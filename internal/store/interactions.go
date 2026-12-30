package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"strings"
)

type messageInteraction struct {
	Skill          string
	TargetMemberID string
	CopyOf         string `json:",omitempty"`
	Action         *ProjectAction
	Collection     []Attachment `json:",omitempty"`
	Folder         string       `json:",omitempty"`
	Instead        string       `json:",omitempty"`
	With           string       `json:",omitempty"`
}

func projectMember(ctx context.Context, q querier, projectID, memberID string) (Member, error) {
	return readRecord[Member](q.QueryRowContext(ctx,
		"SELECT data FROM project_members WHERE id=? AND project_id=?", memberID, projectID))
}

// HeardAs is the row that an agent hears in place of this one, or this one.
func (m Message) HeardAs() string { return cmp.Or(m.With, m.ID) }

// Says reports whether the chat says this about who answers the message, with
// why empty when it is the agent the message names. See AnsweredInstead.
func (m Message) Says(why string) bool {
	return m.Author.Kind != "operator" || m.TargetMemberID == "" || m.Instead == why
}

// sentRows are all rows of the message that this is one of.
func sentRows(ctx context.Context, q querier, message Message) ([]Message, error) {
	first := cmp.Or(message.CopyOf, message.ID)
	return queryMessages(ctx, q, "WHERE m.channel_id=? AND m.seq>=(SELECT seq FROM messages WHERE id=?) AND "+sentOfM+"=? ORDER BY m.seq", message.ChannelID, first, first)
}

// AnsweredInstead keeps on the operator's message why the Lead answers it and not
// the agent it names, or that this agent gets it after all, with why empty. Of the
// rows of one message the Lead answers one, and the others with it (With). When it
// has done so already, this row counts as handled too, and the result is true.
func (s *Store) AnsweredInstead(ctx context.Context, message Message, why string) (had bool, err error) {
	if message.Says(why) {
		return false, nil
	}
	return writeValue(ctx, s, func(tx *sql.Tx) (bool, error) {
		message, err := queryMessage(ctx, tx, "WHERE m.id=?", message.ID)
		if err != nil || !message.Waiting {
			return true, err
		}
		rows, err := sentRows(ctx, tx, message)
		if err != nil {
			return false, err
		}
		var with Message
		for _, row := range rows {
			if why != "" && row.ID != message.ID && row.With == "" && (row.Instead != "" || strings.HasPrefix(row.TargetMemberID, "lead:")) {
				with = row
			}
		}
		if err := says(ctx, tx, message, why, with.ID); err != nil {
			return false, err
		}
		switch {
		case why == "":
			return false, freed(ctx, tx, message, rows)
		case with.ID != "" && !with.Waiting:
			return markInput(ctx, tx, message.ID)
		}
		return false, nil
	})
}

// TakenByWorker counts a message as handled by the worker it is for, also when
// the Lead was to answer it before.
func (s *Store) TakenByWorker(ctx context.Context, id string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		message, err := queryMessage(ctx, tx, "WHERE m.id=?", id)
		if err != nil {
			return err
		}
		if message.Instead != "" {
			rows, err := sentRows(ctx, tx, message)
			if err := errors.Join(err, says(ctx, tx, message, "", ""), freed(ctx, tx, message, rows)); err != nil {
				return err
			}
		}
		_, err = markInput(ctx, tx, id)
		return err
	})
}

// says writes on a row why the Lead answers it, and with which other one.
func says(ctx context.Context, tx *sql.Tx, message Message, why, with string) error {
	if _, err := tx.ExecContext(ctx, "UPDATE messages SET interaction=json_set(CAST(interaction AS TEXT),'$.Instead',?,'$.With',?) WHERE id=?", why, with, message.ID); err != nil {
		return err
	}
	message, err := queryMessage(ctx, tx, "WHERE m.id=?", message.ID)
	if err != nil {
		return err
	}
	return addEvent(ctx, tx, message.ChannelID, "message.updated", message)
}

// freed has the rows that the Lead was to answer with this one wait for
// themselves again, as the Lead won't read it any more.
func freed(ctx context.Context, tx *sql.Tx, message Message, rows []Message) (err error) {
	for _, row := range rows {
		if row.With == message.ID {
			err = errors.Join(err, says(ctx, tx, row, "", ""))
		}
	}
	return err
}
