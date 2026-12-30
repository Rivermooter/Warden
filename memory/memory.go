// Package memory 是可选的长期记忆：三个工具，存在 bot 自己的 SQLite 里。
//
// 记忆分两种范围：chat（只在当前会话里看得到，默认）和 global（这个 bot 的所有会话共用）。
package memory

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/Rivermooter/Warden/provider"
	"github.com/Rivermooter/Warden/store"
	"github.com/Rivermooter/Warden/tools"
)

// Prompt 加在系统提示词后面，告诉模型怎么用记忆。
const Prompt = `你有长期记忆。用户让你记住什么、或者你发现以后用得上的事实（偏好、约定、项目情况），用 memory_save 存下；
需要回忆时用 memory_search 查。默认存在当前会话里，所有会话都该知道的才用 scope=global。别存密码、密钥这类东西。`

// Tools 返回三个记忆工具。
func Tools(st *store.Store) []tools.Tool {
	return []tools.Tool{&save{st}, &search{st}, &del{st}}
}

func scopes(ctx context.Context) []string {
	out := []string{store.GlobalScope}
	if c := tools.ChatFrom(ctx); c != "" {
		out = append(out, c)
	}
	return out
}

type save struct{ st *store.Store }

func (t *save) Spec() provider.ToolSpec {
	return provider.ToolSpec{Name: "memory_save", Description: "存一条长期记忆。",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{
			"text":  map[string]any{"type": "string", "description": "要记住的内容，一条一个事实"},
			"scope": map[string]any{"type": "string", "enum": []string{"chat", "global"}, "description": "chat：只在这个会话（默认）；global：所有会话"},
		}, "required": []string{"text"}}}
}
func (t *save) Replayable() bool { return true } // 同样的文字只存一份
func (t *save) Run(ctx context.Context, in json.RawMessage) (string, error) {
	var p struct{ Text, Scope string }
	if err := tools.Decode(in, &p); err != nil {
		return "", err
	}
	p.Text = strings.TrimSpace(p.Text)
	if p.Text == "" {
		return "", fmt.Errorf("text 不能为空")
	}
	scope := tools.ChatFrom(ctx)
	if p.Scope == "global" || scope == "" {
		scope = store.GlobalScope
	}
	id, err := t.st.SaveMemory(scope, p.Text)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("记住了（#%d）", id), nil
}

type search struct{ st *store.Store }

func (t *search) Spec() provider.ToolSpec {
	return provider.ToolSpec{Name: "memory_search", Description: "查长期记忆。词之间用空格分开，每个词都要出现；不填返回最近的。",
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
	ms, err := t.st.SearchMemories(scopes(ctx), p.Query, p.Limit)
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
		}
		fmt.Fprintf(&b, "#%d [%s %s] %s\n", m.ID, where, m.Created.Format("2006-01-02"), m.Text)
	}
	return b.String(), nil
}

type del struct{ st *store.Store }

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
	ok, err := t.st.DeleteMemory(scopes(ctx), p.ID)
	if err != nil {
		return "", err
	}
	if !ok {
		return "", fmt.Errorf("没有 #%d 这条记忆", p.ID)
	}
	return "删掉了。", nil
}
