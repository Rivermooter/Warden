// Package tools 是 Warden 的内嵌工具：模型通过它们碰沙箱。
package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

	"github.com/Rivermooter/Warden/provider"
)

// Tool 是一个模型可以调用的工具。
type Tool interface {
	Spec() provider.ToolSpec
	// Replayable 说明进程中途崩掉后能不能放心重跑：
	// 读文件、写同一份内容可以；跑命令不行，结果可能已经产生了副作用。
	Replayable() bool
	// Run 执行工具。返回的 error 会作为错误结果交给模型，不会让 bot 停下。
	Run(ctx context.Context, input json.RawMessage) (string, error)
}

// Registry 按名字存工具。
type Registry struct {
	tools map[string]Tool
}

// NewRegistry 用给定的工具建一个表。
func NewRegistry(ts ...Tool) *Registry {
	r := &Registry{tools: map[string]Tool{}}
	for _, t := range ts {
		r.Add(t)
	}
	return r
}

// Add 加一个工具，同名的会被替换。
func (r *Registry) Add(t Tool) { r.tools[t.Spec().Name] = t }

// Get 按名字取工具。
func (r *Registry) Get(name string) (Tool, bool) {
	t, ok := r.tools[name]
	return t, ok
}

// Specs 按名字排序返回全部工具的说明，排序是为了每次请求一样、方便缓存。
func (r *Registry) Specs() []provider.ToolSpec {
	names := make([]string, 0, len(r.tools))
	for n := range r.tools {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([]provider.ToolSpec, 0, len(names))
	for _, n := range names {
		out = append(out, r.tools[n].Spec())
	}
	return out
}

// decode 把工具输入解成结构体，解不开时给模型一句看得懂的错误。
func decode(input json.RawMessage, v any) error {
	if len(input) == 0 {
		input = json.RawMessage("{}")
	}
	if err := json.Unmarshal(input, v); err != nil {
		return fmt.Errorf("参数不是合法的 JSON 对象: %v", err)
	}
	return nil
}

// truncate 把过长的输出截断，并注明截掉了多少。
func truncate(s string, max int) string {
	if len(s) <= max {
		return s
	}
	cut := max
	for cut > 0 && cut < len(s) && (s[cut]&0xC0) == 0x80 { // 别把一个 UTF-8 字符切成两半
		cut--
	}
	return s[:cut] + fmt.Sprintf("\n…（已截断，还有 %d 字节）", len(s)-cut)
}

// Truncate 把过长的输出截断，给别的包里的工具用。
func Truncate(s string, max int) string { return truncate(s, max) }

// Decode 把工具输入解成结构体，给别的包里的工具用。
func Decode(input json.RawMessage, v any) error { return decode(input, v) }

type chatKey struct{}

// WithChat 把当前会话的键放进 ctx，需要知道“在哪个会话里”的工具（比如记忆）从这里取。
func WithChat(ctx context.Context, chat string) context.Context {
	return context.WithValue(ctx, chatKey{}, chat)
}

// ChatFrom 取出当前会话的键，没有时返回空。
func ChatFrom(ctx context.Context) string {
	s, _ := ctx.Value(chatKey{}).(string)
	return s
}
