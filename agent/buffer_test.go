package agent_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Rivermooter/Warden/agent"
	"github.com/Rivermooter/Warden/provider/scripted"
	"github.com/Rivermooter/Warden/store"
	"github.com/Rivermooter/Warden/trigger"
)

func TestBufferAndCollect(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	p := scripted.New(scripted.Say("好"))
	a := agent.Agent{Store: st, Provider: p, Buffer: trigger.Buffer{Enabled: true, Debounce: time.Second, MaxWait: time.Second * 2, MaxMessages: 2}}
	m := groupMsg("不要记录到上下文", false)
	m.ID, m.Seq = "ignore", 1
	if _, err := st.RecordEvent(m, false, false); err != nil {
		t.Fatal(err)
	}
	m.ID, m.Seq, m.Text = "q", 2, "指令"
	if _, err := st.SaveEvent(m, true); err != nil {
		t.Fatal(err)
	}
	key := store.KeyOf(m)
	ctx := waitCtx(t)
	done := make(chan error, 1)
	run, cancel := context.WithCancel(ctx)
	defer cancel()
	go func() { done <- a.Run(run) }()
	time.Sleep(80 * time.Millisecond)
	early := p.Calls()
	m.ID, m.Seq, m.Text = "more", 3, "补充"
	if _, err := st.SaveEvent(m, false); err != nil {
		t.Fatal(err)
	}
	a.Notify(key)
	deadline := time.Now().Add(650 * time.Millisecond)
	for p.Calls() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond * 5)
	}
	cancel()
	<-done
	if early != 0 || p.Calls() != 1 {
		t.Fatalf("合并异常：%d → %d", early, p.Calls())
	}
	got := p.Requests[0].Turns[0].Text
	if strings.Contains(got, "不要记录") || !strings.Contains(got, "补充") || !strings.Contains(got, "指令") {
		t.Fatal(got)
	}
}
