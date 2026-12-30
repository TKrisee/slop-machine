package store

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"slices"
	"strings"
	"time"
)

// sentOfM is the first row of the message that row m is one of, which has its
// files. sentOfR is the same for r, the one m replies to.
const (
	sentOfM = `coalesce(json_extract(CAST(m.interaction AS TEXT),'$.CopyOf'),m.id)`
	sentOfR = `coalesce(json_extract(CAST(r.interaction AS TEXT),'$.CopyOf'),r.id)`
	// Only another project's Lead has a copy whose first row is in another chat.
	firstHere = "(m.id=" + sentOfM + " OR m.author_kind='lead')"
)

const messageColumns = `m.id,coalesce(m.client_id,''),m.channel_id,m.author_kind,m.author_id,m.author_name,m.author_provider,m.author_model,
m.created_at,m.kind,m.body,m.ping,m.mentions_me,m.seq,m.card,coalesce(m.linked_channel_id,''),
coalesce((SELECT part_id FROM channels WHERE id=m.channel_id),''),
m.interaction,m.detail,
EXISTS(SELECT 1 FROM handled_inputs WHERE message_id=m.id),
m.pinned,m.deleted,m.edited_at,m.consumed_before,
coalesce(r.id,''),coalesce(r.seq,0),coalesce(r.author_name,''),coalesce(r.author_kind,''),coalesce(nullif(r.body,''),'/'||nullif(json_extract(CAST(r.interaction AS TEXT),'$.Skill'),''),''),coalesce(r.deleted,0),
EXISTS(SELECT 1 FROM attachments WHERE message_id=` + sentOfR + ` AND NOT r.deleted),
(SELECT json_group_array(json_object('id',id,'name',name,'mime',mime,'kind',kind,'size',size,'url','/api/attachments/'||id))
 FROM (SELECT * FROM attachments WHERE message_id=` + sentOfM + ` AND NOT m.deleted ORDER BY position)),
(SELECT json_group_array(emoji) FROM (SELECT emoji FROM message_reactions WHERE message_id=m.id ORDER BY emoji))`

const messageJoin = ` FROM messages m LEFT JOIN messages r ON r.id=m.reply_to `

func scanMessage(row scanner) (Message, error) {
	var message Message
	var date, editedAt string
	var consumedBefore, replyDeleted bool
	var reactions []string
	var reply ReplyRef
	var interaction messageInteraction
	err := row.Scan(&message.ID, &message.ClientID, &message.ChannelID,
		&message.Author.Kind, &message.Author.ID, &message.Author.Name, &message.Author.Provider, &message.Author.Model,
		&date, &message.Kind, &message.Text, &message.Ping, &message.MentionsMe, &message.Seq, asJSON{&message.Card}, &message.ProjectChannelID,
		&message.ThreadOf, asJSON{&interaction}, &message.Detail, &message.handled, &message.Pinned, &message.Deleted, &editedAt, &consumedBefore,
		&reply.MessageID, &reply.Seq, &reply.AuthorName, &reply.AuthorKind, &reply.Excerpt, &replyDeleted, &reply.HasAttachment, asJSON{&message.Attachments}, asJSON{&reactions})
	if err != nil {
		return Message{}, recordError(err)
	}
	message.At, err = time.Parse(time.RFC3339Nano, date)
	if err != nil {
		return Message{}, err
	}
	for i := range message.Attachments {
		message.Attachments[i].place()
	}
	message.Reactions = make([]Reaction, len(reactions))
	for i, reaction := range reactions {
		message.Reactions[i].Emoji, message.Reactions[i].By, _ = strings.Cut(reaction, " ")
	}
	if editedAt != "" {
		at, err := time.Parse(time.RFC3339Nano, editedAt)
		if err != nil {
			return Message{}, err
		}
		message.Edited = &MessageEdit{At: at, ConsumedBefore: consumedBefore}
	}
	message.TargetMemberID, message.CopyOf, message.Action = interaction.TargetMemberID, interaction.CopyOf, interaction.Action
	message.Skill, message.Folder, message.Instead, message.With, message.Told = interaction.Skill, interaction.Folder, interaction.Instead, interaction.With, interaction.Told
	message.Collection, message.read = interaction.Collection, interaction.Read
	if message.Deleted {
		message.Was, message.Text, message.Skill, message.Collection = message.Text, "", "", nil
	}
	message.Waiting = message.waits() && (!message.handled || message.Told > 0 && message.Instead == "")
	if reply.MessageID != "" {
		if replyDeleted {
			reply.AuthorName, reply.Excerpt = "Unavailable", "Message unavailable"
		} else {
			reply.Excerpt = excerpt(reply.Excerpt, 160)
		}
		message.ReplyTo = &reply
	}
	return message, nil
}

