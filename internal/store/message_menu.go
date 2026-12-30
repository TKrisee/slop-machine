package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

func (s *Store) EditMessage(ctx context.Context, id, text string) (Message, error) {
	if strings.TrimSpace(text) == "" {
		return Message{}, ErrInvalid
	}
	now := time.Now().UTC().Format(time.RFC3339Nano) // the same on all of its rows
	return s.mutateMessage(ctx, id, func(tx *sql.Tx, message Message) error {
		if message.Author.Kind != "operator" || message.Deleted || message.Action != nil {
			return ErrInvalid
		}
		_, err := tx.ExecContext(ctx, "UPDATE messages SET body=? WHERE id=?", text, message.ID)
		return errors.Join(err, changeAnswer(ctx, tx, message, text), changed(ctx, tx, message, now, true))
	})
}

func (s *Store) DeleteMessage(ctx context.Context, id string) (Message, error) {
	now := time.Now().UTC().Format(time.RFC3339Nano)
	return s.mutateMessage(ctx, id, func(tx *sql.Tx, message Message) error {
		if message.Author.Kind != "operator" || message.Action != nil {
			return ErrInvalid
		}
		if message.Deleted {
			return nil
		}
		over, rests, err := workIsOver(ctx, tx, message)
		if err == nil && !over {
			err = changeAnswer(ctx, tx, message, "")
		}
		if err == nil {
			_, err = tx.ExecContext(ctx, "UPDATE messages SET deleted=1,pinned=0 WHERE id=?", message.ID)
		}
		message.Deleted = true
		return errors.Join(err, changed(ctx, tx, message, now, !message.Beside() && !over && !rests && message.ChannelID != ShopID))
	})
}

// changeAnswer keeps on the agents' questions that a message answered what the operator
// made of it. With text empty they deleted it, and those questions are open again.
func changeAnswer(ctx context.Context, tx *sql.Tx, message Message, text string) error {
	questions, err := queryMessages(ctx, tx, "WHERE m.channel_id=? AND m.kind='question' AND json_extract(CAST(m.card AS TEXT),'$.answerMessageId')=?", message.ChannelID, message.ID)
	for _, question := range questions {
		if !question.Card.AgentQuestion() {
			continue // what a start card began goes on
		}
		if question.Card.Answered = strings.Replace(question.Card.Answered, message.Text, text, 1); text == "" {
			question.Card.Answered, question.Card.AnswerMessageID, question.Card.AnswerFiles = "", "", nil
			_, openErr := tx.ExecContext(ctx, "UPDATE inbox_items SET resolved=0 WHERE message_id=?", question.ID)
			err = errors.Join(err, openErr)
		}
		err = errors.Join(err, saveQuestionCard(ctx, tx, question))
		item, itemErr := inboxItem(ctx, tx, question.ID)
		err = errors.Join(err, itemErr, addEvent(ctx, tx, question.ChannelID, "inbox.updated", item))
	}
	return err
}

// workIsOver reports that nothing more can come of a message that an agent has read: over
// when what was made since is delivered or its worker has finished, and rests when the
// project has nothing to do since its last delivery.
func workIsOver(ctx context.Context, tx *sql.Tx, message Message) (over, rests bool, err error) {
	if !message.handled {
		return false, false, nil
	}
	if message.Instead == "" && strings.HasPrefix(message.TargetMemberID, "worker:") {
		err = tx.QueryRowContext(ctx, "SELECT NOT EXISTS(SELECT 1 FROM project_members WHERE id=? AND json_extract(CAST(data AS TEXT),'$.state')<>'offline')", message.TargetMemberID).Scan(&over)
		return over, false, err
	}
	err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM messages d JOIN messages m ON m.id=? WHERE d.channel_id=m.channel_id AND d.kind='delivery' AND d.seq>m.seq
 AND (m.edited_at='' OR julianday(d.created_at)>julianday(m.edited_at)))
