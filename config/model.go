package config

import (
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/Rivermooter/Warden/provider"
	"github.com/Rivermooter/Warden/provider/anthropic"
	"github.com/Rivermooter/Warden/provider/echo"
	"github.com/Rivermooter/Warden/provider/gemini"
	"github.com/Rivermooter/Warden/provider/openai"
	"github.com/Rivermooter/Warden/provider/responses"
)

// Model 是一个 bot 用哪个模型、怎么连。
type Model struct {
	// Provider 是预设名，见 Presets：anthropic、openai、openai-responses、gemini、
	// deepseek、deepseek-anthropic、qwen、openrouter、ollama、vllm，
	// 以及不带默认地址的 openai-compatible、anthropic-compatible；开发时可用 echo。
	Provider string `yaml:"provider"`
	// Protocol 一般不用填，由预设决定：anthropic、openai-chat、openai-responses、gemini。
	Protocol  string `yaml:"protocol"`
	BaseURL   string `yaml:"base_url"`
	Model     string `yaml:"model"`
	APIKeyEnv string `yaml:"api_key_env"`
	MaxTokens int    `yaml:"max_tokens"`
	// Effort 是思考力度。Claude：low…max（默认 medium）；OpenAI：reasoning_effort；
	// Gemini 3：thinking level（low / high）。
	Effort string `yaml:"effort"`
	// ThinkingBudget 只给 Gemini 2.5 用（token 数，-1 自动）。
	ThinkingBudget *int `yaml:"thinking_budget"`
	// ReasoningReplay 只给 Chat Completions 用：turn（默认）、none、all。
	ReasoningReplay string `yaml:"reasoning_replay"`
	// MaxTokensField 只给 Chat Completions 用：max_tokens 或 max_completion_tokens。
	MaxTokensField string            `yaml:"max_tokens_field"`
	Stream         *bool             `yaml:"stream"`
	Extra          map[string]any    `yaml:"extra"`
	Headers        map[string]string `yaml:"headers"`
}

// Preset 是一家服务的默认设置。
type Preset struct {
	Protocol       string
	BaseURL        string
	APIKeyEnv      string
	Model          string // 空表示必须自己填
	MaxTokensField string
	NeedBaseURL    bool
	Note           string
}

// Presets 是内置的服务预设。
var Presets = map[string]Preset{
	"anthropic":            {Protocol: "anthropic", APIKeyEnv: "ANTHROPIC_API_KEY", Model: anthropic.DefaultModel, Note: "Claude 官方，用官方 Go SDK"},
	"anthropic-compatible": {Protocol: "anthropic", NeedBaseURL: true, Note: "任何兼容 Anthropic Messages 的接口"},
	"deepseek-anthropic":   {Protocol: "anthropic", BaseURL: "https://api.deepseek.com/anthropic", APIKeyEnv: "DEEPSEEK_API_KEY", Model: "deepseek-chat", Note: "DeepSeek 的 Anthropic 兼容接口"},
	"openai":               {Protocol: "openai-chat", BaseURL: openai.DefaultBaseURL, APIKeyEnv: "OPENAI_API_KEY", MaxTokensField: "max_completion_tokens", Note: "OpenAI Chat Completions"},
	"openai-responses":     {Protocol: "openai-responses", BaseURL: responses.DefaultBaseURL, APIKeyEnv: "OPENAI_API_KEY", Note: "OpenAI Responses，推理模型推荐用这个"},
	"openai-compatible":    {Protocol: "openai-chat", NeedBaseURL: true, Note: "任何兼容 OpenAI Chat Completions 的接口"},
	"deepseek":             {Protocol: "openai-chat", BaseURL: "https://api.deepseek.com", APIKeyEnv: "DEEPSEEK_API_KEY", Model: "deepseek-chat", Note: "DeepSeek；deepseek-reasoner 是思考模式"},
	"qwen":                 {Protocol: "openai-chat", BaseURL: "https://dashscope.aliyuncs.com/compatible-mode/v1", APIKeyEnv: "DASHSCOPE_API_KEY", Note: "通义千问（阿里云百炼）"},
	"openrouter":           {Protocol: "openai-chat", BaseURL: "https://openrouter.ai/api/v1", APIKeyEnv: "OPENROUTER_API_KEY", Note: "OpenRouter"},
	"ollama":               {Protocol: "openai-chat", BaseURL: "http://localhost:11434/v1", Note: "本地 Ollama"},
	"vllm":                 {Protocol: "openai-chat", BaseURL: "http://localhost:8000/v1", Note: "本地 vLLM"},
	"gemini":               {Protocol: "gemini", BaseURL: gemini.DefaultBaseURL, APIKeyEnv: "GEMINI_API_KEY", Note: "Google Gemini 原生接口"},
	"echo":                 {Protocol: "echo", Note: "不调模型，原样回显，开发用"},
}

