// Package ford 是 Warden 连 Ford 的客户端。
//
// 收到事件先落盘再 ack；发消息走发件箱，Ford 回 result 才算发出，断线重连后
// 没确认的会按原 echo 再发一次（Ford 按 echo 去重）。
package ford

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/coder/websocket"

	runeproto "github.com/Rivermooter/Rune/runeproto"

	"github.com/Rivermooter/Warden/store"
)

// Client 维持和 Ford 的连接。
type Client struct {
	queries queries
	URL     string // 例如 ws://127.0.0.1:8765/v1/ws
	Token   string
	Store   *store.Store
	// Trigger 判断一条消息要不要让 bot 开口；为 nil 时用 DefaultTrigger。
	Trigger       func(runeproto.Message) bool
	TriggeredOnly bool
	ReplyTrigger  func(runeproto.Message) bool
	// OnMessage 在一条新消息落盘后调用，参数是会话键。
	OnMessage func(chat string)
	Logger    *slog.Logger

	PingEvery   time.Duration // 默认 30 秒
	ReadTimeout time.Duration // 默认 90 秒，这么久一帧都没收到就断开重连
	ResendEvery time.Duration // 默认 5 秒，没确认的动作隔多久再发

	wake chan struct{}
	once sync.Once
}

// DefaultTrigger：私聊都回，群里只回 @ 了 bot 的。
func DefaultTrigger(m runeproto.Message) bool {
	return m.ChatType == runeproto.ChatPrivate || m.MentionedMe
}

// AllTrigger：每条消息都回。
func AllTrigger(runeproto.Message) bool { return true }

func (c *Client) init() {
	c.once.Do(func() {
		c.wake = make(chan struct{}, 1)
		if c.Trigger == nil {
			c.Trigger = DefaultTrigger
		}
		if c.Logger == nil {
			c.Logger = slog.Default()
		}
		if c.PingEvery <= 0 {
			c.PingEvery = 30 * time.Second
		}
		if c.ReadTimeout <= 0 {
			c.ReadTimeout = 90 * time.Second
		}
		if c.ResendEvery <= 0 {
			c.ResendEvery = 5 * time.Second
		}
	})
}

// Wake 告诉客户端发件箱里有新东西，马上发。
func (c *Client) Wake() {
	c.init()
	select {
	case c.wake <- struct{}{}:
	default:
	}
}

// Run 一直连着 Ford，断了就退避重连，直到 ctx 结束。
func (c *Client) Run(ctx context.Context) error {
	c.init()
	backoff := time.Second
	for {
		start := time.Now()
		err := c.session(ctx)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if time.Since(start) > time.Minute {
			backoff = time.Second // 连上过一阵子，说明不是一直连不上
		}
		c.Logger.Warn("和 Ford 的连接断了，稍后重连", "err", err, "wait", backoff)
		select {
		case <-time.After(backoff):
		case <-ctx.Done():
			return ctx.Err()
		}
		backoff = min(backoff*2, 30*time.Second)
	}
}

func (c *Client) session(ctx context.Context) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)

	dctx, dcancel := context.WithTimeout(ctx, 15*time.Second)
	ws, _, err := websocket.Dial(dctx, c.URL, nil)
	dcancel()
	if err != nil {
		return fmt.Errorf("连接失败: %w", err)
	}
	defer ws.CloseNow()
	ws.SetReadLimit(16 << 20)

	last, err := c.Store.LastSeq()
	if err != nil {
		return err
	}
	if err := write(ctx, ws, runeproto.Frame{Op: runeproto.OpHello, Token: c.Token, LastSeq: last, Version: runeproto.Version}); err != nil {
		return err
	}
	rctx, rcancel := context.WithTimeout(ctx, 15*time.Second)
	ready, err := read(rctx, ws)
	rcancel()
	if err != nil {
		return fmt.Errorf("等 ready 失败: %w", err)
	}
	if ready.Op != runeproto.OpReady {
		return fmt.Errorf("第一帧应该是 ready，收到 %q", ready.Op)
	}
	if ready.Resync {
		c.Logger.Warn("Ford 要求重新同步，从头接收（重复的消息按 id 去重）")
		if err := c.Store.ResetSeq(); err != nil {
			return err
		}
	}
	c.Logger.Info("已连上 Ford", "last_seq", last, "from_seq", ready.FromSeq)

	c.queries.attach(ctx, ws)
	inflight := &inflight{sent: map[string]time.Time{}}
	go c.pinger(ctx, cancel, ws)
	go c.sender(ctx, cancel, ws, inflight)

	for {
		fctx, fcancel := context.WithTimeout(ctx, c.ReadTimeout)
		f, err := read(fctx, ws)
		fcancel()
		if err != nil {
			if cause := context.Cause(ctx); cause != nil && !errors.Is(cause, context.Canceled) {
				return cause
			}
			return err
		}
		switch f.Op {
		case runeproto.OpEvent:
			if err := c.handleEvent(ctx, ws, f); err != nil {
				return err
			}
		case runeproto.OpResult:
			if c.queries.deliver(f) {
				continue
			}
			if err := c.handleResult(f, inflight); err != nil {
				return err
			}
		case runeproto.OpPing:
			if err := write(ctx, ws, runeproto.Frame{Op: runeproto.OpPong}); err != nil {
				return err
			}
		case runeproto.OpPong:
		default:
			c.Logger.Debug("忽略不认识的帧", "op", f.Op)
		}
	}
}