,EXISTS(SELECT 1 FROM projects p JOIN channels c ON c.project_id=p.id WHERE c.id=? AND p.status='done' AND p.milestone_index>0)`,
		message.ID, message.ChannelID).Scan(&over, &rests)
	return over, rests, err
}

// changed keeps when the operator edited or deleted a message. When an agent has it, that
// waits for an agent like a new message, or, without tell, for nobody.
func changed(ctx context.Context, tx *sql.Tx, message Message, at string, tell bool) error {
	had := message.had()
	_, err := tx.ExecContext(ctx, "UPDATE messages SET edited_at=?,consumed_before=? WHERE id=?", at, had, message.ID)
	if err != nil || !had || message.ChannelID == ShopID && tell {
		return err
	}
	if !tell {
		_, err = markInput(ctx, tx, message.ID)
		return err
	}
	_, err = tx.ExecContext(ctx, "DELETE FROM handled_inputs WHERE message_id=?", message.ID)
	if message.Deleted && message.With != "" {
		with, withErr := queryMessage(ctx, tx, "WHERE m.id=?", message.With)
		if err = errors.Join(err, withErr); !with.had() { // so nobody hears of that row, and this one's agent does
			err = errors.Join(err, note(ctx, tx, message, "'$.Instead','','$.With',''"))
		}
	}
	return errors.Join(err, note(ctx, tx, message, "'$.Read',json('false'),'$.Told',0"))
}

func (s *Store) PinMessage(ctx context.Context, id string, on bool) (Message, error) {
	return s.mutateMessage(ctx, id, func(tx *sql.Tx, message Message) error {
		if message.Deleted {
			return ErrInvalid
		}
		_, err := tx.ExecContext(ctx, "UPDATE messages SET pinned=? WHERE id=?", on, message.ID)
		return err
	})
}

// ReactMessage puts an emoji on a message or takes it off. An agent's is saved
// with its name behind it. The operator's on an open question answers it.
func (s *Store) ReactMessage(ctx context.Context, id string, reaction Reaction, on bool) (Message, error) {
	emoji := reaction.Emoji
	if emoji == "" || len(emoji) > 64 || strings.IndexFunc(emoji, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) || r == utf8.RuneError }) >= 0 {
		return Message{}, ErrInvalid
	}
	return s.mutateMessage(ctx, id, func(tx *sql.Tx, message Message) error {
		if message.Deleted {
			return ErrInvalid
		}
		if reaction.By != "" && message.ID != id {
			return nil // an agent's stays on the row it has read
		}
		if on && reaction.By == "" && message.Card.AgentQuestion() && message.Card.Answered == "" {
			answer, err := insertMessage(ctx, tx, answerTo(message, Message{
				ClientID: "react:" + id, ChannelID: message.ChannelID, Author: Author{Kind: "operator", ID: OperatorID, Name: operator().Name}, Kind: "text", Text: emoji,
			}, emoji))
			if err == nil {
				err = answerAgentQuestion(ctx, tx, message, answer)
			}
			if err != nil {
				return err
			}
		}
		emoji := strings.TrimSpace(emoji + " " + reaction.By)
		if on {
			_, err := tx.ExecContext(ctx, "INSERT OR IGNORE INTO message_reactions(message_id,emoji) VALUES(?,?)", message.ID, emoji)
			return err
		}
		_, err := tx.ExecContext(ctx, "DELETE FROM message_reactions WHERE message_id=? AND emoji=?", message.ID, emoji)
		return err
	})
}

// mutateMessage changes a message on each of its rows: the chat shows the
// operator's to several agents as one.
func (s *Store) mutateMessage(ctx context.Context, id string, change func(*sql.Tx, Message) error) (Message, error) {
	if id == "" {
		return Message{}, ErrInvalid
	}
	return writeValue(ctx, s, func(tx *sql.Tx) (Message, error) {
		message, err := queryMessage(ctx, tx, "WHERE m.id=?", id)
		if err != nil {
			return Message{}, err
		}
		rows, err := sentRows(ctx, tx, message)
		if err != nil {
			return Message{}, err
		}
		for _, row := range rows {
			if err := change(tx, row); err != nil {
				return Message{}, err
			}
			row, err = queryMessage(ctx, tx, "WHERE m.id=?", row.ID)
			if err != nil {
				return Message{}, err
			}
			if err := addEvent(ctx, tx, row.ChannelID, "message.updated", row); err != nil {
				return Message{}, err
			}
			if row.ID == id {
				message = row
			}
			// Refresh visible quote projections when a source text changes.
			if row.Edited != nil || row.Deleted {
				replies, err := queryMessages(ctx, tx, "WHERE m.reply_to=?", row.ID)
				if err != nil {
					return Message{}, err
				}
				for _, reply := range replies {
					if err := addEvent(ctx, tx, reply.ChannelID, "message.updated", reply); err != nil {
						return Message{}, err
					}
				}
			}
		}
		return message, nil
	})
}

func (s *Store) MarkMessageUnread(ctx context.Context, id string) (Channel, error) {
	return writeValue(ctx, s, func(tx *sql.Tx) (Channel, error) {
		var channelID string
		var seq int64
		if err := tx.QueryRowContext(ctx, "SELECT channel_id,seq FROM messages WHERE id=?", id).Scan(&channelID, &seq); err != nil {
			return Channel{}, recordError(err)
		}
		if _, err := tx.ExecContext(ctx, `
INSERT INTO read_positions(channel_id,seq,unread_anchor) VALUES(?,?,?)
ON CONFLICT(channel_id) DO UPDATE SET seq=excluded.seq,unread_anchor=excluded.unread_anchor`,
			channelID, seq-1, seq); err != nil {
			return Channel{}, err
		}
		channel, err := lookupChannel(ctx, tx, channelID)
		if err != nil {
			return Channel{}, err
		}
		return channel, addEvent(ctx, tx, channelID, "channel.updated", channel)
	})
}
