// Package gemini 接 Google Gemini 的原生协议（generateContent / streamGenerateContent）。
//
// 要点：
//   - 模型返回的每个 part（包括思考部分和它们的 thoughtSignature）原样存进 Raw，
//     下次请求原样带回。Gemini 3 在多轮工具调用时会检查这些签名。
//   - functionResponse 要带工具名，从之前助手轮的工具调用里按 id 找回来。
//   - 工具参数用 parametersJsonSchema 传完整的 JSON Schema，不用再裁剪成 OpenAPI 子集。
package gemini

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/Rivermooter/Warden/provider"
	"github.com/Rivermooter/Warden/provider/internal/httpx"
)

// DefaultBaseURL 是 Gemini API 的地址。
const DefaultBaseURL = "https://generativelanguage.googleapis.com/v1beta"

// 模型没给 id 时我们自己编的前缀；带回去时不发这种 id。
const localIDPrefix = "gemini_call_"

// Config 是 Gemini Provider 的配置。
type Config struct {
	BaseURL   string
	APIKey    string
	Model     string // 必填，比如 gemini-2.5-pro
	MaxTokens int
	// ThinkingLevel（Gemini 3：low / high）和 ThinkingBudget（Gemini 2.5：token 数，-1 为自动）二选一，留空用模型默认。
	ThinkingLevel  string
	ThinkingBudget *int
	// IncludeThoughts 让接口返回思考摘要（只用于日志，回复里不会出现）。
	IncludeThoughts bool
	Extra           map[string]any // 合并进 generationConfig
	Headers         map[string]string
	NoStream        bool
	HTTPClient      *http.Client
}

// Provider 调 Gemini。
type Provider struct {
	cfg  Config
	name string
}

// New 新建一个 Provider。
func New(cfg Config) (*Provider, error) {
	if cfg.Model == "" {
		return nil, fmt.Errorf("gemini: 没有填模型名")
	}
	if cfg.BaseURL == "" {
		cfg.BaseURL = DefaultBaseURL
	}
	cfg.BaseURL = strings.TrimRight(cfg.BaseURL, "/")
	cfg.Model = strings.TrimPrefix(cfg.Model, "models/")
	return &Provider{cfg: cfg, name: "gemini|" + cfg.BaseURL + "|" + cfg.Model}, nil
}

// Name 带上地址和模型：思考签名只送回同一个模型。
func (p *Provider) Name() string { return p.name }

type functionCall struct {
	ID   string          `json:"id,omitempty"`
	Name string          `json:"name"`
	Args json.RawMessage `json:"args,omitempty"`
}

type part struct {
	Text             *string       `json:"text,omitempty"`
	Thought          bool          `json:"thought,omitempty"`
	ThoughtSignature string        `json:"thoughtSignature,omitempty"`
	FunctionCall     *functionCall `json:"functionCall,omitempty"`
}

type content struct {
	Role  string            `json:"role"`
	Parts []json.RawMessage `json:"parts"`
}

type wireResponse struct {
	Candidates []struct {
		Content struct {
			Parts []json.RawMessage `json:"parts"`
		} `json:"content"`
		FinishReason string `json:"finishReason"`
	} `json:"candidates"`
	PromptFeedback *struct {
		BlockReason string `json:"blockReason"`
	} `json:"promptFeedback"`
	UsageMetadata *struct {
		PromptTokenCount     int64 `json:"promptTokenCount"`
		CandidatesTokenCount int64 `json:"candidatesTokenCount"`
		ThoughtsTokenCount   int64 `json:"thoughtsTokenCount"`
	} `json:"usageMetadata"`
}

