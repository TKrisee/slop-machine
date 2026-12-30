package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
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
	Told           int          `json:",omitempty"`
	Read           bool         `json:",omitempty"`
}

func projectMember(ctx context.Context, q querier, projectID, memberID string) (Member, error) {
	return readRecord[Member](q.QueryRowContext(ctx,
		"SELECT data FROM project_members WHERE id=? AND project_id=?", memberID, projectID))
}

// HeardAs names what an agent hears: this row or the one in its place, as the operator
// last changed it. So whoever has a message hears of an edit or a deletion like of a
// new one.
func (m Message) HeardAs() string { return cmp.Or(m.With, m.ID) + "@" + m.changed() }

func (m Message) changed() string {
	if m.Edited == nil {
		return ""
	}
	return m.Edited.At.Format(time.RFC3339Nano)
}

// Unchanged are those of the messages that are in the queue as they were heard.
func Unchanged(messages, queue []Message) []Message {
	return slices.DeleteFunc(slices.Clone(messages), func(m Message) bool {
		return !slices.ContainsFunc(queue, func(now Message) bool { return now.HeardAs() == m.HeardAs() })
	})
}

// Beside reports a command that changes nothing in the project, and what another
// project's Lead asks: only the operator can make work of that. The Lead answers it
// beside the work.
func (m Message) Beside() bool {
	return m.Asks() || slices.Contains([]string{"status", "how", "why", "teach", "learn", "approved"}, m.Skill)
}

// For reports whether the message is this member's to have. One that it was told of
// twice is the Lead's, and so is a deleted one that the Lead has.
func (m Message) For(member string) bool {
	return m.TargetMemberID == member && m.Told < 2 && !(m.Deleted && m.Instead != "")
}

// had reports whether an agent has the message, or had what it was.
func (m Message) had() bool {
	return m.handled || m.read || m.Told > 0 || m.Edited != nil && m.Edited.ConsumedBefore
}

// gone reports a message that the operator deleted before any agent had read it.
func (m Message) gone() bool { return m.Deleted && !m.Edited.ConsumedBefore }

// Wakes reports whether this member goes on with the message when its work rests.
func (m Message) Wakes(member string) bool { return m.For(member) && !m.Beside() && !m.Deleted }

// Says reports whether the chat says this about who answers the message, with
// why empty when it is the agent the message names. See answeredInstead.
func (m Message) Says(why string) bool {
	return m.Author.Kind != "operator" || m.TargetMemberID == "" || m.Instead == why
}

// heard returns the rows that an agent has with this message, by its ID or as it heard it
// (HeardAs), and whether that is still how the message is. If not, the rows say that
// somebody had read what they were, so what they are now waits for an agent too. The
// Shop goes on with a request as it read it.
func heard(ctx context.Context, tx *sql.Tx, what string) (rows []Message, now bool, err error) {
	message, now, err := asHeard(ctx, tx, what)
	if err != nil {
		return nil, false, err
	}
	rows, err = sentRows(ctx, tx, message)
	rows = slices.DeleteFunc(rows, func(row Message) bool { return row.HeardAs() != message.HeardAs() })
	for _, row := range rows {
		if !now {
			err = errors.Join(err, wasRead(ctx, tx, row))
		}
	}
	return rows, now, err
}

func asHeard(ctx context.Context, tx *sql.Tx, what string) (message Message, now bool, err error) {
	id, changed, exact := strings.Cut(what, "@")
	message, err = queryMessage(ctx, tx, "WHERE m.id=?", id)
	return message, !exact || changed == message.changed() || message.ChannelID == ShopID, err
}

func wasRead(ctx context.Context, tx *sql.Tx, message Message) error {
	_, err := tx.ExecContext(ctx, "UPDATE messages SET consumed_before=1 WHERE id=?", message.ID)
	return errors.Join(err, note(ctx, tx, message, "'$.Read',json('false')"))
}

