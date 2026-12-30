package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"fmt"
	"path"
	"slices"
	"strings"
)

// The Lead offers a tool that agents built on the way as a project of its own, and a card
// asks the operator. After their yes the app (internal/toolproject) copies it into a new
// project, which is connected with the one it is from. The cards are the only record of what
// was offered, and the message that says how it went the only one of what came of it.

// toolProject is the kind of that card.
const toolProject = "toolProject"

// toolNote begins the ID of the message that says how it went.
const toolNote = "tool:project:"

// Piece is some files of a project's finished work, as the repository names them.
type Piece struct {
	Top   string   `json:"top,omitempty"`   // the folder that has them, "." for the repository's own
	Files []string `json:"files,omitempty"` // the files and folders in it that belong to the piece, none for all
}

// Paths are the piece's files and folders from the repository's own folder on.
func (p Piece) Paths() []string {
	if len(p.Files) == 0 {
		return []string{path.Clean(p.Top)}
	}
	var paths []string
	for _, file := range p.Files {
		paths = append(paths, path.Join(p.Top, file))
	}
	return paths
}

// holds reports whether all of another piece is in this one.
func (p Piece) holds(other Piece) bool {
	return !slices.ContainsFunc(other.Paths(), func(inner string) bool {
		return !slices.ContainsFunc(p.Paths(), func(outer string) bool { return inner == outer || strings.HasPrefix(inner, outer+"/") })
	})
}

// Tool is what a card offers as a project of its own.
type Tool struct {
	Title string `json:"title"`
	What  string `json:"what"` // for the operator
	Piece
	Handover string `json:"handover"` // for the new project's Lead
}

// OfferTool puts the card in the project's chat. folder is the project's folder that has the
// tool. A tool is offered once: again only when the operator has asked for it, and then in
// the place of an open card.
func (s *Store) OfferTool(ctx context.Context, projectID, folder string, tool Tool, asked bool) error {
	return s.write(ctx, func(tx *sql.Tx) error {
		_, channel, err := lookupProjectChannel(ctx, tx, projectID)
		if err != nil {
			return err
		}
		cards, err := queryMessages(ctx, tx, "WHERE m.channel_id=? AND m.kind='question' AND json_extract(CAST(m.card AS TEXT),'$.permission.kind')=? ORDER BY m.seq DESC", channel.ID, toolProject)
		if err != nil {
			return err
		}
		if last := slices.IndexFunc(cards, func(old Message) bool {
			before := old.Card.Permission
			return before.Folder == folder && (before.NewProject.holds(tool.Piece) || tool.holds(before.NewProject.Piece))
		}); last >= 0 {
			card := cards[last]
			said, err := messageByClient(ctx, tx, channel.ID, "app", toolNote+card.ID)
			title, answer, failed := card.Card.Permission.NewProject.Title, card.Card.Answered, said.TargetMemberID != ""
			switch {
			case err != nil && !errors.Is(err, ErrNotFound):
				return err
			case !asked && answer == "":
				return fmt.Errorf("%w: not offered: a card about “%s” is open already", ErrInvalid, title)
			case !asked && !failed:
				return fmt.Errorf("%w: not offered: a card has asked about “%s” before, and the answer was “%s”. Don't bring it up again. When the customer asks for it themselves, set asked", ErrInvalid, title, answer)
			case answer == "":
				card.Card.Answered = replacedCard
				if err := saveResolvedQuestion(ctx, tx, card); err != nil {
					return err
				}
			}
		}
		_, err = saveQuestion(ctx, tx, QuestionInput{
			ChannelID: channel.ID, ClientID: "tool-" + rand.Text(),
			Question:   "**“" + tool.Title + "” as a project of its own?**\n\nYour agents built this tool for their work here, and you can use it too. " + tool.What,
			Continuing: "The app copies it into a new project and connects the two, so that their leads can ask each other. Nothing changes here.",
			Permission: &PermissionRequest{Kind: toolProject, ProjectID: projectID, Release: Release{Folder: folder}, NewProject: &tool},
			Options:    []QuestionOption{{ID: allowPermission, Label: "Make it a project"}, {ID: "decline_permission", Label: "No, thanks"}},
		})
		return err
	})
}

// ToolsToOpen are the cards that the operator said yes to, as long as the chat doesn't say
// what came of it.
func (s *Store) ToolsToOpen(ctx context.Context) ([]Message, error) {
	return allowedCards(ctx, s.db, toolProject, toolNote)
}

// ToolNotOpened says in the chat that it didn't work, for the Lead to act on.
func (s *Store) ToolNotOpened(ctx context.Context, card Message, detail string) error {
	asked := card.Card.Permission
	_, err := s.SendAppMessage(ctx, AppMessageInput{ChannelID: card.ChannelID, ClientID: toolNote + card.ID, TargetMemberID: "lead:" + asked.ProjectID,
		Text: "“" + asked.NewProject.Title + "” isn't a project of its own yet, because the app couldn't copy it. Nothing has changed here. The Lead looks at it.", Detail: detail})
	return err
}

// openedTool connects the new project of a tool with the one it is from, and says so in both.
func openedTool(ctx context.Context, tx *sql.Tx, card Message, project Project, channel Channel) error {
	if card.Card == nil || card.Card.QuestionCard == nil || card.Card.Permission == nil || card.Card.Permission.Kind != toolProject {
		return ErrInvalid
	}
	from, home, err := lookupProjectChannel(ctx, tx, card.Card.Permission.ProjectID)
	if err != nil {
		return err
	}
	for _, note := range []Message{
		{ChannelID: home.ID, ClientID: toolNote + card.ID, ProjectChannelID: channel.ID, Text: "“" + project.Name + "” is a project of its own now and connected with this one. Nothing has changed here."},
		{ChannelID: channel.ID, Folder: project.Folder, Text: "This is a copy of a tool from " + from.Name + ", and the two projects are connected. What you change here changes nothing there."},
	} {
		note.Kind, note.Author = "app", appAuthor
		if _, err := insertMessage(ctx, tx, note); err != nil {
			return err
		}
	}
	return connectPair(ctx, tx, from.ID, project.ID)
}