func (c *Client) handleEvent(ctx context.Context, ws *websocket.Conn, f runeproto.Frame) error {
	var m runeproto.Message
	if err := json.Unmarshal(f.Data, &m); err != nil {
		c.Logger.Error("事件解不开，跳过", "seq", f.Seq, "err", err)
		return write(ctx, ws, runeproto.Frame{Op: runeproto.OpAck, Seq: f.Seq})
	}
	if m.Seq == 0 {
		m.Seq = f.Seq
	}
	triggered := c.Trigger(m)
	if !triggered && m.ReplyTo != "" && c.ReplyTrigger != nil && c.ReplyTrigger(m) {
		own, err := c.Store.SentMessage(store.KeyOf(m), m.ReplyTo)
		if err != nil {
			return err
		}
		triggered = own
	}
	isNew, err := c.Store.RecordEvent(m, triggered, triggered || !c.TriggeredOnly)
	if err != nil {
		return fmt.Errorf("事件落盘失败，不 ack: %w", err)
	}
	if err := write(ctx, ws, runeproto.Frame{Op: runeproto.OpAck, Seq: m.Seq}); err != nil {
		return err
	}
	if isNew && c.OnMessage != nil {
		c.OnMessage(store.KeyOf(m))
	}
	return nil
}

func (c *Client) handleResult(f runeproto.Frame, in *inflight) error {
	if f.Echo == "" {
		return nil
	}
	in.done(f.Echo)
	switch {
	case f.OK:
		return c.Store.MarkOutbox(f.Echo, store.OutboxDone, 0, f.Data)
	case runeproto.Retryable(f.Code):
		c.Logger.Warn("动作暂时失败，稍后重发", "echo", f.Echo, "code", f.Code, "msg", f.ErrorMsg)
		return nil
	default:
		c.Logger.Error("动作失败，不再重发", "echo", f.Echo, "code", f.Code, "msg", f.ErrorMsg)
		data, _ := json.Marshal(map[string]string{"message": f.ErrorMsg})
		return c.Store.MarkOutbox(f.Echo, store.OutboxFailed, f.Code, data)
	}
}

func (c *Client) pinger(ctx context.Context, cancel context.CancelCauseFunc, ws *websocket.Conn) {
	t := time.NewTicker(c.PingEvery)
	defer t.Stop()
	for {
		select {
		case <-t.C:
			if err := write(ctx, ws, runeproto.Frame{Op: runeproto.OpPing}); err != nil {
				cancel(fmt.Errorf("发 ping 失败: %w", err))
				return
			}
		case <-ctx.Done():
			return
		}
	}
}

// inflight 记着哪些动作发出去了还没回复，避免一秒内重复发。
type inflight struct {
	mu   sync.Mutex
	sent map[string]time.Time
}

func (in *inflight) due(echo string, wait time.Duration) bool {
	in.mu.Lock()
	defer in.mu.Unlock()
	t, ok := in.sent[echo]
	return !ok || time.Since(t) >= wait
}

func (in *inflight) mark(echo string) {
	in.mu.Lock()
	in.sent[echo] = time.Now()
	in.mu.Unlock()
}

func (in *inflight) done(echo string) {
	in.mu.Lock()
	delete(in.sent, echo)
	in.mu.Unlock()
}

func (c *Client) sender(ctx context.Context, cancel context.CancelCauseFunc, ws *websocket.Conn, in *inflight) {
	t := time.NewTicker(c.ResendEvery)
	defer t.Stop()
	for {
		items, err := c.Store.PendingOutbox()
		if err != nil {
			cancel(err)
			return
		}
		for _, o := range items {
			if !in.due(o.Echo, c.ResendEvery) {
				continue
			}
			f := runeproto.Frame{Op: runeproto.OpAction, Echo: o.Echo, Action: o.Action, Params: o.Params}
			if err := write(ctx, ws, f); err != nil {
				cancel(fmt.Errorf("发动作失败: %w", err))
				return
			}
			in.mark(o.Echo)
		}
		select {
		case <-c.wake:
		case <-t.C:
		case <-ctx.Done():
			return
		}
	}
}

func write(ctx context.Context, ws *websocket.Conn, f runeproto.Frame) error {
	b, err := json.Marshal(f)
	if err != nil {
		return err
	}
	wctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	return ws.Write(wctx, websocket.MessageText, b)
}

func read(ctx context.Context, ws *websocket.Conn) (runeproto.Frame, error) {
	var f runeproto.Frame
	_, b, err := ws.Read(ctx)
	if err != nil {
		return f, err
	}
	return f, json.Unmarshal(b, &f)
}
