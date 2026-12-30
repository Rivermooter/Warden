package main

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/Rivermooter/Warden/agent"
	"github.com/Rivermooter/Warden/config"
	"github.com/Rivermooter/Warden/ford"
	"github.com/Rivermooter/Warden/sandbox"
	"github.com/Rivermooter/Warden/store"
	"github.com/Rivermooter/Warden/tools"
)

const defaultSystem = `你是一个聊天机器人，住在一个聊天平台里。
用户的消息会写成“[时间] 名字（编号）：内容”，附件另起一行列出。
你有一个沙箱，可以用 run_code 执行代码，用 read_file 和 write_file 读写文件。
回复用平常说话的语气，简短直接，用户用什么语言就用什么语言回。`

func run(ctx context.Context, log *slog.Logger, cfg *config.Bot, token string) error {
	sys, err := cfg.SystemPrompt()
	if err != nil {
		return err
	}
	if sys == "" {
		sys = defaultSystem
	}
	prov, err := cfg.Model.Build()
	if err != nil {
		return err
	}
	trig := ford.DefaultTrigger
	switch cfg.Trigger {
	case "mention":
	case "all":
		trig = ford.AllTrigger
	default:
		return fmt.Errorf("不认识的 trigger %q", cfg.Trigger)
	}

	st, err := store.Open(cfg.Path(cfg.DB))
	if err != nil {
		return err
	}
	defer st.Close()

	var sb sandbox.Sandbox
	switch cfg.Sandbox.Kind {
	case "local":
		local, err := sandbox.NewLocal(cfg.Path(cfg.Sandbox.Workdir))
		if err != nil {
			return err
		}
		sb = local
	default:
		return fmt.Errorf("不认识的沙箱 %q", cfg.Sandbox.Kind)
	}

	client := &ford.Client{URL: cfg.Ford.URL, Token: token, Store: st, Trigger: trig, Logger: log}
	ag := &agent.Agent{
		Store: st, Provider: prov, Tools: tools.NewRegistry(tools.Builtins(sb)...),
		System: sys, Outbox: client, Logger: log, MaxSteps: cfg.MaxSteps,
	}
	client.OnMessage = ag.Notify

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	errc := make(chan error, 2)
	go func() { errc <- ag.Run(ctx) }()
	go func() { errc <- client.Run(ctx) }()
	log.Info("warden 已启动", "bot", cfg.Name, "provider", prov.Name(), "db", cfg.DB, "sandbox", cfg.Sandbox.Kind)
	err = <-errc
	cancel()
	<-errc
	return err
}
