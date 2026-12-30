package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
)

// ChatPost is a message a project member writes in the project chat, to
// everyone or to the one member it names. Detail is what only another agent
// needs; the chat shows it folded. A post with a ClientID is made once. A
// Given one doesn't wait for its member, who has it from the app. On is the
// number of the message it answers. An emoji alone goes on that message
// instead and wakes nobody. Collection names files of the chat by ID, each
// with the name it gets in the download.
type ChatPost struct {
	ProjectID, From, To, ClientID, Text, Detail string
	Files                                       []WorkerAttachment
	Given                                       bool
	On                                          int64
	Ask                                         []string // answers the operator can press; makes it a question
	Collection                                  []Attachment
}

var emojiOnly = regexp.MustCompile(`^\p{So}[\p{So}\p{Sk}\x{200D}\x{FE0F}]{0,10}$`)

// IsEmoji says whether a text is one emoji and nothing else.
func IsEmoji(text string) bool { return emojiOnly.MatchString(strings.TrimSpace(text)) }

// ChatMembers are the project's current members: the Lead, and the workers of
// the milestone's parts, whether they are waiting, running or finished. The Lead
// can also write to those of the connected projects.
func (s *Store) ChatMembers(ctx context.Context, projectID, reader string) ([]Member, error) {
	members, err := chatMembers(ctx, s.db, projectID)
	if err != nil || reader != idleLead(projectID).ID {
		return members, err
	}
	others, err := otherLeads(ctx, s.db, projectID)
	return append(members, slices.DeleteFunc(others, func(m Member) bool { return m.State == "offline" })...), err
}

func chatMembers(ctx context.Context, q querier, projectID string) ([]Member, error) {
	return readRecords[Member](ctx, q, `
SELECT m.data FROM project_members m
LEFT JOIN project_parts p ON m.id='worker:'||p.id
WHERE m.project_id=? AND (p.id IS NULL AND m.id NOT LIKE 'worker:%' OR
 p.milestone>=(SELECT milestone FROM project_projection_heads WHERE project_id=m.project_id) AND json_extract(CAST(p.data AS TEXT),'$.status')<>'cancelled')
ORDER BY p.rowid IS NOT NULL,p.rowid`, projectID)
}

