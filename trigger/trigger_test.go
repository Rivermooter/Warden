package trigger

import (
	r "github.com/Rivermooter/Rune/runeproto"
	"testing"
	"time"
)

func TestRules(t *testing.T) {
	match, err := (Rules{Mention: true, Private: true, Keywords: []string{"纪要"}, Prefixes: []string{"/go"}, Patterns: []string{`^任务\d+$`}, Senders: []string{"a"}}).Compile()
	if err != nil {
		t.Fatal(err)
	}
	for _, m := range []r.Message{{Text: "做纪要吗"}, {Text: " /go hi"}, {Text: "任务42"}, {MentionedMe: true}, {ChatType: "private"}} {
		if match(m) {
			t.Fatal("未授权", m)
		}
		m.SenderID = "a"
		if !match(m) {
			t.Fatal("未触发", m)
		}
	}
	if match(r.Message{SenderID: "a", Text: "abc/go"}) {
		t.Fatal("不是指令前缀")
	}
	if _, err := (Rules{Patterns: []string{"["}}).Compile(); err == nil {
		t.Fatal("无效正则")
	}
}
func TestLimits(t *testing.T) {
	b := Buffer{Enabled: true}
	if err := b.Defaults(); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if b.Wait(now, now, 1) <= 0 || b.Wait(now, now, 30) != 0 || b.Wait(now.Add(-9*time.Second), now, 2) != 0 {
		t.Fatal("缓冲边界不正确")
	}
}
