// Package openai 接 OpenAI 的 Chat Completions 协议。
//
// 同一套代码也接各家“OpenAI 兼容”接口：DeepSeek、通义千问（DashScope）、
// Ollama、vLLM、OpenRouter 等，只要换 BaseURL、密钥和模型名。
//
// 几家的差别在这里处理：
//   - 思考内容：DeepSeek、千问、vLLM 放在 reasoning_content，Ollama、OpenRouter 放在 reasoning。
//     原样存进 Raw；按 ReasoningReplay 决定下次请求带不带回去。DeepSeek 要求
//     同一轮工具调用中间带回，新一轮不带，这就是默认的 "turn"。
//   - 工具调用：有的服务停在 finish_reason=stop 却带着 tool_calls，按要调工具处理；
//     没给 id 的补一个。
//   - 流式：默认开，增量拼回完整消息；顺带要用量（stream_options.include_usage）。
package openai

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/Rivermooter/Warden/provider"
	"github.com/Rivermooter/Warden/provider/internal/httpx"
)

// DefaultBaseURL 是 OpenAI 官方地址。
const DefaultBaseURL = "https://api.openai.com/v1"

// Config 是 Chat Completions Provider 的配置。
type Config struct {
	BaseURL string // 默认 DefaultBaseURL
	APIKey  string // 为空时不发 Authorization（本地的 Ollama、vLLM 用不着）
	Model   string // 必填
	// MaxTokens 大于 0 时发给接口。MaxTokensField 是字段名：
	// OpenAI 新模型要 max_completion_tokens，多数兼容接口认 max_tokens（默认）。
	MaxTokens      int
	MaxTokensField string
	// ReasoningEffort 不为空时作为 reasoning_effort 发出（OpenAI 的推理模型认）。
	ReasoningEffort string
	// ReasoningReplay：turn（默认）只把本轮工具调用过程中的思考内容带回去；
	// none 一律不带；all 全带。
	ReasoningReplay string
	// Extra 合并进请求体，用来开各家自己的开关，比如 DeepSeek 的 {"thinking":{"type":"enabled"}}、
	// 千问的 {"enable_thinking":true}。
	Extra   map[string]any
	Headers map[string]string
	// NoStream 关掉流式；NoStreamUsage 流式时不要求返回用量（个别老服务不认这个参数）。
	NoStream      bool
	NoStreamUsage bool
	HTTPClient    *http.Client
}

// Provider 调 /chat/completions。
type Provider struct {
	cfg  Config
	name string
}

// New 新建一个 Provider。
func New(cfg Config) (*Provider, error) {
	if cfg.Model == "" {
		return nil, fmt.Errorf("openai: 没有填模型名")
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = DefaultBaseURL
	}
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")
	if cfg.MaxTokensField == "" {
		cfg.MaxTokensField = "max_tokens"
	}
	if cfg.ReasoningReplay == "" {
		cfg.ReasoningReplay = "turn"
	}
	return &Provider{cfg: cfg, name: "openai-chat|" + cfg.BaseURL + "|" + cfg.Model}, nil
}

// Name 带上地址和模型：思考内容只送回给同一个服务的同一个模型。
func (p *Provider) Name() string { return p.name }

// wireToolCall 是消息里的一个工具调用。
type wireToolCall struct {
	Index    *int   `json:"index,omitempty"`
	ID       string `json:"id,omitempty"`
	Type     string `json:"type,omitempty"`
	Function struct {
		Name      string `json:"name,omitempty"`
		Arguments string `json:"arguments"`
	} `json:"function"`
}

// wireMessage 是接口返回的 assistant 消息（或流式里的 delta）。
type wireMessage struct {
	Role             string         `json:"role,omitempty"`
	Content          *string        `json:"content"`
	ReasoningContent string         `json:"reasoning_content,omitempty"`
	Reasoning        string         `json:"reasoning,omitempty"`
	Refusal          *string        `json:"refusal,omitempty"`
	ToolCalls        []wireToolCall `json:"tool_calls,omitempty"`
}

type wireUsage struct {
	PromptTokens     int64 `json:"prompt_tokens"`
	CompletionTokens int64 `json:"completion_tokens"`
}

