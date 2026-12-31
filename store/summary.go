package store

import (
	"database/sql"
	"errors"
)

type Summary struct {
	Start   int
	History string
	Backlog string
}

func (s *Store) Summary(chat string) (Summary, error) {
	var v Summary
	err := s.db.QueryRow(`SELECT start_idx, history, backlog FROM summaries WHERE chat=?`, chat).Scan(&v.Start, &v.History, &v.Backlog)
	if errors.Is(err, sql.ErrNoRows) {
		err = nil
	}
	return v, err
}

func (s *Store) SaveSummary(chat string, v Summary, consume []string) error {
	tx, err := s.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.Exec(`INSERT INTO summaries(chat,start_idx,history,backlog) VALUES(?,?,?,?)
 ON CONFLICT(chat) DO UPDATE SET start_idx=excluded.start_idx,history=excluded.history,backlog=excluded.backlog`, chat, v.Start, v.History, v.Backlog)
	if err != nil {
		return err
	}
	for _, id := range consume {
		if _, err = tx.Exec(`UPDATE inbox SET consumed=1 WHERE chat=? AND id=? AND is_trigger=0`, chat, id); err != nil {
			return err
		}
	}
	return tx.Commit()
}
