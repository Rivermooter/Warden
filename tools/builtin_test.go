package tools

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Rivermooter/Warden/sandbox"
)

func TestBuiltins(t *testing.T) {
	ctx := context.Background()
	sb, err := sandbox.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r := NewRegistry(Builtins(sb)...)
	if got := len(r.Specs()); got != 3 {
		t.Fatalf("应有 3 个工具，实际 %d", got)
	}
	w, _ := r.Get("write_file")
	if _, err := w.Run(ctx, json.RawMessage(`{"path":"hi.py","content":"print(6*7)"}`)); err != nil {
		t.Fatal(err)
	}
	rd, _ := r.Get("read_file")
	out, err := rd.Run(ctx, json.RawMessage(`{"path":"hi.py"}`))
	if err != nil || out != "print(6*7)" {
		t.Fatalf("read_file: %q %v", out, err)
	}
	rc, _ := r.Get("run_code")
	out, err = rc.Run(ctx, json.RawMessage(`{"language":"bash","code":"echo 42; exit 1"}`))
	if err != nil || !strings.Contains(out, "退出码 1") || !strings.Contains(out, "42") {
		t.Fatalf("run_code: %q %v", out, err)
	}
	if _, err := rc.Run(ctx, json.RawMessage(`{"language":"cobol","code":""}`)); err == nil {
		t.Fatal("不支持的语言应该报错")
	}
	if rc.Replayable() || !w.Replayable() {
		t.Fatal("Replayable 设置不对")
	}
}

func TestTruncate(t *testing.T) {
	s := strings.Repeat("中", 10) // 每个 3 字节
	got := truncate(s, 10)
	if !strings.HasPrefix(got, "中中中\n") {
		t.Fatalf("截断位置不对: %q", got)
	}
}
