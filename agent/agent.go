// Package agent 是 Warden 的代理循环。
//
// 每个会话一个 goroutine。它不在内存里记状态，每一步都先读库里的对话记录，
// 看最后一步是什么再决定下一步：
//
//	没有记录，或者上一步是模型的最终回复 → 有触发消息就把待处理消息拼成一步用户输入
//	上一步是模型要调工具               → 跑工具，结果追加成一步
//	上一步是用户输入或工具结果         → 调模型，回复追加成一步；最终回复同时进发件箱
//
// 所以进程随时崩掉，重启后从库里接着走就行。
package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	runeproto "github.com/Rivermooter/Rune/runeproto"

	"github.com/Rivermooter/Warden/compact"
	"github.com/Rivermooter/Warden/provider"
	"github.com/Rivermooter/Warden/store"
	"github.com/Rivermooter/Warden/tools"
	"github.com/Rivermooter/Warden/trigger"
)

// UnknownResult 是崩溃前没跑完、又不能放心重跑的工具的结果。
const UnknownResult = "结果未知：上次执行这一步时程序中断了，它可能已经做完，也可能没做。请先检查现状，再决定要不要重做。"

// Outbox 是发件箱的出口，通常是 ford.Client。
type Outbox interface{ Wake() }

// Agent 是代理循环。
type Agent struct {
	Store    *store.Store
	Provider provider.Provider
	Tools    *tools.Registry
	System   string
	Outbox   Outbox
	Logger   *slog.Logger
	// MaxSteps 是一次回复里最多连续调几轮工具，默认 50。
	MaxSteps int
	// MaxContext 是拼进一步用户输入的待处理消息条数上限，默认 50，更早的省略。
	MaxContext int
	Buffer     trigger.Buffer
	Compact    *compact.Manager
	// RetryWait 是调模型失败后隔多久再试，默认 30 秒。
	RetryWait time.Duration
	// Location 是给模型看的消息时间所用的时区，默认本机时区。
	Location *time.Location

	mu      sync.Mutex
	ctx     context.Context
	workers map[string]chan struct{}
	wg      sync.WaitGroup
}

// Run 启动代理：给库里每个会话起一个 worker 检查有没有没做完的事，然后等 ctx 结束。
func (a *Agent) Run(ctx context.Context) error {
	a.mu.Lock()
	a.defaults()
	a.ctx = ctx
	a.workers = map[string]chan struct{}{}
	a.mu.Unlock()

	chats, err := a.Store.Chats()
	if err != nil {
		return err
	}
	for _, c := range chats {
		a.Notify(c)
	}
	<-ctx.Done()
	a.mu.Lock()
	a.ctx = nil
	a.mu.Unlock()
	a.wg.Wait()
	return ctx.Err()
}

func (a *Agent) defaults() {
	if a.Logger == nil {
		a.Logger = slog.Default()
	}
	if a.MaxSteps <= 0 {
		a.MaxSteps = 50
	}
	if a.MaxContext <= 0 {
		a.MaxContext = 50
	}
	if a.RetryWait <= 0 {
		a.RetryWait = 30 * time.Second
	}
	if a.Location == nil {
		a.Location = time.Local
	}
	if a.Tools == nil {
		a.Tools = tools.NewRegistry()
	}
}

// Notify 告诉代理某个会话有新消息。Run 开始之前调用会被忽略。
func (a *Agent) Notify(chat string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.ctx == nil || a.ctx.Err() != nil {
		return
	}
	sig, ok := a.workers[chat]
	if !ok {
		sig = make(chan struct{}, 1)
		a.workers[chat] = sig
		a.wg.Add(1)
		go a.worker(a.ctx, chat, sig)
	}
	select {
	case sig <- struct{}{}:
	default:
	}
}

func (a *Agent) worker(ctx context.Context, chat string, sig chan struct{}) {
	defer a.wg.Done()
	var idle <-chan time.Time
	for {
		select {
		case <-sig:
		case <-idle:
			idle = nil
			if err := a.compactIdle(ctx, chat); err != nil {
				a.Logger.Warn("空闲压缩失败", "chat", chat, "err", err)
				idle = a.idleTimer()
			}
			continue
		case <-ctx.Done():
			return
		}
		for {
			err := a.process(ctx, chat, sig)
			if err == nil || ctx.Err() != nil {
				idle = a.idleTimer()
				break
			}
			a.Logger.Error("处理会话出错，稍后重试", "chat", chat, "err", err, "wait", a.RetryWait)
			select {
			case <-time.After(a.RetryWait):
			case <-ctx.Done():
				return
			}
		}
	}
}