// Heard keeps that an agent has these messages (HeardAs), which stay in the queue. It
// reports whether all of them are still like that.
func (s *Store) Heard(ctx context.Context, messages ...string) (all bool, err error) {
	err = s.write(ctx, func(tx *sql.Tx) error {
		all = true
		for _, what := range messages {
			rows, now, err := heard(ctx, tx, what)
			for _, row := range rows {
				if now && row.Author.Kind == "operator" && !row.read { // nobody else can change theirs
					err = errors.Join(err, note(ctx, tx, row, "'$.Read',json('true')"))
				}
			}
			if all = all && now; err != nil {
				return err
			}
		}
		return nil
	})
	return all && err == nil, err
}

// sentRows are all rows of the message that this is one of.
func sentRows(ctx context.Context, q querier, message Message) ([]Message, error) {
	first := cmp.Or(message.CopyOf, message.ID)
	return queryMessages(ctx, q, "WHERE m.channel_id=? AND m.seq>=coalesce((SELECT seq FROM messages WHERE id=?),0) AND "+sentOfM+"=? ORDER BY m.seq", message.ChannelID, first, first)
}

// answeredInstead keeps on the operator's message why the Lead answers it and not
// the agent it names, or that this agent gets it after all, with why empty. Of the
// rows of one message the Lead answers one, and the others with it (With). When it
// has done so already, this row counts as handled too.
func answeredInstead(ctx context.Context, tx *sql.Tx, id, why string) error {
	message, err := queryMessage(ctx, tx, "WHERE m.id=?", id)
	if err != nil || message.handled {
		return err
	}
	rows, err := sentRows(ctx, tx, message)
	if err != nil {
		return err
	}
	var with Message
	for _, row := range rows {
		if why != "" && row.ID != message.ID && row.With == "" && !row.gone() && (row.Instead != "" || strings.HasPrefix(row.TargetMemberID, "lead:")) {
			with = row
		}
	}
	if err := note(ctx, tx, message, "'$.Instead',?,'$.With',?", why, with.ID); err != nil {
		return err
	}
	switch {
	case why == "":
		return freed(ctx, tx, message, rows)
	case with.handled:
		_, err = markInput(ctx, tx, message.ID)
	}
	return err
}

// InputsFor has the chat say who answers each message, before anyone gets it: why is
// what answeredInstead keeps. It returns what is pending then, without the rows that
// the Lead answers with another one.
func (s *Store) InputsFor(ctx context.Context, why func(Message) string) ([]Message, error) {
	for { // one that changes can change others
		pending, err := s.PendingProjectInputs(ctx)
		instead := map[string]string{}
		for _, message := range pending {
			if said := why(message); (message.waits() || message.Deleted) && !message.Says(said) {
				instead[message.ID] = said
			}
		}
		if err != nil || len(instead) == 0 {
			return slices.DeleteFunc(pending, func(m Message) bool { return m.With != "" }), err
		}
		if err := s.write(ctx, func(tx *sql.Tx) (err error) { // at once: the Lead reads all the names or none
			for _, message := range pending {
				if said, changes := instead[message.ID]; changes {
					err = errors.Join(err, answeredInstead(ctx, tx, message.ID, said))
				}
			}
			return err
		}); err != nil {
			return nil, err
		}
	}
}

// NamesOf is who a message is for, as an agent reads it, with those that the Lead
// answers in the same message.
func (s *Store) NamesOf(ctx context.Context, projectID string, message Message) string {
	rows, _ := sentRows(ctx, s.db, message)
	var names []string
	for _, row := range rows {
		if row.ID != message.ID && row.With != message.ID {
			continue
		}
		name := "someone who left"
		member, err := s.Member(ctx, projectID, row.TargetMemberID)
		if strings.HasPrefix(row.TargetMemberID, "lead:") && errors.Is(err, ErrNotFound) {
			member, err = otherLead(ctx, s.db, projectID, row.TargetMemberID)
			member.State = "idle"
		}
		if err == nil {
			name = member.Name
			if member.State == "offline" && member.Kind != "reviewer" {
				name += " (finished)"
			}
		}
		names = append(names, name)
	}
	return strings.Join(names, ", ")
}

