package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
	"unicode"
)

// The Leads of two projects can write to each other once the operator has connected
// the projects. Such a message is a row in both chats. The one in the other chat waits
// for the Lead there, like any message to it. The first one about a question of theirs
// answers it. Any other is a question or a request (Asks): the Lead there answers it, and
// decides itself whether it makes work of it.

// connectProject is the kind of the card that asks whether two projects may be connected.
const connectProject = "connectProject"

// leadOf comes before a project's name where another project's chat names its Lead.
const leadOf = "Lead of "

// mostAsked is how often a Lead can ask another project within an hour, counted from when
// the operator last wrote to it. It only stops two Leads that would go on for ever: work
// that both projects do together takes far fewer.
const mostAsked = 20

func (q *QuestionCard) connects() bool {
	return q.Permission != nil && q.Permission.Kind == connectProject
}

// Asks reports a question or a request of another project's Lead to the one here.
func (m Message) Asks() bool {
	return m.Author.Kind == "lead" && m.CopyOf != "" && m.ReplyTo == nil && strings.HasPrefix(m.TargetMemberID, "lead:")
}

func (s Settings) connected(a, b string) bool {
	return slices.Contains(s.ConnectedProjects, [2]string{a, b}) || slices.Contains(s.ConnectedProjects, [2]string{b, a})
}

// setConnected replaces the pairs of projects that are connected. What waits on a card for
// one of them goes out, and a card about a project that is gone closes.
func setConnected(ctx context.Context, tx *sql.Tx, settings *Settings, pairs [][2]string) error {
	settings.ConnectedProjects = [][2]string{}
	for _, pair := range pairs {
		_, _, err := lookupProjectChannel(ctx, tx, pair[0])
		_, _, otherErr := lookupProjectChannel(ctx, tx, pair[1])
		if err := errors.Join(err, otherErr); err != nil {
			return err
		}
		if pair[0] == pair[1] {
			return ErrInvalid
		}
		if !settings.connected(pair[0], pair[1]) {
			settings.ConnectedProjects = append(settings.ConnectedProjects, pair)
		}
	}
	cards, err := queryMessages(ctx, tx, "JOIN inbox_items i ON i.message_id=m.id WHERE NOT i.resolved AND json_extract(CAST(m.card AS TEXT),'$.permission.kind')=?", connectProject)
	for _, card := range cards {
		message, readErr := queryMessage(ctx, tx, "WHERE m.id=?", card.ReplyTo.MessageID)
		if err = errors.Join(err, readErr); err != nil {
			return err
		}
		other := projectOf(message.TargetMemberID)
		if _, _, gone := lookupProjectChannel(ctx, tx, other); errors.Is(gone, ErrNotFound) {
			card.Card.Answered = "The project is gone"
		} else if settings.connected(projectOf(message.Author.ID), other) {
			card.Card.Answered, card.Card.PermissionGranted = option(card.Card.QuestionCard, allowPermission).Label, true
			err = copyToOther(ctx, tx, message, Message{})
		}
		if card.Card.Answered != "" {
			err = errors.Join(err, saveResolvedQuestion(ctx, tx, card))
		}
	}
	return err
}

// projectOf is the project that a Lead's ID is of.
func projectOf(lead string) string { return strings.TrimPrefix(lead, "lead:") }

// otherLeads are the Leads of all other projects, as this one's chat names them. They
// are offline for it until the operator has connected the projects.
func otherLeads(ctx context.Context, q querier, projectID string) ([]Member, error) {
	settings, err := readSettings(ctx, q)
	if err != nil {
		return nil, err
	}
	return queryAll(ctx, q, func(row scanner) (Member, error) {
		var id, name string
		err := row.Scan(&id, &name)
		lead := idleLead(id)
		lead.Name = leadOf + name
		if !settings.connected(projectID, id) {
			lead.State = "offline"
		}
		return lead, err
	}, "SELECT id,name FROM projects WHERE id<>? ORDER BY name", projectID)
}

// tagOf is a project's name as the chat writes it behind a #. slug in mentions.ts does the same.
func tagOf(name string) string {
	return strings.Join(strings.FieldsFunc(strings.ToLower(name), func(r rune) bool { return !unicode.In(r, unicode.L, unicode.M, unicode.N) }), "-")
}

// otherLead is the one Lead of another project that a name, a #tag or an ID means. A part
// of the project's name is enough, because the operator seldom writes all of it.
func otherLead(ctx context.Context, q querier, projectID, name string) (Member, error) {
	leads, err := otherLeads(ctx, q, projectID)
	if err != nil {
		return Member{}, err
	}
	project := name[min(len(leadOf), len(name)):]
	for _, means := range []func(Member) bool{
		func(m Member) bool { return m.ID == name || strings.EqualFold(m.Name, name) },
		func(m Member) bool {
			return tagOf(m.Name[len(leadOf):]) == strings.ToLower(strings.TrimPrefix(project, "#"))
		},
		func(m Member) bool { return strings.Contains(strings.ToLower(m.Name), strings.ToLower(project)) },
	} {
		if found := slices.DeleteFunc(slices.Clone(leads), func(m Member) bool { return !means(m) }); len(found) == 1 {
			return found[0], nil
		}
	}
	// It learns no names of projects that aren't connected.
	return Member{}, fmt.Errorf("%w: not posted: the customer has no other project called “%s”, or more than one. Ask them which one they mean", ErrInvalid, project)
}

