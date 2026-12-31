// Package store 是 Warden 的 SQLite 落盘层。
//
// 收到的事件先写进 inbox 再回 ack；对话的每一步（模型回复、工具结果）都追加到
// transcript，不改旧行；工具开跑前先记一笔 claimed，跑完改成 done；要发的消息先进
// outbox，等 Ford 回 result 才算发出。进程崩了重启，照着这些表就能接着干。
package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	runeproto "github.com/Rivermooter/Rune/runeproto"
	_ "modernc.org/sqlite"

	"github.com/Rivermooter/Warden/provider"
)

const schema = `
CREATE TABLE IF NOT EXISTS schedules (
 name TEXT PRIMARY KEY,
 spec TEXT NOT NULL,
 due INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS job_queue (
 id INTEGER PRIMARY KEY,
 name TEXT NOT NULL,
 chat TEXT NOT NULL,
 action TEXT NOT NULL,
 prompt TEXT NOT NULL,
 UNIQUE(name,chat)
);
CREATE INDEX IF NOT EXISTS job_queue_chat ON job_queue(chat,id);
CREATE TABLE IF NOT EXISTS summaries (
 chat TEXT PRIMARY KEY,
 start_idx INTEGER NOT NULL,
 history TEXT NOT NULL,
 backlog TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS meta (
	key   TEXT PRIMARY KEY,
	value TEXT NOT NULL
);
CREATE TABLE IF NOT EXISTS inbox (
	id          TEXT PRIMARY KEY,
	seq         INTEGER NOT NULL,
	chat        TEXT NOT NULL,
	body        TEXT NOT NULL,
	is_trigger  INTEGER NOT NULL,
	consumed    INTEGER NOT NULL DEFAULT 0,
	received_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS inbox_pending ON inbox (chat, consumed, seq);
CREATE INDEX IF NOT EXISTS inbox_triggers ON inbox(chat) WHERE consumed=0 AND is_trigger=1;
CREATE TABLE IF NOT EXISTS chats (
	chat         TEXT PRIMARY KEY,
	platform     TEXT NOT NULL,
	account      TEXT NOT NULL,
	chat_type    TEXT NOT NULL,
	chat_id      TEXT NOT NULL,
	chat_parent  TEXT NOT NULL DEFAULT '',
	last_trigger TEXT NOT NULL DEFAULT ''
);
CREATE TABLE IF NOT EXISTS transcript (
	chat       TEXT NOT NULL,
	idx        INTEGER NOT NULL,
	body       TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	PRIMARY KEY (chat, idx)
);
CREATE TABLE IF NOT EXISTS tool_calls (
	call_id    TEXT PRIMARY KEY,
	chat       TEXT NOT NULL,
	name       TEXT NOT NULL,
	input      TEXT NOT NULL,
	state      TEXT NOT NULL,
	result     TEXT NOT NULL DEFAULT '',
	is_error   INTEGER NOT NULL DEFAULT 0,
	claimed_at INTEGER NOT NULL,
	done_at    INTEGER
);
CREATE TABLE IF NOT EXISTS outbox (
	echo       TEXT PRIMARY KEY,
	chat       TEXT NOT NULL,
	action     TEXT NOT NULL,
	params     TEXT NOT NULL,
	state      TEXT NOT NULL,
	code       INTEGER NOT NULL DEFAULT 0,
	result     TEXT NOT NULL DEFAULT '',
	created_at INTEGER NOT NULL,
	updated_at INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS outbox_state ON outbox (state, created_at);
CREATE TABLE IF NOT EXISTS memories (
	id         INTEGER PRIMARY KEY AUTOINCREMENT,
	scope      TEXT NOT NULL,
	text       TEXT NOT NULL,
	created_at INTEGER NOT NULL,
	UNIQUE (scope, text)
);
CREATE TABLE IF NOT EXISTS memory_meta (
 memory_id INTEGER PRIMARY KEY REFERENCES memories(id) ON DELETE CASCADE,
 source TEXT NOT NULL,
 importance INTEGER NOT NULL,
 expires_at INTEGER NOT NULL,
 updated_at INTEGER NOT NULL
);
CREATE TABLE IF NOT EXISTS daily_usage (
 day TEXT NOT NULL, purpose TEXT NOT NULL, provider TEXT NOT NULL, model TEXT NOT NULL,
 calls INTEGER NOT NULL, failed INTEGER NOT NULL, input INTEGER NOT NULL, output INTEGER NOT NULL,
 elapsed_ms INTEGER NOT NULL, unreported INTEGER NOT NULL,
 PRIMARY KEY(day,purpose,provider,model)
);
`

// Outbox 的状态。
const (
	OutboxPending = "pending"
	OutboxDone    = "done"
	OutboxFailed  = "failed"
)

