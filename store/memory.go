package store

import (
	"strings"
	"time"
)

// Memory 是一条记忆。Scope 是会话键，或者 "global" 表示所有会话共用。
type Memory struct {
	ID      int64
	Scope   string
	Text    string
	Created time.Time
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

// SearchMemories 在给定范围里找记忆：每个词都要出现（不分大小写）；query 为空时返回最近的。
func (s *Store) SearchMemories(scopes []string, query string, limit int) ([]Memory, error) {
	if limit <= 0 {
		limit = 20
	}
	where := []string{}
	args := []any{}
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
	rows, err := s.db.Query(`SELECT id, scope, text, created_at FROM memories WHERE `+strings.Join(where, " AND ")+
		` ORDER BY id DESC LIMIT ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Memory
	for rows.Next() {
		var m Memory
		var ts int64
		if err := rows.Scan(&m.ID, &m.Scope, &m.Text, &ts); err != nil {
			return nil, err
		}
		m.Created = time.Unix(ts, 0)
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