// toOtherLead hands a message that was just posted to another project's Lead, or asks the
// operator first whether the projects may be connected. It says for the sender which.
// about is what the message answers there.
func toOtherLead(ctx context.Context, tx *sql.Tx, message, about Message, to Member) (string, error) {
	if _, err := markInput(ctx, tx, message.ID); err != nil { // nobody here is to answer it
		return "", err
	}
	switch {
	case to.State != "offline" && about.ID != "":
		return to.Name + " gets it.", copyToOther(ctx, tx, message, about)
	case to.State != "offline":
		var sent int
		if err := tx.QueryRowContext(ctx, `
SELECT count(DISTINCT `+sentOfM+`) FROM messages m JOIN channels c ON c.id=m.channel_id WHERE c.project_id=? AND m.author_id=? AND m.reply_to IS NULL
AND m.created_at>max(?,(SELECT coalesce(max(created_at),'') FROM messages WHERE channel_id=? AND author_kind='operator'))`,
			to.ProjectID, message.Author.ID, time.Now().UTC().Add(-time.Hour).Format(time.RFC3339Nano), message.ChannelID).Scan(&sent); err != nil {
			return "", err
		}
		if sent >= mostAsked {
			return "", fmt.Errorf("%w: not posted: you have written there %d times within an hour. Go on with what you know and write there later. Don't ask the customer about it", ErrInvalid, sent)
		}
		return to.Name + " answers in this chat, which can take a while. The answer reaches you by itself, so don't wait for it.", copyToOther(ctx, tx, message, about)
	case about.ID != "":
		return to.Name + " doesn't get it: the customer has ended the connection between the two projects.", nil
	}
	question := "Let this project and " + strings.TrimPrefix(to.Name, leadOf) + " talk to each other?"
	open, err := openQuestions(ctx, tx, message.ChannelID)
	if err == nil && slices.ContainsFunc(open, func(card Message) bool { return card.Text == question }) {
		err = fmt.Errorf("%w: not posted: the customer hasn't said yet whether the two projects may talk to each other. Your first message goes out when they allow it", ErrInvalid)
	}
	if err != nil {
		return "", err
	}
	_, err = saveQuestion(ctx, tx, QuestionInput{
		ChannelID: message.ChannelID, ClientID: "connect-" + message.ID, ReplyTo: message.ID, Question: question,
		Continuing: "Their leads then settle between them what one project needs from the other, and plan the work for it. You see all of it in both chats, and they ask you only when it changes what you asked for or decided, costs money or can't be undone. You can end this in the project's settings.",
		Permission: &PermissionRequest{Kind: connectProject, ProjectID: projectOf(message.Author.ID)},
		Options:    []QuestionOption{{ID: allowPermission, Label: "Allow"}, {ID: "decline_permission", Label: "Deny"}},
	})
	return "It isn't sent yet: a card asks the customer whether the two projects may talk to each other. When they allow it, your message goes out and the answer reaches you by itself. Don't wait for it, and don't write it again.", err
}

// connect does what the operator allowed on a card.
func connect(ctx context.Context, tx *sql.Tx, card Message) error {
	message, err := queryMessage(ctx, tx, "WHERE m.id=?", card.ReplyTo.MessageID)
	if err != nil {
		return err
	}
	return connectPair(ctx, tx, projectOf(message.Author.ID), projectOf(message.TargetMemberID))
}

func connectPair(ctx context.Context, tx *sql.Tx, one, other string) error {
	settings, err := readSettings(ctx, tx)
	if err != nil {
		return err
	}
	if err := setConnected(ctx, tx, &settings, append(settings.ConnectedProjects, [2]string{one, other})); err != nil {
		return err
	}
	return errors.Join(writeSettings(ctx, tx, settings), addEvent(ctx, tx, ShopID, "settings.updated", settings))
}

// asked is what another project's Lead asked and this message to it answers, or none. A
// second answer isn't one: what it says could be a wish of its own, so it counts for mostAsked.
func asked(ctx context.Context, q querier, message Message) (Message, error) {
	if message.ReplyTo == nil {
		return Message{}, nil
	}
	about, err := queryMessage(ctx, q, `WHERE m.id=? AND NOT EXISTS(SELECT 1 FROM messages old WHERE old.reply_to=m.id AND old.author_id=?
 AND json_extract(CAST(old.interaction AS TEXT),'$.TargetMemberID')=m.author_id)`, message.ReplyTo.MessageID, message.Author.ID)
	if errors.Is(err, ErrNotFound) || err == nil && (!about.Asks() || about.Author.ID != message.TargetMemberID) {
		return Message{}, nil
	}
	return about, err
}

