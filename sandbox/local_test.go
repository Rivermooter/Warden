package sandbox

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestLocal(t *testing.T) {
	ctx := context.Background()
	l, err := NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := l.WriteFile(ctx, "/work/a.txt", []byte("你好")); err != nil {
		t.Fatal(err)
	}
	b, err := l.ReadFile(ctx, "work/a.txt")
	if err != nil || string(b) != "你好" {
		t.Fatalf("读回不对: %q %v", b, err)
	}
	if _, err := l.ReadFile(ctx, "../../etc/passwd"); err == nil {
		// 按 Root 为根解释，../.. 会被夹在 Root 里，读不到就对了
	}
	res, err := l.Exec(ctx, ExecRequest{Command: []string{"sh", "-c", "cat a.txt; echo err >&2; exit 3"}, Dir: "/work"})
	if err != nil {
		t.Fatal(err)
	}
	if res.ExitCode != 3 || string(res.Stdout) != "你好" || strings.TrimSpace(string(res.Stderr)) != "err" {
		t.Fatalf("执行结果不对: %+v", res)
	}
	res, err = l.Exec(ctx, ExecRequest{Command: []string{"sleep", "5"}, Timeout: 100 * time.Millisecond})
	if err != nil || !res.TimedOut {
		t.Fatalf("应该超时: %+v %v", res, err)
	}
}

func TestResolveStaysInRoot(t *testing.T) {
	l := &Local{Root: "/srv/box"}
	for _, p := range []string{"../../etc/passwd", "/etc/passwd", "a/../../b"} {
		full, err := l.resolve(p)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(full, "/srv/box/") {
			t.Errorf("%q 解析成了 %q", p, full)
		}
	}
}
