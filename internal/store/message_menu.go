package store

import (
	"context"
	"database/sql"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

func (s *Store) EditMessage(ctx context.Context, id, text string) (Message, error) {
	if strings.TrimSpace(text) == "" {
		return Message{}, ErrInvalid
	}
	return s.mutateMessage(ctx, id, func(tx *sql.Tx, message Message) error {
		if message.Author.Kind != "operator" || message.Deleted || message.Action != nil {
			return ErrInvalid
		}
		_, err := tx.ExecContext(ctx, `
UPDATE messages SET body=?,edited_at=?,consumed_before=(consumed_before OR EXISTS(SELECT 1 FROM handled_inputs WHERE message_id=?))
WHERE id=?`, text, time.Now().UTC().Format(time.RFC3339Nano), message.ID, message.ID)
		return err
	})
}

func (s *Store) DeleteMessage(ctx context.Context, id string) (Message, error) {
	return s.mutateMessage(ctx, id, func(tx *sql.Tx, message Message) error {
		if message.Author.Kind != "operator" || message.Action != nil {
			return ErrInvalid
		}
		_, err := tx.ExecContext(ctx, `
UPDATE messages SET deleted=1,pinned=0,edited_at=?,consumed_before=(consumed_before OR EXISTS(SELECT 1 FROM handled_inputs WHERE message_id=?))
WHERE id=? AND NOT deleted`, time.Now().UTC().Format(time.RFC3339Nano), message.ID, message.ID)
		return err
	})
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
