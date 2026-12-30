// Package mcpclient 把 MCP 服务的工具接成 Warden 的工具。
//
// 每个服务一个连接，本地进程走 stdio，远程走 Streamable HTTP。连接断了，
// 下次调用时自动重连；断开那一刻正在跑的调用按出错处理，不会自动重跑，
// 因为它可能已经产生了副作用。
//
// 交给模型的工具名是“服务名__工具名”，避免不同服务的工具重名。
package mcpclient

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/Rivermooter/Warden/provider"
	"github.com/Rivermooter/Warden/tools"
)

// Config 是一个 MCP 服务的连接方式。Command 和 URL 二选一。
type Config struct {
	Name    string
	Command []string
	Env     map[string]string
	URL     string
	Headers map[string]string
	// Allow 只开放这几个工具；空表示全开。
	Allow []string
	// Timeout 是单次调用的上限，默认 10 分钟。
	Timeout time.Duration
}

// Server 是一个 MCP 服务的连接。
type Server struct {
	cfg    Config
	client *mcp.Client

	mu      sync.Mutex
	session *mcp.ClientSession
}

// MaxOutput 是交给模型的工具结果的上限。
const MaxOutput = 32 << 10

// New 新建一个连接，先不连。
func New(cfg Config) (*Server, error) {
	if cfg.Name == "" {
		return nil, fmt.Errorf("mcp: 服务没有名字")
	}
	if (len(cfg.Command) == 0) == (cfg.URL == "") {
		return nil, fmt.Errorf("mcp %s: command 和 url 要填且只填一个", cfg.Name)
	}
	if cfg.Timeout == 0 {
		cfg.Timeout = 10 * time.Minute
	}
	return &Server{cfg: cfg, client: mcp.NewClient(&mcp.Implementation{Name: "warden", Version: "0.1"}, nil)}, nil
}

// Name 返回服务名。
func (s *Server) Name() string { return s.cfg.Name }

func (s *Server) transport() mcp.Transport {
	if s.cfg.URL != "" {
		hc := &http.Client{Transport: headerTransport{headers: s.cfg.Headers, base: http.DefaultTransport}}
		return &mcp.StreamableClientTransport{Endpoint: s.cfg.URL, HTTPClient: hc}
	}
	cmd := exec.Command(s.cfg.Command[0], s.cfg.Command[1:]...)
	cmd.Env = os.Environ()
	for k, v := range s.cfg.Env {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	cmd.Stderr = os.Stderr
	return &mcp.CommandTransport{Command: cmd}
}

// conn 返回当前连接，没有就连上。
func (s *Server) conn(ctx context.Context) (*mcp.ClientSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.session != nil {
		return s.session, nil
	}
	cs, err := s.client.Connect(ctx, s.transport(), nil)
	if err != nil {
		return nil, fmt.Errorf("mcp %s: 连不上: %w", s.cfg.Name, err)
	}
	s.session = cs
	go func() { // 连接断了就清掉，下次调用重连
		cs.Wait()
		s.mu.Lock()
		if s.session == cs {
			s.session = nil
		}
		s.mu.Unlock()
	}()
	return cs, nil
}

// Close 断开连接。
func (s *Server) Close() error {
	s.mu.Lock()
	cs := s.session
	s.session = nil
	s.mu.Unlock()
	if cs != nil {
		return cs.Close()
	}
	return nil
}

// Tools 连上服务，列出它的工具，包成 Warden 的工具。
func (s *Server) Tools(ctx context.Context) ([]tools.Tool, error) {
	cs, err := s.conn(ctx)
	if err != nil {
		return nil, err
	}
	allow := map[string]bool{}
	for _, n := range s.cfg.Allow {
		allow[n] = true
	}
	var out []tools.Tool
	for t, err := range cs.Tools(ctx, nil) {
		if err != nil {
			return nil, fmt.Errorf("mcp %s: 列工具失败: %w", s.cfg.Name, err)
		}
		if len(allow) > 0 && !allow[t.Name] {
			continue
		}
		out = append(out, &Tool{server: s, tool: t, name: ToolName(s.cfg.Name, t.Name)})
	}
	return out, nil
}

// Call 直接调服务上的一个工具（沙箱适配器用）。返回文字结果和服务说的是否出错。
func (s *Server) Call(ctx context.Context, name string, args any) (string, bool, error) {
	cs, err := s.conn(ctx)
	if err != nil {
		return "", false, err
	}
	ctx, cancel := context.WithTimeout(ctx, s.cfg.Timeout)
	defer cancel()
	res, err := cs.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return "", false, fmt.Errorf("mcp %s: 调 %s 失败: %w", s.cfg.Name, name, err)
	}
	return ResultText(res), res.IsError, nil
}

