package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// folderOption answers a card with the folder the operator chose, whose path
// is the text.
const folderOption = "folder"

// ErrButtonAnswerRequired describes typed text sent to an open button-only card.
var ErrButtonAnswerRequired = fmt.Errorf("question requires a button answer: %w", ErrInvalid)

type QuestionInput struct {
	Permission                                            *PermissionRequest
	Start                                                 *StartCard
	ChannelID, ClientID, Question, Assumption, Continuing string
	ReplyTo                                               string // the message the question is about
	Blocking, FolderPicker                                bool
	Replaces                                              bool // takes the place of the chat's open cards
	WaitingParts                                          []string
	Setup                                                 []SetupStep
	Options                                               []QuestionOption
	Changes                                               []ChangedFile
	CommitMessage                                         string
}

// replacedCard is what an open card shows once a newer one takes its place.
const replacedCard = "Replaced by the newer version below."

func (s *Store) SaveQuestion(ctx context.Context, input QuestionInput) (Message, error) {
	return writeValue(ctx, s, func(tx *sql.Tx) (Message, error) { return saveQuestion(ctx, tx, input) })
}

func saveQuestion(ctx context.Context, tx *sql.Tx, input QuestionInput) (Message, error) {
	if strings.TrimSpace(input.Question) == "" || input.ChannelID == "" || input.ClientID == "" {
		return Message{}, ErrInvalid
	}
	card := &MessageCard{Type: "question", QuestionCard: &QuestionCard{
		Permission: input.Permission, Start: input.Start, WaitingParts: input.WaitingParts,
		Question: input.Question, Setup: input.Setup, Assumption: input.Assumption, Continuing: input.Continuing,
		Blocking: input.Blocking, FolderPicker: input.FolderPicker, Options: input.Options,
		Changes: input.Changes, CommitMessage: input.CommitMessage,
	}}
	title := "Question"
	if input.Start != nil {
		title = "Ready to start"
	}
	if _, err := lookupChannel(ctx, tx, input.ChannelID); err != nil {
		return Message{}, err
	}
	if existing, err := messageByClient(ctx, tx, input.ChannelID, appAuthor.ID, input.ClientID); !errors.Is(err, ErrNotFound) {
		return existing, err
	}
	if card.Permission != nil {
		project, err := permissionTarget(ctx, tx, input.ChannelID, *card.Permission)
		if err != nil {
			return Message{}, err
		}
		if card.Permission.enabled(project) {
			return Message{}, ErrNotFound
		}
	}
	message := Message{ChannelID: input.ChannelID, ClientID: input.ClientID, Author: appAuthor, Kind: card.Type, Text: input.Question, Card: card, MentionsMe: true}
	if input.ReplyTo != "" {
		source, err := queryMessage(ctx, tx, "WHERE m.id=? AND m.channel_id=?", input.ReplyTo, input.ChannelID)
		if err != nil {
			return Message{}, err
		}
		message.ReplyTo = replyTo(source)
	}
	if input.Replaces {
		open, err := openQuestions(ctx, tx, input.ChannelID)
		if err != nil {
			return Message{}, err
		}
		for _, prior := range open {
			if prior.Author.Kind != "app" || prior.Card.connects() || prior.Card.publishes() {
				continue // what an agent asked about its own work stands, what waits to go to another project, and a version of what is finished
			}
			prior.Card.Answered = replacedCard
			if err := saveResolvedQuestion(ctx, tx, prior); err != nil {
				return Message{}, err
			}
		}
	}
	message, err := insertMessage(ctx, tx, message)
	if err != nil {
		return Message{}, err
	}
	err = insertInbox(ctx, tx, message, card.Type, title)
	if card.toolCall() {
		err = errors.Join(err, projectUpdated(ctx, tx, card.Permission.ProjectID))
	}
	return message, err
}

