// fakeford 是本地的假 Ford：在终端里打字，就是往一个会话里发消息；bot 的回复打印出来。
package main

import (
	"bufio"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"

	runeproto "github.com/Rivermooter/Rune/runeproto"

	"github.com/Rivermooter/Warden/fakeford"
)

func main() {
	var (
		addr     = flag.String("addr", "127.0.0.1:8765", "监听地址")
		token    = flag.String("token", "", "要求 bot 带的 token，空则不校验")
		platform = flag.String("platform", "qq", "消息的平台名")
		account  = flag.String("account", "bot-dev", "bot 在平台上的账号")
		chat     = flag.String("chat", "g_dev", "会话号")
		chatType = flag.String("chat-type", "group", "会话类型：private group channel thread")
		parent   = flag.String("chat-parent", "", "上一层空间的号，比如 Discord 服务器，可以不填")
		sender   = flag.String("sender", "u_me", "你的用户号")
		name     = flag.String("name", "我", "你的昵称")
	)
	flag.Parse()

	s := fakeford.New(*token)
	s.OnSend = func(m fakeford.Sent) {
		var texts []string
		for _, p := range m.Params.Parts {
			if p.Text != "" {
				texts = append(texts, p.Text)
			}
		}
		fmt.Printf("\n[bot → %s] %s\n> ", m.Params.ChatID, strings.Join(texts, ""))
	}
	go func() {
		log.Printf("假 Ford 在 ws://%s/v1/ws 等 bot 连上", *addr)
		log.Fatal(http.ListenAndServe(*addr, s.Handler()))
	}()

	fmt.Println("直接打字发消息。群聊里 bot 默认只回 @ 它的，行首加 @ 就算 @ 了 bot。")
	fmt.Print("> ")
	in := bufio.NewScanner(os.Stdin)
	for in.Scan() {
		text := strings.TrimSpace(in.Text())
		if text == "" {
			fmt.Print("> ")
			continue
		}
		mentioned := strings.HasPrefix(text, "@")
		text = strings.TrimSpace(strings.TrimPrefix(text, "@"))
		s.Push(runeproto.Message{
			Platform: *platform, Account: *account, ChatType: *chatType, ChatID: *chat, ChatParent: *parent,
			SenderID: *sender, SenderName: *name, Text: text, MentionedMe: mentioned,
		})
		fmt.Print("> ")
	}
}
