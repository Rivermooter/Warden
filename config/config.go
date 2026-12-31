// Package config 读 bot 的配置文件（YAML）。
//
// 一个 Warden 进程就是一个 bot，一个配置文件。命令行参数可以覆盖其中几项。
package config

import (
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"

	"github.com/Rivermooter/Warden/scheduler"
	"github.com/Rivermooter/Warden/trigger"
)

// Bot 是一个 bot 的全部配置。
type Bot struct {
	Name string `yaml:"name"`
	Ford struct {
		URL      string `yaml:"url"`
		TokenEnv string `yaml:"token_env"` // 默认 WARDEN_TOKEN
	} `yaml:"ford"`
	DB        string           `yaml:"db"`
	Trigger   string           `yaml:"trigger"` // mention（默认）或 all
	Rules     trigger.Rules    `yaml:"rules"`
	Buffer    trigger.Buffer   `yaml:"buffer"`
	Context   Context          `yaml:"context"`
	Scheduler scheduler.Config `yaml:"scheduler"`
	// System 直接写提示词；SystemFile 从文件读（相对配置文件所在目录）。都不填用内置的。
	System     string  `yaml:"system"`
	SystemFile string  `yaml:"system_file"`
	Model      Model   `yaml:"model"`
	Sandbox    Sandbox `yaml:"sandbox"`
	MCP        struct {
		Servers []MCPServer `yaml:"servers"`
	} `yaml:"mcp"`
	Skills struct {
		Dirs []string `yaml:"dirs"`
	} `yaml:"skills"`
	Memory struct {
		Enabled     bool  `yaml:"enabled"`
		AllowGlobal *bool `yaml:"allow_global"`
	} `yaml:"memory"`
	History struct {
		Enabled bool `yaml:"enabled"`
	} `yaml:"history"`
	MaxSteps int `yaml:"max_steps"`

	dir string // 配置文件所在目录
}

// Sandbox 是代码在哪儿跑。
type Sandbox struct {
	// Kind：none（禁用）、local（默认，只用于开发，不隔离）、docker、mcp（instabox 是它的别名）。
	Kind    string `yaml:"kind"`
	Workdir string `yaml:"workdir"` // local：本机目录；docker、mcp：容器或机器里的工作目录
	Timeout int    `yaml:"timeout"` // 命令默认超时（秒）
	// Notes 是沙箱里的环境说明文件，启动时读进系统提示词。docker、mcp 默认读
	// /etc/hold/AGENTS.md（Hold 装机脚本写的），local 默认不读；填 none 关掉。
	Notes string `yaml:"notes"`
	// docker
	Container string   `yaml:"container"` // 容器名
	Image     string   `yaml:"image"`     // 容器不存在时用这个镜像建
	RunArgs   []string `yaml:"run_args"`  // 建容器时额外的 docker run 参数
	Binary    string   `yaml:"binary"`    // docker 或 podman
	// mcp：用某个 MCP 服务的工具当沙箱，比如 Instabox。这个服务的工具不会再交给模型。
	Server    string            `yaml:"server"`    // mcp.servers 里的名字
	Tools     map[string]string `yaml:"tools"`     // exec、read_file、write_file 改名时填
	Arguments map[string]any    `yaml:"arguments"` // 每次调用都带上的参数，比如 machine
}

// MCPServer 是一个 MCP 服务。Command 和 URL 二选一。
type MCPServer struct {
	Name    string            `yaml:"name"`
	Command []string          `yaml:"command"` // 本地进程，走 stdio
	Env     map[string]string `yaml:"env"`
	URL     string            `yaml:"url"` // 远程，走 Streamable HTTP
	// HeadersEnv 把环境变量的值放进请求头，比如 {Authorization: INSTABOX_AUTH}。
	HeadersEnv map[string]string `yaml:"headers_env"`
	// Tools 只开放这几个工具；不填全开。
	Tools []string `yaml:"tools"`
}

// Load 读配置文件。
func Load(path string) (*Bot, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var c Bot
	var doc yaml.Node
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if len(doc.Content) > 0 && doc.Content[0].Kind == yaml.MappingNode {
		fields := doc.Content[0].Content
		for i := 0; i < len(fields); i += 2 {
			if fields[i].Value == "trigger" && fields[i+1].Kind == yaml.MappingNode {
				fields[i].Value = "rules"
				c.Trigger = "rules"
			}
		}
	}
	if len(doc.Content) > 0 {
		if err := doc.Decode(&c); err != nil {
			return nil, err
		}
	}
	c.dir = filepath.Dir(path)
	return &c, nil
}

// Path 把相对路径解释成相对配置文件所在目录。
func (c *Bot) Path(p string) string {
	if p == "" || filepath.IsAbs(p) || c.dir == "" {
		return p
	}
	return filepath.Join(c.dir, p)
}

// Defaults 补上没填的默认值。
func (c *Bot) Defaults() {
	if c.Ford.URL == "" {
		c.Ford.URL = "ws://127.0.0.1:8765/v1/ws"
	}
	if c.Ford.TokenEnv == "" {
		c.Ford.TokenEnv = "WARDEN_TOKEN"
	}
	if c.DB == "" {
		c.DB = "warden.db"
	}
	if c.Trigger == "" {
		c.Trigger = "mention"
	}
	if c.Sandbox.Kind == "" {
		c.Sandbox.Kind = "local"
	}
	if c.Sandbox.Workdir == "" && c.Sandbox.Kind == "local" {
		c.Sandbox.Workdir = "./workdir"
	}
}

// SystemPrompt 返回系统提示词；没配置时返回空。
func (c *Bot) SystemPrompt() (string, error) {
	if c.System != "" {
		return c.System, nil
	}
	if c.SystemFile != "" {
		b, err := os.ReadFile(c.Path(c.SystemFile))
		return string(b), err
	}
	return "", nil
}
