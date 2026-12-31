package store

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Rivermooter/Warden/provider"
	"github.com/Rivermooter/Warden/provider/scripted"
)

func TestUsageReport(t *testing.T) {
	path := filepath.Join(t.TempDir(), "test db.db")
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	p := scripted.New(func(provider.Request) provider.Response {
		return provider.Response{Usage: provider.Usage{InputTokens: 70, OutputTokens: 12}}
	})
	chat := s.Meter(p, "chat", "demo", "model")
	if _, err = chat.Complete(t.Context(), provider.Request{}); err != nil {
		t.Fatal(err)
	}
	if _, err = chat.Complete(t.Context(), provider.Request{}); err == nil {
		t.Fatal("expected failure")
	}
	m := &metered{st: s, purpose: "summary", name: "demo", model: "mini"}
	if err = m.record(time.Now(), 12*time.Millisecond, provider.Usage{InputTokens: 10, OutputTokens: 3}, false); err != nil {
		t.Fatal(err)
	}
	if err = m.record(time.Now().AddDate(0, 0, -10), time.Second, provider.Usage{InputTokens: 900}, false); err != nil {
		t.Fatal(err)
	}
	s.Close()
	var out bytes.Buffer
	if err = UsageReport(path, 7, &out); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	if len(lines) != 3 || !strings.Contains(strings.Join(strings.Fields(lines[1]), " "), "chat demo model 2 1 70 12") || !strings.HasSuffix(strings.Join(strings.Fields(lines[2]), " "), "summary demo mini 1 0 10 3 12 0") {
		t.Fatal(out.String())
	}
}
