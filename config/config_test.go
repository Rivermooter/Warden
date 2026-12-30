package config

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Rivermooter/Warden/provider/gemini"
	"github.com/Rivermooter/Warden/provider/openai"
)

func TestLoadAndBuild(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "sys.md"), []byte("你好"), 0o644)
	path := filepath.Join(dir, "bot.yaml")
	os.WriteFile(path, []byte(`
name: helper
system_file: sys.md
model:
  provider: deepseek
  model: deepseek-reasoner
  extra:
    thinking: {type: enabled}
sandbox:
  kind: docker
  container: hold-1
mcp:
  servers:
    - name: fs
      command: [mcp-fs, /data]
`), 0o644)
	c, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	c.Defaults()
	if s, _ := c.SystemPrompt(); s != "你好" || c.DB != "warden.db" || c.Sandbox.Container != "hold-1" || c.MCP.Servers[0].Command[1] != "/data" {
		t.Fatalf("%+v", c)
	}
	if _, err := c.Model.Build(); err == nil {
		t.Fatal("没设 DEEPSEEK_API_KEY 应该报错")
	}
	t.Setenv("DEEPSEEK_API_KEY", "sk")
	p, err := c.Model.Build()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := p.(*openai.Provider); !ok || p.Name() != "openai-chat|https://api.deepseek.com|deepseek-reasoner" {
		t.Fatalf("%T %s", p, p.Name())
	}
}

func TestPresets(t *testing.T) {
	t.Setenv("GEMINI_API_KEY", "g")
	p, err := Model{Provider: "gemini", Model: "gemini-2.5-pro"}.Build()
	if _, ok := p.(*gemini.Provider); err != nil || !ok {
		t.Fatal(err)
	}
	if _, err := (Model{Provider: "openai"}).Build(); err == nil {
		t.Fatal("openai 没填模型名应该报错")
	}
	if _, err := (Model{Provider: "openai-compatible", Model: "x"}).Build(); err == nil {
		t.Fatal("openai-compatible 没填 base_url 应该报错")
	}
	if _, err := (Model{Provider: "ollama", Model: "qwen3"}).Build(); err != nil {
		t.Fatal("ollama 不需要密钥", err)
	}
	p, err = Model{Provider: "anthropic"}.Build()
	if err != nil || p.Name() != "anthropic" {
		t.Fatal(err)
	}
	t.Setenv("DEEPSEEK_API_KEY", "sk")
	p, err = Model{Provider: "deepseek-anthropic"}.Build()
	if err != nil || p.Name() == "anthropic" {
		t.Fatal(err, p)
	}
	if _, err := (Model{Provider: "nope"}).Build(); err == nil {
		t.Fatal("不认识的 provider 应该报错")
	}
}
