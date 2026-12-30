// Package responses 接 OpenAI 的 Responses 协议（/v1/responses）。
//
// 用无状态的方式调：store=false，每次把完整对话发过去。推理模型的思考内容
// 以加密形式（reasoning.encrypted_content）随响应返回，原样存进 Raw，
// 下次请求按原顺序带回，这样多轮工具调用时模型的思路不断。
package responses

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

// Config 是 Responses Provider 的配置。
type Config struct {
	BaseURL         string
	APIKey          string
	Model           string // 必填
	MaxTokens       int    // 大于 0 时作为 max_output_tokens 发出
	ReasoningEffort string // 不为空时发 reasoning.effort
	// NoEncryptedReasoning 关掉 include reasoning.encrypted_content（不是推理模型、或服务不支持时）。
	NoEncryptedReasoning bool
	Extra                map[string]any
	Headers              map[string]string
	NoStream             bool
	HTTPClient           *http.Client
}

// Provider 调 /responses。
type Provider struct {
	cfg  Config
	name string
}

// New 新建一个 Provider。
func New(cfg Config) (*Provider, error) {
	if cfg.Model == "" {
		return nil, fmt.Errorf("responses: 没有填模型名")
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = DefaultBaseURL
	}
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")
	return &Provider{cfg: cfg, name: "openai-responses|" + cfg.BaseURL + "|" + cfg.Model}, nil
}

// Name 带上地址和模型：加密的思考内容只能送回同一个服务的同一个模型。
func (p *Provider) Name() string { return p.name }

