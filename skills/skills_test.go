package skills

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Rivermooter/Warden/sandbox"
)

func write(t *testing.T, path, s string) {
	os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, []byte(s), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLoadAndRun(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "pdf/SKILL.md"), "---\nname: pdf\ndescription: 处理 PDF 文件\n---\n\n先跑 scripts/info.py。\n")
	write(t, filepath.Join(root, "pdf/scripts/info.py"), "print('hi')\n")
	write(t, filepath.Join(root, "pdf/.git/x"), "no")
	write(t, filepath.Join(root, "notes/SKILL.md"), "---\ndescription: 没写 name，用目录名\n---\n正文\n")
	write(t, filepath.Join(root, "other.txt"), "不是技能")
	single := t.TempDir()
	write(t, filepath.Join(single, "SKILL.md"), "---\nname: pdf\ndescription: 重名的，应被忽略\n---\n")

	ss, err := Load(root, single)
	if err != nil {
		t.Fatal(err)
	}
	if len(ss) != 2 || ss[0].Name != "notes" || ss[1].Description != "处理 PDF 文件" {
		t.Fatalf("%+v", ss)
	}
	if p := Prompt(ss); !strings.Contains(p, "- pdf：处理 PDF 文件") {
		t.Fatal(p)
	}

	sb, _ := sandbox.NewLocal(t.TempDir())
	tool := NewTool(ss, sb)
	out, err := tool.Run(context.Background(), json.RawMessage(`{"name":"pdf"}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(out, "先跑 scripts/info.py。") || !strings.Contains(out, "- scripts/info.py") || strings.Contains(out, ".git") {
		t.Fatal(out)
	}
	if b, err := sb.ReadFile(context.Background(), "skills/pdf/scripts/info.py"); err != nil || string(b) != "print('hi')\n" {
		t.Fatal(string(b), err)
	}
	if _, err := tool.Run(context.Background(), json.RawMessage(`{"name":"nope"}`)); err == nil {
		t.Fatal("不存在的技能应报错")
	}
}

func TestMissingDescription(t *testing.T) {
	root := t.TempDir()
	write(t, filepath.Join(root, "x/SKILL.md"), "只有正文")
	if _, err := Load(root); err == nil {
		t.Fatal("没有 description 应报错")
	}
}
