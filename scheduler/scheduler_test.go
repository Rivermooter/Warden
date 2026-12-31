package scheduler

import (
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	r "github.com/Rivermooter/Rune/runeproto"
	"github.com/Rivermooter/Warden/agent"
	"github.com/Rivermooter/Warden/compact"
	"github.com/Rivermooter/Warden/provider"
	"github.com/Rivermooter/Warden/provider/scripted"
	"github.com/Rivermooter/Warden/store"
)

func TestRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bot.db")
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	const key = "qq/main/group/100"
	cfg := Config{Timezone: "Asia/Shanghai", Jobs: []Job{
		{Name: "once", Target: key, Action: "agent", Prompt: "提醒", After: time.Minute},
		{Name: "daily", Action: "compact", Cron: "0 4 * * *"},
	}}
	var seen []string
	var st *store.Store
	open := func(at time.Time) *Scheduler {
		var err error
		st, err = store.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		s, err := New(cfg, st, func(chat string) { seen = append(seen, chat) }, true, at)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	s := open(now)
	if s.jobs[1].due != now.Add(8*time.Hour).UnixMilli() {
		t.Fatal("时区错误")
	}
	if err := s.tick(now); err != nil || len(seen) != 0 {
		t.Fatal("过早执行", err)
	}
	st.Close()
	s = open(now.Add(2 * time.Minute))
	if err := s.tick(now.Add(2 * time.Minute)); err != nil || len(seen) != 1 || seen[0] != key {
		t.Fatal(err, seen)
	}
	st.Close()
	s = open(now.Add(3 * time.Minute))
	defer st.Close()
	if err := s.tick(now.Add(4 * time.Minute)); err != nil || len(seen) != 1 {
		t.Fatal("一次性任务重跑", err, seen)
	}
	p := scripted.New(scripted.Say("已提醒"))
	a := agent.Agent{Store: st, Provider: p}
	if err := a.Process(t.Context(), key); err != nil {
		t.Fatal(err)
	}
	if p.Calls() != 1 || !strings.Contains(p.Requests[0].Turns[0].Text, "提醒") {
		t.Fatal("没有消费持久化任务")
	}
	out, _ := st.PendingOutbox()
	var msg r.SendMessageParams
	if len(out) != 1 || json.Unmarshal(out[0].Params, &msg) != nil || msg.ChatID != "100" || msg.ReplyTo != "" {
		t.Fatal(out)
	}
	for _, turn := range []provider.Turn{{Role: "user", Text: "问"}, {Role: "assistant", Text: "答"}} {
		if _, err := st.Append(key, store.Append{Turn: turn}); err != nil {
			t.Fatal(err)
		}
	}
	overdue := now.Add(100 * time.Hour)
	if err := s.tick(overdue); err != nil || len(seen) != 2 || s.jobs[1].due <= overdue.UnixMilli() {
		t.Fatal("错过多轮只补一次", err, seen)
	}
	a.Compact = &compact.Manager{Model: scripted.New(scripted.Say("摘要")), Policy: compact.Policy{MaxTokens: 4096, SummaryTokens: 512, KeepRounds: 1, KeepMessages: 2, Threshold: 0.7}}
	if err := a.Process(t.Context(), key); err != nil {
		t.Fatal(err)
	}
	v, _ := st.Summary(key)
	job, _ := st.NextJob(key)
	if v.History != "摘要" || p.Calls() != 1 || job.ID != 0 {
		t.Fatal(v, job)
	}
}

func TestInvalidJobs(t *testing.T) {
	for _, j := range []Job{
		{Name: "x", Cron: "bad", Action: "compact"},
		{Name: "x", After: time.Second, Action: "agent", Prompt: "不能广播"},
		{Name: "x", After: time.Second, Cron: "* * * * *", Action: "compact"},
		{Name: "x", After: -1, Action: "compact"},
	} {
		if _, err := New(Config{Jobs: []Job{j}}, nil, nil, true, time.Now()); err == nil {
			t.Fatal(j)
		}
	}
}

func TestRemovedSchedule(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	now := time.Now()
	j := Job{Name: "old", Action: "agent", Prompt: "旧任务", Target: "qq/main/group/123", After: time.Second}
	s, err := New(Config{Jobs: []Job{j}}, st, func(string) {}, false, now)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.tick(now.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := New(Config{}, st, nil, false, now); err != nil {
		t.Fatal(err)
	}
	if job, err := st.NextJob(j.Target); err != nil || job.ID != 0 {
		t.Fatal(job, err)
	}
}