func validateQuestionAnswer(card *QuestionCard, optionID, text string) error {
	if card.AnswerMessageID != "" || card.Answered != "" {
		return ErrInvalid
	}
	if optionID == "" {
		if strings.TrimSpace(text) == "" {
			return ErrInvalid
		}
		if card.Permission != nil {
			return ErrButtonAnswerRequired
		}
		return nil
	}
	folder := optionID == folderOption && (card.FolderPicker || card.Start != nil) && text != ""
	if !folder && option(card, optionID) == nil {
		return ErrInvalid
	}
	return nil
}

func option(card *QuestionCard, id string) *QuestionOption {
	for i := range card.Options {
		if card.Options[i].ID == id {
			return &card.Options[i]
		}
	}
	return nil
}

func (s *Store) QueueAnswer(ctx context.Context, questionID, clientID, text, optionID string) (Message, error) {
	var channelID string
	var card MessageCard
	if err := s.db.QueryRowContext(ctx, "SELECT channel_id,card FROM messages WHERE id=? AND kind='question'", questionID).Scan(&channelID, asJSON{&card}); err != nil {
		return Message{}, recordError(err)
	}
	if card.toolCall() || card.connects() || card.publishes() {
		return s.answerCall(ctx, questionID, optionID)
	}
	chosen := option(card.QuestionCard, optionID)
	if chosen != nil {
		if grant := card.Permission; grant != nil && grant.Key != "" && optionID == allowPermission && card.Answered == "" {
			if err := s.saveCardKey(ctx, questionID, *grant, text); err != nil {
				return Message{}, err
			}
		}
		text = chosen.Label
	}
	return s.Send(ctx, SendInput{ChannelID: channelID, ClientID: clientID, Text: text, ReplyTo: questionID, Typed: chosen == nil,
		action: &ProjectAction{Kind: "answer", SourceMessageID: questionID, OptionID: optionID}})
}

func (s *Store) QueueControl(ctx context.Context, projectID, clientID, action string) (Message, error) {
	_, channel, err := lookupProjectChannel(ctx, s.db, projectID)
	if err != nil {
		return Message{}, err
	}
	switch action {
	case "pause", "pause-now", "stop":
		if err := s.write(ctx, func(tx *sql.Tx) error { return closeCalls(ctx, tx, channel.ID, pausedCall) }); err != nil {
			return Message{}, err
		}
	case "resume":
	default:
		return Message{}, ErrInvalid
	}
	return s.Send(ctx, SendInput{ChannelID: channel.ID, ClientID: clientID,
		Text: "/" + action, action: &ProjectAction{Kind: action}})
}

func (s *Store) ResolveQuestion(ctx context.Context, questionID, answerMessageID string) (Message, error) {
	return writeValue(ctx, s, func(tx *sql.Tx) (Message, error) {
		question, err := queryMessage(ctx, tx, "WHERE m.id=?", questionID)
		if err != nil {
			return Message{}, err
		}
		if _, err := lookupChannel(ctx, tx, question.ChannelID); err != nil {
			return Message{}, err
		}
		answer, err := queryMessage(ctx, tx, "WHERE m.id=?", answerMessageID)
		if err != nil {
			return Message{}, err
		}
		return resolveQuestion(ctx, tx, question, answer)
	})
}

