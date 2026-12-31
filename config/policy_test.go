package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestPolicies(t *testing.T) {
	path := filepath.Join(t.TempDir(), "bot.yaml")
	for _, trigger := range []string{"mention", "all", "{private: true, prefixes: [/test]}"} {
		if err := os.WriteFile(path, []byte(`trigger: `+trigger+`
buffer: {enabled: true, debounce: 200ms}
context:
  enabled: true
  max_tokens: 12000
  summary_model: {provider: echo}
  idle: 30m
scheduler:
  jobs:
    - name: once
      action: compact
      at: "2030-01-01T00:00:00Z"
`), 0600); err != nil {
			t.Fatal(err)
		}
		c, err := Load(path)
		if err != nil {
			t.Fatal(err)
		}
		c.Defaults()
		if trigger[0] == '{' {
			if c.Trigger != "rules" || !c.Rules.Private || len(c.Rules.Prefixes) != 1 {
				t.Fatalf("%+v", c)
			}
		} else if c.Trigger != trigger {
			t.Fatal(c.Trigger)
		}
		if !c.Context.Enabled || c.Context.Idle != 30*time.Minute || c.Context.MaxTokens != 12000 || c.Context.SummaryModel.Provider != "echo" || c.Buffer.Debounce != 200*time.Millisecond || c.Scheduler.Jobs[0].At.Year() != 2030 {
			t.Fatal("配置未生效")
		}
	}
}