// Tool 是 MCP 服务上的一个工具。
type Tool struct {
	server *Server
	tool   *mcp.Tool
	name   string
}

// Spec 返回给模型看的说明。
func (t *Tool) Spec() provider.ToolSpec {
	schema := map[string]any{}
	if t.tool.InputSchema != nil {
		b, _ := json.Marshal(t.tool.InputSchema)
		json.Unmarshal(b, &schema)
	}
	desc := t.tool.Description
	if desc == "" {
		desc = t.tool.Title
	}
	return provider.ToolSpec{Name: t.name, Description: desc, InputSchema: schema}
}

// Replayable：服务标了只读或幂等的可以重跑，其余不行。
func (t *Tool) Replayable() bool {
	a := t.tool.Annotations
	return a != nil && (a.ReadOnlyHint || a.IdempotentHint)
}

// Run 调工具。
func (t *Tool) Run(ctx context.Context, input json.RawMessage) (string, error) {
	if len(input) == 0 {
		input = json.RawMessage("{}")
	}
	text, isErr, err := t.server.Call(ctx, t.tool.Name, input)
	if err != nil {
		return "", err
	}
	text = tools.Truncate(text, MaxOutput)
	if isErr {
		return "", fmt.Errorf("%s", text)
	}
	return text, nil
}

var badName = regexp.MustCompile(`[^a-zA-Z0-9_-]`)

// ToolName 是交给模型的工具名：只含字母、数字、下划线、连字符，最长 64。
func ToolName(server, tool string) string {
	n := badName.ReplaceAllString(server, "_") + "__" + badName.ReplaceAllString(tool, "_")
	if len(n) > 64 {
		n = n[:64]
	}
	return n
}

// ResultText 把工具结果转成文字。图片、音频只写一行说明，资源写链接。
func ResultText(res *mcp.CallToolResult) string {
	var parts []string
	for _, c := range res.Content {
		switch v := c.(type) {
		case *mcp.TextContent:
			parts = append(parts, v.Text)
		case *mcp.ImageContent:
			parts = append(parts, fmt.Sprintf("[图片 %s，%d 字节]", v.MIMEType, len(v.Data)))
		case *mcp.AudioContent:
			parts = append(parts, fmt.Sprintf("[音频 %s，%d 字节]", v.MIMEType, len(v.Data)))
		case *mcp.ResourceLink:
			parts = append(parts, fmt.Sprintf("[资源 %s %s]", v.Name, v.URI))
		case *mcp.EmbeddedResource:
			if r := v.Resource; r != nil {
				if r.Text != "" {
					parts = append(parts, r.Text)
				} else {
					parts = append(parts, fmt.Sprintf("[资源 %s，%d 字节]", r.URI, len(r.Blob)))
				}
			}
		default:
			b, _ := json.Marshal(c)
			parts = append(parts, string(b))
		}
	}
	if len(parts) == 0 && res.StructuredContent != nil {
		b, _ := json.Marshal(res.StructuredContent)
		parts = append(parts, string(b))
	}
	return strings.Join(parts, "\n")
}

// headerTransport 给每个请求加上固定的请求头（比如鉴权）。
type headerTransport struct {
	headers map[string]string
	base    http.RoundTripper
}

func (h headerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if len(h.headers) == 0 {
		return h.base.RoundTrip(r)
	}
	r = r.Clone(r.Context())
	for k, v := range h.headers {
		r.Header.Set(k, v)
	}
	return h.base.RoundTrip(r)
}
