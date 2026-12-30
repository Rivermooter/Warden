// Package provider 定义 Warden 和模型之间的接口。
//
// 代理循环只认这里的类型；每接一家模型就写一个实现，比如 provider/anthropic。
// 对话按 Turn 落盘，助手的那一轮另存一份模型原样返回的 Raw，
// 下次请求时由同一家 Provider 原样送回（思考块等内容不能改动）。
package provider

import (
	"context"
	"encoding/json"
)

// Role 是一轮对话的说话方。
type Role string

const (
	RoleUser      Role = "user"
	RoleAssistant Role = "assistant"
)

// ToolSpec 描述一个工具。InputSchema 是完整的 JSON Schema 对象（type 为 object）。
type ToolSpec struct {
	Name        string         `json:"name"`
	Description string         `json:"description"`
	InputSchema map[string]any `json:"input_schema"`
}

// ToolCall 是模型要求调用的一个工具。
type ToolCall struct {
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

// ToolResult 是一次工具调用的结果，CallID 对应 ToolCall.ID。
type ToolResult struct {
	CallID  string `json:"call_id"`
	Content string `json:"content"`
	IsError bool   `json:"is_error,omitempty"`
}

// Turn 是对话里的一轮，也是 transcript 表里的一行。
type Turn struct {
	Role        Role         `json:"role"`
	Text        string       `json:"text,omitempty"`         // 用户的话，或助手说给人看的话
	ToolCalls   []ToolCall   `json:"tool_calls,omitempty"`   // 只在助手轮
	ToolResults []ToolResult `json:"tool_results,omitempty"` // 只在用户轮

	// Raw 是模型原样返回的这一轮，RawProvider 记下是哪家 Provider 写的。
	// 同一家 Provider 构造请求时优先用 Raw，别家忽略它、改用上面的字段。
	Raw         json.RawMessage `json:"raw,omitempty"`
	RawProvider string          `json:"raw_provider,omitempty"`
}

// Final 说明这一轮是不是助手的最终回答（没有再要工具）。
func (t Turn) Final() bool {
	return t.Role == RoleAssistant && len(t.ToolCalls) == 0
}

// Request 是一次模型调用的输入。
type Request struct {
	System string
	Tools  []ToolSpec
	Turns  []Turn
}

// StopReason 是模型停下来的原因。
type StopReason string

const (
	StopEnd       StopReason = "end"        // 说完了
	StopToolUse   StopReason = "tool_use"   // 要调工具
	StopMaxTokens StopReason = "max_tokens" // 输出被截断
	StopRefusal   StopReason = "refusal"    // 模型拒绝回答
	StopOther     StopReason = "other"
)

// Usage 记录这次调用用了多少 token。
type Usage struct {
	InputTokens  int64 `json:"input_tokens"`
	OutputTokens int64 `json:"output_tokens"`
}

// Response 是一次模型调用的结果。Turn 是要追加进对话的助手轮。
type Response struct {
	Turn  Turn
	Stop  StopReason
	Usage Usage
}

// Provider 是一家模型的接入。实现要能被多个对话并发调用。
type Provider interface {
	Name() string
	Complete(ctx context.Context, req Request) (Response, error)
}
