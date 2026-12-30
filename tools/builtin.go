package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Rivermooter/Warden/provider"
	"github.com/Rivermooter/Warden/sandbox"
)

const (
	maxExecOutput = 16 << 10
	maxReadOutput = 64 << 10
)

// Builtins 返回三个内嵌工具：run_code、read_file、write_file。
func Builtins(sb sandbox.Sandbox) []Tool {
	return []Tool{&RunCode{SB: sb}, &ReadFile{SB: sb}, &WriteFile{SB: sb}}
}

// RunCode 在沙箱里跑一段 bash、python 或 node 代码。
type RunCode struct{ SB sandbox.Sandbox }

func (t *RunCode) Spec() provider.ToolSpec {
	return provider.ToolSpec{
		Name:        "run_code",
		Description: "在沙箱里执行一段代码，返回退出码、标准输出和标准错误。适合跑命令、算东西、装包、检查文件。每次执行都是新进程，变量不会保留，要保留的东西写进文件。",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"language":        map[string]any{"type": "string", "enum": []string{"bash", "python", "node"}, "description": "代码的语言"},
				"code":            map[string]any{"type": "string", "description": "要执行的代码"},
				"timeout_seconds": map[string]any{"type": "integer", "description": "超时秒数，默认 60，最多 600"},
			},
			"required": []string{"language", "code"},
		},
	}
}

func (t *RunCode) Replayable() bool { return false }

func (t *RunCode) Run(ctx context.Context, input json.RawMessage) (string, error) {
	var in struct {
		Language       string `json:"language"`
		Code           string `json:"code"`
		TimeoutSeconds int    `json:"timeout_seconds"`
	}
	if err := decode(input, &in); err != nil {
		return "", err
	}
	var cmd []string
	switch in.Language {
	case "bash", "":
		cmd = []string{"bash", "-c", in.Code}
	case "python":
		cmd = []string{"python3", "-c", in.Code}
	case "node":
		cmd = []string{"node", "-e", in.Code}
	default:
		return "", fmt.Errorf("不支持的语言 %q，只能是 bash、python、node", in.Language)
	}
	timeout := time.Duration(in.TimeoutSeconds) * time.Second
	if timeout <= 0 {
		timeout = 60 * time.Second
	}
	if timeout > 10*time.Minute {
		timeout = 10 * time.Minute
	}
	res, err := t.SB.Exec(ctx, sandbox.ExecRequest{Command: cmd, Timeout: timeout})
	if err != nil {
		return "", err
	}
	var b strings.Builder
	if res.TimedOut {
		fmt.Fprintf(&b, "超时（%s）被终止\n", timeout)
	} else {
		fmt.Fprintf(&b, "退出码 %d\n", res.ExitCode)
	}
	if len(res.Stdout) > 0 {
		fmt.Fprintf(&b, "--- stdout ---\n%s\n", res.Stdout)
	}
	if len(res.Stderr) > 0 {
		fmt.Fprintf(&b, "--- stderr ---\n%s\n", res.Stderr)
	}
	return truncate(strings.TrimRight(b.String(), "\n"), maxExecOutput), nil
}

// ReadFile 读沙箱里的一个文本文件。
type ReadFile struct{ SB sandbox.Sandbox }

func (t *ReadFile) Spec() provider.ToolSpec {
	return provider.ToolSpec{
		Name:        "read_file",
		Description: "读取沙箱里的一个文本文件。路径相对沙箱根目录。",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"path": map[string]any{"type": "string", "description": "文件路径"},
			},
			"required": []string{"path"},
		},
	}
}

func (t *ReadFile) Replayable() bool { return true }

func (t *ReadFile) Run(ctx context.Context, input json.RawMessage) (string, error) {
	var in struct {
		Path string `json:"path"`
	}
	if err := decode(input, &in); err != nil {
		return "", err
	}
	if in.Path == "" {
		return "", errors.New("缺少 path")
	}
	b, err := t.SB.ReadFile(ctx, in.Path)
	if err != nil {
		return "", err
	}
	return truncate(string(b), maxReadOutput), nil
}

// WriteFile 把内容写进沙箱里的一个文件，覆盖原有内容。
type WriteFile struct{ SB sandbox.Sandbox }

func (t *WriteFile) Spec() provider.ToolSpec {
	return provider.ToolSpec{
		Name:        "write_file",
		Description: "把内容写进沙箱里的一个文件，文件已存在就覆盖，目录不存在会自动建。路径相对沙箱根目录。",
		InputSchema: map[string]any{
			"type": "object",
			"properties": map[string]any{
				"path":    map[string]any{"type": "string", "description": "文件路径"},
				"content": map[string]any{"type": "string", "description": "完整的文件内容"},
			},
			"required": []string{"path", "content"},
		},
	}
}

func (t *WriteFile) Replayable() bool { return true }

func (t *WriteFile) Run(ctx context.Context, input json.RawMessage) (string, error) {
	var in struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	}
	if err := decode(input, &in); err != nil {
		return "", err
	}
	if in.Path == "" {
		return "", errors.New("缺少 path")
	}
	if err := t.SB.WriteFile(ctx, in.Path, []byte(in.Content)); err != nil {
		return "", err
	}
	return fmt.Sprintf("已写入 %s（%d 字节）", in.Path, len(in.Content)), nil
}
