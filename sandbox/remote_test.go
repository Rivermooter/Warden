package sandbox

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// 假 docker：exec 时去掉容器名，在本机跑后面的命令；路径映射到临时目录下。
const fakeDocker = `#!/bin/bash
root="$FAKE_ROOT"
case "$1" in
inspect) [ -f "$root/.running" ] && echo true || exit 1 ;;
run) touch "$root/.running"; echo id ;;
start) touch "$root/.running" ;;
exec)
  shift
  while [[ "$1" == -* ]]; do
    case "$1" in -w) shift 2;; -e) export "$2"; shift 2;; *) shift;; esac
  done
  shift # 容器名
  # 把容器里的绝对路径映射到 $root 下
  args=()
  for a in "$@"; do args+=("${a//\/workspace/$root/workspace}"); done
  exec "${args[@]}"
  ;;
esac
`

func fakeDockerSetup(t *testing.T) (*Docker, string) {
	root := t.TempDir()
	bin := filepath.Join(t.TempDir(), "docker")
	os.WriteFile(bin, []byte(fakeDocker), 0o755)
	t.Setenv("FAKE_ROOT", root)
	return &Docker{Container: "hold-1", Image: "hold:latest", Binary: bin}, root
}

func TestDocker(t *testing.T) {
	d, root := fakeDockerSetup(t)
	ctx := context.Background()
	if err := d.Ensure(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, ".running")); err != nil {
		t.Fatal("应该建了容器")
	}
	if err := d.WriteFile(ctx, "a/b.txt", []byte("你好")); err != nil {
		t.Fatal(err)
	}
	if b, err := d.ReadFile(ctx, "a/b.txt"); err != nil || string(b) != "你好" {
		t.Fatal(string(b), err)
	}
	res, err := d.Exec(ctx, ExecRequest{Command: []string{"bash", "-c", "cat; echo $X; exit 3"}, Stdin: []byte("in\n"), Env: []string{"X=1"}})
	if err != nil || res.ExitCode != 3 || string(res.Stdout) != "in\n1\n" {
		t.Fatalf("%+v %v", res, err)
	}
	res, err = d.Exec(ctx, ExecRequest{Command: []string{"sleep", "5"}, Timeout: time.Second})
	if err != nil || !res.TimedOut {
		t.Fatalf("应超时: %+v %v", res, err)
	}
	if _, err := d.ReadFile(ctx, "nope"); err == nil {
		t.Fatal("读不存在的文件应报错")
	}
}

// fakeCaller 模拟 Instabox MCP 的三个工具，落到一个本地沙箱上。
type fakeCaller struct {
	local *Local
	calls []map[string]any
}

func (f *fakeCaller) Call(ctx context.Context, tool string, args any) (string, bool, error) {
	a := args.(map[string]any)
	f.calls = append(f.calls, a)
	switch tool {
	case "exec":
		req := ExecRequest{Command: a["argv"].([]string), Timeout: time.Duration(a["timeout_seconds"].(int)) * time.Second}
		if s, ok := a["stdin"].(string); ok {
			req.Stdin = []byte(s)
		}
		if env, ok := a["env"].(map[string]string); ok {
			for k, v := range env {
				req.Env = append(req.Env, k+"="+v)
			}
		}
		for i, c := range req.Command { // 把 /home 映射进本地沙箱
			req.Command[i] = strings.ReplaceAll(c, "/home/box", f.local.Root+"/home/box")
		}
		r, err := f.local.Exec(ctx, req)
		if err != nil {
			return err.Error(), true, nil
		}
		b, _ := json.Marshal(map[string]any{"stdout": string(r.Stdout), "stderr": string(r.Stderr), "exitCode": r.ExitCode})
		return string(b), false, nil
	case "read_file":
		data, err := f.local.ReadFile(ctx, a["path"].(string))
		if err != nil {
			return "no such file", true, nil
		}
		b, _ := json.Marshal(map[string]any{"content": string(data), "encoding": "utf-8"})
		return string(b), false, nil
	case "write_file":
		data, _ := base64.StdEncoding.DecodeString(a["content"].(string))
		return "ok", false, f.local.WriteFile(ctx, a["path"].(string), data)
	}
	return "unknown", true, nil
}

func TestMCP(t *testing.T) {
	local, _ := NewLocal(t.TempDir())
	fc := &fakeCaller{local: local}
	m := &MCP{Server: fc, Args: map[string]any{"machine": "m_1"}, Workdir: "/home/box/work"}
	ctx := context.Background()
	if err := m.WriteFile(ctx, "x.txt", []byte("hi")); err != nil {
		t.Fatal(err)
	}
	if b, err := m.ReadFile(ctx, "x.txt"); err != nil || string(b) != "hi" {
		t.Fatal(string(b), err)
	}
	res, err := m.Exec(ctx, ExecRequest{Command: []string{"bash", "-c", "cat x.txt; echo $Y; exit 2"}, Env: []string{"Y=z=1"}})
	if err != nil || res.ExitCode != 2 || string(res.Stdout) != "hiz=1\n" {
		t.Fatalf("%+v %v", res, err)
	}
	for _, c := range fc.calls {
		if c["machine"] != "m_1" {
			t.Fatal("每次都要带 machine", c)
		}
	}
	if _, err := m.ReadFile(ctx, "nope"); err == nil {
		t.Fatal("应报错")
	}
}
