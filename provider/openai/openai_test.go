package openai

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Rivermooter/Warden/provider"
)

// DeepSeek 风格的流式响应：先是思考内容，再是分几段到达的工具调用。
const dsStream = `data: {"choices":[{"index":0,"delta":{"role":"assistant","content":null,"reasoning_content":"先想"}}]}

data: {"choices":[{"index":0,"delta":{"reasoning_content":"一想"}}]}

data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"run_code","arguments":""}}]}}]}

data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"language\":\"bash\","}}]}}]}

data: {"choices":[{"index":0,"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"code\":\"ls\"}"}}]}}]}

data: {"choices":[{"index":0,"delta":{},"finish_reason":"tool_calls"}]}

data: {"choices":[],"usage":{"prompt_tokens":30,"completion_tokens":12}}

data: [DONE]

`

func TestDeepSeekStreamAndReplay(t *testing.T) {
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/chat/completions" || r.Header.Get("Authorization") != "Bearer sk-test" {
			t.Errorf("路径或密钥不对: %s %q", r.URL.Path, r.Header.Get("Authorization"))
		}
		var m map[string]any
		json.NewDecoder(r.Body).Decode(&m)
		bodies = append(bodies, m)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, dsStream)
	}))
	defer srv.Close()

	p, err := New(Config{BaseURL: srv.URL + "/", APIKey: "sk-test", Model: "deepseek-reasoner",
		Extra: map[string]any{"thinking": map[string]any{"type": "enabled"}}})
	if err != nil {
		t.Fatal(err)
	}
	req := provider.Request{System: "sys", Tools: []provider.ToolSpec{{Name: "run_code", InputSchema: map[string]any{"properties": map[string]any{}}}},
		Turns: []provider.Turn{{Role: provider.RoleUser, Text: "列文件"}}}
	resp, err := p.Complete(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Stop != provider.StopToolUse || len(resp.Turn.ToolCalls) != 1 {
		t.Fatalf("%+v", resp)
	}
	if c := resp.Turn.ToolCalls[0]; c.ID != "call_a" || string(c.Input) != `{"language":"bash","code":"ls"}` {
		t.Fatalf("工具调用拼错: %+v %s", c, c.Input)
	}
	if resp.Usage.InputTokens != 30 || !strings.Contains(string(resp.Turn.Raw), "先想一想") {
		t.Fatalf("用量或思考内容不对: %+v %s", resp.Usage, resp.Turn.Raw)
	}
	b0 := bodies[0]
	if b0["stream"] != true || b0["thinking"] == nil || b0["messages"].([]any)[0].(map[string]any)["role"] != "system" {
		t.Fatalf("请求体不对: %v", b0)
	}

	// 同一轮里接着请求：思考内容要带回去
	turns := append(req.Turns, resp.Turn, provider.Turn{Role: provider.RoleUser,
		ToolResults: []provider.ToolResult{{CallID: "call_a", Content: "a.txt"}}})
	msgs, _ := p.toMessages(provider.Request{Turns: turns})
	if msgs[1]["reasoning_content"] != "先想一想" || msgs[2]["role"] != "tool" || msgs[2]["tool_call_id"] != "call_a" {
		t.Fatalf("本轮应带回思考内容: %v", msgs)
	}
	// 新一轮：旧的思考内容不带
	turns = append(turns, provider.Turn{Role: provider.RoleAssistant, Text: "有 a.txt"},
		provider.Turn{Role: provider.RoleUser, Text: "好"})
	msgs, _ = p.toMessages(provider.Request{Turns: turns})
	if _, has := msgs[1]["reasoning_content"]; has {
		t.Fatalf("上一轮的思考内容不该带: %v", msgs[1])
	}
}

// Ollama 风格：不流式、finish_reason 是 stop 却带着工具调用、没有 id。
func TestOllamaStyle(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			t.Error("没配密钥就不该发 Authorization")
		}
		io.WriteString(w, `{"choices":[{"message":{"role":"assistant","content":"","reasoning":"嗯","tool_calls":[{"function":{"name":"read_file","arguments":"{\"path\":\"x\"}"}}]},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":3}}`)
	}))
	defer srv.Close()
	p, _ := New(Config{BaseURL: srv.URL, Model: "qwen3", NoStream: true})
	resp, err := p.Complete(context.Background(), provider.Request{Turns: []provider.Turn{{Role: provider.RoleUser, Text: "读 x"}}})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Stop != provider.StopToolUse || resp.Turn.ToolCalls[0].ID == "" || resp.Turn.ToolCalls[0].Name != "read_file" {
		t.Fatalf("%+v", resp)
	}
}

// 别家写的助手轮（比如换过模型）按文字和工具调用重建。
func TestForeignTurn(t *testing.T) {
	p, _ := New(Config{Model: "gpt-x", MaxTokens: 100, MaxTokensField: "max_completion_tokens", ReasoningEffort: "low"})
	body, _ := p.buildBody(provider.Request{Turns: []provider.Turn{
		{Role: provider.RoleUser, Text: "a"},
		{Role: provider.RoleAssistant, RawProvider: "anthropic", Raw: json.RawMessage(`{"x":1}`),
			ToolCalls: []provider.ToolCall{{ID: "t1", Name: "f", Input: json.RawMessage(`{}`)}}},
		{Role: provider.RoleUser, ToolResults: []provider.ToolResult{{CallID: "t1", Content: "bad", IsError: true}}, Text: "又一条"},
	}})
	b, _ := json.Marshal(body)
	s := string(b)
	for _, want := range []string{`"max_completion_tokens":100`, `"reasoning_effort":"low"`, `"tool_call_id":"t1"`, `[错误] bad`, `"content":null`} {
		if !strings.Contains(s, want) {
			t.Errorf("缺 %s: %s", want, s)
		}
	}
	if strings.Index(s, `"role":"tool"`) > strings.Index(s, `"又一条"`) {
		t.Error("tool 消息应在用户文字前面")
	}
}
