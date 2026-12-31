package scheduler

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"
	_ "time/tzdata"

	"github.com/robfig/cron/v3"

	"github.com/Rivermooter/Warden/store"
)

type Config struct {
	Timezone string `yaml:"timezone"`
	Jobs     []Job  `yaml:"jobs"`
}

type Job struct {
	Name   string        `yaml:"name"`
	Cron   string        `yaml:"cron"`
	At     time.Time     `yaml:"at"`
	After  time.Duration `yaml:"after"`
	Action string        `yaml:"action"`
	Target string        `yaml:"target"`
	Prompt string        `yaml:"prompt"`
}

type entry struct {
	Job
	cron cron.Schedule
	due  int64
}

type Scheduler struct {
	st     *store.Store
	jobs   []entry
	loc    *time.Location
	notify func(string)
}

func New(cfg Config, st *store.Store, notify func(string), compact bool, now time.Time) (*Scheduler, error) {
	loc := time.Local
	if cfg.Timezone != "" {
		l, err := time.LoadLocation(cfg.Timezone)
		if err != nil {
			return nil, err
		}
		loc = l
	}
	s := &Scheduler{st: st, loc: loc, notify: notify}
	names := map[string]bool{}
	for _, j := range cfg.Jobs {
		if names[j.Name] || strings.TrimSpace(j.Name) == "" {
			return nil, fmt.Errorf("任务名为空或重复: %q", j.Name)
		}
		names[j.Name] = true
		if j.Target != "" {
			p := strings.SplitN(j.Target, "/", 4)
			if len(p) != 4 || p[0] == "" || p[1] == "" || p[3] == "" || (p[2] != "private" && p[2] != "group" && p[2] != "channel" && p[2] != "thread") {
				return nil, fmt.Errorf("任务 %s 的 target 必须是 platform/account/chat_type/chat_id", j.Name)
			}
		}
		switch j.Action {
		case "agent":
			if j.Target == "" || strings.TrimSpace(j.Prompt) == "" {
				return nil, fmt.Errorf("任务 %s 需要 target 和 prompt", j.Name)
			}
		case "compact":
			if !compact {
				return nil, fmt.Errorf("任务 %s 需要 context.enabled", j.Name)
			}
		default:
			return nil, fmt.Errorf("任务 %s 的 action 只支持 agent、compact", j.Name)
		}
		e := entry{Job: j}
		var due time.Time
		switch {
		case j.Cron != "" && j.After == 0 && j.At.IsZero():
			plan, err := cron.ParseStandard(j.Cron)
			if err != nil {
				return nil, fmt.Errorf("任务 %s: %w", j.Name, err)
			}
			e.cron = plan
			due = plan.Next(now.In(loc))
		case !j.At.IsZero() && j.Cron == "" && j.After == 0:
			due = j.At
		case j.After > 0 && j.Cron == "" && j.At.IsZero():
			due = now.Add(j.After)
		default:
			return nil, fmt.Errorf("任务 %s 需要且只能填一项 cron、at、after", j.Name)
		}
		if due.IsZero() {
			return nil, fmt.Errorf("任务 %s 没有可执行的时间", j.Name)
		}
		e.due = due.UnixMilli()
		s.jobs = append(s.jobs, e)
	}
	plans := make([]store.Schedule, len(s.jobs))
	for i, e := range s.jobs {
		spec, err := json.Marshal(e.Job)
		if err != nil {
			return nil, err
		}
		plans[i] = store.Schedule{Name: e.Name, Spec: loc.String() + ":" + string(spec), Due: e.due}
	}
	if err := st.SyncSchedules(plans); err != nil {
		return nil, err
	}
	for i, p := range plans {
		s.jobs[i].due = p.Due
	}
	return s, nil
}

func (s *Scheduler) tick(now time.Time) error {
	for i := range s.jobs {
		e := &s.jobs[i]
		if e.due == 0 || e.due > now.UnixMilli() {
			continue
		}
		var next int64
		if e.cron != nil {
			// 停机期间错过多轮，只补一次，不向会话灌入过期提醒。
			next = e.cron.Next(now.In(s.loc)).UnixMilli()
		}
		chats, err := s.st.Dispatch(e.Name, e.due, next, e.Action, e.Prompt, e.Target)
		if err != nil {
			return err
		}
		e.due = next
		for _, chat := range chats {
			s.notify(chat)
		}
	}
	return nil
}

func (s *Scheduler) Run(ctx context.Context) error {
	for ctx.Err() == nil {
		if err := s.tick(time.Now()); err != nil {
			return err
		}
		delay := time.Minute
		for _, j := range s.jobs {
			if j.due != 0 {
				delay = min(delay, time.Until(time.UnixMilli(j.due)))
			}
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(delay):
		}
	}
	return ctx.Err()
}