type wireItem struct {
	Type      string          `json:"type"`
	Role      string          `json:"role,omitempty"`
	Content   json.RawMessage `json:"content,omitempty"`
	CallID    string          `json:"call_id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Arguments string          `json:"arguments,omitempty"`
}

type wireResponse struct {
	Status            string            `json:"status"`
	Output            []json.RawMessage `json:"output"`
	IncompleteDetails *struct {
		Reason string `json:"reason"`
	} `json:"incomplete_details"`
	Error *struct {
		Message string `json:"message"`
	} `json:"error"`
	Usage *struct {
		InputTokens  int64 `json:"input_tokens"`
		OutputTokens int64 `json:"output_tokens"`
	} `json:"usage"`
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
	resp, err := httpx.PostJSON(ctx, p.cfg.HTTPClient, p.cfg.BaseURL+"/responses", headers, body)
	if err != nil {
		return provider.Response{}, fmt.Errorf("responses: %w", err)
	}
	var wr *wireResponse
	if p.cfg.NoStream {
		wr = &wireResponse{}
		if err := httpx.DecodeJSON(resp, wr); err != nil {
			return provider.Response{}, fmt.Errorf("responses: 响应解不开: %w", err)
		}
	} else {
		defer resp.Body.Close()
		err := httpx.ReadSSE(resp.Body, func(_, data string) error {
			var ev struct {
				Type     string        `json:"type"`
				Response *wireResponse `json:"response"`
				Message  string        `json:"message"`
			}
			if err := json.Unmarshal([]byte(data), &ev); err != nil {
				return fmt.Errorf("流式数据解不开: %w", err)
			}
			switch ev.Type {
			case "response.completed", "response.incomplete", "response.failed":
				wr = ev.Response
			case "error":
				return fmt.Errorf("%s", ev.Message)
			}
			return nil
		})
		if err != nil {
			return provider.Response{}, fmt.Errorf("responses: %w", err)
		}
		if wr == nil {
			return provider.Response{}, fmt.Errorf("responses: 流式响应没有收到结束事件")
		}
	}
	return p.toResponse(wr)
}

func (p *Provider) buildBody(req provider.Request) (map[string]any, error) {
	input, err := p.toInput(req)
	if err != nil {
		return nil, err
	}
	body := map[string]any{"model": p.cfg.Model, "input": input, "store": false}
	for k, v := range p.cfg.Extra {
		body[k] = v
	}
	if req.System != "" {
		body["instructions"] = req.System
	}
	if p.cfg.MaxTokens > 0 {
		body["max_output_tokens"] = p.cfg.MaxTokens
	}
	if p.cfg.ReasoningEffort != "" {
		body["reasoning"] = map[string]any{"effort": p.cfg.ReasoningEffort}
	}
	if !p.cfg.NoEncryptedReasoning {
		body["include"] = []string{"reasoning.encrypted_content"}
	}
	if len(req.Tools) > 0 {
		var tools []map[string]any
		for _, t := range req.Tools {
			tools = append(tools, map[string]any{"type": "function", "name": t.Name,
				"description": t.Description, "parameters": httpx.Schema(t.InputSchema)})
		}
		body["tools"] = tools
	}
	if !p.cfg.NoStream {
		body["stream"] = true
	}
	return body, nil
}

func (p *Provider) toInput(req provider.Request) ([]any, error) {
	var out []any
	for _, t := range req.Turns {
		if t.Role == provider.RoleAssistant {
			if t.RawProvider == p.name && len(t.Raw) > 0 {
				var items []json.RawMessage
				if err := json.Unmarshal(t.Raw, &items); err != nil {
					return nil, fmt.Errorf("responses: 读不出存下的输出: %w", err)
				}
				for _, it := range items {
					out = append(out, it)
				}
				continue
			}
			if t.Text != "" {
				out = append(out, map[string]any{"type": "message", "role": "assistant",
					"content": []map[string]any{{"type": "output_text", "text": t.Text}}})
			}
			for _, c := range t.ToolCalls {
				args := string(c.Input)
				if args == "" {
					args = "{}"
				}
				out = append(out, map[string]any{"type": "function_call", "call_id": c.ID, "name": c.Name, "arguments": args})
			}
			continue
		}
		for _, r := range t.ToolResults {
			content := r.Content
			if r.IsError {
				content = "[错误] " + content
			}
			out = append(out, map[string]any{"type": "function_call_output", "call_id": r.CallID, "output": content})
		}
		if t.Text != "" {
			out = append(out, map[string]any{"type": "message", "role": "user",
				"content": []map[string]any{{"type": "input_text", "text": t.Text}}})
		}
	}
	return out, nil
}

func (p *Provider) toResponse(wr *wireResponse) (provider.Response, error) {
	if wr.Error != nil && wr.Status == "failed" {
		return provider.Response{}, fmt.Errorf("responses: %s", wr.Error.Message)
	}
	raw, err := json.Marshal(wr.Output)
	if err != nil {
		return provider.Response{}, err
	}
	turn := provider.Turn{Role: provider.RoleAssistant, Raw: raw, RawProvider: p.name}
	var text []string
	refused := false
	for _, r := range wr.Output {
		var it wireItem
		if err := json.Unmarshal(r, &it); err != nil {
			return provider.Response{}, fmt.Errorf("responses: 输出项解不开: %w", err)
		}
		switch it.Type {
		case "message":
			var parts []struct {
				Type    string `json:"type"`
				Text    string `json:"text"`
				Refusal string `json:"refusal"`
			}
			json.Unmarshal(it.Content, &parts)
			for _, pt := range parts {
				switch pt.Type {
				case "output_text":
					text = append(text, pt.Text)
				case "refusal":
					refused = true
					text = append(text, pt.Refusal)
				}
			}
		case "function_call":
			in := json.RawMessage(it.Arguments)
			if strings.TrimSpace(it.Arguments) == "" {
				in = json.RawMessage("{}")
			} else if !json.Valid(in) {
				in, _ = json.Marshal(map[string]string{"_raw_arguments": it.Arguments})
			}
			turn.ToolCalls = append(turn.ToolCalls, provider.ToolCall{ID: it.CallID, Name: it.Name, Input: in})
		}
	}
	turn.Text = strings.Join(text, "")
	resp := provider.Response{Turn: turn}
	if wr.Usage != nil {
		resp.Usage = provider.Usage{InputTokens: wr.Usage.InputTokens, OutputTokens: wr.Usage.OutputTokens}
	}
	reason := ""
	if wr.IncompleteDetails != nil {
		reason = wr.IncompleteDetails.Reason
	}
	switch {
	case refused || reason == "content_filter":
		resp.Stop = provider.StopRefusal
	case reason == "max_output_tokens":
		resp.Stop = provider.StopMaxTokens
	case len(turn.ToolCalls) > 0:
		resp.Stop = provider.StopToolUse
	case wr.Status == "completed" || wr.Status == "":
		resp.Stop = provider.StopEnd
	default:
		resp.Stop = provider.StopOther
	}
	if resp.Stop != provider.StopToolUse {
		resp.Turn.ToolCalls = nil
	}
	return resp, nil
}