// Complete 发一次请求。
func (p *Provider) Complete(ctx context.Context, req provider.Request) (provider.Response, error) {
	body, err := p.buildBody(req)
	if err != nil {
		return provider.Response{}, err
	}
	headers := map[string]string{"x-goog-api-key": p.cfg.APIKey}
	for k, v := range p.cfg.Headers {
		headers[k] = v
	}
	url := p.cfg.BaseURL + "/models/" + p.cfg.Model
	if p.cfg.NoStream {
		url += ":generateContent"
	} else {
		url += ":streamGenerateContent?alt=sse"
	}
	resp, err := httpx.PostJSON(ctx, p.cfg.HTTPClient, url, headers, body)
	if err != nil {
		return provider.Response{}, fmt.Errorf("gemini: %w", err)
	}
	var parts []json.RawMessage
	var finish, block string
	var usage provider.Usage
	take := func(wr *wireResponse) {
		if len(wr.Candidates) > 0 {
			parts = append(parts, wr.Candidates[0].Content.Parts...)
			if f := wr.Candidates[0].FinishReason; f != "" {
				finish = f
			}
		}
		if wr.PromptFeedback != nil && wr.PromptFeedback.BlockReason != "" {
			block = wr.PromptFeedback.BlockReason
		}
		if u := wr.UsageMetadata; u != nil {
			usage = provider.Usage{InputTokens: u.PromptTokenCount, OutputTokens: u.CandidatesTokenCount + u.ThoughtsTokenCount}
		}
	}
	if p.cfg.NoStream {
		var wr wireResponse
		if err := httpx.DecodeJSON(resp, &wr); err != nil {
			return provider.Response{}, fmt.Errorf("gemini: 响应解不开: %w", err)
		}
		take(&wr)
	} else {
		defer resp.Body.Close()
		err := httpx.ReadSSE(resp.Body, func(_, data string) error {
			var wr wireResponse
			if err := json.Unmarshal([]byte(data), &wr); err != nil {
				return fmt.Errorf("流式数据解不开: %w", err)
			}
			take(&wr)
			return nil
		})
		if err != nil {
			return provider.Response{}, fmt.Errorf("gemini: %w", err)
		}
		parts = mergeText(parts)
	}
	return p.toResponse(parts, finish, block, usage)
}

func (p *Provider) buildBody(req provider.Request) (map[string]any, error) {
	contents, err := p.toContents(req)
	if err != nil {
		return nil, err
	}
	body := map[string]any{"contents": contents}
	if req.System != "" {
		body["systemInstruction"] = map[string]any{"parts": []map[string]any{{"text": req.System}}}
	}
	if len(req.Tools) > 0 {
		var decls []map[string]any
		for _, t := range req.Tools {
			decls = append(decls, map[string]any{"name": t.Name, "description": t.Description,
				"parametersJsonSchema": httpx.Schema(t.InputSchema)})
		}
		body["tools"] = []map[string]any{{"functionDeclarations": decls}}
	}
	gen := map[string]any{}
	for k, v := range p.cfg.Extra {
		gen[k] = v
	}
	if p.cfg.MaxTokens > 0 {
		gen["maxOutputTokens"] = p.cfg.MaxTokens
	}
	thinking := map[string]any{}
	if p.cfg.ThinkingLevel != "" {
		thinking["thinkingLevel"] = p.cfg.ThinkingLevel
	}
	if p.cfg.ThinkingBudget != nil {
		thinking["thinkingBudget"] = *p.cfg.ThinkingBudget
	}
	if p.cfg.IncludeThoughts {
		thinking["includeThoughts"] = true
	}
	if len(thinking) > 0 {
		gen["thinkingConfig"] = thinking
	}
	if len(gen) > 0 {
		body["generationConfig"] = gen
	}
	return body, nil
}

func (p *Provider) toContents(req provider.Request) ([]content, error) {
	names := map[string]string{} // 工具调用 id → 工具名
	for _, t := range req.Turns {
		for _, c := range t.ToolCalls {
			names[c.ID] = c.Name
		}
	}
	var out []content
	add := func(role string, parts ...json.RawMessage) {
		if len(parts) == 0 {
			return
		}
		// Gemini 要求 user / model 交替；同角色的连在一起
		if n := len(out); n > 0 && out[n-1].Role == role {
			out[n-1].Parts = append(out[n-1].Parts, parts...)
			return
		}
		out = append(out, content{Role: role, Parts: parts})
	}
	for _, t := range req.Turns {
		if t.Role == provider.RoleAssistant {
			if t.RawProvider == p.name && len(t.Raw) > 0 {
				var c content
				if err := json.Unmarshal(t.Raw, &c); err != nil {
					return nil, fmt.Errorf("gemini: 读不出存下的回复: %w", err)
				}
				add("model", c.Parts...)
				continue
			}
			var parts []json.RawMessage
			if t.Text != "" {
				parts = append(parts, mustJSON(map[string]any{"text": t.Text}))
			}
			for _, c := range t.ToolCalls {
				fc := map[string]any{"name": c.Name, "args": argsObject(c.Input)}
				if !strings.HasPrefix(c.ID, localIDPrefix) && c.ID != "" {
					fc["id"] = c.ID
				}
				parts = append(parts, mustJSON(map[string]any{"functionCall": fc}))
			}
			add("model", parts...)
			continue
		}
		var parts []json.RawMessage
		for _, r := range t.ToolResults {
			resp := map[string]any{"output": r.Content}
			if r.IsError {
				resp = map[string]any{"error": r.Content}
			}
			fr := map[string]any{"name": names[r.CallID], "response": resp}
			if !strings.HasPrefix(r.CallID, localIDPrefix) && r.CallID != "" {
				fr["id"] = r.CallID
			}
			parts = append(parts, mustJSON(map[string]any{"functionResponse": fr}))
		}
		if t.Text != "" {
			parts = append(parts, mustJSON(map[string]any{"text": t.Text}))
		}
		add("user", parts...)
	}
	return out, nil
}

