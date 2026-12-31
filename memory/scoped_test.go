package memory

import (
	"strings"
	"testing"
	"time"

	r "github.com/Rivermooter/Rune/runeproto"
	"github.com/Rivermooter/Warden/store"
	"github.com/Rivermooter/Warden/tools"
)

func TestScopedMetadata(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	reg := tools.NewRegistry(ScopedTools(st, false)...)
	key := "qq/main/group/1"
	run := func(name, in string) (string, error) {
		tool, _ := reg.Get(name)
		return tool.Run(tools.WithChat(t.Context(), key), []byte(in))
	}
	trigger := func(user string) {
		m := r.Message{ID: "id-" + user, SenderID: user, Platform: "qq", Account: "main", ChatType: "group", ChatID: "1"}
		if _, err := st.SaveEvent(m, true); err != nil {
			t.Fatal(err)
		}
		if _, err := st.Append(key, store.Append{LastTrigger: m.ID}); err != nil {
			t.Fatal(err)
		}
	}
	trigger("a")
	if _, err = run("memory_save", `{"text":"偏好","scope":"user","importance":5,"ttl":"1h"}`); err != nil {
		t.Fatal(err)
	}
	if _, err = run("memory_save", `{"text":"不共享","scope":"global"}`); err == nil {
		t.Fatal("全局写入未拦截")
	}
	if _, err = st.SaveMemory(key, "老记录"); err != nil {
		t.Fatal(err)
	}
	if _, err = st.Remember(store.Memory{Scope: key, Text: "超时记录", Expires: time.Now().Add(-time.Minute), Importance: 5}); err != nil {
		t.Fatal(err)
	}
	if _, err = st.SaveMemory(store.GlobalScope, "旧共享"); err != nil {
		t.Fatal(err)
	}
	got, err := run("memory_search", "{}")
	if err != nil || !strings.HasPrefix(got, "#1") || !strings.Contains(got, "来源:id-a") || !strings.Contains(got, "到期:") || !strings.Contains(got, "老记录") || strings.Contains(got, "超时") || strings.Contains(got, "共享") {
		t.Fatal(got, err)
	}
	trigger("b")
	got, err = run("memory_search", "{}")
	if err != nil || strings.Contains(got, "偏好") {
		t.Fatal(got, err)
	}
	if _, err = run("memory_delete", `{"id":1}`); err == nil {
		t.Fatal("跨用户删除")
	}
}
