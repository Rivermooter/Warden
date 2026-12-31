package agent

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/Rivermooter/Warden/compact"
	"github.com/Rivermooter/Warden/provider"
	"github.com/Rivermooter/Warden/store"
)

func (a *Agent) history(chat string) (store.Summary, []provider.Turn, error) {
	v, err := a.Store.Summary(chat)
	if err != nil {
		return v, nil, err
	}
	tr, err := a.Store.TranscriptFrom(chat, v.Start)
	return v, tr, err
}

func (a *Agent) shrink(ctx context.Context, chat string, v *store.Summary, tr []provider.Turn, force bool) ([]provider.Turn, error) {
	m := a.Compact
	if m == nil {
		return tr, nil
	}
	extra := compact.Size(provider.Request{System: a.System, Tools: a.Tools.Specs()}) + compact.Estimate(v.History)
	n := m.Cut(tr, extra, force)
	if n == 0 {
		return tr, nil
	}
	text, err := m.Summarize(ctx, v.History, compact.History(tr[:n]))
	if err != nil {
		return nil, fmt.Errorf("压缩对话: %w", err)
	}
	v.History = text
	v.Start += n
	if err := a.Store.SaveSummary(chat, *v, nil); err != nil {
		return nil, err
	}
	return tr[n:], nil
}

func (a *Agent) backlog(ctx context.Context, chat string, v *store.Summary, ps []store.Pending, force bool) ([]store.Pending, error) {
	m := a.Compact
	if m == nil {
		return ps, nil
	}
	// 只有触发消息之前的旁听内容可以提前消费。问题本身留给常规对话事务。
	end := len(ps)
	size := 0
	for i, p := range ps {
		if p.Trigger {
			end = i
			break
		}
		size += compact.Estimate(a.formatMessage(p.Message)) + 1
	}
	n := end - min(a.MaxContext-1, m.KeepMessages)
	if !force && end < a.MaxContext && size < m.ThresholdTokens() {
		return ps, nil
	}
	for i := 0; i < end && size > m.MaxTokens/2; i++ {
		size -= compact.Estimate(a.formatMessage(ps[i].Message)) + 1
		n = max(n, i+1)
	}
	if n <= 0 {
		return ps, nil
	}
	parts := make([]string, n)
	for i, p := range ps[:n] {
		parts[i] = a.formatMessage(p.Message)
	}
	text, err := m.Summarize(ctx, v.Backlog, strings.Join(parts, "\n"))
	if err != nil {
		return nil, fmt.Errorf("压缩待处理消息: %w", err)
	}
	v.Backlog = text
	if err := a.Store.SaveSummary(chat, *v, ids(ps[:n])); err != nil {
		return nil, err
	}
	return ps[n:], nil
}

func (a *Agent) compactIdle(ctx context.Context, chat string) error {
	if a.Compact == nil {
		return nil
	}
	v, tr, err := a.history(chat)
	if err != nil {
		return err
	}
	if len(tr) > 0 && !tr[len(tr)-1].Final() {
		return nil
	}
	if _, err := a.shrink(ctx, chat, &v, tr, true); err != nil {
		return err
	}
	ps, err := a.Store.Pending(chat)
	if err != nil {
		return err
	}
	_, err = a.backlog(ctx, chat, &v, ps, true)
	return err
}

func (a *Agent) idleTimer() <-chan time.Time {
	if a.Compact == nil || a.Compact.Idle <= 0 {
		return nil
	}
	return time.After(a.Compact.Idle)
}
