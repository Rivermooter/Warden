package fakeford

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sync"
	"time"

	r "github.com/Rivermooter/Rune/runeproto"
	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
)

type Sent struct {
	Echo   string
	Params r.SendMessageParams
}

type Server struct {
	OnSend   func(Sent)
	FailNext int
	token    string
	mu       sync.Mutex
	conn     *websocket.Conn
	events   []r.Message
	ack      int64
	sent     []Sent
	changed  chan struct{}
}

func New(token string) *Server {
	return &Server{token: token, changed: make(chan struct{})}
}

func (s *Server) notify() {
	close(s.changed)
	s.changed = make(chan struct{})
}

func (s *Server) Push(m r.Message) r.Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	m.Seq = int64(len(s.events) + 1)
	m.ID = fmt.Sprintf("in%d", m.Seq)
	if m.Time == 0 {
		m.Time = time.Now().UnixMilli()
	}
	if m.Type == "" {
		m.Type = r.TypeMessageCreated
	}
	s.events = append(s.events, m)
	s.notify()
	return m
}

func (s *Server) Kick() {
	s.mu.Lock()
	c := s.conn
	s.mu.Unlock()
	if c != nil {
		c.CloseNow()
	}
}

func (s *Server) Sent() []Sent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.sent)
}

func (s *Server) wait(ctx context.Context, ready func() bool) error {
	for {
		s.mu.Lock()
		ok, ch := ready(), s.changed
		s.mu.Unlock()
		if ok {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ch:
		}
	}
}

func (s *Server) WaitSent(ctx context.Context, n int) ([]Sent, error) {
	err := s.wait(ctx, func() bool { return len(s.sent) >= n })
	return s.Sent(), err
}

func (s *Server) WaitAcked(ctx context.Context, n int64) error {
	return s.wait(ctx, func() bool { return s.ack >= n })
}

func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/ws", s.serve)
	return mux
}

func (s *Server) serve(w http.ResponseWriter, req *http.Request) {
	c, err := websocket.Accept(w, req, nil)
	if err != nil {
		return
	}
	defer c.CloseNow()
	ctx, cancel := context.WithCancel(req.Context())
	defer cancel()
	var hello r.Frame
	if wsjson.Read(ctx, c, &hello) != nil || hello.Op != r.OpHello || (s.token != "" && hello.Token != s.token) {
		return
	}
	if wsjson.Write(ctx, c, r.Frame{Op: r.OpReady, FromSeq: hello.LastSeq + 1}) != nil {
		return
	}
	s.mu.Lock()
	s.conn = c
	s.mu.Unlock()
	go func() {
		defer cancel()
		for i := max(hello.LastSeq, 0); ; i++ {
			if s.wait(ctx, func() bool { return int64(len(s.events)) > i }) != nil {
				return
			}
			s.mu.Lock()
			m := s.events[i]
			s.mu.Unlock()
			f, err := r.EventFrame(m.ForBot(m.Seq))
			f.Seq = m.Seq
			if err != nil || wsjson.Write(ctx, c, f) != nil {
				return
			}
		}
	}()
	for {
		var f r.Frame
		if wsjson.Read(ctx, c, &f) != nil {
			return
		}
		var reply r.Frame
		switch f.Op {
		case r.OpAck:
			s.mu.Lock()
			s.ack = max(s.ack, f.Seq)
			s.notify()
			s.mu.Unlock()
			continue
		case r.OpPing:
			reply.Op = r.OpPong
		case r.OpAction:
			result, sent := s.send(f)
			if sent != nil && s.OnSend != nil {
				s.OnSend(*sent)
			}
			reply = result
		default:
			continue
		}
		if wsjson.Write(ctx, c, reply) != nil {
			return
		}
	}
}

func (s *Server) send(f r.Frame) (r.Frame, *Sent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := Sent{Echo: f.Echo}
	if f.Action != r.ActionSendMessage || json.Unmarshal(f.Params, &m.Params) != nil {
		return r.ResultFrame(f.Echo, nil, r.Errorf(r.CodeBadParams, "只支持 send_message")), nil
	}
	if code := s.FailNext; code != 0 {
		s.FailNext = 0
		return r.ResultFrame(f.Echo, nil, r.Errorf(code, "模拟发送失败")), nil
	}
	id := "out:" + f.Echo
	result := r.ResultFrame(f.Echo, r.SendMessageResult{ID: id, MessageID: id}, nil)
	for _, prev := range s.sent {
		if prev.Echo == f.Echo {
			return result, nil
		}
	}
	s.sent = append(s.sent, m)
	s.notify()
	return result, &m
}