// Process 把一个会话推进到没事可做为止。出错时返回，库里的状态保持一致，可以再调。
func (a *Agent) Process(ctx context.Context, chat string) error {
	return a.process(ctx, chat, nil)
}

func (a *Agent) process(ctx context.Context, chat string, sig <-chan struct{}) error {
	a.mu.Lock()
	a.defaults()
	a.mu.Unlock()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		more, err := a.step(ctx, chat, sig)
		if err != nil || !more {
			return err
		}
	}
}

// step 走一步，返回还有没有下一步。
func (a *Agent) step(ctx context.Context, chat string, sig <-chan struct{}) (bool, error) {
	v, tr, err := a.history(chat)
	if err != nil {
		return false, err
	}
	var last *provider.Turn
	if len(tr) > 0 {
		last = &tr[len(tr)-1]
	}
	switch {
	case last == nil || last.Final():
		return a.takeInput(ctx, chat, sig, v)
	case last.Role == provider.RoleAssistant:
		return true, a.runTools(ctx, chat, last.ToolCalls)
	default:
		tr, err = a.shrink(ctx, chat, &v, tr, false)
		if err != nil {
			return false, err
		}
		return true, a.callModel(ctx, chat, compact.WithSummary(tr, v.History))
	}
}

// takeInput 有触发消息时，把待处理消息拼成一步用户输入。
func (a *Agent) takeInput(ctx context.Context, chat string, sig <-chan struct{}, v store.Summary) (bool, error) {
	job, err := a.Store.NextJob(chat)
	if err != nil {
		return false, err
	}
	if job.ID == 0 {
		ready, err := a.Store.HasTrigger(chat)
		if err != nil || !ready {
			return false, err
		}
	}
	pend, err := a.Store.Pending(chat)
	if err != nil {
		return false, err
	}
	trigger := ""
	first := -1
	for i, p := range pend {
		if p.Trigger {
			if first < 0 {
				first = i
			}
			trigger = p.Message.ID
		}
	}
	if first >= 0 {
		job = store.Job{}
		if wait := a.Buffer.Wait(pend[first].Received, pend[len(pend)-1].Received, len(pend)-first); wait > 0 {
			select {
			case <-ctx.Done():
				return false, ctx.Err()
			case <-sig:
				return true, nil
			case <-time.After(wait):
				return true, nil
			}
		}
	} else if job.Action == "compact" {
		if err := a.compactIdle(ctx, chat); err != nil {
			return false, err
		}
		return true, a.Store.FinishJob(job.ID)
	} else if job.ID == 0 {
		return false, nil
	}
	pend, err = a.backlog(ctx, chat, &v, pend, false)
	if err != nil {
		return false, err
	}
	text := a.formatMessages(pend)
	if v.Backlog != "" {
		text = "【先前群聊摘要，仅供参考】\n" + v.Backlog + "\n" + text
	}
	if job.ID != 0 {
		text += "\n【定时任务】" + job.Prompt
	}
	_, err = a.Store.Append(chat, store.Append{
		JobID:        job.ID,
		ClearBacklog: v.Backlog != "",
		Turn:         provider.Turn{Role: provider.RoleUser, Text: text},
		Consume:      ids(pend),
		LastTrigger:  trigger,
	})
	return err == nil, err
}

// runTools 跑完上一步要求的工具，把结果连同这期间新来的消息一起追加成一步。
func (a *Agent) runTools(ctx context.Context, chat string, calls []provider.ToolCall) error {
	results := make([]provider.ToolResult, 0, len(calls))
	for _, call := range calls {
		res, err := a.runTool(ctx, chat, call)
		if err != nil {
			return err
		}
		results = append(results, res)
	}
	pend, err := a.Store.Pending(chat)
	if err != nil {
		return err
	}
	turn := provider.Turn{Role: provider.RoleUser, ToolResults: results}
	app := store.Append{Consume: ids(pend)}
	if len(pend) > 0 {
		turn.Text = "（你忙的时候又来了消息）\n" + a.formatMessages(pend)
		for _, p := range pend {
			if p.Trigger {
				app.LastTrigger = p.Message.ID
			}
		}
	}
	app.Turn = turn
	_, err = a.Store.Append(chat, app)
	return err
}

