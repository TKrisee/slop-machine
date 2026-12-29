package store

import (
	"context"
	"database/sql"
)

type messageInteraction struct {
	Skill          string
	TargetMemberID string
	Action         *ProjectAction
	Collection     []Attachment `json:",omitempty"`
	Folder         string       `json:",omitempty"`
	Instead        string       `json:",omitempty"`
}

func projectMember(ctx context.Context, q querier, projectID, memberID string) (Member, error) {
	return readRecord[Member](q.QueryRowContext(ctx,
		"SELECT data FROM project_members WHERE id=? AND project_id=?", memberID, projectID))
}

// AnsweredInstead keeps on the customer's message why the Lead answers it and not
// the agent it names, or that this agent gets it after all, with why empty.
func (s *Store) AnsweredInstead(ctx context.Context, message Message, why string) error {
	if message.Author.Kind != "operator" || message.TargetMemberID == "" || message.Instead == why {
		return nil
	}
	return s.write(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, "UPDATE messages SET interaction=json_set(CAST(interaction AS TEXT),'$.Instead',?) WHERE id=?", why, message.ID); err != nil {
			return err
		}
		message, err := queryMessage(ctx, tx, "WHERE m.id=?", message.ID)
		if err != nil {
			return err
		}
		return addEvent(ctx, tx, message.ChannelID, "message.updated", message)
	})
}
