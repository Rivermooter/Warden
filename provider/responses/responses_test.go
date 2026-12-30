package responses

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

const stream = `event: response.created
data: {"type":"response.created","response":{"status":"in_progress","output":[]}}

event: response.output_text.delta
data: {"type":"response.output_text.delta","delta":"我看看"}

event: response.completed
data: {"type":"response.completed","response":{"status":"completed","output":[{"type":"reasoning","id":"rs_1","encrypted_content":"ENC","summary":[]},{"type":"message","id":"msg_1","role":"assistant","content":[{"type":"output_text","text":"我看看"}]},{"type":"function_call","id":"fc_1","call_id":"call_1","name":"read_file","arguments":"{\"path\":\"a\"}"}],"usage":{"input_tokens":11,"output_tokens":7}}}

`

func TestStreamAndReplay(t *testing.T) {
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var m map[string]any
		json.NewDecoder(r.Body).Decode(&m)
		bodies = append(bodies, m)
		io.WriteString(w, stream)
	}))
	defer srv.Close()
	p, _ := New(Config{BaseURL: srv.URL, APIKey: "k", Model: "gpt-x", ReasoningEffort: "medium"})
	req := provider.Request{System: "sys", Tools: []provider.ToolSpec{{Name: "read_file"}},
		Turns: []provider.Turn{{Role: provider.RoleUser, Text: "读 a"}}}
	resp, err := p.Complete(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if resp.Stop != provider.StopToolUse || resp.Turn.Text != "我看看" || resp.Turn.ToolCalls[0].ID != "call_1" || resp.Usage.OutputTokens != 7 {
		t.Fatalf("%+v", resp)
	}
	b := bodies[0]
	if b["store"] != false || b["instructions"] != "sys" || b["stream"] != true {
		t.Fatalf("%v", b)
	}
	if inc, _ := json.Marshal(b["include"]); !strings.Contains(string(inc), "encrypted_content") {
		t.Fatalf("缺 include: %v", b)
	}

	turns := append(req.Turns, resp.Turn, provider.Turn{Role: provider.RoleUser,
		ToolResults: []provider.ToolResult{{CallID: "call_1", Content: "内容"}}})
	in, _ := p.toInput(provider.Request{Turns: turns})
	s, _ := json.Marshal(in)
	for _, want := range []string{`"encrypted_content":"ENC"`, `"call_id":"call_1","output":"内容","type":"function_call_output"`, `"input_text"`} {
		if !strings.Contains(string(s), want) {
			t.Errorf("缺 %s: %s", want, s)
		}
	}
}

func TestIncomplete(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[]}`)
	}))
	defer srv.Close()
	p, _ := New(Config{BaseURL: srv.URL, Model: "m", NoStream: true})
	resp, err := p.Complete(context.Background(), provider.Request{Turns: []provider.Turn{{Role: provider.RoleUser, Text: "x"}}})
	if err != nil || resp.Stop != provider.StopMaxTokens {
		t.Fatalf("%v %+v", err, resp)
	}
}

func TestForeignTurn(t *testing.T) {
	p, _ := New(Config{Model: "m"})
	in, _ := p.toInput(provider.Request{Turns: []provider.Turn{
		{Role: provider.RoleUser, Text: "a"},
		{Role: provider.RoleAssistant, Text: "好", RawProvider: "other", Raw: json.RawMessage(`[]`),
			ToolCalls: []provider.ToolCall{{ID: "c", Name: "f"}}},
	}})
	s, _ := json.Marshal(in)
	if !strings.Contains(string(s), `"text":"好","type":"output_text"`) || !strings.Contains(string(s), `"arguments":"{}"`) {
		t.Fatal(string(s))
	}
}
