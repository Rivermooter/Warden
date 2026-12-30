// Package anthropic 用 Anthropic 官方 Go SDK 接 Claude。
//
// 凭证按 SDK 的默认顺序找：ANTHROPIC_API_KEY、ANTHROPIC_AUTH_TOKEN，
// 或者 `ant auth login` 存下的配置。
//
// 默认打开了服务端的拒答回退（server-side fallbacks，测试版功能）：
// 模型因安全分类拒答时，由服务端按类别换一个模型在同一次调用里重答。
// 不想要可以把 Config.NoFallbacks 设为 true。
package anthropic

import (
	"context"
	"encoding/json"
	"fmt"

	sdk "github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"github.com/Rivermooter/Warden/provider"
)

// DefaultModel 是默认模型。注意它要求账号开着 30 天数据保留，
// 处在零数据保留的组织用 claude-opus-5-5。
const DefaultModel = "claude-opus-5-6"

// Config 是 Anthropic Provider 的配置。
type Config struct {
	Model       string // 默认 DefaultModel
	MaxTokens   int64  // 默认 16000
	Effort      string // low、medium、high、xhigh、max；空则用 medium
	NoFallbacks bool   // 关掉服务端拒答回退
	Options     []option.RequestOption
}

// Provider 调 Claude 的 Messages API。
type Provider struct {
	client sdk.Client
	cfg    Config
}

// New 新建一个 Provider。
func New(cfg Config) *Provider {
	if cfg.Model == "" {
		cfg.Model = DefaultModel
	}
	if cfg.MaxTokens == 0 {
		cfg.MaxTokens = 16000
	}
	if cfg.Effort == "" {
		cfg.Effort = "medium"
	}
	return &Provider{client: sdk.NewClient(cfg.Options...), cfg: cfg}
}

// Name 也写进 Turn.RawProvider，用来判断 Raw 能不能原样送回。
func (p *Provider) Name() string { return "anthropic" }

// Complete 发一次请求。
func (p *Provider) Complete(ctx context.Context, req provider.Request) (provider.Response, error) {
	params, err := p.buildParams(req)
	if err != nil {
		return provider.Response{}, err
	}
	msg, err := p.client.Beta.Messages.New(ctx, params)
	if err != nil {
		return provider.Response{}, err
	}
	return toResponse(p.Name(), msg)
}

func (p *Provider) buildParams(req provider.Request) (sdk.BetaMessageNewParams, error) {
	msgs, err := p.toMessages(req.Turns)
	if err != nil {
		return sdk.BetaMessageNewParams{}, err
	}
	params := sdk.BetaMessageNewParams{
		Model:        sdk.Model(p.cfg.Model),
		MaxTokens:    p.cfg.MaxTokens,
		Messages:     msgs,
		OutputConfig: sdk.BetaOutputConfigParam{Effort: sdk.BetaOutputConfigEffort(p.cfg.Effort)},
	}
	if req.System != "" {
		params.System = []sdk.BetaTextBlockParam{{Text: req.System}}
	}
	for _, t := range req.Tools {
		params.Tools = append(params.Tools, toTool(t))
	}
	if !p.cfg.NoFallbacks {
		params.Betas = append(params.Betas, sdk.AnthropicBetaServerSideFallback2026_07_01)
		params.Fallbacks = sdk.BetaFallbacksParamOfDefault()
	}
	return params, nil
}

func toTool(t provider.ToolSpec) sdk.BetaToolUnionParam {
	schema := sdk.BetaToolInputSchemaParam{ExtraFields: map[string]any{}}
	for k, v := range t.InputSchema {
		switch k {
		case "type":
		case "properties":
			schema.Properties = v
		case "required":
			switch r := v.(type) {
			case []string:
				schema.Required = r
			case []any:
				for _, s := range r {
					if str, ok := s.(string); ok {
						schema.Required = append(schema.Required, str)
					}
				}
			}
		default:
			schema.ExtraFields[k] = v
		}
	}
	return sdk.BetaToolUnionParam{OfTool: &sdk.BetaToolParam{
		Name:        t.Name,
		Description: sdk.String(t.Description),
		InputSchema: schema,
	}}
}

