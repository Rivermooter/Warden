package ford

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	r "github.com/Rivermooter/Rune/runeproto"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"

	"github.com/Rivermooter/Warden/store"
	"github.com/Rivermooter/Warden/tools"
)

func TestHistory(t *testing.T) {
	st, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	m := r.Message{Platform: "qq", Account: "main", ChatType: "group", ChatID: "100", ID: "test", Text: "找到原文"}
	if _, err = st.SaveEvent(m, true); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		ws, err := websocket.Accept(w, req, nil)
		if err != nil {
			return
		}
		defer ws.CloseNow()
		for i := 0; i < 2; i++ {
			var f r.Frame
			if wsjson.Read(ctx, ws, &f) != nil {
				return
			}
			var p r.Message
			if f.Action != "search_messages" || json.Unmarshal(f.Params, &p) != nil || store.KeyOf(p) != store.KeyOf(m) {
				t.Error("未限制会话")
				return
			}
			reply := m
			if i == 1 {
				reply.ChatID = "other"
			}
			if wsjson.Write(ctx, ws, r.ResultFrame(f.Echo, []r.Message{reply}, nil)) != nil {
				return
			}
		}
		<-ctx.Done()
	}))
	defer srv.Close()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ws.CloseNow()
	defer cancel()
	c := &Client{Store: st}
	c.queries.attach(ctx, ws)
	go func() {
		for {
			var f r.Frame
			if wsjson.Read(ctx, ws, &f) != nil {
				return
			}
			c.queries.deliver(f)
		}
	}()
	tool := c.HistoryTools()[0]
	chat := tools.WithChat(ctx, store.KeyOf(m))
	if out, err := tool.Run(chat, []byte(`{"chat_id":"other","query":"原文"}`)); err != nil || !strings.Contains(out, "找到原文") {
		t.Fatal(out, err)
	}
	if _, err := tool.Run(chat, []byte(`{}`)); err == nil {
		t.Fatal("错会话结果未拦截")
	}
}