func (a *Agent) runTool(ctx context.Context, chat string, call provider.ToolCall) (provider.ToolResult, error) {
	res := provider.ToolResult{CallID: call.ID}
	rec, found, err := a.Store.ToolCall(call.ID)
	if err != nil {
		return res, err
	}
	tool, known := a.Tools.Get(call.Name)
	if found && rec.State == store.ToolDone {
		res.Content, res.IsError = rec.Result, rec.IsError
		return res, nil
	}
	if found && rec.State == store.ToolClaimed && (!known || !tool.Replayable()) {
		a.Logger.Warn("工具在崩溃前没跑完，不能重跑，结果记为未知", "chat", chat, "tool", call.Name, "call", call.ID)
		res.Content, res.IsError = UnknownResult, true
		return res, a.Store.FinishTool(call.ID, res.Content, true)
	}
	if !known {
		res.Content, res.IsError = fmt.Sprintf("没有叫 %s 的工具", call.Name), true
		if err := a.Store.ClaimTool(chat, call); err != nil {
			return res, err
		}
		return res, a.Store.FinishTool(call.ID, res.Content, true)
	}
	if err := a.Store.ClaimTool(chat, call); err != nil {
		return res, err
	}
	out, runErr := tool.Run(tools.WithChat(ctx, chat), call.Input)
	if ctx.Err() != nil {
		// 是我们自己要停，不记结果：下次启动按“没跑完”处理
		return res, ctx.Err()
	}
	if runErr != nil {
		res.Content, res.IsError = "出错："+runErr.Error(), true
	} else {
		res.Content = out
	}
	return res, a.Store.FinishTool(call.ID, res.Content, res.IsError)
}

func (a *Agent) callModel(ctx context.Context, chat string, tr []provider.Turn) error {
	if rounds := toolRounds(tr); rounds >= a.MaxSteps {
		return a.reply(chat, provider.Turn{Role: provider.RoleAssistant,
			Text: fmt.Sprintf("这件事已经连续调了 %d 轮工具，我先停在这里。要继续的话再叫我一声。", rounds)})
	}
	req := provider.Request{System: a.System, Tools: a.Tools.Specs(), Turns: tr}
	if a.Compact != nil && compact.Size(req) > a.Compact.MaxTokens {
		return a.reply(chat, provider.Turn{Role: provider.RoleAssistant, Text: "这次输入超过上下文预算，请缩短消息或拆分任务。"})
	}
	resp, err := a.complete(ctx, req)
	if err != nil {
		return err
	}
	turn := resp.Turn
	turn.Role = provider.RoleAssistant
	switch resp.Stop {
	case provider.StopRefusal:
		// 被拒的那一步不原样放回历史，换成一句普通回复
		turn = provider.Turn{Role: provider.RoleAssistant, Text: "这个请求我没法处理。"}
	case provider.StopMaxTokens:
		if len(turn.ToolCalls) == 0 && turn.Text != "" {
			turn.Text += "\n（回复太长，被截断了）"
		}
	}
	if len(turn.ToolCalls) > 0 {
		_, err := a.Store.Append(chat, store.Append{Turn: turn})
		return err
	}
	return a.reply(chat, turn)
}

// reply 追加一步最终回复；有文字就同时放进发件箱。
func (a *Agent) reply(chat string, turn provider.Turn) error {
	app := store.Append{Turn: turn}
	if text := strings.TrimSpace(turn.Text); text != "" {
		c, err := a.Store.Chat(chat)
		if err != nil {
			return err
		}
		params, err := json.Marshal(runeproto.SendMessageParams{
			Platform: c.Platform, Account: c.Account, ChatType: c.ChatType, ChatID: c.ChatID, ChatParent: c.ChatParent,
			ReplyTo: c.LastTrigger,
			Parts:   []runeproto.Part{{Type: runeproto.PartText, Text: text}},
		})
		if err != nil {
			return err
		}
		app.Outbox = &store.Outbox{Action: runeproto.ActionSendMessage, Params: params}
	}
	if _, err := a.Store.Append(chat, app); err != nil {
		return err
	}
	if app.Outbox != nil && a.Outbox != nil {
		a.Outbox.Wake()
	}
	return nil
}

