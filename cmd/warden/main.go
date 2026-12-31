// warden 是一个 bot：连上 Ford，收消息，调模型和工具，回消息。
//
//	warden -config bot.yaml
//
// 不写配置文件也能跑，所有设置都有命令行参数；两者都给时命令行优先。
package main

import (
	"context"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/Rivermooter/Warden/config"
	"github.com/Rivermooter/Warden/store"
)

func main() {
	var (
		cfgPath  = flag.String("config", "", "配置文件（YAML）")
		fordURL  = flag.String("ford", "", "Ford 的 WebSocket 地址，默认 ws://127.0.0.1:8765/v1/ws")
		token    = flag.String("token", "", "连 Ford 用的 token，默认读 WARDEN_TOKEN")
		dbPath   = flag.String("db", "", "SQLite 数据库文件，默认 warden.db")
		workdir  = flag.String("workdir", "", "本地沙箱目录，默认 ./workdir（只用于开发，不做隔离）")
		provName = flag.String("provider", "", "模型服务："+strings.Join(config.PresetNames(), "、"))
		model    = flag.String("model", "", "模型名")
		baseURL  = flag.String("base-url", "", "接口地址，覆盖预设")
		keyEnv   = flag.String("api-key-env", "", "从哪个环境变量读密钥，覆盖预设")
		effort   = flag.String("effort", "", "思考力度")
		system   = flag.String("system", "", "系统提示词文件")
		trigger  = flag.String("trigger", "", "什么时候开口：mention（私聊和 @ 时，默认）或 all（每条都回）")
		list     = flag.Bool("list-providers", false, "列出内置的模型服务预设")
		usage    = flag.Bool("usage", false, "只读查看每日用量（UTC），不启动 bot")
		days     = flag.Int("usage-days", 7, "用量统计天数，含今天")
		verbose  = flag.Bool("v", false, "输出调试日志")
	)
	flag.Parse()

	if *list {
		for _, n := range config.PresetNames() {
			p := config.Presets[n]
			fmt.Printf("%-22s %-17s %-50s %s\n", n, p.Protocol, p.BaseURL, p.Note)
		}
		return
	}

	level := slog.LevelInfo
	if *verbose {
		level = slog.LevelDebug
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))

	cfg := &config.Bot{}
	if *cfgPath != "" {
		var err error
		if cfg, err = config.Load(*cfgPath); err != nil {
			log.Error("读配置失败", "err", err)
			os.Exit(1)
		}
	}
	set := func(dst *string, v string) {
		if v != "" {
			*dst = v
		}
	}
	set(&cfg.Ford.URL, *fordURL)
	set(&cfg.DB, *dbPath)
	set(&cfg.Sandbox.Workdir, *workdir)
	set(&cfg.Model.Provider, *provName)
	set(&cfg.Model.Model, *model)
	set(&cfg.Model.BaseURL, *baseURL)
	set(&cfg.Model.APIKeyEnv, *keyEnv)
	set(&cfg.Model.Effort, *effort)
	set(&cfg.Trigger, *trigger)
	if *system != "" {
		cfg.System, cfg.SystemFile = "", *system
	}
	cfg.Defaults()
	if *usage {
		if err := store.UsageReport(cfg.Path(cfg.DB), *days, os.Stdout); err != nil {
			log.Error("读取用量失败", "err", err)
			os.Exit(1)
		}
		return
	}
	tok := *token
	if tok == "" {
		tok = os.Getenv(cfg.Ford.TokenEnv)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := run(ctx, log, cfg, tok); err != nil && err != context.Canceled {
		log.Error("退出", "err", err)
		os.Exit(1)
	}
}
