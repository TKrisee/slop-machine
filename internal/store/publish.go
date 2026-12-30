package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
)

// The Lead asks to publish a version, and a card asks the operator. After their press
// the app (internal/release) puts it online and says in the chat how that went. The card
// and that message are the only record of it.

// publishVersion is the kind of that card.
const publishVersion = "publishVersion"

// publishedNote begins the ID of the message that says how it went.
const publishedNote = "online:version:"

// Release is the version that a card asks to publish.
type Release struct {
	Version string `json:"version,omitempty"`
	Tag     string `json:"tag,omitempty"`    // the Git object of its tag, which isn't online yet
	Folder  string `json:"folder,omitempty"` // the project's folder it is of
}

// aside reports a card whose yes the app acts on beside the project's work: with what is
// finished. New work leaves it, and a press on it is no message.
func (q *QuestionCard) aside() bool {
	return q.Permission != nil && (q.Permission.Kind == publishVersion || q.Permission.Kind == toolProject)
}

// AskToPublish puts the card in the project's chat, in the place of an open one for the
// same folder. where is what people know the repository by.
func (s *Store) AskToPublish(ctx context.Context, projectID, where, notes string, what Release) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		_, channel, err := lookupProjectChannel(ctx, tx, projectID)
		if err != nil {
			return err
		}
		open, err := openQuestions(ctx, tx, channel.ID)
		for _, old := range open {
			if asked := old.Card.Permission; asked != nil && asked.Kind == publishVersion && asked.Folder == what.Folder {
				old.Card.Answered = replacedCard
				err = errors.Join(err, saveResolvedQuestion(ctx, tx, old))
			}
		}
		if err != nil {
			return err
		}
		_, err = saveQuestion(ctx, tx, QuestionInput{
			ChannelID: channel.ID, ClientID: "publish-" + rand.Text(), Question: "**Publish " + what.Version + "?**\n\n" + notes,
			Continuing: "Whoever can see " + where + " can get it from then on.",
			Permission: &PermissionRequest{Kind: publishVersion, ProjectID: projectID, Release: what},
			Options:    []QuestionOption{{ID: allowPermission, Label: "Publish"}, {ID: "decline_permission", Label: "Not now"}},
		})
		return err
	})
}

// Publishing are the cards that the operator said yes to, as long as the chat doesn't say
// how it went.
func (s *Store) Publishing(ctx context.Context) ([]Message, error) {
	return allowedCards(ctx, s.db, publishVersion, publishedNote)
}

// allowedCards are those of a kind that the operator said yes to, without the message that
// says how it went, whose ID begins with note.
func allowedCards(ctx context.Context, q querier, kind, note string) ([]Message, error) {
	return queryMessages(ctx, q, `WHERE m.kind='question' AND json_extract(CAST(m.card AS TEXT),'$.permission.kind')=? AND json_extract(CAST(m.card AS TEXT),'$.permissionGranted')
AND NOT EXISTS(SELECT 1 FROM messages said WHERE said.author_id='app' AND said.channel_id=m.channel_id AND said.client_id=?||m.id) ORDER BY m.seq`, kind, note)
}

// Published says in the chat how it went, for the Lead to act on.
func (s *Store) Published(ctx context.Context, card Message, text, detail string) error {
	_, err := s.SendAppMessage(ctx, AppMessageInput{ChannelID: card.ChannelID, ClientID: publishedNote + card.ID,
		TargetMemberID: "lead:" + card.Card.Permission.ProjectID, Text: text, Detail: detail})
	return err
}
