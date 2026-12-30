// warden 是一个 bot：连上 Ford，收消息，调模型和工具，回消息。
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/Rivermooter/Warden/agent"
	"github.com/Rivermooter/Warden/ford"
	"github.com/Rivermooter/Warden/provider"
	"github.com/Rivermooter/Warden/provider/anthropic"
	"github.com/Rivermooter/Warden/provider/echo"
	"github.com/Rivermooter/Warden/sandbox"
	"github.com/Rivermooter/Warden/store"
	"github.com/Rivermooter/Warden/tools"
)

const defaultSystem = `你是一个聊天机器人，住在一个聊天平台里。
用户的消息会写成“[时间] 名字（编号）：内容”，附件另起一行列出。
你有一个沙箱，可以用 run_code 执行代码，用 read_file 和 write_file 读写文件。
回复用平常说话的语气，简短直接，用户用什么语言就用什么语言回。`

func main() {
	var (
		fordURL  = flag.String("ford", "ws://127.0.0.1:8765/v1/ws", "Ford 的 WebSocket 地址")
		token    = flag.String("token", os.Getenv("WARDEN_TOKEN"), "连 Ford 用的 token，默认读 WARDEN_TOKEN")
		dbPath   = flag.String("db", "warden.db", "SQLite 数据库文件")
		workdir  = flag.String("workdir", "./workdir", "本地沙箱目录（只用于开发，不做隔离）")
		provName = flag.String("provider", "anthropic", "模型：anthropic 或 echo")
		model    = flag.String("model", anthropic.DefaultModel, "模型名")
		effort   = flag.String("effort", "medium", "思考力度：low medium high xhigh max")
		system   = flag.String("system", "", "系统提示词文件，不填用内置的")
		trigger  = flag.String("trigger", "mention", "什么时候开口：mention（私聊和 @ 时）或 all（每条都回）")
		verbose  = flag.Bool("v", false, "输出调试日志")
	)
	flag.Parse()

	level := slog.LevelInfo
	if *verbose {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	if err := run(log, *fordURL, *token, *dbPath, *workdir, *provName, *model, *effort, *system, *trigger); err != nil && err != context.Canceled {
		log.Error("退出", "err", err)
		os.Exit(1)
	}
}

func run(log *slog.Logger, fordURL, token, dbPath, workdir, provName, model, effort, systemFile, trigger string) error {
	sys := defaultSystem
	if systemFile != "" {
		b, err := os.ReadFile(systemFile)
		if err != nil {
			return err
		}
		sys = string(b)
	}
	var prov provider.Provider
	switch provName {
	case "anthropic":
		prov = anthropic.New(anthropic.Config{Model: model, Effort: effort})
	case "echo":
		prov = echo.New()
	default:
		return fmt.Errorf("不认识的 provider %q", provName)
	}
	trig := ford.DefaultTrigger
	switch trigger {
	case "mention":
	case "all":
		trig = ford.AllTrigger
	default:
		return fmt.Errorf("不认识的 trigger %q", trigger)
	}

	st, err := store.Open(dbPath)
	if err != nil {
		return err
	}
	defer st.Close()
	sb, err := sandbox.NewLocal(workdir)
	if err != nil {
		return err
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	client := &ford.Client{URL: fordURL, Token: token, Store: st, Trigger: trig, Logger: log}
	ag := &agent.Agent{
		Store: st, Provider: prov, Tools: tools.NewRegistry(tools.Builtins(sb)...),
		System: sys, Outbox: client, Logger: log,
	}
	client.OnMessage = ag.Notify

	errc := make(chan error, 2)
	go func() { errc <- ag.Run(ctx) }()
	go func() { errc <- client.Run(ctx) }()
	log.Info("warden 已启动", "provider", prov.Name(), "db", dbPath, "sandbox", sb.Root)
	err = <-errc
	stop()
	<-errc
	return err
}