func (p *Provider) toResponse(raw []json.RawMessage, finish, block string, usage provider.Usage) (provider.Response, error) {
	turn := provider.Turn{Role: provider.RoleAssistant, RawProvider: p.name}
	var text []string
	for i, r := range raw {
		var pt part
		if err := json.Unmarshal(r, &pt); err != nil {
			return provider.Response{}, fmt.Errorf("gemini: part 解不开: %w", err)
		}
		switch {
		case pt.FunctionCall != nil:
			id := pt.FunctionCall.ID
			if id == "" {
				id = fmt.Sprintf("%s%d", localIDPrefix, i)
			}
			in := pt.FunctionCall.Args
			if len(in) == 0 || string(in) == "null" {
				in = json.RawMessage("{}")
			}
			turn.ToolCalls = append(turn.ToolCalls, provider.ToolCall{ID: id, Name: pt.FunctionCall.Name, Input: in})
		case pt.Text != nil && !pt.Thought:
			text = append(text, *pt.Text)
		}
	}
	turn.Text = strings.Join(text, "")
	if raw == nil {
		raw = []json.RawMessage{}
	}
	turn.Raw = mustJSON(content{Role: "model", Parts: raw})
	resp := provider.Response{Turn: turn, Usage: usage}
	switch {
	case block != "" || finish == "SAFETY" || finish == "PROHIBITED_CONTENT" || finish == "BLOCKLIST" || finish == "SPII" || finish == "RECITATION":
		resp.Stop = provider.StopRefusal
	case finish == "MAX_TOKENS":
		resp.Stop = provider.StopMaxTokens
	case len(turn.ToolCalls) > 0:
		resp.Stop = provider.StopToolUse
	case finish == "STOP" || finish == "":
		resp.Stop = provider.StopEnd
	default:
		resp.Stop = provider.StopOther
	}
	if resp.Stop != provider.StopToolUse {
		resp.Turn.ToolCalls = nil
	}
	return resp, nil
}

// mergeText 把流式里一段段到达的文字 part 合起来。
// 只合并“同为思考或同为正文、没有工具调用”的相邻文字；签名留在合并后的 part 上。
// 工具调用 part 原样保留，因为它的签名必须跟着它自己。
func mergeText(parts []json.RawMessage) []json.RawMessage {
	var out []json.RawMessage
	var cur map[string]any
	flush := func() {
		if cur != nil {
			out = append(out, mustJSON(cur))
			cur = nil
		}
	}
	for _, r := range parts {
		var m map[string]any
		if json.Unmarshal(r, &m) != nil {
			flush()
			out = append(out, r)
			continue
		}
		text, isText := m["text"].(string)
		onlyText := isText
		for k := range m {
			if k != "text" && k != "thought" && k != "thoughtSignature" {
				onlyText = false
			}
		}
		if !onlyText {
			flush()
			out = append(out, r)
			continue
		}
		thought, _ := m["thought"].(bool)
		if cur != nil {
			ct, _ := cur["thought"].(bool)
			_, curSigned := cur["thoughtSignature"]
			_, newSigned := m["thoughtSignature"]
			if ct == thought && !(curSigned && newSigned) {
				cur["text"] = cur["text"].(string) + text
				if sig, ok := m["thoughtSignature"]; ok {
					cur["thoughtSignature"] = sig
				}
				continue
			}
			flush()
		}
		cur = m
	}
	flush()
	return out
}

func argsObject(in json.RawMessage) json.RawMessage {
	if len(in) == 0 {
		return json.RawMessage("{}")
	}
	return in
}

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}
