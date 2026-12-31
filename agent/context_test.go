package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	r "github.com/Rivermooter/Rune/runeproto"
	"github.com/Rivermooter/Warden/compact"
	"github.com/Rivermooter/Warden/provider"
	"github.com/Rivermooter/Warden/provider/scripted"
	"github.com/Rivermooter/Warden/store"
)

func fixture(t *testing.T) (*Agent, string) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { st.Close() })
	a := &Agent{Store: st, Compact: &compact.Manager{Policy: compact.Policy{Enabled: true, MaxTokens: 4096, KeepRounds: 1, KeepMessages: 1, Threshold: 0.7, SummaryTokens: 200}}}
	a.defaults()
	return a, "qq/a/group/1"
}

func put(t *testing.T, a *Agent, id string, seq int64, trigger bool) {
	t.Helper()
	if _, err := a.Store.SaveEvent(r.Message{ID: id, Platform: "qq", Account: "a", ChatType: "group", ChatID: "1", Seq: seq, Text: id}, trigger); err != nil {
		t.Fatal(err)
	}
}

func TestRollingSummary(t *testing.T) {
	a, chat := fixture(t)
	p := scripted.New(scripted.Say("甲"), scripted.Say("乙"), scripted.Say("丙"))
	summary := scripted.New(scripted.Say("摘要一"))
	a.Provider = p
	a.Compact.Model = summary
	a.Compact.Threshold = 0.01
	for i, s := range []string{"第一个问题", "第二个问题", "第三个问题"} {
		put(t, a, s, int64(i+1), true)
		if err := a.Process(t.Context(), chat); err != nil {
			t.Fatal(err)
		}
	}
	req := p.Requests[2]
	tr, _ := a.Store.Transcript(chat)
	if len(tr) != 6 || len(req.Turns) != 3 || !strings.Contains(req.Turns[0].Text, "摘要一") || strings.Contains(req.Turns[0].Text, "第一个问题") || !strings.Contains(req.Turns[0].Text, "第二个问题") {
		t.Fatalf("%+v", req)
	}
	if !strings.Contains(summary.Requests[0].Turns[0].Text, "第一个问题") || len(summary.Requests[0].Tools) != 0 {
		t.Fatal("摘要输入错误")
	}
	v, _ := a.Store.Summary("another")
	if v.History != "" {
		t.Fatal("摘要跨会话")
	}
}

func TestIdleBacklog(t *testing.T) {
	a, chat := fixture(t)
	a.Compact.Idle = 30 * time.Millisecond
	a.Compact.Model = scripted.New(scripted.Say("群聊主题"))
	p := scripted.New(scripted.Say("回复"))
	a.Provider = p
	put(t, a, "甲", 1, false)
	put(t, a, "乙", 2, false)
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- a.Run(ctx) }()
	defer func() { cancel(); <-done }()
	deadline := time.Now().Add(2 * time.Second)
	for {
		v, err := a.Store.Summary(chat)
		if err != nil {
			t.Fatal(err)
		}
		if v.Backlog == "群聊主题" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("没有空闲压缩")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if p.Calls() != 0 {
		t.Fatal("旁听不应主动回复")
	}
	put(t, a, "问题", 3, true)
	a.Notify(chat)
	for p.Calls() == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if p.Calls() != 1 || !strings.Contains(p.Requests[0].Turns[0].Text, "群聊主题") || !strings.Contains(p.Requests[0].Turns[0].Text, "乙") {
		t.Fatal("没有带上摘要和原文")
	}
}

func TestNoPartialSummary(t *testing.T) {
	a, chat := fixture(t)
	put(t, a, "甲", 1, false)
	put(t, a, "乙", 2, false)
	a.Compact.Model = scripted.New(scripted.Say(""))
	if err := a.compactIdle(t.Context(), chat); err == nil {
		t.Fatal("空摘要无效")
	}
	ps, _ := a.Store.Pending(chat)
	if len(ps) != 2 {
		t.Fatal("失败后不应消费消息")
	}
}

func TestToolBoundary(t *testing.T) {
	a, _ := fixture(t)
	turns := []provider.Turn{{Role: "user"}, {Role: "assistant"}, {Role: "user"}, {Role: "assistant"}, {Role: "user"}, {Role: "assistant", ToolCalls: []provider.ToolCall{{ID: "x"}}}, {Role: "user", ToolResults: []provider.ToolResult{{CallID: "x"}}}}
	if n := a.Compact.Cut(turns, 0, true); n != 2 {
		t.Fatal(n)
	}
}

func TestOversizeInput(t *testing.T) {
	a, chat := fixture(t)
	p := scripted.New()
	a.Provider = p
	put(t, a, strings.Repeat("大", 5000), 1, true)
	if err := a.Process(t.Context(), chat); err != nil {
		t.Fatal(err)
	}
	out, err := a.Store.PendingOutbox()
	if err != nil || p.Calls() != 0 || len(out) != 1 || !strings.Contains(string(out[0].Params), "超过上下文预算") {
		t.Fatal(err, p.Calls(), len(out))
	}
}
