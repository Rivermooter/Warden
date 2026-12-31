package store

import (
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Memory 是一条记忆。Scope 是会话键，或者 "global" 表示所有会话共用。
type Memory struct {
	ID         int64
	Scope      string
	Text       string
	Created    time.Time
	Updated    time.Time
	Importance int
	Source     string
	Expires    time.Time
}

// GlobalScope 是所有会话共用的记忆范围。
const GlobalScope = "global"

// SaveMemory 存一条记忆；同一范围里一模一样的文字只存一份，返回它的编号。
func (s *Store) SaveMemory(scope, text string) (int64, error) {
	_, err := s.db.Exec(`INSERT OR IGNORE INTO memories (scope, text, created_at) VALUES (?, ?, ?)`,
		scope, text, time.Now().Unix())
	if err != nil {
		return 0, err
	}
	var id int64
	err = s.db.QueryRow(`SELECT id FROM memories WHERE scope = ? AND text = ?`, scope, text).Scan(&id)
	return id, err
}

// MemoryOrigin 只从会话内已落盘的触发消息取来源，不能由模型指定用户身份。
func (s *Store) MemoryOrigin(chat string) (id, sender string, err error) {
	err = s.db.QueryRow(`SELECT i.id, json_extract(i.body,'$.sender_id') FROM chats c JOIN inbox i ON i.chat=c.chat AND i.id=c.last_trigger WHERE c.chat=?`, chat).Scan(&id, &sender)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return
}

func (s *Store) Remember(m Memory) (int64, error) {
	if m.Importance < 1 || m.Importance > 5 {
		return 0, fmt.Errorf("importance 必须在 1 到 5 之间")
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	now := time.Now().Unix()
	var id, expires int64
	if !m.Expires.IsZero() {
		expires = m.Expires.Unix()
	}
	err = tx.QueryRow(`INSERT INTO memories(scope,text,created_at) VALUES(?,?,?) ON CONFLICT(scope,text) DO UPDATE SET text=excluded.text RETURNING id`, m.Scope, m.Text, now).Scan(&id)
	if err != nil {
		return 0, err
	}
	_, err = tx.Exec(`INSERT INTO memory_meta(memory_id,source,importance,expires_at,updated_at) VALUES(?,?,?,?,?)
 ON CONFLICT(memory_id) DO UPDATE SET source=excluded.source,importance=excluded.importance,expires_at=excluded.expires_at,updated_at=excluded.updated_at`, id, m.Source, m.Importance, expires, now)
	if err != nil {
		return 0, err
	}
	return id, tx.Commit()
}

// SearchMemories 旧记录没有元数据时按普通优先级、永不过期处理。
func (s *Store) SearchMemories(scopes []string, query string, limit int) ([]Memory, error) {
	if limit <= 0 {
		limit = 20
	}
	where := []string{}
	args := []any{time.Now().Unix()}
	where = append(where, "(COALESCE(expires_at,0)=0 OR expires_at>?)")
	ph := make([]string, len(scopes))
	for i, sc := range scopes {
		ph[i] = "?"
		args = append(args, sc)
	}
	where = append(where, "scope IN ("+strings.Join(ph, ",")+")")
	for _, w := range strings.Fields(query) {
		where = append(where, "lower(text) LIKE ? ESCAPE '\\'")
		w = strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(strings.ToLower(w))
		args = append(args, "%"+w+"%")
	}
	args = append(args, limit)
	rows, err := s.db.Query(`SELECT id, scope, text, created_at,COALESCE(updated_at,created_at),COALESCE(importance,3),COALESCE(source,''),COALESCE(expires_at,0)
 FROM memories LEFT JOIN memory_meta ON memory_id=id WHERE `+strings.Join(where, " AND ")+
		` ORDER BY COALESCE(importance,3) DESC, COALESCE(updated_at,created_at) DESC,id DESC LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Memory
	for rows.Next() {
		var m Memory
		var ts, updated, expires int64
		if err := rows.Scan(&m.ID, &m.Scope, &m.Text, &ts, &updated, &m.Importance, &m.Source, &expires); err != nil {
			return nil, err
		}
		m.Created = time.Unix(ts, 0)
		m.Updated = time.Unix(updated, 0)
		if expires != 0 {
			m.Expires = time.Unix(expires, 0)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

// DeleteMemory 删一条记忆，只能删给定范围里的。返回是否真的删了。
func (s *Store) DeleteMemory(scopes []string, id int64) (bool, error) {
	args := []any{id}
	ph := make([]string, len(scopes))
	for i, sc := range scopes {
		ph[i] = "?"
		args = append(args, sc)
	}
	res, err := s.db.Exec(`DELETE FROM memories WHERE id = ? AND scope IN (`+strings.Join(ph, ",")+`)`, args...)
	if err != nil {
		return false, err
	}
	n, _ := res.RowsAffected()
	return n > 0, nil
}
