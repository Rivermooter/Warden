package memory

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/Rivermooter/Warden/store"
	"github.com/Rivermooter/Warden/tools"
)

func TestMemory(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	reg := tools.NewRegistry(Tools(st)...)
	run := func(chat, name, in string) (string, error) {
		tl, _ := reg.Get(name)
		return tl.Run(tools.WithChat(context.Background(), chat), json.RawMessage(in))
	}
	if out, err := run("qq/a/group/1", "memory_save", `{"text":"Bergman 喜欢短回复"}`); err != nil || !strings.Contains(out, "#1") {
		t.Fatal(out, err)
	}
	run("qq/a/group/1", "memory_save", `{"text":"Bergman 喜欢短回复"}`) // 重复不再存
	run("qq/a/group/2", "memory_save", `{"text":"项目叫 Rivermooter","scope":"global"}`)
	run("qq/a/group/2", "memory_save", `{"text":"二群的秘密_100%"}`)

	out, _ := run("qq/a/group/1", "memory_search", `{}`)
	if !strings.Contains(out, "短回复") || !strings.Contains(out, "Rivermooter") || strings.Contains(out, "秘密") {
		t.Fatalf("会话之间不该串: %s", out)
	}
	if out, _ := run("qq/a/group/2", "memory_search", `{"query":"秘密 100%"}`); !strings.Contains(out, "秘密") {
		t.Fatal(out)
	}
	if out, _ := run("qq/a/group/2", "memory_search", `{"query":"bergman"}`); out != "没有找到。" {
		t.Fatal(out)
	}
	if _, err := run("qq/a/group/2", "memory_delete", `{"id":1}`); err == nil {
		t.Fatal("不能删别的会话的记忆")
	}
	if _, err := run("qq/a/group/1", "memory_delete", `{"id":1}`); err != nil {
		t.Fatal(err)
	}
}
