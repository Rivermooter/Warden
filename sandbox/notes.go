package sandbox

import (
	"context"
	"strings"
	"time"
)

// DefaultNotesPath 是 Hold 装机脚本写环境说明的位置。
const DefaultNotesPath = "/etc/hold/AGENTS.md"

// ReadNotes 读沙箱里的环境说明（装了什么、怎么用），读不到返回空。
// 超过 max 字节的部分截掉，免得占满上下文。
func ReadNotes(ctx context.Context, sb Sandbox, path string, max int) string {
	if sb == nil || path == "" {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	b, err := sb.ReadFile(ctx, path)
	if err != nil {
		return ""
	}
	s := strings.TrimSpace(string(b))
	if max > 0 && len(s) > max {
		cut := max
		for cut > 0 && !utf8Start(s[cut]) {
			cut--
		}
		s = s[:cut] + "\n……（后面省略了，完整内容在沙箱的 " + path + "）"
	}
	return s
}

func utf8Start(b byte) bool { return b&0xC0 != 0x80 }
