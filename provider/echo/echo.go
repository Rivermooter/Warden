// Package echo 是一个不调模型的 Provider：把最后一句用户的话原样回过去。
// 没有 API 密钥时用它把 Ford、信箱、落盘、发件箱整条链路跑通。
package echo

import (
	"context"

	"github.com/Rivermooter/Warden/provider"
)

type Provider struct{}

func New() Provider { return Provider{} }

func (Provider) Name() string { return "echo" }

func (Provider) Complete(_ context.Context, req provider.Request) (provider.Response, error) {
	text := ""
	for i := len(req.Turns) - 1; i >= 0; i-- {
		if t := req.Turns[i]; t.Role == provider.RoleUser && t.Text != "" {
			text = t.Text
			break
		}
	}
	return provider.Response{
		Turn: provider.Turn{Role: provider.RoleAssistant, Text: "收到：" + text},
		Stop: provider.StopEnd,
	}, nil
}