// Post saves a member's message in the project chat, where the operator reads
// it. When it is for a member, it returns for the sender when that one gets it. The
// message stays among the pending inputs until that member has it. One for the
// Reviewer doesn't: it reads what its worker wrote when it looks. Neither does the
// Lead's to a member that has finished, whose messages the Lead answers. One to another
// project's Lead waits in that project's chat (toOtherLead).
func (s *Store) Post(ctx context.Context, in ChatPost) (message Message, gets string, err error) {
	if strings.TrimSpace(in.Text) == "" {
		return Message{}, "", ErrInvalid
	}
	var answers *ReplyRef
	var on Message
	if in.On != 0 {
		var err error
		on, err = s.Numbered(ctx, in.ProjectID, in.On)
		if errors.Is(err, ErrDeleted) {
			return Message{}, "", err
		}
		if err == nil && on.Action != nil && on.Action.OptionID != "" { // the chat shows a press on its card
			on, err = s.Message(ctx, on.Action.SourceMessageID)
		}
		if err == nil && in.Detail == "" && len(in.Files) == 0 && IsEmoji(in.Text) {
			author, err := s.Member(ctx, in.ProjectID, in.From)
			if err == nil {
				on, err = s.ReactMessage(ctx, on.ID, Reaction{Emoji: strings.TrimSpace(in.Text), By: author.Name}, true)
			}
			if err == nil {
				_, err = writeValue(ctx, s, func(tx *sql.Tx) ([]string, error) { return told(ctx, tx, in.From, 0, on.sameAs) })
			}
			return on, "", err
		}
		if err == nil && on.ForAgent() { // nobody answers a press on Resume: the customer wrote nothing
			answers = replyTo(on)
		}
	}
	message, err = writeValue(ctx, s, func(tx *sql.Tx) (Message, error) {
		_, channel, err := lookupProjectChannel(ctx, tx, in.ProjectID)
		if err != nil {
			return Message{}, err
		}
		if in.ClientID != "" {
			if existing, err := messageByClient(ctx, tx, channel.ID, in.From, in.ClientID); !errors.Is(err, ErrNotFound) {
				return existing, err
			}
		}
		author, err := projectMember(ctx, tx, in.ProjectID, in.From)
		if err != nil {
			return Message{}, err
		}
		message := Message{ChannelID: channel.ID, ClientID: in.ClientID, Kind: "text", Text: strings.TrimSpace(in.Text), Detail: strings.TrimSpace(in.Detail), ReplyTo: answers,
			Author: Author{ID: author.ID, Kind: author.Kind, Name: author.Name, Provider: author.Provider, Model: author.Model}}
		for _, file := range in.Collection {
			err := tx.QueryRowContext(ctx, "SELECT mime,size,kind FROM attachments WHERE id=? AND channel_id=? AND message_id IS NOT NULL", file.ID, channel.ID).Scan(&file.MIME, &file.Size, &file.Kind)
			if err != nil {
				return Message{}, recordError(err)
			}
			file.URL = "/api/attachments/" + file.ID
			message.Collection = append(message.Collection, file)
		}
		if len(in.Ask) != 0 {
			card := &QuestionCard{Question: message.Text}
			for i, label := range in.Ask {
				card.Options = append(card.Options, QuestionOption{ID: fmt.Sprint(i + 1), Label: label})
			}
			message.Kind, message.MentionsMe, message.Card = "question", true, &MessageCard{Type: "question", QuestionCard: card}
		}
		if in.To == "" && len(in.Ask) == 0 && author.Kind == "lead" && on.Asks() {
			in.To = on.Author.ID // whose question it answers
		}
		var target Member
		var about Message // what another project's Lead asked and this answers
		if in.To != "" {
			if target, err = addressee(ctx, tx, in, author); err != nil {
				return Message{}, err
			}
			message.TargetMemberID = target.ID
			if about, err = asked(ctx, tx, message); err != nil {
				return Message{}, err
			}
		}
		// An agent often ends its turn with the words it just posted itself,
		// which come without a client ID.
		last, err := queryMessage(ctx, tx, "WHERE m.channel_id=? AND m.author_id=? AND coalesce(json_extract(CAST(m.interaction AS TEXT),'$.TargetMemberID'),'')=? ORDER BY m.seq DESC LIMIT 1", channel.ID, in.From, message.TargetMemberID)
		if err == nil && in.ClientID != "" && last.ClientID == "" && last.Text == message.Text {
			return last, nil
		}
		message, err = insertWorkerMessage(ctx, tx, channel.ID, message, in.Files)
		if err == nil && message.Card != nil {
			err = insertInbox(ctx, tx, message, "question", "Question from "+author.Name)
		}
		if err == nil && target.ID != "" && target.ProjectID != in.ProjectID {
			gets, err = toOtherLead(ctx, tx, message, about, target)
			return message, err
		}
		if err == nil && (in.Given || target.Kind == "reviewer" || author.Kind == "lead" && target.State == "offline") {
			_, err = markInput(ctx, tx, message.ID)
		}
		gets = target.gets(author)
		if err == nil && target.ID == "" && in.On != 0 { // what came before it is answered with it
			_, err = told(ctx, tx, in.From, 0, func(m Message) bool { return m.Seq < on.Seq || on.sameAs(m) })
		}
		return message, err
	})
	return message, gets, err
}