// TakenByWorker counts a message as handled by the worker it is for, also when
// the Lead was to answer it before. What the operator wrote waits on for its answer.
func (s *Store) TakenByWorker(ctx context.Context, what string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		message, now, err := asHeard(ctx, tx, what)
		if err != nil {
			return err
		}
		if !now {
			return wasRead(ctx, tx, message)
		}
		if message.Instead != "" {
			rows, err := sentRows(ctx, tx, message)
			if err := errors.Join(err, note(ctx, tx, message, "'$.Instead','','$.With',''"), freed(ctx, tx, message, rows)); err != nil {
				return err
			}
		}
		if message.waits() && message.Action == nil { // a press on their question says all
			err = note(ctx, tx, message, "'$.Told',?", message.Told+1)
		}
		_, marked := markInput(ctx, tx, message.ID)
		return errors.Join(err, marked)
	})
}

// owed are the operator's messages that a worker has and hasn't answered (Told).
const owed = `m.author_kind='operator' AND NOT m.deleted AND json_extract(CAST(m.interaction AS TEXT),'$.TargetMemberID')=? AND json_extract(CAST(m.interaction AS TEXT),'$.Told')>0
 AND coalesce(json_extract(CAST(m.interaction AS TEXT),'$.Instead'),'')='' AND EXISTS(SELECT 1 FROM handled_inputs WHERE message_id=m.id)`

// sameAs reports whether both are rows of one message to several agents, which the
// chat shows once.
func (m Message) sameAs(other Message) bool {
	return cmp.Or(m.CopyOf, m.ID) == cmp.Or(other.CopyOf, other.ID)
}

// told keeps on those messages that a worker owes an answer how often it was told of
// them, with 0 times that it has answered. It returns the numbers of those it wasn't
// told of that often.
func told(ctx context.Context, tx *sql.Tx, worker string, times int, those func(Message) bool) (numbers []string, err error) {
	messages, err := queryMessages(ctx, tx, "WHERE "+owed+" ORDER BY m.seq", worker)
	for _, message := range messages {
		if message.Told != times && those(message) {
			numbers = append(numbers, fmt.Sprintf("#%d", message.Seq))
			err = errors.Join(err, note(ctx, tx, message, "'$.Told',?", times))
		}
	}
	return numbers, err
}

// Remind returns the numbers of the operator's messages that a worker has and hasn't
// answered, each once: it is told of them again, and if that doesn't help, the Lead
// answers once the worker's run has ended. No worker is told more than twice, also
// when its runs end early.
func (s *Store) Remind(ctx context.Context, worker string) ([]string, error) {
	return writeValue(ctx, s, func(tx *sql.Tx) ([]string, error) {
		return told(ctx, tx, worker, 2, func(Message) bool { return true })
	})
}

// handBack has what a worker hasn't answered wait for someone again, as its run ended.
func handBack(ctx context.Context, tx *sql.Tx, worker string) error {
	_, err := tx.ExecContext(ctx, "DELETE FROM handled_inputs WHERE message_id IN (SELECT m.id FROM messages m WHERE "+owed+")", worker)
	return err
}

// note changes what a row keeps of how it is answered, by JSON path and value.
func note(ctx context.Context, tx *sql.Tx, message Message, set string, values ...any) error {
	if _, err := tx.ExecContext(ctx, "UPDATE messages SET interaction=json_set(coalesce(CAST(interaction AS TEXT),'{}'),"+set+") WHERE id=?", append(values, message.ID)...); err != nil {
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
			err = errors.Join(err, note(ctx, tx, row, "'$.Instead','','$.With',''"))
		}
	}
	return err
}