// 工具调用的状态。
const (
	ToolClaimed = "claimed"
	ToolDone    = "done"
)

// Store 包着一个 SQLite 文件。
type Store struct {
	db *sql.DB
}

// Open 打开（或新建）数据库文件。path 用 ":memory:" 时只在内存里，测试用。
func Open(path string) (*Store, error) {
	dsn := path
	if path != ":memory:" {
		dsn = "file:" + path + "?_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)&_pragma=synchronous(NORMAL)"
	}
	db, err := sql.Open("sqlite", dsn)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1) // SQLite 一次只让一个写，干脆只开一条连接
	if _, err := db.Exec("PRAGMA foreign_keys=ON"); err != nil {
		db.Close()
		return nil, err
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: 建表失败: %w", err)
	}
	// 旧库（Rune v0.1 时建的）没有 chat_parent 列，补上。
	var has int
	if err := db.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('chats') WHERE name = 'chat_parent'`).Scan(&has); err != nil {
		db.Close()
		return nil, fmt.Errorf("store: 读表结构失败: %w", err)
	}
	if has == 0 {
		if _, err := db.Exec(`ALTER TABLE chats ADD COLUMN chat_parent TEXT NOT NULL DEFAULT ''`); err != nil {
			db.Close()
			return nil, fmt.Errorf("store: 加 chat_parent 列失败: %w", err)
		}
	}
	return &Store{db: db}, nil
}

// Close 关闭数据库。
func (s *Store) Close() error { return s.db.Close() }

// ChatKey 是一个会话在库里的键：平台/账号/类型/会话号。
func ChatKey(platform, account, chatType, chatID string) string {
	return strings.Join([]string{platform, account, chatType, chatID}, "/")
}

// KeyOf 取一条消息所在会话的键。
func KeyOf(m runeproto.Message) string {
	return ChatKey(m.Platform, m.Account, m.ChatType, m.ChatID)
}

func now() int64 { return time.Now().UnixMilli() }

// LastSeq 是已经落盘的最大 seq，重连时作为 last_seq 发给 Ford。
func (s *Store) LastSeq() (int64, error) {
	var v string
	err := s.db.QueryRow(`SELECT value FROM meta WHERE key = 'last_seq'`).Scan(&v)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var n int64
	_, err = fmt.Sscan(v, &n)
	return n, err
}

// ResetSeq 把 last_seq 清零，Ford 回 resync 时用：旧的 seq 已经不作数了。
func (s *Store) ResetSeq() error {
	_, err := s.db.Exec(`DELETE FROM meta WHERE key = 'last_seq'`)
	return err
}

// SaveEvent 把一个事件落盘，并推进 last_seq。
// 同一个 id 重复收到只算一次，返回 isNew=false。
// 编辑、撤回和 bot 自己发出的消息只存档，不进待处理队列。
func (s *Store) SaveEvent(m runeproto.Message, trigger bool) (isNew bool, err error) {
	return s.RecordEvent(m, trigger, true)
}

func (s *Store) RecordEvent(m runeproto.Message, trigger, collect bool) (isNew bool, err error) {
	if m.ID == "" {
		return false, errors.New("store: 事件没有 id")
	}
	seq := m.Seq
	body, err := json.Marshal(m)
	if err != nil {
		return false, err
	}
	consumed := 0
	if !collect || (m.Type != "" && m.Type != runeproto.TypeMessageCreated) || (m.SenderID != "" && m.SenderID == m.Account) {
		consumed, trigger = 1, false
	}
	tx, err := s.db.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	key := KeyOf(m)
	res, err := tx.Exec(`INSERT OR IGNORE INTO inbox (id, seq, chat, body, is_trigger, consumed, received_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, m.ID, seq, key, string(body), boolInt(trigger), consumed, now())
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	isNew = n > 0
	if isNew {
		if _, err := tx.Exec(`INSERT INTO chats (chat, platform, account, chat_type, chat_id, chat_parent) VALUES (?, ?, ?, ?, ?, ?)
			ON CONFLICT(chat) DO UPDATE SET chat_parent = excluded.chat_parent WHERE excluded.chat_parent != ''`,
			key, m.Platform, m.Account, m.ChatType, m.ChatID, m.ChatParent); err != nil {
			return false, err
		}
	}
	if seq > 0 {
		if _, err := tx.Exec(`INSERT INTO meta (key, value) VALUES ('last_seq', ?)
			ON CONFLICT(key) DO UPDATE SET value = excluded.value
			WHERE CAST(meta.value AS INTEGER) < CAST(excluded.value AS INTEGER)`, fmt.Sprint(seq)); err != nil {
			return false, err
		}
	}
	return isNew, tx.Commit()
}

