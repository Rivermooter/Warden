package store

import (
	"encoding/json"
	"path/filepath"
	"testing"

	runeproto "github.com/Rivermooter/Rune/runeproto"

	"github.com/Rivermooter/Warden/provider"
)

func msg(id string, seq int64, text string) runeproto.Message {
	return runeproto.Message{ID: id, Seq: seq, Type: runeproto.TypeMessageCreated, Platform: "qq", Account: "bot",
		ChatType: "group", ChatID: "g1", SenderID: "u1", MessageID: "pm_" + id, Text: text}
}

func TestReplyTarget(t *testing.T) {
	st, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	key := "qq/main/group/1"
	_, err = st.Append(key, Append{Outbox: &Outbox{Echo: "test", Action: runeproto.ActionSendMessage, Params: []byte(`{}`)}})
	if err != nil {
		t.Fatal(err)
	}
	if err = st.MarkOutbox("test", OutboxDone, 0, []byte(`{"id":"out1"}`)); err != nil {
		t.Fatal(err)
	}
	if ok, err := st.SentMessage(key, "out1"); err != nil || !ok {
		t.Fatal(err)
	}
	if ok, err := st.SentMessage("another", "out1"); err != nil || ok {
		t.Fatal("跨会话触发", err)
	}
}

func TestEventsAndSeq(t *testing.T) {
	s, err := Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if n, _ := s.LastSeq(); n != 0 {
		t.Fatalf("新库 last_seq 应为 0，实际 %d", n)
	}
	if isNew, err := s.SaveEvent(msg("e1", 1, "a"), false); err != nil || !isNew {
		t.Fatal(isNew, err)
	}
	if isNew, _ := s.SaveEvent(msg("e1", 1, "a"), false); isNew {
		t.Fatal("重复的事件不应算新的")
	}
	if _, err := s.SaveEvent(msg("e3", 3, "c"), true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SaveEvent(msg("e2", 2, "b"), false); err != nil { // 乱序到达不能让 last_seq 倒退
		t.Fatal(err)
	}
	self := msg("e4", 4, "我发的")
	self.SenderID = "bot"
	if _, err := s.SaveEvent(self, true); err != nil {
		t.Fatal(err)
	}
	if n, _ := s.LastSeq(); n != 4 {
		t.Fatalf("last_seq 应为 4，实际 %d", n)
	}
	key := ChatKey("qq", "bot", "group", "g1")
	pend, err := s.Pending(key)
	if err != nil {
		t.Fatal(err)
	}
	if len(pend) != 3 || pend[0].Message.ID != "e1" || pend[1].Message.ID != "e2" || !pend[2].Trigger {
		t.Fatalf("待处理消息不对: %+v", pend)
	}

	params, _ := json.Marshal(map[string]string{"x": "y"})
	idx, err := s.Append(key, Append{
		Turn:        provider.Turn{Role: provider.RoleUser, Text: "a b c"},
		Consume:     []string{"e1", "e2", "e3"},
		LastTrigger: "pm_e3",
	})
	if err != nil || idx != 0 {
		t.Fatal(idx, err)
	}
	if _, err := s.Append(key, Append{Turn: provider.Turn{Role: provider.RoleAssistant, Text: "好"},
		Outbox: &Outbox{Action: runeproto.ActionSendMessage, Params: params}}); err != nil {
		t.Fatal(err)
	}
	if pend, _ := s.Pending(key); len(pend) != 0 {
		t.Fatalf("消息应已处理完: %+v", pend)
	}
	c, err := s.Chat(key)
	if err != nil || c.LastTrigger != "pm_e3" || c.ChatID != "g1" {
		t.Fatalf("会话信息不对: %+v %v", c, err)
	}
	tr, _ := s.Transcript(key)
	if len(tr) != 2 || tr[1].Text != "好" {
		t.Fatalf("对话记录不对: %+v", tr)
	}
	out, _ := s.PendingOutbox()
	if len(out) != 1 || out[0].Echo != key+"#1" {
		t.Fatalf("发件箱不对: %+v", out)
	}
	if err := s.MarkOutbox(out[0].Echo, OutboxDone, 0, json.RawMessage(`{"id":"o1"}`)); err != nil {
		t.Fatal(err)
	}
	if out, _ := s.PendingOutbox(); len(out) != 0 {
		t.Fatal("确认后不应再待发")
	}
}

func TestToolClaims(t *testing.T) {
	s, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	call := provider.ToolCall{ID: "c1", Name: "run_code", Input: json.RawMessage(`{"code":"ls"}`)}
	if _, ok, _ := s.ToolCall("c1"); ok {
		t.Fatal("还没有记录")
	}
	if err := s.ClaimTool("k", call); err != nil {
		t.Fatal(err)
	}
	tc, ok, _ := s.ToolCall("c1")
	if !ok || tc.State != ToolClaimed {
		t.Fatalf("%+v", tc)
	}
	if err := s.FinishTool("c1", "done", false); err != nil {
		t.Fatal(err)
	}
	tc, _, _ = s.ToolCall("c1")
	if tc.State != ToolDone || tc.Result != "done" {
		t.Fatalf("%+v", tc)
	}
}

// v0.1 时建的库没有 chat_parent 列，打开时要补上。
func TestOpenOldDB(t *testing.T) {
	path := filepath.Join(t.TempDir(), "old.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec(`ALTER TABLE chats DROP COLUMN chat_parent`); err != nil {
		t.Fatal(err)
	}
	s.Close()
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	m := msg("e1", 1, "a")
	m.ChatParent = "guild-1"
	if _, err := s.SaveEvent(m, true); err != nil {
		t.Fatal(err)
	}
	c, err := s.Chat(KeyOf(m))
	if err != nil || c.ChatParent != "guild-1" {
		t.Fatalf("chat_parent 没存上: %+v %v", c, err)
	}
}