// waits reports whether the chat shows that the message waits until it is
// handled, and answered by the worker that has it: one that an agent reads, and a
// press on Stop, Pause, Resume or Remove. An answer shows on its card.
func (m Message) waits() bool {
	return m.Author.Kind == "operator" && !m.IsAnswer() && !m.Deleted && m.ChannelID != ShopID
}

// IsAnswer reports whether the message answers a card, by a press or in words.
func (m Message) IsAnswer() bool { return m.Action != nil && m.Action.Kind == "answer" }

// ForAgent reports whether an agent reads the message, and not only the app.
func (m Message) ForAgent() bool { return m.Action == nil || m.Action.Kind == ChoiceAction }

// answerTo makes a message the answer to an agent's question. It goes to who
// asked. A press on a button or an emoji is a choice, which shows on the card.
func answerTo(question, message Message, pressed string) Message {
	message.ReplyTo, message.Action = replyTo(question), nil
	if message.TargetMemberID == "" && question.Author.Kind == "worker" {
		message.TargetMemberID = question.Author.ID
	}
	if pressed != "" {
		message.Action = &ProjectAction{Kind: ChoiceAction, SourceMessageID: question.ID, OptionID: pressed}
	}
	return message
}

// queryMessage reads the one message a WHERE clause selects.
func queryMessage(ctx context.Context, q querier, where string, args ...any) (Message, error) {
	return scanMessage(q.QueryRowContext(ctx, "SELECT "+messageColumns+messageJoin+where, args...))
}

// Message is one message by ID.
func (s *Store) Message(ctx context.Context, id string) (Message, error) {
	return queryMessage(ctx, s.db, "WHERE m.id=?", id)
}

// queryMessages reads every message a WHERE clause selects.
func queryMessages(ctx context.Context, q querier, where string, args ...any) ([]Message, error) {
	return queryAll(ctx, q, scanMessage, "SELECT "+messageColumns+messageJoin+where, args...)
}

// messageByClient is the message an author already sent with a client ID,
// so a retried send returns it instead of posting twice.
func messageByClient(ctx context.Context, q querier, channel, author, clientID string) (Message, error) {
	return queryMessage(ctx, q, "WHERE m.author_id=? AND m.channel_id=? AND m.client_id=?", author, channel, clientID)
}

