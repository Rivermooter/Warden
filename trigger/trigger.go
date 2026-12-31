package trigger

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	r "github.com/Rivermooter/Rune/runeproto"
)

type Rules struct {
	Mention  bool     `yaml:"mention"`
	Private  bool     `yaml:"private"`
	Reply    bool     `yaml:"reply"`
	Keywords []string `yaml:"keywords"`
	Prefixes []string `yaml:"prefixes"`
	Patterns []string `yaml:"patterns"`
	Senders  []string `yaml:"senders"`
}

type Match func(r.Message) bool

func (rules Rules) Allows(m r.Message) bool {
	return len(rules.Senders) == 0 || slices.Contains(rules.Senders, m.SenderID)
}

func (rules Rules) Compile() (Match, error) {
	var patterns []*regexp.Regexp
	for _, s := range rules.Patterns {
		re, err := regexp.Compile(s)
		if err != nil {
			return nil, err
		}
		patterns = append(patterns, re)
	}
	for _, ss := range [][]string{rules.Prefixes, rules.Keywords, rules.Patterns, rules.Senders} {
		for _, s := range ss {
			if strings.TrimSpace(s) == "" {
				return nil, fmt.Errorf("触发规则不能为空字符串")
			}
		}
	}
	return func(m r.Message) bool {
		if !rules.Allows(m) {
			return false
		}
		if rules.Mention && m.MentionedMe || rules.Private && m.ChatType == r.ChatPrivate {
			return true
		}
		text := strings.TrimSpace(m.Text)
		for _, p := range rules.Prefixes {
			if strings.HasPrefix(text, p) {
				return true
			}
		}
		for _, k := range rules.Keywords {
			if strings.Contains(text, k) {
				return true
			}
		}
		for _, p := range patterns {
			if p.MatchString(text) {
				return true
			}
		}
		return false
	}, nil
}

type Buffer struct {
	Enabled     bool          `yaml:"enabled"`
	Debounce    time.Duration `yaml:"debounce"`
	MaxWait     time.Duration `yaml:"max_wait"`
	MaxMessages int           `yaml:"max_messages"`
}

func (b *Buffer) Defaults() error {
	if !b.Enabled {
		return nil
	}
	if b.Debounce == 0 {
		b.Debounce = 2 * time.Second
	}
	if b.MaxWait == 0 {
		b.MaxWait = 8 * time.Second
	}
	if b.MaxMessages == 0 {
		b.MaxMessages = 30
	}
	if b.Debounce < 0 || b.MaxWait < b.Debounce || b.MaxMessages < 1 {
		return fmt.Errorf("buffer 要求 0 < debounce <= max_wait，max_messages > 0")
	}
	return nil
}

func (b Buffer) Wait(first, last time.Time, n int) time.Duration {
	if !b.Enabled || n >= b.MaxMessages {
		return 0
	}
	return max(0, min(time.Until(first.Add(b.MaxWait)), time.Until(last.Add(b.Debounce))))
}