// copyToOther puts a message in the chat of the project whose Lead it is for, with its
// files (sentOfM), and about what it answers there. The workers there whose parts wait for
// that Lead get it too, which ends the wait.
func copyToOther(ctx context.Context, tx *sql.Tx, message, about Message) error {
	from, _, err := lookupProjectChannel(ctx, tx, projectOf(message.Author.ID))
	_, there, thereErr := lookupProjectChannel(ctx, tx, projectOf(message.TargetMemberID))
	if err := errors.Join(err, thereErr); err != nil {
		return err
	}
	row := message
	row.ClientID, row.ChannelID, row.CopyOf, row.Author.Name, row.ReplyTo = "", there.ID, message.ID, leadOf+from.Name, nil
	if about.ID != "" {
		own, err := queryMessage(ctx, tx, "WHERE m.id=?", about.CopyOf)
		if err != nil {
			return err
		}
		row.ReplyTo = replyTo(own)
	}
	waiting, err := readRecords[Part](ctx, tx, `SELECT data FROM project_parts WHERE project_id=? AND json_extract(CAST(data AS TEXT),'$.status')='queued'
AND json_extract(CAST(data AS TEXT),'$.waitsFor')=? ORDER BY rowid`, projectOf(message.TargetMemberID), message.Author.ID)
	to := []string{message.TargetMemberID}
	for _, part := range waiting {
		to = append(to, "worker:"+part.ID)
	}
	for _, row.TargetMemberID = range to {
		sent, sendErr := insertMessage(ctx, tx, row)
		sent.Attachments = message.Attachments
		err = errors.Join(err, sendErr, writeEvent(ctx, tx, sent.Seq, sent))
	}
	return err
}

// goesOn is what the operator can do about a project that stands still, by its status.
var goesOn = map[string]string{
	"paused":  "is paused, so open it and press Resume there first.",
	"blocked": "is paused, so open it and press Resume there first.",
	"waiting": "waits too, so open it and see what for.",
	"done":    "is finished, so tell its lead there what is still needed.",
}

// AwaitProjects returns the status line of a project where all that is left waits for other
// projects, or "" when no part does, or one waits for the operator's answer. With tell it also
// says so in the chat and how the other project stands, once in a milestone for each way it
// stands. That goes to the Lead with the parts that wait, so that it can plan around them.
func (s *Store) AwaitProjects(ctx context.Context, projectID, channelID string, milestone int, tell bool) (string, error) {
	waits, err := s.PartWaits(ctx, projectID, milestone)
	all := slices.Compact(slices.Sorted(maps.Values(waits)))
	if slices.ContainsFunc(all, func(on string) bool { return strings.HasPrefix(on, "message-") }) {
		return "", err
	}
	var names []string
	for _, on := range all {
		if !strings.HasPrefix(on, "lead:") {
			continue
		}
		var name, status string
		if err := s.db.QueryRowContext(ctx, "SELECT name,status FROM projects WHERE id=?", projectOf(on)).Scan(&name, &status); err != nil {
			return "", err
		}
		names = append(names, "“"+name+"”")
		if !tell {
			continue
		}
		text := "A task here needs something from “" + name + "” first, and goes on by itself when the lead there writes."
		if how := goesOn[status]; how != "" {
			text += " “" + name + "” " + how
		}
		var parts []string
		for id, other := range waits {
			if other == on {
				parts = append(parts, id[strings.LastIndex(id, ":")+1:])
			}
		}
		slices.Sort(parts)
		_, sendErr := s.SendAppMessage(ctx, AppMessageInput{ChannelID: channelID, ClientID: fmt.Sprintf("awaits:%d:%s:%s", milestone, on, status), TargetMemberID: "lead:" + projectID,
			Text: text + " The Lead looks at what can go on without it.", Detail: "What waits: " + strings.Join(parts, ", ")})
		err = errors.Join(err, sendErr)
	}
	if len(names) == 0 {
		return "", err
	}
	return "Waiting for " + strings.Join(names, " and "), err
}

// tellAsker tells another project's Lead what the operator said on the card about its request.
func tellAsker(ctx context.Context, tx *sql.Tx, question Message) error {
	if question.ReplyTo == nil || question.Author.Kind != "lead" {
		return nil
	}
	request, err := queryMessage(ctx, tx, "WHERE m.id=?", question.ReplyTo.MessageID)
	if err != nil || !request.Asks() {
		return err
	}
	asker, err := otherLead(ctx, tx, projectOf(question.Author.ID), request.Author.ID)
	if errors.Is(err, ErrInvalid) {
		return nil // that project is gone
	}
	message := Message{ChannelID: question.ChannelID, Kind: "text", Author: question.Author, TargetMemberID: asker.ID,
		Text: "The customer's answer: " + question.Card.Answered, ReplyTo: replyTo(request)}
	if err == nil {
		message, err = insertMessage(ctx, tx, message)
	}
	if err == nil {
		_, err = toOtherLead(ctx, tx, message, request, asker)
	}
	return err
}
