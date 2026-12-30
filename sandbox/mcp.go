package sandbox

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Caller 能调 MCP 服务上的工具。mcpclient.Server 实现了它。
type Caller interface {
	Call(ctx context.Context, tool string, args any) (text string, isError bool, err error)
}

// MCP 用一个 MCP 服务的三个工具当沙箱：执行命令、读文件、写文件。
//
// 参数格式按 Instabox MCP 来：exec 收 argv、cwd、env、stdin、timeout_seconds，
// read_file 收 path，write_file 收 path、content、encoding、parents。
// 别的 MCP 沙箱只要参数一样也能用；工具名可以改。
// Args 里的参数每次都带上，比如 {"machine": "m_xxx"}。
type MCP struct {
	Server Caller
	Args   map[string]any
	// 工具名，默认 exec、read_file、write_file。
	ExecTool, ReadTool, WriteTool string
	Workdir                       string        // 相对路径相对这个目录；空则相对机器的 HOME
	DefaultTimeout                time.Duration // 默认 2 分钟，最长 10 分钟
}

func (m *MCP) args(extra map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range m.Args {
		out[k] = v
	}
	for k, v := range extra {
		out[k] = v
	}
	return out
}

func (m *MCP) path(p string) string {
	if m.Workdir == "" || (len(p) > 0 && p[0] == '/') {
		return p
	}
	if p == "" {
		return m.Workdir
	}
	return m.Workdir + "/" + p
}

func name(n, def string) string {
	if n == "" {
		return def
	}
	return n
}

func (m *MCP) Exec(ctx context.Context, req ExecRequest) (ExecResult, error) {
	if len(req.Command) == 0 {
		return ExecResult{}, errors.New("sandbox: 命令为空")
	}
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = m.DefaultTimeout
	}
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	if timeout > 10*time.Minute {
		timeout = 10 * time.Minute
	}
	a := map[string]any{"argv": req.Command, "timeout_seconds": int((timeout + time.Second - 1) / time.Second)}
	if dir := m.path(req.Dir); dir != "" {
		// 工作目录可能还不存在：用 sh 先建出来
		a["argv"] = append([]string{"sh", "-c", `mkdir -p "$0" && cd "$0" && exec "$@"`, dir}, req.Command...)
	}
	if len(req.Env) > 0 {
		env := map[string]string{}
		for _, e := range req.Env {
			for i := 0; i < len(e); i++ {
				if e[i] == '=' {
					env[e[:i]] = e[i+1:]
					break
				}
			}
		}
		a["env"] = env
	}
	if len(req.Stdin) > 0 {
		a["stdin"] = string(req.Stdin)
	}
	text, isErr, err := m.Server.Call(ctx, name(m.ExecTool, "exec"), m.args(a))
	if err != nil {
		return ExecResult{}, err
	}
	var r struct {
		Stdout    string `json:"stdout"`
		Stderr    string `json:"stderr"`
		ExitCode  *int   `json:"exitCode"`
		ExitCode2 *int   `json:"exit_code"`
		TimedOut  bool   `json:"timedOut"`
		TimedOut2 bool   `json:"timed_out"`
	}
	if json.Unmarshal([]byte(text), &r) != nil || (r.ExitCode == nil && r.ExitCode2 == nil) {
		if isErr {
			return ExecResult{}, fmt.Errorf("sandbox: %s", text)
		}
		return ExecResult{Stdout: []byte(text)}, nil
	}
	res := ExecResult{Stdout: []byte(r.Stdout), Stderr: []byte(r.Stderr), TimedOut: r.TimedOut || r.TimedOut2}
	if r.ExitCode != nil {
		res.ExitCode = *r.ExitCode
	} else {
		res.ExitCode = *r.ExitCode2
	}
	if res.TimedOut {
		res.ExitCode = -1
	}
	return res, nil
}

func (m *MCP) ReadFile(ctx context.Context, p string) ([]byte, error) {
	text, isErr, err := m.Server.Call(ctx, name(m.ReadTool, "read_file"), m.args(map[string]any{"path": m.path(p), "max_bytes": 1 << 20}))
	if err != nil {
		return nil, err
	}
	if isErr {
		return nil, fmt.Errorf("sandbox: %s", text)
	}
	var r struct {
		Content  *string `json:"content"`
		Encoding string  `json:"encoding"`
	}
	if json.Unmarshal([]byte(text), &r) != nil || r.Content == nil {
		return []byte(text), nil
	}
	if r.Encoding == "base64" {
		return base64.StdEncoding.DecodeString(*r.Content)
	}
	return []byte(*r.Content), nil
}

func (m *MCP) WriteFile(ctx context.Context, p string, data []byte) error {
	text, isErr, err := m.Server.Call(ctx, name(m.WriteTool, "write_file"), m.args(map[string]any{
		"path": m.path(p), "content": base64.StdEncoding.EncodeToString(data), "encoding": "base64", "parents": true,
	}))
	if err != nil {
		return err
	}
	if isErr {
		return fmt.Errorf("sandbox: %s", text)
	}
	return nil
}
