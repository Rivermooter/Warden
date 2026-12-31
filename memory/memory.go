// Package memory 是可选的长期记忆：三个工具，存在 bot 自己的 SQLite 里。
//
// user 限当前会话的触发者，chat 限当前会话，global 由配置控制。
package memory

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/Rivermooter/Warden/provider"
	"github.com/Rivermooter/Warden/store"
	"github.com/Rivermooter/Warden/tools"
)

// Prompt 加在系统提示词后面，告诉模型怎么用记忆。
const Prompt = `你有长期记忆。用户让你记住什么、或者你发现以后用得上的事实（偏好、约定、项目情况），用 memory_save 存下；
需要回忆时用 memory_search 查。默认存在当前会话里，个人偏好用 user。不要保存密钥或私密内容。`

// Tools 返回三个记忆工具。
func Tools(st *store.Store) []tools.Tool {
	return ScopedTools(st, true)
}

type policy struct {
	st     *store.Store
	global bool
}

func ScopedTools(st *store.Store, global bool) []tools.Tool {
	p := policy{st, global}
	return []tools.Tool{&save{p}, &search{p}, &del{p}}
}

func (p policy) scopes(ctx context.Context) (map[string]string, string, error) {
	chat := tools.ChatFrom(ctx)
	if chat == "" {
		return nil, "", fmt.Errorf("缺少当前会话")
	}
	id, sender, err := p.st.MemoryOrigin(chat)
	if err != nil {
		return nil, "", err
	}
	scopes := map[string]string{"chat": chat}
	if p.global {
		scopes["global"] = store.GlobalScope
	}
	if sender != "" {
		key, _ := json.Marshal([]string{chat, sender})
		scopes["user"] = "user:" + string(key)
	}
	return scopes, id, nil
}

func values(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

type save struct{ policy }

func (t *save) Spec() provider.ToolSpec {
	opts := []string{"chat", "user"}
	if t.global {
		opts = append(opts, "global")
	}
	return provider.ToolSpec{Name: "memory_save", Description: "存一条长期记忆。",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{
			"text":       map[string]any{"type": "string", "description": "要记住的内容，一条一个事实"},
			"scope":      map[string]any{"type": "string", "enum": opts, "description": "chat：当前会话，user：当前会话的触发者，global：所有会话共享（需开启）"},
			"importance": map[string]any{"type": "integer", "minimum": 1, "maximum": 5, "description": "重要性，默认 3"},
			"ttl":        map[string]any{"type": "string", "description": "有效期，如 24h 或 30m，不填则长期有效"},
		}, "required": []string{"text"}}}
}
func (t *save) Replayable() bool { return true } // 同样的文字只存一份
func (t *save) Run(ctx context.Context, in json.RawMessage) (string, error) {
	var p struct {
		Text, Scope, TTL string
		Importance       *int
	}
	if err := tools.Decode(in, &p); err != nil {
		return "", err
	}
	p.Text = strings.TrimSpace(p.Text)
	if p.Text == "" {
		return "", fmt.Errorf("text 不能为空")
	}
	scopes, source, err := t.scopes(ctx)
	if err != nil {
		return "", err
	}
	if p.Scope == "" {
		p.Scope = "chat"
	}
	scope, ok := scopes[p.Scope]
	if !ok {
		return "", fmt.Errorf("不可使用这个记忆范围")
	}
	m := store.Memory{Scope: scope, Text: p.Text, Importance: 3, Source: source}
	if p.Importance != nil {
		m.Importance = *p.Importance
	}
	if p.TTL != "" {
		d, err := time.ParseDuration(p.TTL)
		if err != nil || d < time.Second {
			return "", fmt.Errorf("ttl 必须是至少 1 秒的有效时长")
		}
		m.Expires = time.Now().Add(d)
	}
	id, err := t.st.Remember(m)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("记住了（#%d）", id), nil
}

type search struct{ policy }

func (t *search) Spec() provider.ToolSpec {
	return provider.ToolSpec{Name: "memory_search", Description: "查有效记忆。每个词都要出现；按重要性和更新时间排序。",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{
			"query": map[string]any{"type": "string"},
			"limit": map[string]any{"type": "integer", "description": "最多返回几条，默认 20"},
		}}}
}
func (t *search) Replayable() bool { return true }
func (t *search) Run(ctx context.Context, in json.RawMessage) (string, error) {
	var p struct {
		Query string
		Limit int
	}
	if err := tools.Decode(in, &p); err != nil {
		return "", err
	}
	scopes, _, err := t.scopes(ctx)
	if err != nil {
		return "", err
	}
	ms, err := t.st.SearchMemories(values(scopes), p.Query, min(p.Limit, 100))
	if err != nil {
		return "", err
	}
	if len(ms) == 0 {
		return "没有找到。", nil
	}
	var b strings.Builder
	for _, m := range ms {
		where := "本会话"
		if m.Scope == store.GlobalScope {
			where = "全局"
		} else if m.Scope == scopes["user"] {
			where = "当前用户"
		}
		meta := fmt.Sprintf("%s %s 重要性:%d", where, m.Updated.Format("2006-01-02"), m.Importance)
		if m.Source != "" && m.Scope != store.GlobalScope {
			meta += " 来源:" + m.Source
		}
		if !m.Expires.IsZero() {
			meta += " 到期:" + m.Expires.Format(time.RFC3339)
		}
		fmt.Fprintf(&b, "#%d [%s] %s\n", m.ID, meta, m.Text)
	}
	return b.String(), nil
}

type del struct{ policy }

func (t *del) Spec() provider.ToolSpec {
	return provider.ToolSpec{Name: "memory_delete", Description: "删一条记忆（过时或用户要求忘掉时）。",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{
			"id": map[string]any{"type": "integer", "description": "memory_search 结果里的编号"},
		}, "required": []string{"id"}}}
}
func (t *del) Replayable() bool { return true }
func (t *del) Run(ctx context.Context, in json.RawMessage) (string, error) {
	var p struct{ ID int64 }
	if err := tools.Decode(in, &p); err != nil {
		return "", err
	}
	scopes, _, err := t.scopes(ctx)
	if err != nil {
		return "", err
	}
	ok, err := t.st.DeleteMemory(values(scopes), p.ID)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("没有 #%d 这条记忆", p.ID)
	}
	return "删掉了。", nil
}