type wireResponse struct {
	Choices []struct {
		Message      wireMessage `json:"message"`
		Delta        wireMessage `json:"delta"`
		FinishReason string      `json:"finish_reason"`
	} `json:"choices"`
	Usage *wireUsage `json:"usage"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
}

// Complete 发一次请求。
func (p *Provider) Complete(ctx context.Context, req provider.Request) (provider.Response, error) {
	body, err := p.buildBody(req)
	if err != nil {
		return provider.Response{}, err
	}
	headers := map[string]string{}
	for k, v := range p.cfg.Headers {
		headers[k] = v
	}
	if p.cfg.APIKey != "" {
		headers["Authorization"] = "Bearer " + p.cfg.APIKey
	}
	resp, err := httpx.PostJSON(ctx, p.cfg.HTTPClient, p.cfg.BaseURL+"/chat/completions", headers, body)
	if err != nil {
		return provider.Response{}, fmt.Errorf("openai: %w", err)
	}
	var msg wireMessage
	var finish string
	var usage wireUsage
	if p.cfg.NoStream {
		var wr wireResponse
		if err := httpx.DecodeJSON(resp, &wr); err != nil {
			return provider.Response{}, fmt.Errorf("openai: 响应解不开: %w", err)
		}
		if wr.Error != nil {
			return provider.Response{}, fmt.Errorf("openai: %s", wr.Error.Message)
		}
		if len(wr.Choices) == 0 {
			return provider.Response{}, fmt.Errorf("openai: 响应里没有 choices")
		}
		msg, finish = wr.Choices[0].Message, wr.Choices[0].FinishReason
		if wr.Usage != nil {
			usage = *wr.Usage
		}
	} else {
		defer resp.Body.Close()
		acc := &accumulator{}
		err := httpx.ReadSSE(resp.Body, func(_, data string) error {
			var wr wireResponse
			if err := json.Unmarshal([]byte(data), &wr); err != nil {
				return fmt.Errorf("流式数据解不开: %w", err)
			}
			if wr.Error != nil {
				return fmt.Errorf("%s", wr.Error.Message)
			}
			if wr.Usage != nil {
				usage = *wr.Usage
			}
			for _, c := range wr.Choices {
				acc.add(c.Delta)
				if c.FinishReason != "" {
					finish = c.FinishReason
				}
			}
			return nil
		})
		if err != nil {
			return provider.Response{}, fmt.Errorf("openai: %w", err)
		}
		msg = acc.message()
	}
	return p.toResponse(msg, finish, usage)
}

func (p *Provider) buildBody(req provider.Request) (map[string]any, error) {
	msgs, err := p.toMessages(req)
	if err != nil {
		return nil, err
	}
	body := map[string]any{"model": p.cfg.Model, "messages": msgs}
	for k, v := range p.cfg.Extra {
		body[k] = v
	}
	if p.cfg.MaxTokens > 0 {
		body[p.cfg.MaxTokensField] = p.cfg.MaxTokens
	}
	if p.cfg.ReasoningEffort != "" {
		body["reasoning_effort"] = p.cfg.ReasoningEffort
	}
	if len(req.Tools) > 0 {
		var tools []map[string]any
		for _, t := range req.Tools {
			tools = append(tools, map[string]any{"type": "function", "function": map[string]any{
				"name": t.Name, "description": t.Description, "parameters": httpx.Schema(t.InputSchema),
			}})
		}
		body["tools"] = tools
	}
	if !p.cfg.NoStream {
		body["stream"] = true
		if !p.cfg.NoStreamUsage {
			body["stream_options"] = map[string]any{"include_usage": true}
		}
	}
	return body, nil
}

// toMessages 把对话转成 messages。工具结果一条一条放在 tool 角色里，紧跟在调用它的助手消息后面。
func (p *Provider) toMessages(req provider.Request) ([]map[string]any, error) {
	var out []map[string]any
	if req.System != "" {
		out = append(out, map[string]any{"role": "system", "content": req.System})
	}
	// 本轮起点：最后一条不带工具结果的用户输入。它之后的思考内容属于“本轮”。
	turnStart := 0
	for i, t := range req.Turns {
		if t.Role == provider.RoleUser && len(t.ToolResults) == 0 {
			turnStart = i
		}
	}
	for i, t := range req.Turns {
		switch t.Role {
		case provider.RoleAssistant:
			keep := p.cfg.ReasoningReplay == "all" || (p.cfg.ReasoningReplay == "turn" && i > turnStart)
			m, err := p.assistantMessage(t, keep)
			if err != nil {
				return nil, err
			}
			out = append(out, m)
		default:
			for _, r := range t.ToolResults {
				content := r.Content
				if r.IsError {
					content = "[错误] " + content
				}
				out = append(out, map[string]any{"role": "tool", "tool_call_id": r.CallID, "content": content})
			}
			if t.Text != "" {
				out = append(out, map[string]any{"role": "user", "content": t.Text})
			}
		}
	}
	return out, nil
}

func (p *Provider) assistantMessage(t provider.Turn, keepReasoning bool) (map[string]any, error) {
	if t.RawProvider == p.name && len(t.Raw) > 0 {
		var m map[string]any
		if err := json.Unmarshal(t.Raw, &m); err != nil {
			return nil, fmt.Errorf("openai: 读不出存下的助手消息: %w", err)
		}
		if !keepReasoning {
			delete(m, "reasoning_content")
			delete(m, "reasoning")
		}
		delete(m, "refusal")
		m["role"] = "assistant"
		return m, nil
	}
	m := map[string]any{"role": "assistant", "content": t.Text}
	if len(t.ToolCalls) > 0 {
		var calls []map[string]any
		for _, c := range t.ToolCalls {
			args := string(c.Input)
			if args == "" {
				args = "{}"
			}
			calls = append(calls, map[string]any{"id": c.ID, "type": "function",
				"function": map[string]any{"name": c.Name, "arguments": args}})
		}
		m["tool_calls"] = calls
		if t.Text == "" {
			m["content"] = nil
		}
	}
	return m, nil
}

func (p *Provider) toResponse(msg wireMessage, finish string, usage wireUsage) (provider.Response, error) {
	for i := range msg.ToolCalls {
		msg.ToolCalls[i].Index = nil
		msg.ToolCalls[i].Type = "function"
		if msg.ToolCalls[i].ID == "" {
			msg.ToolCalls[i].ID = fmt.Sprintf("call_%d", i)
		}
		if strings.TrimSpace(msg.ToolCalls[i].Function.Arguments) == "" {
			msg.ToolCalls[i].Function.Arguments = "{}"
		}
	}
	msg.Role = "assistant"
	raw, err := json.Marshal(msg)
	if err != nil {
		return provider.Response{}, err
	}
	turn := provider.Turn{Role: provider.RoleAssistant, Raw: raw, RawProvider: p.name}
	if msg.Content != nil {
		turn.Text = *msg.Content
	}
	for _, c := range msg.ToolCalls {
		in := json.RawMessage(c.Function.Arguments)
		if !json.Valid(in) {
			// 模型给的参数不是合法 JSON：包一层交给工具，让它报错，模型下一步能看到
			in, _ = json.Marshal(map[string]string{"_raw_arguments": c.Function.Arguments})
		}
		turn.ToolCalls = append(turn.ToolCalls, provider.ToolCall{ID: c.ID, Name: c.Function.Name, Input: in})
	}
	resp := provider.Response{Turn: turn, Usage: provider.Usage{InputTokens: usage.PromptTokens, OutputTokens: usage.CompletionTokens}}
	switch {
	case msg.Refusal != nil && *msg.Refusal != "":
		resp.Stop = provider.StopRefusal
		resp.Turn.Text = *msg.Refusal
	case finish == "length":
		resp.Stop = provider.StopMaxTokens
	case finish == "content_filter":
		resp.Stop = provider.StopRefusal
	case len(turn.ToolCalls) > 0:
		resp.Stop = provider.StopToolUse
	case finish == "stop" || finish == "" || finish == "eos":
		resp.Stop = provider.StopEnd
	default:
		resp.Stop = provider.StopOther
	}
	if resp.Stop != provider.StopToolUse {
		resp.Turn.ToolCalls = nil
	}
	return resp, nil
}

// accumulator 把流式的 delta 拼成一条完整消息。
type accumulator struct {
	content, reasoningContent, reasoning, refusal strings.Builder
	hasContent, hasRefusal                        bool
	calls                                         []wireToolCall
}

func (a *accumulator) add(d wireMessage) {
	if d.Content != nil {
		a.hasContent = true
		a.content.WriteString(*d.Content)
	}
	if d.Refusal != nil {
		a.hasRefusal = true
		a.refusal.WriteString(*d.Refusal)
	}
	a.reasoningContent.WriteString(d.ReasoningContent)
	a.reasoning.WriteString(d.Reasoning)
	for _, tc := range d.ToolCalls {
		i := len(a.calls)
		if tc.Index != nil {
			i = *tc.Index
		} else if tc.ID == "" && len(a.calls) > 0 {
			i = len(a.calls) - 1 // 没有 index 也没有 id：接在上一个后面
		}
		for len(a.calls) <= i {
			a.calls = append(a.calls, wireToolCall{})
		}
		c := &a.calls[i]
		if tc.ID != "" {
			c.ID = tc.ID
		}
		if tc.Function.Name != "" {
			c.Function.Name += tc.Function.Name
		}
		c.Function.Arguments += tc.Function.Arguments
	}
}

func (a *accumulator) message() wireMessage {
	m := wireMessage{Role: "assistant", ReasoningContent: a.reasoningContent.String(), Reasoning: a.reasoning.String()}
	if a.hasContent || len(a.calls) == 0 {
		s := a.content.String()
		m.Content = &s
	}
	if a.hasRefusal {
		s := a.refusal.String()
		m.Refusal = &s
	}
	m.ToolCalls = a.calls
	return m
}
