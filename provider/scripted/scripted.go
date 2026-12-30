// Package scripted 是按脚本回答的 Provider，给测试用。
package scripted

import (
	"context"
	"fmt"
	"sync"

	"github.com/Rivermooter/Warden/provider"
)

// Step 根据这次请求给出回答。
type Step func(req provider.Request) provider.Response

// Provider 依次执行 Steps；用完后返回错误。
type Provider struct {
	mu       sync.Mutex
	Steps    []Step
	Requests []provider.Request
}

func New(steps ...Step) *Provider { return &Provider{Steps: steps} }

func (p *Provider) Name() string { return "scripted" }

func (p *Provider) Complete(_ context.Context, req provider.Request) (provider.Response, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.Requests = append(p.Requests, req)
	n := len(p.Requests) - 1
	if n >= len(p.Steps) {
		return provider.Response{}, fmt.Errorf("scripted: 第 %d 次调用没有脚本", n+1)
	}
	return p.Steps[n](req), nil
}

// Calls 返回已收到的请求次数。
func (p *Provider) Calls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.Requests)
}

// Say 返回一个直接说话的步骤。
func Say(text string) Step {
	return func(provider.Request) provider.Response {
		return provider.Response{Turn: provider.Turn{Role: provider.RoleAssistant, Text: text}, Stop: provider.StopEnd}
	}
}

// Call 返回一个调工具的步骤。
func Call(id, name, input string) Step {
	return func(provider.Request) provider.Response {
		return provider.Response{
			Turn: provider.Turn{Role: provider.RoleAssistant, ToolCalls: []provider.ToolCall{{ID: id, Name: name, Input: []byte(input)}}},
			Stop: provider.StopToolUse,
		}
	}
}