// Send saves what the operator writes: a row for each agent it is for, or one
// for the Lead when it names none. It returns the first.
func (s *Store) Send(ctx context.Context, input SendInput) (Message, error) {
	if strings.TrimSpace(input.ClientID) == "" || input.ChannelID == "" {
		return Message{}, ErrInvalid
	}
	var written []Attachment
	if input.Typed {
		var err error
		if written, err = s.writtenFiles(ctx, input.Text); err != nil {
			return Message{}, err
		}
	}
	return writeValue(ctx, s, func(tx *sql.Tx) (Message, error) {
		channel, err := lookupChannel(ctx, tx, input.ChannelID)
		if err != nil {
			return Message{}, err
		}
		if channel.Kind == "thread" {
			return Message{}, ErrInvalid // a part's thread is its worker's record
		}
		if existing, err := messageByClient(ctx, tx, input.ChannelID, OperatorID, input.ClientID); !errors.Is(err, ErrNotFound) {
			return existing, err
		}
		if len(input.AttachmentIDs) > MaxAttachments {
			return Message{}, ErrInvalid
		}
		if strings.TrimSpace(input.Text) == "" && input.Skill == "" && input.action == nil && len(input.AttachmentIDs) == 0 {
			return Message{}, ErrInvalid
		}
		var targets []string
		for _, id := range input.TargetMemberIDs {
			if _, err := projectMember(ctx, tx, channel.ProjectID, id); err != nil {
				return Message{}, err
			}
			if !slices.Contains(targets, id) {
				targets = append(targets, id)
			}
		}
		user := operator()
		message := Message{
			ClientID: input.ClientID, ChannelID: input.ChannelID, Author: Author{Kind: "operator", ID: OperatorID, Name: user.Name},
			Kind: "text", Text: input.Text, Ping: input.Ping, Action: input.action, Skill: input.Skill,
		}
		if len(targets) != 0 {
			message.TargetMemberID = targets[0]
		}
		var answers *Message
		if input.ReplyTo != "" {
			reply, err := queryMessage(ctx, tx, "JOIN channels c ON c.id=m.channel_id WHERE m.id=? AND (m.channel_id=? OR c.project_id=?)", input.ReplyTo, input.ChannelID, channel.ProjectID)
			if err != nil {
				return Message{}, err
			}
			message.ReplyTo = replyTo(reply)
			if input.Ping && input.Skill == "" && channel.Kind == "project" && slices.Contains([]string{"worker", "reviewer", "tester"}, reply.Author.Kind) { // the page says that a skill goes to the Lead
				message.TargetMemberID = cmp.Or(message.TargetMemberID, reply.Author.ID)
			}
			if input.action != nil {
				if err := validateQuestionAnswer(reply.Card.QuestionCard, input.action.OptionID, input.Text); err != nil {
					return Message{}, err
				}
			}
			if channel.Kind == "project" && reply.Card.AgentQuestion() && reply.Card.Answered == "" && input.Skill == "" {
				pressed := ""
				if input.action != nil {
					pressed = input.action.OptionID
				}
				message, answers = answerTo(reply, message, pressed), &reply
			}
			// Commit project settings with the authenticated button press. The
			// engine still consumes the saved answer to continue its own work.
			if input.action != nil && reply.Card.projectSetting() {
				message, err = insertMessage(ctx, tx, message)
				if err != nil {
					return Message{}, err
				}
				_, err = resolveQuestion(ctx, tx, reply, message)
				return message, err
			}
		}
		if message, err = insertMessage(ctx, tx, message); err != nil {
			return Message{}, err
		}
		for position, id := range input.AttachmentIDs {
			attachment, err := claimAttachment(ctx, tx, input.ChannelID, message.ID, id, position)
			if err != nil {
				return Message{}, err
			}
			message.Attachments = append(message.Attachments, attachment)
		}
		for _, file := range written {
			if len(message.Attachments) == MaxAttachments || slices.ContainsFunc(message.Attachments, func(a Attachment) bool { return a.Path == file.Path }) {
				continue
			}
			if file, err = insertAttachment(ctx, tx, input.ChannelID, file, []byte{}, message.ID, len(message.Attachments)); err != nil {
				return Message{}, err
			}
			message.Attachments = append(message.Attachments, file)
		}
		if len(message.Attachments) != 0 {
			err = writeEvent(ctx, tx, message.Seq, message)
		}
		for _, id := range targets[min(1, len(targets)):] {
			row := message
			row.ClientID, row.CopyOf, row.TargetMemberID = "", message.ID, id
			row, saved := insertMessage(ctx, tx, row)
			row.Attachments = message.Attachments
			err = errors.Join(err, saved, writeEvent(ctx, tx, row.Seq, row))
		}
		if answers != nil {
			err = errors.Join(err, answerAgentQuestion(ctx, tx, *answers, message))
		}
		return message, err
	})
}

// SendAppMessage publishes an app-authored message to an accessible conversation.
func (s *Store) SendAppMessage(ctx context.Context, input AppMessageInput) (Message, error) {
	if input.ChannelID == "" || strings.TrimSpace(input.Text) == "" {
		return Message{}, ErrInvalid
	}
	return writeValue(ctx, s, func(tx *sql.Tx) (Message, error) {
		if _, err := lookupChannel(ctx, tx, input.ChannelID); err != nil {
			return Message{}, err
		}
		if input.ClientID != "" {
			if existing, err := messageByClient(ctx, tx, input.ChannelID, "app", input.ClientID); !errors.Is(err, ErrNotFound) {
				return existing, err
			}
		}
		message := Message{
			ChannelID: input.ChannelID, ClientID: input.ClientID,
			Author: appAuthor, Kind: "app", Text: input.Text, Detail: input.Detail, MentionsMe: input.MentionOperator,
			TargetMemberID: input.TargetMemberID, Skill: input.Skill, Folder: input.Folder,
		}
		if input.ReplyTo != "" {
			source, err := queryMessage(ctx, tx, "WHERE m.id=?", input.ReplyTo)
			if err != nil {
				return Message{}, err
			}
			message.ReplyTo = replyTo(source)
		}
		message, err := insertMessage(ctx, tx, message)
		if err != nil || !input.MentionOperator {
			return message, err
		}
		return message, insertInbox(ctx, tx, message, "mention", cmp.Or(input.Title, "Slop Machine activity"))
	})
}