// addressee is the member that a post names. The Lead can also name another project's.
func addressee(ctx context.Context, q querier, in ChatPost, author Member) (Member, error) {
	members, err := chatMembers(ctx, q, in.ProjectID)
	if err != nil {
		return Member{}, err
	}
	members = slices.DeleteFunc(members, func(m Member) bool { return m.ID == in.From })
	name := strings.TrimPrefix(in.To, "@")
	index := slices.IndexFunc(members, func(m Member) bool { return m.ID == in.To || strings.EqualFold(m.Name, name) })
	switch {
	case index < 0 && author.Kind == "lead" && (strings.HasPrefix(name, "lead:") || strings.HasPrefix(strings.ToLower(name), strings.ToLower(leadOf))):
		return otherLead(ctx, q, in.ProjectID, name)
	case index < 0:
		return Member{}, fmt.Errorf("%w: %s is not in this chat; write to %s, or to nobody by name for the customer", ErrInvalid, in.To, memberNames(members))
	case members[index].Kind == "tester" || members[index].Kind == "reviewer" && author.Kind != "worker":
		return Member{}, fmt.Errorf("%w: the %s takes no messages; you read what it finds", ErrInvalid, members[index].Name)
	}
	return members[index], nil
}

// gets says for the sender when this member of the project gets its message, or nothing
// when it is for nobody by name.
func (m Member) gets(from Member) string {
	switch {
	case m.ID == "":
		return ""
	case m.Kind == "reviewer":
		return "The Reviewer reads it when it looks again."
	case m.State == "waiting":
		return m.Name + " hasn't started and gets it with its assignment."
	case m.State == "offline" && from.Kind == "lead":
		return m.Name + " has finished and won't act on it. Plan the work if it is still needed."
	case m.State == "offline":
		return m.Name + " has finished its part, so the Lead answers you."
	}
	return m.Name + " gets it right away. Go on with your work; an answer reaches you in this turn."
}

// Numbered is the message with this number in a project's chat. For one that the
// operator deleted it returns ErrDeleted.
func (s *Store) Numbered(ctx context.Context, projectID string, number int64) (Message, error) {
	message, err := queryMessage(ctx, s.db, "WHERE m.seq=? AND m.channel_id=(SELECT id FROM channels WHERE project_id=? AND part_id IS NULL)", number, projectID)
	if message.Deleted {
		err = ErrDeleted
	}
	return message, err
}

// AnswerTo is what a member, or the operator, last wrote on a message, on
// whichever of its rows, or empty.
func (s *Store) AnswerTo(ctx context.Context, messageID, member string) (string, error) {
	answer, err := queryMessage(ctx, s.db, "WHERE "+sentOfR+"=(SELECT "+sentOfM+" FROM messages m WHERE m.id=?) AND m.author_id=? AND m.body<>'' AND NOT m.deleted ORDER BY m.seq DESC LIMIT 1", messageID, member)
	if errors.Is(err, ErrNotFound) {
		err = nil
	}
	return answer.Text, err
}

// OthersAnswer is what another agent last answered the operator's message with
// this number, or the one that the message with it is about, unless the member
// has answered it too.
func (s *Store) OthersAnswer(ctx context.Context, projectID string, number int64, member string) (Message, error) {
	answer, err := queryMessage(ctx, s.db, `
WHERE m.reply_to=(SELECT CASE author_kind WHEN 'operator' THEN id ELSE reply_to END FROM messages WHERE seq=? AND channel_id=(SELECT id FROM channels WHERE project_id=? AND part_id IS NULL))
 AND m.author_kind IN ('lead','worker') AND NOT m.deleted AND coalesce(json_extract(CAST(m.interaction AS TEXT),'$.TargetMemberID'),'')=''
 AND NOT EXISTS(SELECT 1 FROM messages own WHERE own.reply_to=m.reply_to AND own.author_id=?)
ORDER BY m.seq DESC LIMIT 1`, number, projectID, member)
	if errors.Is(err, ErrNotFound) {
		err = nil
	}
	return answer, err
}

func memberNames(members []Member) string {
	names := make([]string, len(members))
	for i, member := range members {
		names[i] = member.Name
	}
	return strings.Join(names, ", ")
}

