package sandbox

import (
	"context"
	"strings"
	"testing"
)

func TestReadNotes(t *testing.T) {
	l, err := NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	if got := ReadNotes(ctx, l, "etc/hold/AGENTS.md", 0); got != "" {
		t.Fatalf("没有文件时应为空，得到 %q", got)
	}
	if err := l.WriteFile(ctx, "etc/hold/AGENTS.md", []byte("\n# 环境\n装了 Python、Go\n")); err != nil {
		t.Fatal(err)
	}
	if got := ReadNotes(ctx, l, "etc/hold/AGENTS.md", 0); got != "# 环境\n装了 Python、Go" {
		t.Fatalf("得到 %q", got)
	}
	got := ReadNotes(ctx, l, "etc/hold/AGENTS.md", 10)
	if !strings.HasPrefix(got, "# 环境\n") || !strings.Contains(got, "省略") {
		t.Fatalf("截断不对：%q", got)
	}
	if got := ReadNotes(ctx, l, "", 0); got != "" {
		t.Fatal("路径为空时应为空")
	}
}