// Chat 是一个会话的定位信息，发消息时要用。
type Chat struct {
	Key         string
	Platform    string
	Account     string
	ChatType    string
	ChatID      string
	ChatParent  string // 上一层空间，比如 Discord 服务器；没有就空
	LastTrigger string // 最近一条触发 bot 的消息在 Ford 里的 id，回复时引用它
}

// Chats 列出库里所有会话的键。
func (s *Store) Chats() ([]string, error) {
	rows, err := s.db.Query(`SELECT chat FROM chats ORDER BY chat`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var k string
		if err := rows.Scan(&k); err != nil {
			return nil, err
		}
		out = append(out, k)
	}
	return out, rows.Err()
}

// Chat 读一个会话的定位信息。
func (s *Store) Chat(key string) (Chat, error) {
	c := Chat{Key: key}
	err := s.db.QueryRow(`SELECT platform, account, chat_type, chat_id, chat_parent, last_trigger FROM chats WHERE chat = ?`, key).
		Scan(&c.Platform, &c.Account, &c.ChatType, &c.ChatID, &c.ChatParent, &c.LastTrigger)
	return c, err
}

// Pending 是还没交给模型的一条消息。
type Pending struct {
	Message  runeproto.Message
	Trigger  bool
	Received time.Time
}

func (s *Store) HasTrigger(chat string) (bool, error) {
	var ready bool
	err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM inbox WHERE chat=? AND consumed=0 AND is_trigger=1)`, chat).Scan(&ready)
	return ready, err
}

// Pending 按 seq 顺序列出一个会话里还没交给模型的消息。
func (s *Store) Pending(chat string) ([]Pending, error) {
	rows, err := s.db.Query(`SELECT body, is_trigger, received_at FROM inbox WHERE chat = ? AND consumed = 0 ORDER BY seq, received_at`, chat)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Pending
	for rows.Next() {
		var body string
		var trig int
		var ms int64
		if err := rows.Scan(&body, &trig, &ms); err != nil {
			return nil, err
		}
		var p Pending
		if err := json.Unmarshal([]byte(body), &p.Message); err != nil {
			return nil, err
		}
		p.Trigger = trig != 0
		p.Received = time.UnixMilli(ms)
		out = append(out, p)
	}
	return out, rows.Err()
}

// Transcript 按顺序读出一个会话的全部对话记录。
func (s *Store) Transcript(chat string) ([]provider.Turn, error) {
	return s.TranscriptFrom(chat, 0)
}

func (s *Store) TranscriptFrom(chat string, start int) ([]provider.Turn, error) {
	rows, err := s.db.Query(`SELECT body FROM transcript WHERE chat = ? AND idx>=? ORDER BY idx`, chat, start)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []provider.Turn
	for rows.Next() {
		var body string
		if err := rows.Scan(&body); err != nil {
			return nil, err
		}
		var t provider.Turn
		if err := json.Unmarshal([]byte(body), &t); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// Append 是一次追加：一步对话，加上同一个事务里要一起做的事。
type Append struct {
	JobID        int64
	ClearBacklog bool
	Turn         provider.Turn
	// Consume 是这一步吃掉的 inbox 消息 id，标成已处理。
	Consume []string
	// LastTrigger 不为空时更新会话的“最近触发消息”。
	LastTrigger string
	// Outbox 不为空时一起写进发件箱。
	Outbox *Outbox
}

// Append 在一个事务里追加一步对话，返回它的序号。
func (s *Store) Append(chat string, a Append) (int, error) {
	body, err := json.Marshal(a.Turn)
	if err != nil {
		return 0, err
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var idx int
	if err := tx.QueryRow(`SELECT COALESCE(MAX(idx) + 1, 0) FROM transcript WHERE chat = ?`, chat).Scan(&idx); err != nil {
		return 0, err
	}
	if _, err := tx.Exec(`INSERT INTO transcript (chat, idx, body, created_at) VALUES (?, ?, ?, ?)`,
		chat, idx, string(body), now()); err != nil {
		return 0, err
	}
	for _, id := range a.Consume {
		if _, err := tx.Exec(`UPDATE inbox SET consumed = 1 WHERE id = ?`, id); err != nil {
			return 0, err
		}
	}
	if a.ClearBacklog {
		if _, err := tx.Exec(`UPDATE summaries SET backlog='' WHERE chat=?`, chat); err != nil {
			return 0, err
		}
	}
	if a.JobID != 0 {
		res, err := tx.Exec(`DELETE FROM job_queue WHERE id=? AND chat=?`, a.JobID, chat)
		if err != nil {
			return 0, err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return 0, fmt.Errorf("任务 %d 已被处理", a.JobID)
		}
	}
	if a.LastTrigger != "" || a.JobID != 0 {
		if _, err := tx.Exec(`UPDATE chats SET last_trigger = ? WHERE chat = ?`, a.LastTrigger, chat); err != nil {
			return 0, err
		}
	}
	if o := a.Outbox; o != nil {
		if o.Echo == "" {
			o.Echo = fmt.Sprintf("%s#%d", chat, idx)
		}
		t := now()
		if _, err := tx.Exec(`INSERT INTO outbox (echo, chat, action, params, state, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)`, o.Echo, chat, o.Action, string(o.Params), OutboxPending, t, t); err != nil {
			return 0, err
		}
	}
	return idx, tx.Commit()
}

// ToolCall 是一次工具调用的记录。
type ToolCall struct {
	CallID  string
	Chat    string
	Name    string
	Input   json.RawMessage
	State   string
	Result  string
	IsError bool
}

// ToolCall 读一次工具调用的记录；没有记录时 ok=false。
func (s *Store) ToolCall(callID string) (tc ToolCall, ok bool, err error) {
	var input string
	var isErr int
	err = s.db.QueryRow(`SELECT call_id, chat, name, input, state, result, is_error FROM tool_calls WHERE call_id = ?`, callID).
		Scan(&tc.CallID, &tc.Chat, &tc.Name, &input, &tc.State, &tc.Result, &isErr)
	if errors.Is(err, sql.ErrNoRows) {
		return ToolCall{}, false, nil
	}
	if err != nil {
		return ToolCall{}, false, err
	}
	tc.Input = json.RawMessage(input)
	tc.IsError = isErr != 0
	return tc, true, nil
}

// ClaimTool 在工具开跑前记一笔。已经有记录时覆盖成 claimed（重跑可重放的工具时用）。
func (s *Store) ClaimTool(chat string, call provider.ToolCall) error {
	_, err := s.db.Exec(`INSERT INTO tool_calls (call_id, chat, name, input, state, claimed_at) VALUES (?, ?, ?, ?, ?, ?)
		ON CONFLICT(call_id) DO UPDATE SET state = excluded.state, claimed_at = excluded.claimed_at, done_at = NULL`,
		call.ID, chat, call.Name, string(call.Input), ToolClaimed, now())
	return err
}

// FinishTool 记下工具的结果。
func (s *Store) FinishTool(callID, result string, isError bool) error {
	_, err := s.db.Exec(`UPDATE tool_calls SET state = ?, result = ?, is_error = ?, done_at = ? WHERE call_id = ?`,
		ToolDone, result, boolInt(isError), now(), callID)
	return err
}

// Outbox 是发件箱里的一条：一个要交给 Ford 的动作。
type Outbox struct {
	Echo   string // 同时是幂等键；空时用 “会话#序号”
	Chat   string
	Action string
	Params json.RawMessage
	State  string
	Code   int
	Result json.RawMessage
}

// PendingOutbox 按时间顺序列出还没被 Ford 确认的动作。
func (s *Store) PendingOutbox() ([]Outbox, error) {
	rows, err := s.db.Query(`SELECT echo, chat, action, params, state FROM outbox WHERE state = ? ORDER BY created_at, echo`, OutboxPending)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Outbox
	for rows.Next() {
		var o Outbox
		var params string
		if err := rows.Scan(&o.Echo, &o.Chat, &o.Action, &params, &o.State); err != nil {
			return nil, err
		}
		o.Params = json.RawMessage(params)
		out = append(out, o)
	}
	return out, rows.Err()
}

// GetOutbox 读一条发件记录。
func (s *Store) GetOutbox(echo string) (Outbox, error) {
	var o Outbox
	var params, result string
	err := s.db.QueryRow(`SELECT echo, chat, action, params, state, code, result FROM outbox WHERE echo = ?`, echo).
		Scan(&o.Echo, &o.Chat, &o.Action, &params, &o.State, &o.Code, &result)
	o.Params, o.Result = json.RawMessage(params), json.RawMessage(result)
	return o, err
}

// MarkOutbox 记下 Ford 对一个动作的回复。
func (s *Store) MarkOutbox(echo, state string, code int, result json.RawMessage) error {
	_, err := s.db.Exec(`UPDATE outbox SET state = ?, code = ?, result = ?, updated_at = ? WHERE echo = ?`,
		state, code, string(result), now(), echo)
	return err
}

func (s *Store) SentMessage(chat, id string) (bool, error) {
	var found bool
	err := s.db.QueryRow(`SELECT EXISTS(SELECT 1 FROM outbox WHERE chat=? AND state='done' AND action='send_message' AND json_valid(result) AND json_extract(result,'$.id')=?)`, chat, id).Scan(&found)
	return found, err
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}