// PresetNames 返回排好序的预设名。
func PresetNames() []string {
	var out []string
	for k := range Presets {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Resolve 套上预设，补全默认值。
func (m Model) Resolve() (Model, error) {
	if m.Provider == "" {
		m.Provider = "anthropic"
	}
	pre, ok := Presets[m.Provider]
	if !ok && m.Protocol == "" {
		return m, fmt.Errorf("不认识的 provider %q，可选：%s；或者填 protocol 和 base_url", m.Provider, strings.Join(PresetNames(), "、"))
	}
	if m.Protocol == "" {
		m.Protocol = pre.Protocol
	}
	if m.BaseURL == "" {
		if pre.NeedBaseURL {
			return m, fmt.Errorf("provider %s 要填 base_url", m.Provider)
		}
		m.BaseURL = pre.BaseURL
	}
	if m.APIKeyEnv == "" {
		m.APIKeyEnv = pre.APIKeyEnv
	}
	if m.Model == "" {
		m.Model = pre.Model
	}
	if m.MaxTokensField == "" {
		m.MaxTokensField = pre.MaxTokensField
	}
	if m.Model == "" && m.Protocol != "echo" {
		return m, fmt.Errorf("provider %s 要填 model（模型名）", m.Provider)
	}
	return m, nil
}

// Build 按配置造出 Provider。密钥从 APIKeyEnv 指定的环境变量读。
func (m Model) Build() (provider.Provider, error) {
	m, err := m.Resolve()
	if err != nil {
		return nil, err
	}
	key := ""
	if m.APIKeyEnv != "" {
		key = os.Getenv(m.APIKeyEnv)
	}
	noStream := m.Stream != nil && !*m.Stream
	switch m.Protocol {
	case "echo":
		return echo.New(), nil
	case "anthropic":
		// 官方接口不设 key 时，SDK 自己读 ANTHROPIC_API_KEY 或 ant auth login 的凭据
		if m.BaseURL != "" && m.APIKeyEnv != "" && key == "" {
			return nil, fmt.Errorf("环境变量 %s 没有设置", m.APIKeyEnv)
		}
		return anthropic.New(anthropic.Config{Model: m.Model, MaxTokens: int64(m.MaxTokens), Effort: m.Effort,
			BaseURL: m.BaseURL, APIKey: key, NoStream: noStream}), nil
	case "openai-chat":
		if m.APIKeyEnv != "" && key == "" {
			return nil, fmt.Errorf("环境变量 %s 没有设置", m.APIKeyEnv)
		}
		return openai.New(openai.Config{BaseURL: m.BaseURL, APIKey: key, Model: m.Model, MaxTokens: m.MaxTokens,
			MaxTokensField: m.MaxTokensField, ReasoningEffort: m.Effort, ReasoningReplay: m.ReasoningReplay,
			Extra: m.Extra, Headers: m.Headers, NoStream: noStream})
	case "openai-responses":
		if m.APIKeyEnv != "" && key == "" {
			return nil, fmt.Errorf("环境变量 %s 没有设置", m.APIKeyEnv)
		}
		return responses.New(responses.Config{BaseURL: m.BaseURL, APIKey: key, Model: m.Model, MaxTokens: m.MaxTokens,
			ReasoningEffort: m.Effort, Extra: m.Extra, Headers: m.Headers, NoStream: noStream})
	case "gemini":
		if key == "" {
			return nil, fmt.Errorf("环境变量 %s 没有设置", m.APIKeyEnv)
		}
		return gemini.New(gemini.Config{BaseURL: m.BaseURL, APIKey: key, Model: m.Model, MaxTokens: m.MaxTokens,
			ThinkingLevel: m.Effort, ThinkingBudget: m.ThinkingBudget, Extra: m.Extra, Headers: m.Headers, NoStream: noStream})
	}
	return nil, fmt.Errorf("不认识的 protocol %q", m.Protocol)
}