func resolveQuestion(ctx context.Context, tx *sql.Tx, question, answer Message) (Message, error) {
	if question.Card == nil || question.Card.QuestionCard == nil || answer.ChannelID != question.ChannelID || answer.Author.ID != OperatorID {
		return Message{}, ErrInvalid
	}
	card := question.Card.QuestionCard
	// A plain chat message can answer a question too, but no permission.
	action := ProjectAction{Kind: "answer", SourceMessageID: question.ID}
	if !answer.ForAgent() {
		action = *answer.Action
	}
	if action.Kind != "answer" || action.SourceMessageID != question.ID || answer.ForAgent() && card.Permission != nil {
		return Message{}, ErrInvalid
	}
	if card.AnswerMessageID != "" || card.Answered != "" {
		if card.AnswerMessageID == answer.ID {
			return question, nil
		}
		return Message{}, ErrInvalid
	}
	stale := ""
	if card.Permission != nil {
		err := resolvePermission(ctx, tx, question, action.OptionID)
		if errors.Is(err, ErrNotFound) {
			stale = "Too late. Nothing was changed."
			if card.Permission.Kind == "skillImport" {
				stale = "Too late. The skill was not added."
			}
		} else if err != nil {
			return Message{}, err
		} else {
			card.PermissionGranted = action.OptionID == allowPermission
		}
	}
	card.AnswerMessageID, card.Answered = answer.ID, answer.Text
	if chosen := option(card, action.OptionID); chosen != nil {
		card.Answered = chosen.Label
	}
	question.Pinned = question.Pinned || card.Start != nil // what the customer agreed to stays at hand
	if stale != "" {
		card.Answered = stale
	}
	if err := saveResolvedQuestion(ctx, tx, question); err != nil {
		return Message{}, err
	}
	return question, nil
}

// AgentQuestion reports a question of the Lead or a worker: the operator
// answers it in their own words too, and the one who asked reads the answer
// like any message.
func (c *MessageCard) AgentQuestion() bool {
	return c != nil && c.QuestionCard != nil && c.Permission == nil && c.Start == nil && !c.FolderPicker && len(c.Changes) == 0
}

// Answerable reports a card that the chat can answer too: an agent's question,
// or the start card.
func (c *MessageCard) Answerable() bool {
	return c.AgentQuestion() || c != nil && c.QuestionCard != nil && c.Start != nil
}

// AnswerQuestion closes a question of an agent with what an agent has just read:
// all that the operator wrote, as it is now, or else a press on another card or
// the app's news that what it asked for can be used.
func (s *Store) AnswerQuestion(ctx context.Context, questionID string, heard []Message) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		question, err := queryMessage(ctx, tx, "WHERE m.id=?", questionID)
		if err != nil || !question.Card.AgentQuestion() || question.Card.Answered != "" {
			return err
		}
		var answer Message
		var written []string
		var files []Attachment
		for _, message := range slices.SortedFunc(slices.Values(heard), func(a, b Message) int { return cmp.Compare(a.Seq, b.Seq) }) {
			message, err := queryMessage(ctx, tx, "WHERE m.id=? AND NOT m.deleted AND m.author_id IN (?,?)", message.ID, OperatorID, appAuthor.ID)
			if errors.Is(err, ErrNotFound) {
				continue
			} else if err != nil {
				return err
			}
			if message.Author.ID == OperatorID && message.Action == nil {
				for _, file := range message.Attachments { // so that each stays with its words
					message.Text = strings.TrimSpace(message.Text + " (" + file.Name + ")")
				}
				written, files = append(written, message.Text), append(files, message.Attachments...)
				message.Text, message.Attachments = strings.TrimSpace(strings.Join(written, "\n")), files
			} else if len(written) != 0 {
				continue
			}
			answer = message
		}
		if answer.ID == "" {
			return nil
		}
		return answerAgentQuestion(ctx, tx, question, answer)
	})
}

// Continuing says on an agent's question what goes on without the answer.
func Continuing(blocking bool, parts []string) string {
	switch {
	case !blocking:
		return "Work can continue while we wait."
	case len(parts) != 0:
		return "Only the work that depends on this waits."
	}
	return "The work waits for this."
}

// AnswersTo is what came of the question that a part waited for and of the
// agents' later ones that held it too, as far as they are closed, the newest answer last.
func (s *Store) AnswersTo(ctx context.Context, questionID, part string) (closed []QuestionCard, err error) {
	asked, err := queryMessages(ctx, s.db, `JOIN messages first ON first.id=? AND first.channel_id=m.channel_id
LEFT JOIN messages answer ON answer.id=json_extract(CAST(m.card AS TEXT),'$.answerMessageId')
WHERE m.kind='question' AND m.seq>=first.seq ORDER BY coalesce(answer.seq,m.seq),m.seq`, questionID)
	for _, question := range asked {
		card := question.Card
		if card.Answered != "" && (question.ID == questionID || card.AgentQuestion() && card.Blocking && (len(card.WaitingParts) == 0 || slices.Contains(card.WaitingParts, part))) {
			closed = append(closed, *card.QuestionCard)
		}
	}
	return closed, err
}