// toMessages 把对话转成请求里的 messages。相邻同一方的轮次合成一条；
// 用户轮里工具结果放在文字前面，这是 API 的要求。
func (p *Provider) toMessages(turns []provider.Turn) ([]sdk.BetaMessageParam, error) {
	type msg struct {
		user   bool
		blocks []sdk.BetaContentBlockParamUnion
	}
	var list []msg
	for _, t := range turns {
		var m msg
		switch t.Role {
		case provider.RoleAssistant:
			if t.RawProvider == p.Name() && len(t.Raw) > 0 {
				var bm sdk.BetaMessage
				if err := json.Unmarshal(t.Raw, &bm); err != nil {
					return nil, fmt.Errorf("anthropic: 读不出存下的助手轮: %w", err)
				}
				m.blocks = bm.ToParam().OfAssistant.Content
			} else {
				if t.Text != "" {
					m.blocks = append(m.blocks, sdk.NewBetaTextBlock(t.Text))
				}
				for _, c := range t.ToolCalls {
					var input any = map[string]any{}
					if len(c.Input) > 0 {
						if err := json.Unmarshal(c.Input, &input); err != nil {
							return nil, fmt.Errorf("anthropic: 工具参数不是 JSON: %w", err)
						}
					}
					m.blocks = append(m.blocks, sdk.NewBetaToolUseBlock(c.ID, input, c.Name))
				}
			}
		default:
			m.user = true
			for _, r := range t.ToolResults {
				m.blocks = append(m.blocks, sdk.NewBetaToolResultBlock(r.CallID, r.Content, r.IsError))
			}
			if t.Text != "" {
				m.blocks = append(m.blocks, sdk.NewBetaTextBlock(t.Text))
			}
		}
		if len(m.blocks) == 0 {
			continue
		}
		if n := len(list); n > 0 && list[n-1].user == m.user {
			if m.user {
				list[n-1].blocks = mergeUser(list[n-1].blocks, m.blocks)
			} else {
				list[n-1].blocks = append(list[n-1].blocks, m.blocks...)
			}
			continue
		}
		list = append(list, m)
	}
	out := make([]sdk.BetaMessageParam, 0, len(list))
	for _, m := range list {
		if m.user {
			out = append(out, sdk.NewBetaUserMessage(m.blocks...))
		} else {
			out = append(out, sdk.BetaMessageParam{OfAssistant: &sdk.BetaAssistantMessageParam{Content: m.blocks}})
		}
	}
	return out, nil
}

// mergeUser 合并两段用户内容，工具结果一律排在最前。
func mergeUser(a, b []sdk.BetaContentBlockParamUnion) []sdk.BetaContentBlockParamUnion {
	var results, rest []sdk.BetaContentBlockParamUnion
	for _, blk := range append(append([]sdk.BetaContentBlockParamUnion{}, a...), b...) {
		if blk.OfToolResult != nil {
			results = append(results, blk)
		} else {
			rest = append(rest, blk)
		}
	}
	return append(results, rest...)
}

func toResponse(name string, msg *sdk.BetaMessage) (provider.Response, error) {
	turn := provider.Turn{Role: provider.RoleAssistant, RawProvider: name, Raw: json.RawMessage(msg.RawJSON())}
	for _, blk := range msg.Content {
		switch b := blk.AsAny().(type) {
		case sdk.BetaTextBlock:
			if turn.Text != "" {
				turn.Text += "\n"
			}
			turn.Text += b.Text
		case sdk.BetaToolUseBlock:
			turn.ToolCalls = append(turn.ToolCalls, provider.ToolCall{
				ID: b.ID, Name: b.Name, Input: json.RawMessage(b.JSON.Input.Raw()),
			})
		}
	}
	resp := provider.Response{
		Turn:  turn,
		Usage: provider.Usage{InputTokens: msg.Usage.InputTokens, OutputTokens: msg.Usage.OutputTokens},
	}
	switch msg.StopReason {
	case sdk.BetaStopReasonEndTurn:
		resp.Stop = provider.StopEnd
	case sdk.BetaStopReasonToolUse:
		resp.Stop = provider.StopToolUse
	case sdk.BetaStopReasonMaxTokens:
		resp.Stop = provider.StopMaxTokens
	case sdk.BetaStopReasonRefusal:
		resp.Stop = provider.StopRefusal
	default:
		resp.Stop = provider.StopOther
	}
	// 只有停在 tool_use 时才执行工具；其它停法下的工具调用不算数。
	if resp.Stop != provider.StopToolUse {
		resp.Turn.ToolCalls = nil
	}
	return resp, nil
}
