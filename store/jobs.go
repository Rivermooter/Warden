package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
)

type Job struct {
	ID     int64
	Action string
	Prompt string
}

func (s *Store) NextJob(chat string) (Job, error) {
	var j Job
	err := s.db.QueryRow(`SELECT id,action,prompt FROM job_queue WHERE chat=? ORDER BY id LIMIT 1`, chat).Scan(&j.ID, &j.Action, &j.Prompt)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return j, err
}

func (s *Store) FinishJob(id int64) error {
	_, err := s.db.Exec(`DELETE FROM job_queue WHERE id=?`, id)
	return err
}

type Schedule struct {
	Name, Spec string
	Due        int64
}

func (s *Store) SyncSchedules(plans []Schedule) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	specs := map[string]string{}
	for _, p := range plans {
		specs[p.Name] = p.Spec
	}
	raw, err := json.Marshal(specs)
	if err != nil {
		return err
	}
	// 重启时移除已删除或改过的任务，避免用旧提示词往原会话发消息。
	if _, err := tx.Exec(`DELETE FROM schedules WHERE NOT EXISTS
 (SELECT 1 FROM json_each(?) WHERE key=schedules.name AND value=schedules.spec)`, string(raw)); err != nil {
		return err
	}
	if _, err := tx.Exec(`DELETE FROM job_queue WHERE name NOT IN (SELECT name FROM schedules)`); err != nil {
		return err
	}
	for i, p := range plans {
		err = tx.QueryRow(`INSERT INTO schedules(name,spec,due) VALUES(?,?,?)
   ON CONFLICT(name) DO UPDATE SET spec=excluded.spec RETURNING due`, p.Name, p.Spec, p.Due).Scan(&plans[i].Due)
		if err != nil {
			return err
		}
	}
	return tx.Commit()
}

// 时钟推进和任务入队必须一起提交，否则重启可能漏跑或者重发。
func (s *Store) Dispatch(name string, due, next int64, action, prompt, target string) ([]string, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	res, err := tx.Exec(`UPDATE schedules SET due=? WHERE name=? AND due=?`, next, name, due)
	if err != nil {
		return nil, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return nil, nil
	}
	if target != "" && action == "agent" {
		p := strings.SplitN(target, "/", 4)
		if len(p) != 4 {
			return nil, sql.ErrNoRows
		}
		if _, err := tx.Exec(`INSERT OR IGNORE INTO chats(chat,platform,account,chat_type,chat_id) VALUES(?,?,?,?,?)`, target, p[0], p[1], p[2], p[3]); err != nil {
			return nil, err
		}
	}
	rows, err := tx.Query(`INSERT INTO job_queue(name,chat,action,prompt)
 SELECT ?,chat,?,? FROM chats WHERE (?='' OR chat=?)
 ON CONFLICT(name,chat) DO NOTHING RETURNING chat`, name, action, prompt, target, target)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var chats []string
	for rows.Next() {
		var chat string
		if err := rows.Scan(&chat); err != nil {
			return nil, err
		}
		chats = append(chats, chat)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return chats, tx.Commit()
}
