package agent_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	runeproto "github.com/Rivermooter/Rune/runeproto"

	"github.com/Rivermooter/Warden/agent"
	"github.com/Rivermooter/Warden/fakeford"
	"github.com/Rivermooter/Warden/ford"
	"github.com/Rivermooter/Warden/provider"
	"github.com/Rivermooter/Warden/provider/scripted"
	"github.com/Rivermooter/Warden/sandbox"
	"github.com/Rivermooter/Warden/store"
	"github.com/Rivermooter/Warden/tools"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

type rig struct {
	ford   *fakeford.Server
	store  *store.Store
	sb     *sandbox.Local
	client *ford.Client
	agent  *agent.Agent
	cancel context.CancelFunc
	done   chan struct{}
}

// start 起一个假 Ford，再起一个连着它的 Warden。
func start(t *testing.T, prov provider.Provider) *rig {
	t.Helper()
	fs := fakeford.New("secret")
	srv := httptest.NewServer(fs.Handler())
	t.Cleanup(srv.Close)
	st, err := store.Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	sb, err := sandbox.NewLocal(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{ford: fs, store: st, sb: sb, done: make(chan struct{})}
	r.client = &ford.Client{URL: "ws" + strings.TrimPrefix(srv.URL, "http") + "/v1/ws", Token: "secret",
		Store: st, Logger: quiet, ResendEvery: 100 * time.Millisecond}
	r.agent = &agent.Agent{Store: st, Provider: prov, Tools: tools.NewRegistry(tools.Builtins(sb)...),
		System: "test", Outbox: r.client, Logger: quiet, RetryWait: 50 * time.Millisecond}
	r.client.OnMessage = r.agent.Notify
	ctx, cancel := context.WithCancel(context.Background())
	r.cancel = cancel
	go r.agent.Run(ctx)
	go func() { r.client.Run(ctx); close(r.done) }()
	t.Cleanup(func() {
		cancel()
		<-r.done
		st.Close()
	})
	return r
}

func groupMsg(text string, mentioned bool) runeproto.Message {
	return runeproto.Message{Platform: "qq", Account: "bot", ChatType: runeproto.ChatGroup, ChatID: "g1",
		SenderID: "u1", SenderName: "小明", Text: text, MentionedMe: mentioned}
}

func waitCtx(t *testing.T) context.Context {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	return ctx
}

func lastResults(req provider.Request) []provider.ToolResult {
	return req.Turns[len(req.Turns)-1].ToolResults
}

// 一条 @ 消息进来：模型写文件、跑代码、看到结果后回话，回话经发件箱到达 Ford。
func TestEndToEnd(t *testing.T) {
	prov := scripted.New(
		scripted.Call("c1", "write_file", `{"path":"a.sh","content":"echo $((6*7))"}`),
		scripted.Call("c2", "run_code", `{"language":"bash","code":"sh a.sh"}`),
		func(req provider.Request) provider.Response {
			text := "没看到结果"
			if rs := lastResults(req); len(rs) == 1 && strings.Contains(rs[0].Content, "42") {
				text = "答案是 42"
			}
			return scripted.Say(text)(req)
		},
	)
	r := start(t, prov)
	r.ford.Push(groupMsg("大家好", false)) // 没 @ bot，只当上下文
	trig := r.ford.Push(groupMsg("6 乘 7 是多少", true))

	sent, err := r.ford.WaitSent(waitCtx(t), 1)
	if err != nil {
		t.Fatal("等不到回复:", err)
	}
	p := sent[0].Params
	if got := p.Parts[0].Text; got != "答案是 42" {
		t.Fatalf("回复不对: %q", got)
	}
	if p.ReplyTo != trig.ID || p.ChatID != "g1" || p.ChatType != runeproto.ChatGroup {
		t.Fatalf("发送参数不对: %+v", p)
	}
	first := prov.Requests[0].Turns[0].Text
	if !strings.Contains(first, "大家好") || !strings.Contains(first, "6 乘 7 是多少") || !strings.Contains(first, "@了你") {
		t.Fatalf("第一步用户输入应包含两条消息: %q", first)
	}
	if err := r.ford.WaitAcked(waitCtx(t), 2); err != nil {
		t.Fatal("事件没被 ack:", err)
	}
	// 发件箱要等 Ford 确认才算完
	deadline := time.Now().Add(5 * time.Second)
	for {
		out, _ := r.store.PendingOutbox()
		if len(out) == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("发件箱一直没被确认")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// Ford 暂时出错时重发；断线期间来的消息，重连后补上。
func TestRetryAndReconnect(t *testing.T) {
	prov := scripted.New(scripted.Say("第一句"), scripted.Say("第二句"))
	r := start(t, prov)
	r.ford.FailNext = 20001 // Ford 自己出错，可以重试
	r.ford.Push(groupMsg("在吗", true))
	if _, err := r.ford.WaitSent(waitCtx(t), 1); err != nil {
		t.Fatal("重试后应该发出去:", err)
	}
	r.ford.Kick()
	r.ford.Push(groupMsg("还在吗", true)) // 这时 bot 不在线
	sent, err := r.ford.WaitSent(waitCtx(t), 2)
	if err != nil {
		t.Fatal("重连后应该补上:", err)
	}
	if sent[0].Params.Parts[0].Text != "第一句" || sent[1].Params.Parts[0].Text != "第二句" {
		t.Fatalf("顺序不对: %+v", sent)
	}
	if len(r.ford.Sent()) != 2 {
		t.Fatal("同一条消息不应发两次")
	}
}

// 进程在工具跑到一半时崩了：不能重跑的记为结果未知，能重跑的重跑。
func TestCrashReplay(t *testing.T) {
	ctx := waitCtx(t)
	st, err := store.Open(filepath.Join(t.TempDir(), "w.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	sb, _ := sandbox.NewLocal(t.TempDir())

	// 模拟崩溃前的现场
	m := groupMsg("帮我建两个文件", true)
	m.ID, m.Seq, m.MessageID, m.Type = "e1", 1, "pm_1", runeproto.TypeMessageCreated
	if _, err := st.SaveEvent(m, true); err != nil {
		t.Fatal(err)
	}
	key := store.KeyOf(m)
	if _, err := st.Append(key, store.Append{Turn: provider.Turn{Role: provider.RoleUser, Text: "帮我建两个文件"},
		Consume: []string{"e1"}, LastTrigger: "pm_1"}); err != nil {
		t.Fatal(err)
	}
	calls := []provider.ToolCall{
		{ID: "c1", Name: "run_code", Input: json.RawMessage(`{"language":"bash","code":"touch ran.txt"}`)},
		{ID: "c2", Name: "write_file", Input: json.RawMessage(`{"path":"b.txt","content":"hi"}`)},
	}
	if _, err := st.Append(key, store.Append{Turn: provider.Turn{Role: provider.RoleAssistant, ToolCalls: calls}}); err != nil {
		t.Fatal(err)
	}
	for _, c := range calls {
		if err := st.ClaimTool(key, c); err != nil {
			t.Fatal(err)
		}
	}

	// 重启
	prov := scripted.New(scripted.Say("好了"))
	a := &agent.Agent{Store: st, Provider: prov, Tools: tools.NewRegistry(tools.Builtins(sb)...), Logger: quiet}
	if err := a.Process(ctx, key); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(sb.Root, "ran.txt")); err == nil {
		t.Fatal("run_code 不应被重跑")
	}
	if b, err := os.ReadFile(filepath.Join(sb.Root, "b.txt")); err != nil || string(b) != "hi" {
		t.Fatal("write_file 应该重跑:", err)
	}
	rs := lastResults(prov.Requests[0])
	if len(rs) != 2 || rs[0].Content != agent.UnknownResult || !rs[0].IsError || rs[1].IsError {
		t.Fatalf("工具结果不对: %+v", rs)
	}
	out, _ := st.PendingOutbox()
	if len(out) != 1 {
		t.Fatalf("应有一条待发回复: %+v", out)
	}
	var p runeproto.SendMessageParams
	json.Unmarshal(out[0].Params, &p)
	if p.Parts[0].Text != "好了" || p.ReplyTo != "pm_1" {
		t.Fatalf("待发回复不对: %+v", p)
	}
	// 再处理一次什么也不做
	if err := a.Process(ctx, key); err != nil || prov.Calls() != 1 {
		t.Fatal("不该再调模型", err, prov.Calls())
	}
}

// 模型一直调工具时，到上限就停。
func TestMaxSteps(t *testing.T) {
	ctx := waitCtx(t)
	st, _ := store.Open(":memory:")
	defer st.Close()
	sb, _ := sandbox.NewLocal(t.TempDir())
	m := groupMsg("一直读", true)
	m.ID, m.Seq, m.MessageID, m.Type = "e1", 1, "pm_1", runeproto.TypeMessageCreated
	st.SaveEvent(m, true)
	var steps []scripted.Step
	for i := 0; i < 5; i++ {
		steps = append(steps, scripted.Call("c"+string(rune('a'+i)), "read_file", `{"path":"nope"}`))
	}
	prov := scripted.New(steps...)
	a := &agent.Agent{Store: st, Provider: prov, Tools: tools.NewRegistry(tools.Builtins(sb)...), Logger: quiet, MaxSteps: 3}
	if err := a.Process(ctx, store.KeyOf(m)); err != nil {
		t.Fatal(err)
	}
	if prov.Calls() != 3 {
		t.Fatalf("应调 3 次模型，实际 %d", prov.Calls())
	}
	out, _ := st.PendingOutbox()
	if len(out) != 1 || !strings.Contains(string(out[0].Params), "连续调了 3 轮工具") {
		t.Fatalf("应回一句停下的话: %+v", out)
	}
}

// Discord 帖子这类会话：回话时带回 chat_type thread 和 chat_parent。
func TestThreadReply(t *testing.T) {
	r := start(t, scripted.New(scripted.Say("收到")))
	m := runeproto.Message{Platform: "discord", Account: "bot", ChatType: runeproto.ChatThread,
		ChatID: "1120", ChatParent: "9001", SenderID: "u1", Text: "在吗", MentionedMe: true}
	trig := r.ford.Push(m)
	sent, err := r.ford.WaitSent(waitCtx(t), 1)
	if err != nil {
		t.Fatal("等不到回复:", err)
	}
	p := sent[0].Params
	if p.ChatType != runeproto.ChatThread || p.ChatID != "1120" || p.ChatParent != "9001" || p.ReplyTo != trig.ID {
		t.Fatalf("发送参数不对: %+v", p)
	}
}
