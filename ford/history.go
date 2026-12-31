package ford

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"time"

	r "github.com/Rivermooter/Rune/runeproto"
	"github.com/coder/websocket"

	"github.com/Rivermooter/Warden/provider"
	"github.com/Rivermooter/Warden/store"
	"github.com/Rivermooter/Warden/tools"
)

type queries struct {
	mu      sync.Mutex
	ws      *websocket.Conn
	done    <-chan struct{}
	next    uint64
	waiting map[string]chan r.Frame
}

func (q *queries) attach(ctx context.Context, ws *websocket.Conn) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.ws, q.done = ws, ctx.Done()
	q.waiting = make(map[string]chan r.Frame)
}

func (q *queries) deliver(f r.Frame) bool {
	if !strings.HasPrefix(f.Echo, "history:") {
		return false
	}
	q.mu.Lock()
	defer q.mu.Unlock()
	if ch := q.waiting[f.Echo]; ch != nil {
		delete(q.waiting, f.Echo)
		ch <- f
	}
	return true
}

func (q *queries) request(ctx context.Context, params any) ([]r.Message, error) {
	q.mu.Lock()
	ws, done := q.ws, q.done
	if ws == nil {
		q.mu.Unlock()
		return nil, fmt.Errorf("Ford 未连接")
	}
	q.next++
	echo := fmt.Sprintf("history:%d", q.next)
	ch := make(chan r.Frame, 1)
	q.waiting[echo] = ch
	q.mu.Unlock()
	defer func() { q.mu.Lock(); delete(q.waiting, echo); q.mu.Unlock() }()
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	f, err := r.ActionFrame(echo, "search_messages", params)
	if err != nil {
		return nil, err
	}
	if err = write(ctx, ws, f); err != nil {
		return nil, err
	}
	select {
	case <-done:
		return nil, fmt.Errorf("Ford 连接已断开")
	case <-ctx.Done():
		return nil, ctx.Err()
	case result := <-ch:
		if err := result.Err(); err != nil {
			return nil, err
		}
		var rows []r.Message
		if err := json.Unmarshal(result.Data, &rows); err != nil {
			return nil, err
		}
		return rows, nil
	}
}

type historyTool struct {
	client *Client
	name   string
}

func (c *Client) HistoryTools() []tools.Tool {
	return []tools.Tool{&historyTool{c, "search_messages"}, &historyTool{c, "get_history"}, &historyTool{c, "get_message"}}
}

func (t *historyTool) Replayable() bool { return true }
func (t *historyTool) Spec() provider.ToolSpec {
	props := map[string]any{}
	schema := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	desc := "读取当前会话历史，最新在前。before_id 用于翻页，limit 默认 20，最多 50。"
	if t.name == "get_message" {
		desc = "按 Ford 消息 id 读取当前会话的一条消息。"
		props["id"] = map[string]string{"type": "string"}
		schema["required"] = []string{"id"}
	} else {
		props["before_id"] = map[string]string{"type": "string"}
		props["limit"] = map[string]any{"type": "integer", "minimum": 1, "maximum": 50}
		if t.name == "search_messages" {
			desc += " 可按 query（空格分词，全部匹配）、sender_id、kind（如 image）、since 和 until（Unix 毫秒，左闭右开）筛选。"
			for _, key := range []string{"query", "sender_id", "kind"} {
				props[key] = map[string]string{"type": "string"}
			}
			for _, key := range []string{"since", "until"} {
				props[key] = map[string]string{"type": "integer"}
			}
		}
	}
	return provider.ToolSpec{Name: t.name, Description: desc, InputSchema: schema}
}

func (t *historyTool) Run(ctx context.Context, in json.RawMessage) (string, error) {
	c, err := t.client.Store.Chat(tools.ChatFrom(ctx))
	if err != nil {
		return "", fmt.Errorf("无法定位当前会话: %w", err)
	}
	var p struct {
		ID       string `json:"id,omitempty"`
		Before   string `json:"before_id,omitempty"`
		Limit    int    `json:"limit,omitempty"`
		Query    string `json:"query,omitempty"`
		Sender   string `json:"sender_id,omitempty"`
		Since    int64  `json:"since,omitempty"`
		Until    int64  `json:"until,omitempty"`
		Kind     string `json:"kind,omitempty"`
		Platform string `json:"platform"`
		Account  string `json:"account"`
		ChatType string `json:"chat_type"`
		ChatID   string `json:"chat_id"`
		Parent   string `json:"chat_parent"`
	}
	if err := tools.Decode(in, &p); err != nil {
		return "", err
	}
	if t.name == "get_message" && p.ID == "" {
		return "", fmt.Errorf("缺少消息 id")
	}
	if p.Limit < 0 || p.Limit > 50 {
		return "", fmt.Errorf("limit 超出范围")
	}
	// 地址只来自本地会话，绝不接受模型指定的其他会话。
	p.Platform, p.Account, p.ChatType, p.ChatID, p.Parent = c.Platform, c.Account, c.ChatType, c.ChatID, c.ChatParent
	rows, err := t.client.queries.request(ctx, p)
	if err != nil {
		return "", err
	}
	var out strings.Builder
	for _, m := range rows {
		if store.KeyOf(m) != c.Key || m.ChatParent != c.ChatParent {
			return "", fmt.Errorf("Ford 返回了其他会话的数据")
		}
		fmt.Fprintf(&out, "%s %s %s(%s): %s\n", m.ID, time.UnixMilli(m.Time).UTC().Format(time.RFC3339), m.SenderName, m.SenderID, m.Text)
		if out.Len() > 24000 {
			break
		}
	}
	if out.Len() == 0 {
		return "没有找到。", nil
	}
	return tools.Truncate(out.String(), 24000), nil
}
