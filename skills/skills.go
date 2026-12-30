// Package skills 加载 SKILL.md 格式的技能。
//
// 一个技能是一个目录，里面有 SKILL.md：开头是 YAML 头（name、description），
// 下面是正文，目录里还可以放脚本和参考文件。
//
// 模型平时只看到技能的名字和一句话说明（写进系统提示词）。用到时调 load_skill，
// 拿到正文，同时技能目录被复制进沙箱的 skills/<名字>/，里面的脚本可以直接跑。
package skills

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/Rivermooter/Warden/provider"
	"github.com/Rivermooter/Warden/sandbox"
	"github.com/Rivermooter/Warden/tools"
)

// Skill 是一个技能。
type Skill struct {
	Name        string
	Description string
	Dir         string // 技能所在的目录
	Body        string // SKILL.md 去掉 YAML 头之后的正文
}

// 复制进沙箱的上限：单个文件 2 MB，一个技能一共 20 MB。
const (
	maxFile  = 2 << 20
	maxTotal = 20 << 20
)

// Load 从几个目录里找技能：目录本身有 SKILL.md 就算一个，否则看它下面每个子目录。
// 同名的以先找到的为准。
func Load(dirs ...string) ([]Skill, error) {
	seen := map[string]bool{}
	var out []Skill
	add := func(dir string) error {
		sk, err := parse(dir)
		if err != nil {
			return err
		}
		if !seen[sk.Name] {
			seen[sk.Name] = true
			out = append(out, sk)
		}
		return nil
	}
	for _, d := range dirs {
		if _, err := os.Stat(filepath.Join(d, "SKILL.md")); err == nil {
			if err := add(d); err != nil {
				return nil, err
			}
			continue
		}
		entries, err := os.ReadDir(d)
		if err != nil {
			return nil, err
		}
		for _, e := range entries {
			sub := filepath.Join(d, e.Name())
			if !e.IsDir() {
				continue
			}
			if _, err := os.Stat(filepath.Join(sub, "SKILL.md")); err != nil {
				continue
			}
			if err := add(sub); err != nil {
				return nil, err
			}
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func parse(dir string) (Skill, error) {
	b, err := os.ReadFile(filepath.Join(dir, "SKILL.md"))
	if err != nil {
		return Skill{}, err
	}
	b = bytes.ReplaceAll(b, []byte("\r\n"), []byte("\n"))
	sk := Skill{Dir: dir, Body: string(b)}
	if rest, ok := bytes.CutPrefix(b, []byte("---\n")); ok {
		if head, body, ok := bytes.Cut(rest, []byte("\n---")); ok {
			var meta struct {
				Name        string `yaml:"name"`
				Description string `yaml:"description"`
			}
			if err := yaml.Unmarshal(head, &meta); err != nil {
				return Skill{}, fmt.Errorf("%s/SKILL.md 的 YAML 头解不开: %w", dir, err)
			}
			sk.Name, sk.Description = meta.Name, strings.TrimSpace(meta.Description)
			sk.Body = strings.TrimLeft(strings.TrimPrefix(string(body), "-"), "\n")
		}
	}
	if sk.Name == "" {
		sk.Name = filepath.Base(dir)
	}
	if sk.Description == "" {
		return Skill{}, fmt.Errorf("%s/SKILL.md 没有 description", dir)
	}
	return sk, nil
}

// Prompt 生成加在系统提示词后面的技能列表。没有技能时返回空。
func Prompt(ss []Skill) string {
	if len(ss) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("你有下面这些技能。任务用得上某个技能时，先调 load_skill 读它的说明再动手：\n")
	for _, s := range ss {
		fmt.Fprintf(&b, "- %s：%s\n", s.Name, s.Description)
	}
	return b.String()
}

// Tool 是 load_skill 工具。
type Tool struct {
	skills  map[string]Skill
	sandbox sandbox.Sandbox
	// Root 是沙箱里放技能文件的目录，默认 skills。
	Root string
}

// NewTool 建 load_skill 工具。sb 为空时不复制文件。
func NewTool(ss []Skill, sb sandbox.Sandbox) *Tool {
	m := map[string]Skill{}
	for _, s := range ss {
		m[s.Name] = s
	}
	return &Tool{skills: m, sandbox: sb, Root: "skills"}
}

// Spec 实现 tools.Tool。
func (t *Tool) Spec() provider.ToolSpec {
	names := make([]string, 0, len(t.skills))
	for n := range t.skills {
		names = append(names, n)
	}
	sort.Strings(names)
	return provider.ToolSpec{Name: "load_skill", Description: "读一个技能的完整说明，并把它的文件放进沙箱。",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{
			"name": map[string]any{"type": "string", "enum": names},
		}, "required": []string{"name"}}}
}

// Replayable：读说明、覆盖同样的文件，重跑无害。
func (t *Tool) Replayable() bool { return true }

// Run 实现 tools.Tool。
func (t *Tool) Run(ctx context.Context, in json.RawMessage) (string, error) {
	var p struct{ Name string }
	if err := tools.Decode(in, &p); err != nil {
		return "", err
	}
	sk, ok := t.skills[p.Name]
	if !ok {
		return "", fmt.Errorf("没有叫 %s 的技能", p.Name)
	}
	files, err := t.copy(ctx, sk)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString(sk.Body)
	if len(files) > 0 {
		dst := t.Root + "/" + sk.Name
		fmt.Fprintf(&b, "\n\n---\n这个技能的文件已放在沙箱的 %s/ 下（说明里的相对路径都相对这个目录，脚本用 bash、python3 等来跑）：\n", dst)
		for _, f := range files {
			b.WriteString("- " + f + "\n")
		}
	}
	return b.String(), nil
}

func (t *Tool) copy(ctx context.Context, sk Skill) ([]string, error) {
	var files []string
	total := 0
	err := filepath.WalkDir(sk.Dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		name := d.Name()
		if d.IsDir() {
			if strings.HasPrefix(name, ".") && path != sk.Dir {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasPrefix(name, ".") || name == "SKILL.md" || !d.Type().IsRegular() {
			return nil
		}
		rel, _ := filepath.Rel(sk.Dir, path)
		rel = filepath.ToSlash(rel)
		info, err := d.Info()
		if err != nil {
			return err
		}
		if info.Size() > maxFile {
			files = append(files, rel+"（太大，没有复制）")
			return nil
		}
		total += int(info.Size())
		if total > maxTotal {
			return fmt.Errorf("技能 %s 的文件太多，超过 %d MB", sk.Name, maxTotal>>20)
		}
		files = append(files, rel)
		if t.sandbox == nil {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return t.sandbox.WriteFile(ctx, t.Root+"/"+sk.Name+"/"+rel, data)
	})
	return files, err
}
