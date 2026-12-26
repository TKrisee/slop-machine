package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// maxBrowserSessions are kept. The one unused for longest goes first.
const maxBrowserSessions = 16

func (s *Store) SaveBrowserSession(ctx context.Context, verifier [32]byte, expires time.Time) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "DELETE FROM browser_session WHERE expires<=?", time.Now().Unix()); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO browser_session(verifier,expires) VALUES(?,?)", verifier[:], expires.Unix()); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
DELETE FROM browser_session WHERE rowid IN (SELECT rowid FROM browser_session ORDER BY expires DESC LIMIT -1 OFFSET ?)`, maxBrowserSessions); err != nil {
			return err
		}
		return nil
	})
}

// UseBrowserSession says whether the session is still good. Its end moves on
// with its use, at most once an hour, because a write waits for other writes.
func (s *Store) UseBrowserSession(ctx context.Context, verifier [32]byte, now, expires time.Time) (bool, error) {
	var saved int64
	err := s.db.QueryRowContext(ctx, "SELECT expires FROM browser_session WHERE verifier=? AND expires>?", verifier[:], now.Unix()).Scan(&saved)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil || expires.Sub(time.Unix(saved, 0)) < time.Hour {
		return err == nil, err
	}
	return true, s.write(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, "UPDATE browser_session SET expires=? WHERE verifier=?", expires.Unix(), verifier[:])
		return err
	})
}