func insertMessage(ctx context.Context, tx *sql.Tx, message Message) (Message, error) {
	message.ID = "message-" + rand.Text()
	message.At = time.Now().UTC()
	message.Attachments = []Attachment{}
	message.Reactions = []Reaction{}
	message.Waiting = message.waits()
	seq, err := reserveEvent(ctx, tx, message.ChannelID, "message.created")
	if err != nil {
		return Message{}, err
	}
	message.Seq = seq
	var replyID string
	if message.ReplyTo != nil {
		replyID = message.ReplyTo.MessageID
	}
	var card, interaction any // NULL
	if message.Card != nil {
		card = asJSON{message.Card}
	}
	if message.TargetMemberID != "" || message.Action != nil || message.Skill != "" || len(message.Collection) != 0 || message.Folder != "" {
		interaction = asJSON{messageInteraction{Skill: message.Skill, TargetMemberID: message.TargetMemberID, CopyOf: message.CopyOf, Action: message.Action, Collection: message.Collection, Folder: message.Folder, Instead: message.Instead}}
	}
	if _, err := tx.ExecContext(ctx, `
INSERT INTO messages(id,seq,channel_id,client_id,author_kind,author_id,author_name,created_at,kind,body,reply_to,ping,mentions_me,card,linked_channel_id,author_provider,author_model,interaction,pinned,detail)
VALUES(?,?,?,nullif(?,''),?,?,?,?,?,?,nullif(?,''),?,?,?,nullif(?,''),?,?,?,?,?)`,
		message.ID, message.Seq, message.ChannelID, message.ClientID, message.Author.Kind,
		message.Author.ID, message.Author.Name, message.At.Format(time.RFC3339Nano),
		message.Kind, message.Text, replyID, message.Ping, message.MentionsMe, card, message.ProjectChannelID,
		message.Author.Provider, message.Author.Model, interaction, message.Pinned, message.Detail); err != nil {
		return Message{}, err
	}
	if err := writeEvent(ctx, tx, seq, message); err != nil {
		return Message{}, err
	}
	if message.Author.Kind != "operator" || message.MentionsMe {
		channel, err := lookupChannel(ctx, tx, message.ChannelID)
		if err != nil {
			return Message{}, err
		}
		if err := addEvent(ctx, tx, message.ChannelID, "channel.updated", channel); err != nil {
			return Message{}, err
		}
	}
	return message, nil
}

func (s *Store) FilterMessages(ctx context.Context, channel, threadOf string, pinned bool, before int64, limit int) ([]Message, error) {
	if channel == "" || before < 0 || !validLimit(limit) {
		return nil, ErrInvalid
	}
	return readValue(ctx, s, func(tx *sql.Tx) ([]Message, error) {
		if _, err := lookupChannel(ctx, tx, channel); err != nil {
			return nil, err
		}
		return listMessages(ctx, tx, channel, threadOf, pinned, before, limit)
	})
}

// listMessages reads a channel, or with threadOf a part's thread together
// with what the project chat said to and from its worker.
func listMessages(ctx context.Context, q querier, channel, threadOf string, pinned bool, before int64, limit int) ([]Message, error) {
	messages, err := queryMessages(ctx, q, `
WHERE (m.channel_id=? AND (?='' OR 'worker:'||? IN (m.author_id,json_extract(CAST(m.interaction AS TEXT),'$.TargetMemberID')))
  OR m.channel_id=(SELECT id FROM channels WHERE part_id=nullif(?,'')))
AND (NOT ? OR m.pinned) AND (?=0 OR m.seq<?) ORDER BY m.seq DESC LIMIT ?`,
		channel, threadOf, threadOf, threadOf, pinned, before, before, limit)
	slices.Reverse(messages)
	return messages, err
}

// replyTo quotes a message in the reply to it.
func replyTo(source Message) *ReplyRef {
	if source.Text == "" && source.Skill != "" {
		source.Text = "/" + source.Skill
	}
	return &ReplyRef{MessageID: source.ID, Seq: source.Seq, AuthorName: source.Author.Name, AuthorKind: source.Author.Kind,
		Excerpt: excerpt(source.Text, 160), HasAttachment: len(source.Attachments) > 0}
}

// excerpt puts text on one line and clips it after limit characters.
func excerpt(text string, limit int) string {
	display := []rune(strings.Join(strings.Fields(text), " "))
	if len(display) > limit {
		return string(display[:limit]) + "…"
	}
	return string(display)
}