// WaitForAnswer makes a part wait for what its worker still asks the operator,
// and returns the ID of its first question, or "".
func (s *Store) WaitForAnswer(ctx context.Context, channelID, worker, part string) (on string, err error) {
	err = s.write(ctx, func(tx *sql.Tx) error {
		open, err := openQuestions(ctx, tx, channelID)
		for _, question := range open {
			if question.Author.ID != worker {
				continue
			}
			on = cmp.Or(on, question.ID)
			question.Card.Blocking, question.Card.WaitingParts = true, []string{part}
			question.Card.Continuing = Continuing(true, question.Card.WaitingParts)
			err = errors.Join(err, saveQuestionCard(ctx, tx, question))
		}
		return err
	})
	return on, err
}

// CloseQuestion closes an open card without an answer; note says why.
func (s *Store) CloseQuestion(ctx context.Context, questionID, note string) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		question, err := queryMessage(ctx, tx, "WHERE m.id=? AND m.kind='question'", questionID)
		if err != nil || question.Card.Answered != "" {
			return err
		}
		question.Card.Answered = note
		return saveResolvedQuestion(ctx, tx, question)
	})
}

func answerAgentQuestion(ctx context.Context, tx *sql.Tx, question, answer Message) error {
	question.Card.AnswerMessageID, question.Card.Answered, question.Card.AnswerFiles = answer.ID, cmp.Or(answer.Text, "See your message"), answer.Attachments
	return errors.Join(saveResolvedQuestion(ctx, tx, question), tellAsker(ctx, tx, question))
}

func saveResolvedQuestion(ctx context.Context, tx *sql.Tx, question Message) error {
	if err := saveQuestionCard(ctx, tx, question); err != nil {
		return err
	}
	_, err := changeInbox(ctx, tx, question.ID, true)
	if question.Card.toolCall() {
		err = errors.Join(err, projectUpdated(ctx, tx, question.Card.Permission.ProjectID))
	}
	return err
}

// publishProject tells the open pages how the project stands now.
func publishProject(ctx context.Context, tx *sql.Tx, projectID string) (Project, Channel, error) {
	project, channel, err := lookupProjectChannel(ctx, tx, projectID)
	if err == nil {
		err = addEvent(ctx, tx, channel.ID, "project.updated", project)
	}
	return project, channel, err
}

func projectUpdated(ctx context.Context, tx *sql.Tx, projectID string) error {
	_, _, err := publishProject(ctx, tx, projectID)
	return err
}

func saveQuestionCard(ctx context.Context, tx *sql.Tx, question Message) error {
	if _, err := tx.ExecContext(ctx, "UPDATE messages SET card=?,pinned=? WHERE id=?", asJSON{question.Card}, question.Pinned, question.ID); err != nil {
		return err
	}
	return addEvent(ctx, tx, question.ChannelID, "message.updated", question)
}

func (s *Store) OpenQuestions(ctx context.Context, channelID string) ([]Message, error) {
	return readValue(ctx, s, func(tx *sql.Tx) ([]Message, error) {
		if _, err := lookupChannel(ctx, tx, channelID); err != nil {
			return nil, err
		}
		return openQuestions(ctx, tx, channelID)
	})
}

// The card of a call isn't one of them: only its agent waits for that, in a turn.
func openQuestions(ctx context.Context, tx *sql.Tx, channelID string) ([]Message, error) {
	return queryMessages(ctx, tx, `
JOIN inbox_items i ON i.message_id=m.id
WHERE m.channel_id=? AND m.kind='question' AND NOT i.resolved AND NOT `+cardOfCall+`
ORDER BY m.seq`, channelID)
}
