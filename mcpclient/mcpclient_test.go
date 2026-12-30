package mcpclient

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

type echoIn struct {
	Text string `json:"text"`
}

func testServer(t *testing.T) *httptest.Server {
	srv := mcp.NewServer(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	mcp.AddTool(srv, &mcp.Tool{Name: "echo", Description: "原样返回", Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(ctx context.Context, req *mcp.CallToolRequest, in echoIn) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "echo:" + in.Text}}}, nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "fail"},
		func(ctx context.Context, req *mcp.CallToolRequest, in struct{}) (*mcp.CallToolResult, any, error) {
			return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: "坏了"}}}, nil, nil
		})
	mcp.AddTool(srv, &mcp.Tool{Name: "hidden"},
		func(ctx context.Context, req *mcp.CallToolRequest, in struct{}) (*mcp.CallToolResult, any, error) {
			return nil, nil, nil
		})
	h := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, nil)
	hs := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer t" {
			http.Error(w, "no", http.StatusUnauthorized)
			return
		}
		h.ServeHTTP(w, r)
	}))
	t.Cleanup(hs.Close)
	return hs
}

func TestHTTPServer(t *testing.T) {
	hs := testServer(t)
	s, err := New(Config{Name: "my.box", URL: hs.URL, Headers: map[string]string{"Authorization": "Bearer t"}, Allow: []string{"echo", "fail"}})
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	ts, err := s.Tools(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(ts) != 2 {
		t.Fatalf("应只有 2 个工具，得到 %d", len(ts))
	}
	byName := map[string]int{}
	for i, tl := range ts {
		byName[tl.Spec().Name] = i
	}
	echo := ts[byName["my_box__echo"]]
	if !echo.Replayable() || echo.Spec().Description != "原样返回" {
		t.Fatalf("%+v", echo.Spec())
	}
	if p, _ := echo.Spec().InputSchema["properties"].(map[string]any); p["text"] == nil {
		t.Fatalf("schema: %v", echo.Spec().InputSchema)
	}
	out, err := echo.Run(ctx, json.RawMessage(`{"text":"你好"}`))
	if err != nil || out != "echo:你好" {
		t.Fatal(out, err)
	}
	fail := ts[byName["my_box__fail"]]
	if fail.Replayable() {
		t.Fatal("没标只读的不能重跑")
	}
	if _, err := fail.Run(ctx, nil); err == nil || !strings.Contains(err.Error(), "坏了") {
		t.Fatal(err)
	}

	// 断开后下次调用自动重连
	s.Close()
	if out, err := echo.Run(ctx, json.RawMessage(`{"text":"再来"}`)); err != nil || out != "echo:再来" {
		t.Fatal(out, err)
	}
}

func TestConfigErrors(t *testing.T) {
	if _, err := New(Config{Name: "x"}); err == nil {
		t.Fatal("command 和 url 都没填应该报错")
	}
	if n := ToolName("a.b", strings.Repeat("x", 100)); len(n) != 64 || !strings.HasPrefix(n, "a_b__") {
		t.Fatal(n)
	}
}