// ChatLog is the latest of what people and agents wrote in the project chat,
// oldest first: all of it, or only what was written to or by one member or
// contains a text. A press on Stop, Pause or Resume concerns every member,
// and whoever looks for one finds them all, so that nobody takes a pause that is
// over for a current one. A deleted message is in it when an agent had read it: any of
// them can go by it still.
func (s *Store) ChatLog(ctx context.Context, projectID, member, find string, limit int) ([]Message, error) {
	messages, err := queryMessages(ctx, s.db, `
JOIN channels c ON c.id=m.channel_id
WHERE c.project_id=? AND c.part_id IS NULL AND (NOT m.deleted OR m.consumed_before) AND m.kind IN ('text','question','delivery') AND (m.body<>'' OR EXISTS(SELECT 1 FROM attachments a WHERE a.message_id=`+sentOfM+`))
AND coalesce(json_extract(CAST(m.interaction AS TEXT),'$.Action.kind'),'')<>'remove'
AND (?='' OR m.author_id=? OR json_extract(CAST(m.interaction AS TEXT),'$.TargetMemberID')=?
 OR json_extract(CAST(m.interaction AS TEXT),'$.Action.kind') IN ('stop','pause','pause-now','resume'))
AND instr(CASE WHEN json_extract(CAST(m.interaction AS TEXT),'$.Action.kind') IN ('stop','pause','pause-now','resume') THEN '/stop /pause /pause-now pause now /resume' ELSE lower(m.body) END,lower(?))>0 ORDER BY m.seq DESC LIMIT ?`, projectID, member, member, member, find, limit)
	slices.Reverse(messages)
	return messages, errors.Join(err, s.readBy(ctx, messages))
}

// readBy keeps that an agent has what the operator wrote in these messages.
func (s *Store) readBy(ctx context.Context, messages []Message) error {
	var news []string
	for _, message := range messages {
		if message.Author.Kind == "operator" && message.Action == nil && !message.Deleted && !message.handled && !message.read {
			news = append(news, message.HeardAs())
		}
	}
	if len(news) == 0 {
		return nil
	}
	_, err := s.Heard(ctx, news...)
	return err
}

// FileLog is what the project chat says about its files: the messages that
// came with some, and what the operator wrote. They often say what they think
// of a picture without replying to it.
func (s *Store) FileLog(ctx context.Context, projectID string, before int64, limit int) ([]Message, error) {
	messages, err := queryMessages(ctx, s.db, `
JOIN channels c ON c.id=m.channel_id
WHERE c.project_id=? AND c.part_id IS NULL AND NOT m.deleted AND (?=0 OR m.seq<?)
AND `+firstHere+` AND (m.author_kind='operator' AND m.body<>'' OR EXISTS(SELECT 1 FROM attachments a WHERE a.message_id=`+sentOfM+`))
ORDER BY m.seq DESC LIMIT ?`, projectID, before, before, limit)
	slices.Reverse(messages)
	return messages, errors.Join(err, s.readBy(ctx, messages))
}

// Answers are the agents' questions the operator answered, with the answer.
func (s *Store) Answers(ctx context.Context, projectID string) ([]QuestionCard, error) {
	return readRecords[QuestionCard](ctx, s.db, `
SELECT m.card FROM messages m JOIN channels c ON c.id=m.channel_id
WHERE c.project_id=? AND m.kind='question' AND json_extract(CAST(m.card AS TEXT),'$.answerMessageId')<>''
AND coalesce(json_extract(CAST(m.card AS TEXT),'$.permission'),json_extract(CAST(m.card AS TEXT),'$.changes'),
 json_extract(CAST(m.card AS TEXT),'$.start')) IS NULL ORDER BY m.seq`, projectID)
}

// Member is one member of a project.
func (s *Store) Member(ctx context.Context, projectID, memberID string) (Member, error) {
	return projectMember(ctx, s.db, projectID, memberID)
}