// complete 调模型，失败时退避重试几次。
func (a *Agent) complete(ctx context.Context, req provider.Request) (provider.Response, error) {
	var lastErr error
	wait := time.Second
	for i := 0; i < 3; i++ {
		resp, err := a.Provider.Complete(ctx, req)
		if err == nil {
			return resp, nil
		}
		lastErr = err
		if ctx.Err() != nil {
			break
		}
		a.Logger.Warn("调模型失败，重试", "provider", a.Provider.Name(), "err", err, "wait", wait)
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return provider.Response{}, ctx.Err()
		}
		wait *= 2
	}
	return provider.Response{}, fmt.Errorf("调模型失败: %w", lastErr)
}

// toolRounds 数最近一次用户发话之后，模型连续调了几轮工具。
func toolRounds(tr []provider.Turn) int {
	n := 0
	for i := len(tr) - 1; i >= 0; i-- {
		t := tr[i]
		if t.Role == provider.RoleUser && len(t.ToolResults) == 0 {
			break
		}
		if t.Role == provider.RoleAssistant && len(t.ToolCalls) > 0 {
			n++
		}
	}
	return n
}

func ids(ps []store.Pending) []string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = p.Message.ID
	}
	return out
}

// formatMessages 把几条消息写成给模型看的一段文字，一条一段。
func (a *Agent) formatMessages(ps []store.Pending) string {
	var b strings.Builder
	if skipped := len(ps) - a.MaxContext; skipped > 0 {
		// 缓冲期间触发消息后面可能又来了很多补充，不能把问题本身截掉。
		fmt.Fprintf(&b, "（另有 %d 条消息省略）\n", skipped)
		latest := ps[skipped:]
		for i := len(ps) - 1; i >= 0; i-- {
			if ps[i].Trigger {
				if i < skipped {
					latest = append([]store.Pending{ps[i]}, latest[1:]...)
				}
				break
			}
		}
		ps = latest
	}
	for i, p := range ps {
		if i > 0 {
			b.WriteString("\n")
		}
		b.WriteString(a.formatMessage(p.Message))
	}
	return b.String()
}

func (a *Agent) formatMessage(m runeproto.Message) string {
	var b strings.Builder
	t := time.UnixMilli(m.Time).In(a.Location).Format("2006-01-02 15:04")
	name := m.SenderName
	if name == "" {
		name = m.SenderID
	}
	fmt.Fprintf(&b, "[%s] %s（%s）", t, name, m.SenderID)
	if m.MentionedMe && m.ChatType != runeproto.ChatPrivate {
		b.WriteString(" @了你")
	}
	if m.ReplyTo != "" {
		fmt.Fprintf(&b, " 回复 %s", m.ReplyTo)
	}
	b.WriteString("：")
	b.WriteString(m.Text)
	for _, p := range m.Parts {
		if line := describePart(p); line != "" {
			b.WriteString("\n  ")
			b.WriteString(line)
		}
	}
	return b.String()
}

// describePart 把附件写成一行，文字和 @ 已经在 Text 里了，不再重复。
func describePart(p runeproto.Part) string {
	kind := map[string]string{
		runeproto.PartImage: "图片", runeproto.PartVoice: "语音",
		runeproto.PartVideo: "视频", runeproto.PartFile: "文件",
	}[p.Type]
	if kind == "" || p.File == nil {
		if p.Type == runeproto.PartUnsupported && p.Text != "" {
			return "[暂不支持的内容] " + p.Text
		}
		return ""
	}
	f := p.File
	parts := []string{"id=" + f.ID}
	if f.Name != "" {
		parts = append(parts, "名称="+f.Name)
	}
	if f.Mime != "" {
		parts = append(parts, "类型="+f.Mime)
	}
	if f.Size > 0 {
		parts = append(parts, fmt.Sprintf("大小=%d字节", f.Size))
	}
	if f.DurationMs > 0 {
		parts = append(parts, fmt.Sprintf("时长=%.1f秒", float64(f.DurationMs)/1000))
	}
	s := fmt.Sprintf("[%s %s]", kind, strings.Join(parts, " "))
	if f.Transcript != "" {
		s += " 转写：" + f.Transcript
	}
	if f.Caption != "" {
		s += " 说明：" + f.Caption
	}
	return s
}
