package store

import (
	"context"
	"database/sql"
	"errors"
)

const (
	PushInherit = "inherit"
	PushAllowed = "allowed"
	PushDenied  = "denied"
)

const projectPushAllowedSQL = `CASE push WHEN 'allowed' THEN 1 WHEN 'denied' THEN 0
 ELSE coalesce((SELECT json_type(CAST(data AS TEXT),'$.allowPush')='true' FROM operator_settings),0) END`

func validPushPolicy(policy string) bool {
	return policy == PushInherit || policy == PushAllowed || policy == PushDenied
}

// ProjectPushAllowed reads current effective permission before publication.
func (s *Store) ProjectPushAllowed(ctx context.Context, projectID string) (allowed bool, err error) {
	err = s.db.QueryRowContext(ctx, "SELECT "+projectPushAllowedSQL+" FROM projects WHERE id=?", projectID).Scan(&allowed)
	return allowed, recordError(err)
}

func publishInheritedPushPreferences(ctx context.Context, tx *sql.Tx) error {
	projects, err := queryAll(ctx, tx, scanValue[string], "SELECT id FROM projects WHERE push=? ORDER BY rowid", PushInherit)
	for _, id := range projects {
		err = errors.Join(err, projectUpdated(ctx, tx, id))
	}
	return err
}
