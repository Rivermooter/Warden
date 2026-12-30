package gemini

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

const stream = `data: {"candidates":[{"content":{"role":"model","parts":[{"text":"先","thought":true}]}}]}

data: {"candidates":[{"content":{"role":"model","parts":[{"text":"想想","thought":true,"thoughtSignature":"SIG1"}]}}]}

data: {"candidates":[{"content":{"role":"model","parts":[{"text":"好的，"}]}}]}

data: {"candidates":[{"content":{"role":"model","parts":[{"text":"我读一下"},{"functionCall":{"name":"read_file","args":{"path":"a"}},"thoughtSignature":"SIG2"}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":20,"candidatesTokenCount":5,"thoughtsTokenCount":3}}

`

func TestStreamAndReplay(t *testing.T) {
	var gotURL string
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotURL = r.URL.String()
		if r.Header.Get("x-goog-api-key") != "gk" {
			t.Error("密钥没发")
		}
		json.NewDecoder(r.Body).Decode(&body)
		io.WriteString(w, stream)
	}))
	defer srv.Close()
	p, _ := New(Config{BaseURL: srv.URL, APIKey: "gk", Model: "models/gemini-3-pro", ThinkingLevel: "high"})
	req := provider.Request{System: "sys", Tools: []provider.ToolSpec{{Name: "read_file", InputSchema: map[string]any{"type": "object"}}},
		Turns: []provider.Turn{{Role: provider.RoleUser, Text: "读 a"}}}
	resp, err := p.Complete(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if gotURL != "/models/gemini-3-pro:streamGenerateContent?alt=sse" {
		t.Fatal(gotURL)
	}
	if resp.Stop != provider.StopToolUse || resp.Turn.Text != "好的，我读一下" || resp.Usage.OutputTokens != 8 {
		t.Fatalf("%+v", resp)
	}
	call := resp.Turn.ToolCalls[0]
	if !strings.HasPrefix(call.ID, localIDPrefix) || string(call.Input) != `{"path":"a"}` {
		t.Fatalf("%+v", call)
	}
	raw := string(resp.Turn.Raw)
	if !strings.Contains(raw, `"text":"先想想"`) || !strings.Contains(raw, `"thoughtSignature":"SIG1"`) || !strings.Contains(raw, `"thoughtSignature":"SIG2"`) {
		t.Fatalf("签名或合并不对: %s", raw)
	}
	b, _ := json.Marshal(body)
	if !strings.Contains(string(b), `"thinkingLevel":"high"`) || !strings.Contains(string(b), `parametersJsonSchema`) {
		t.Fatalf("%s", b)
	}

	turns := append(req.Turns, resp.Turn, provider.Turn{Role: provider.RoleUser,
		ToolResults: []provider.ToolResult{{CallID: call.ID, Content: "内容"}}})
	cs, _ := p.toContents(provider.Request{Turns: turns})
	s, _ := json.Marshal(cs)
	if len(cs) != 3 || cs[1].Role != "model" || !strings.Contains(string(s), `"functionResponse":{"name":"read_file","response":{"output":"内容"}}`) {
		t.Fatalf("%s", s)
	}
	if !strings.Contains(string(s), "SIG2") {
		t.Fatal("签名没带回去")
	}
}

func TestBlockedAndForeign(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"promptFeedback":{"blockReason":"SAFETY"}}`)
	}))
	defer srv.Close()
	p, _ := New(Config{BaseURL: srv.URL, Model: "g", NoStream: true})
	resp, err := p.Complete(context.Background(), provider.Request{Turns: []provider.Turn{
		{Role: provider.RoleUser, Text: "x"},
		{Role: provider.RoleAssistant, RawProvider: "anthropic", ToolCalls: []provider.ToolCall{{ID: "toolu_1", Name: "f", Input: json.RawMessage(`{"a":1}`)}}},
		{Role: provider.RoleUser, ToolResults: []provider.ToolResult{{CallID: "toolu_1", Content: "bad", IsError: true}}, Text: "嗯"},
	}})
	if err != nil || resp.Stop != provider.StopRefusal {
		t.Fatalf("%v %+v", err, resp)
	}
	cs, _ := p.toContents(provider.Request{Turns: []provider.Turn{
		{Role: provider.RoleAssistant, ToolCalls: []provider.ToolCall{{ID: "toolu_1", Name: "f"}}},
		{Role: provider.RoleUser, ToolResults: []provider.ToolResult{{CallID: "toolu_1", Content: "bad", IsError: true}}},
	}})
	s, _ := json.Marshal(cs)
	if !strings.Contains(string(s), `"functionResponse":{"id":"toolu_1","name":"f","response":{"error":"bad"}}`) {
		t.Fatal(string(s))
	}
}
