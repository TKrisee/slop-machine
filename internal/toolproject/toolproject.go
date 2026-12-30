// Package toolproject makes a project of a tool that agents built in another one. The Lead
// there offers it, the operator says yes on a card, and the app copies the tool into a new
// project, which is connected with the first. The first one stays as it is.
package toolproject

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/TKrisee/slop-machine/internal/mcpproxy"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

// Projects is what this needs of the project engine.
type Projects interface {
	// Folder is a project's folder by its name, which only one of several needs.
	Folder(ctx context.Context, projectID, name string) (workspace.Project, error)
	// OpenTool makes the project that a card asked for, in the folder with the copy.
	OpenTool(ctx context.Context, card store.Message, request string, copied workspace.Project) error
	// Wake has the Leads read what is new for them.
	Wake()
}

// Desk opens the new projects. None, in a test, opens nothing.
type Desk struct {
	store      *store.Store
	workspaces *workspace.Manager
	admit      func(folder string) error // refuses when the disk is too full
	busy       map[string]bool           // the cards whose project is on its way, by ID; only Look uses it
}

func New(database *store.Store, workspaces *workspace.Manager, admit func(folder string) error) *Desk {
	return &Desk{store: database, workspaces: workspaces, admit: admit, busy: map[string]bool{}}
}

// Tool is how the Lead offers one.
func (d *Desk) Tool(projects Projects, projectID string) mcpproxy.Internal {
	text := func(what string) map[string]any { return map[string]any{"type": "string", "description": what} }
	return mcpproxy.Internal{
		Name: "offer_project", Description: "Offer the customer a tool that agents built here as a project of its own. A card asks them. After their yes the app copies the tool from the finished work into a new project with a Lead of its own and connects the two. Nothing changes in this project.",
		InputSchema: map[string]any{
			"type": "object", "additionalProperties": false, "required": []string{"title", "what", "top", "files", "handover", "asked"},
			"properties": map[string]any{
				"title": text("What the tool is called, in two to four words in the customer's language. The new project gets this name."),
				"what":  text("What the customer can do with it: one sentence to them, in plain words and their language."),
				"top":   text("The folder that has the tool, as a path in the repository, such as docs/sound-review. It becomes the new project's folder. Empty for the repository's own folder, together with files."),
				"files": map[string]any{"type": "array", "items": map[string]any{"type": "string"},
					"description": "Empty when all that is in top belongs to the tool, and nothing that it needs is elsewhere. Otherwise the files and folders in top that make it up, and with everything that it needs to work."},
				"handover": text("For the new project's Lead, who knows only this and the files: what the tool is for, how it is opened, what it needs, and what it still takes from this project."),
				"asked":    map[string]any{"type": "boolean", "description": "True when the customer has asked in the chat for this tool as a project of its own. Without that a tool can be offered only once, unless the app couldn't copy it."},
				"folder":   text("The name of the project's folder that has it, when the project has several."),
			},
		},
		Handle: func(ctx context.Context, args json.RawMessage) (string, error) {
			var in struct {
				Title, What, Top, Handover, Folder string
				Files                              []string
				Asked                              bool
			}
			if err := json.Unmarshal(args, &in); err != nil {
				return "", errors.New("title, what, top, handover and folder are texts, files a list of them, and asked is true or false")
			}
			tool := store.Tool{Title: strings.Join(strings.Fields(in.Title), " "), What: strings.TrimSpace(in.What), Handover: strings.TrimSpace(in.Handover),
				Piece: store.Piece{Top: path.Clean(filepath.ToSlash(in.Top))}}
			for _, file := range in.Files {
				tool.Files = append(tool.Files, path.Clean(filepath.ToSlash(file)))
			}
			return d.offer(ctx, projects, projectID, in.Folder, tool, in.Asked)
		},
	}
}

func (d *Desk) offer(ctx context.Context, projects Projects, projectID, folder string, tool store.Tool, asked bool) (string, error) {
	if tool.Title == "" || tool.What == "" || tool.Handover == "" {
		return "", errors.New("not offered: say in title, what and handover what it is")
	}
	from, err := projects.Folder(ctx, projectID, folder)
	if err != nil {
		return "", err
	}
	if _, err := d.workspaces.FindPiece(ctx, from, tool.Piece); err != nil {
		return "", fmt.Errorf("not offered: %w", err)
	}
	return "A card asks the customer now. When they say yes, the app does the rest and says so in the chat. Don't ask them in words too, and don't wait for it.",
		d.store.OfferTool(ctx, projectID, from.Folder, tool, asked)
}

// Look starts on what the operator has said yes to, also before a restart. The project
// engine calls it when something is new, and ends with what it started.
func (d *Desk) Look(ctx context.Context, projects Projects, start func(func())) {
	if d == nil {
		return
	}
	cards, err := d.store.ToolsToOpen(ctx)
	if err != nil {
		slog.Warn("The app can't see which tools become projects", "error", err)
	}
	for _, card := range cards {
		if !d.busy[card.ID] {
			d.busy[card.ID] = true
			start(func() { d.open(ctx, projects, card) })
		}
	}
}

func (d *Desk) open(ctx context.Context, projects Projects, card store.Message) {
	line := d.store.BeginActivity("Copying "+card.Card.Permission.NewProject.Title+" into a new project", card.ChannelID)
	defer line.Clear()
	err := d.copy(ctx, projects, card)
	if ctx.Err() != nil {
		return // the next start does it anew
	}
	if err != nil {
		err = d.store.ToolNotOpened(ctx, card, err.Error())
	}
	if err != nil {
		slog.Warn("The chat can't say that a tool didn't become a project", "error", err)
	}
	projects.Wake()
}

// copy makes the folder and, in one write, the project, the connection and the message about
// it. When that fails, the folder goes again.
func (d *Desk) copy(ctx context.Context, projects Projects, card store.Message) error {
	asked, tool := card.Card.Permission, card.Card.Permission.NewProject
	from, err := projects.Folder(ctx, asked.ProjectID, asked.Folder)
	names, namesErr := d.store.ProjectNames(ctx)
	settings, settingsErr := d.store.Settings(ctx)
	if err := cmp.Or(err, namesErr, settingsErr); err != nil {
		return err
	}
	folder, err := workspace.FreeFolder(settings.ProjectsDir, tool.Title)
	if err == nil {
		err = d.admit(folder)
	}
	if err != nil {
		return err
	}
	copied, err := d.workspaces.CreateFrom(ctx, folder, from, tool.Piece, "Copy of "+tool.Title)
	if err != nil {
		return err
	}
	if err := projects.OpenTool(ctx, card, fmt.Sprintf(request, tool.Title, tool.What, names[asked.ProjectID], tool.Handover), copied); err != nil {
		return errors.Join(err, os.RemoveAll(copied.Folder))
	}
	return nil
}

// request is what the new project begins with. The customer's language comes first, because
// agents write to them in the one that a request begins in.
const request = `%s: %s

The app wrote the rest of this, and the line above is in the customer's language. Agents built this tool in the customer's project “%s”, and the customer wants it as a project of its own. The app has copied it into this project's folder and connected the two projects. The first one stays as it is. Its Lead hands over:

%s

The customer wants nothing built now. Look whether everything that the tool needs is in the folder. Then tell them in two or three sentences what they can do with it, how they open it, and that they can write here what they want changed. The chat has a button that opens the folder, so name what to double-click there. A link to a file doesn't work in the chat.`
