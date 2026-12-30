package anthropic

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"github.com/Rivermooter/Warden/provider"
)

const toolUseResp = `{"id":"msg_1","type":"message","role":"assistant","model":"claude-opus-5-6",
 "content":[
  {"type":"thinking","thinking":"","signature":"sig-abc"},
  {"type":"text","text":"我先跑一下"},
  {"type":"tool_use","id":"tu_1","name":"run_code","input":{"language":"bash","code":"echo hi"}}],
 "stop_reason":"tool_use","stop_sequence":null,"usage":{"input_tokens":10,"output_tokens":5}}`

const endResp = `{"id":"msg_2","type":"message","role":"assistant","model":"claude-opus-5-6",
 "content":[{"type":"text","text":"跑完了，输出 hi"}],
 "stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":20,"output_tokens":6}}`

// 第一次回 tool_use，第二次回 end_turn；检查第二次请求把思考块原样带回、工具结果放在前面。
func TestRoundTrip(t *testing.T) {
	var mu sync.Mutex
	var bodies []map[string]any
	var betas []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		var m map[string]any
		json.Unmarshal(b, &m)
		mu.Lock()
		bodies = append(bodies, m)
		betas = append(betas, r.Header.Get("anthropic-beta"))
		n := len(bodies)
		mu.Unlock()
		w.Header().Set("content-type", "application/json")
		if n == 1 {
			io.WriteString(w, toolUseResp)
		} else {
			io.WriteString(w, endResp)
		}
	}))
	defer srv.Close()

	p := New(Config{Options: []option.RequestOption{option.WithBaseURL(srv.URL), option.WithAPIKey("test"), option.WithMaxRetries(0)}})
	tools := []provider.ToolSpec{{Name: "run_code", Description: "跑代码", InputSchema: map[string]any{
		"type": "object", "properties": map[string]any{"code": map[string]any{"type": "string"}}, "required": []string{"code"}}}}
	turns := []provider.Turn{{Role: provider.RoleUser, Text: "跑一下 echo hi"}}

	resp, err := p.Complete(context.Background(), provider.Request{System: "sys", Tools: tools, Turns: turns})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Stop != provider.StopToolUse || len(resp.Turn.ToolCalls) != 1 || resp.Turn.ToolCalls[0].ID != "tu_1" {
		t.Fatalf("第一次响应解析不对: %+v", resp)
	}
	if resp.Turn.Text != "我先跑一下" || resp.Turn.RawProvider != "anthropic" || len(resp.Turn.Raw) == 0 {
		t.Fatalf("Turn 内容不对: %+v", resp.Turn)
	}
	var in map[string]string
	json.Unmarshal(resp.Turn.ToolCalls[0].Input, &in)
	if in["code"] != "echo hi" {
		t.Fatalf("工具输入不对: %s", resp.Turn.ToolCalls[0].Input)
	}

	// 模拟存盘再读回
	raw, _ := json.Marshal(resp.Turn)
	var stored provider.Turn
	json.Unmarshal(raw, &stored)
	turns = append(turns, stored, provider.Turn{Role: provider.RoleUser,
		ToolResults: []provider.ToolResult{{CallID: "tu_1", Content: "hi"}}, Text: "（又来一条消息）"})
	resp, err = p.Complete(context.Background(), provider.Request{System: "sys", Tools: tools, Turns: turns})
	if err != nil {
		t.Fatal(err)
	}
	if resp.Stop != provider.StopEnd || !resp.Turn.Final() || resp.Turn.Text != "跑完了，输出 hi" {
		t.Fatalf("第二次响应不对: %+v", resp)
	}

	first := bodies[0]
	if first["model"] != DefaultModel || first["fallbacks"] != "default" {
		t.Fatalf("模型或回退设置不对: model=%v fallbacks=%v", first["model"], first["fallbacks"])
	}
	if oc, _ := first["output_config"].(map[string]any); oc["effort"] != "medium" {
		t.Fatalf("effort 不对: %v", first["output_config"])
	}
	if _, has := first["thinking"]; has {
		t.Fatal("不应发 thinking 参数，让模型默认自适应思考")
	}
	if !strings.Contains(betas[0], "server-side-fallback") {
		t.Fatalf("缺少回退的 beta 头: %q", betas[0])
	}

	msgs := bodies[1]["messages"].([]any)
	if len(msgs) != 3 {
		t.Fatalf("第二次请求应有 3 条消息，实际 %d", len(msgs))
	}
	asst := msgs[1].(map[string]any)["content"].([]any)
	if b := asst[0].(map[string]any); b["type"] != "thinking" || b["signature"] != "sig-abc" {
		t.Fatalf("思考块没有原样带回: %v", b)
	}
	user := msgs[2].(map[string]any)["content"].([]any)
	if b := user[0].(map[string]any); b["type"] != "tool_result" || b["tool_use_id"] != "tu_1" {
		t.Fatalf("工具结果应排在最前: %v", user)
	}
	if b := user[len(user)-1].(map[string]any); b["type"] != "text" {
		t.Fatalf("文字应排在工具结果后面: %v", user)
	}
}

// 不是这个 Provider 产生的助手步骤，按文字和工具调用重建。
func TestForeignAssistantTurn(t *testing.T) {
	p := New(Config{Options: []option.RequestOption{option.WithAPIKey("test")}})
	params, err := p.buildParams(provider.Request{Turns: []provider.Turn{
		{Role: provider.RoleUser, Text: "a"},
		{Role: provider.RoleAssistant, Text: "b", ToolCalls: []provider.ToolCall{{ID: "x", Name: "read_file", Input: json.RawMessage(`{"path":"p"}`)}}},
		{Role: provider.RoleUser, ToolResults: []provider.ToolResult{{CallID: "x", Content: "c", IsError: true}}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(params)
	s := string(b)
	for _, want := range []string{`"tool_use"`, `"id":"x"`, `"tool_result"`, `"is_error":true`} {
		if !strings.Contains(s, want) {
			t.Errorf("请求里缺 %s: %s", want, s)
		}
	}
}
