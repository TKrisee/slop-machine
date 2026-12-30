// Package release publishes a version of a project. The Lead names it, the operator says
// yes on a card, and the app puts the version's tag online with their own Git. A release
// process that the repository has for new versions starts with that, on any host. What is
// left is to see how it went, which the app can on GitHub.
package release

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/TKrisee/slop-machine/internal/githubpr"
	"github.com/TKrisee/slop-machine/internal/mcpproxy"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

// Projects is what a version needs of the project engine.
type Projects interface {
	// Folder is a project's folder by its name, which only one of several needs.
	Folder(ctx context.Context, projectID, name string) (workspace.Project, error)
	// Wake has the Lead read what is new for it.
	Wake()
}

// Desk publishes the versions of all projects. None, in a test, publishes nothing.
type Desk struct {
	store      *store.Store
	workspaces *workspace.Manager
	github     githubpr.Service
	busy       map[string]bool // the cards whose version is on its way, by ID; only Look uses it
	// Soon is when GitHub is asked first how it went, and again while something runs there.
	Soon time.Duration
}

func New(database *store.Store, workspaces *workspace.Manager, github githubpr.Service) *Desk {
	return &Desk{store: database, workspaces: workspaces, github: github, busy: map[string]bool{}, Soon: time.Minute}
}

const (
	later     = 10 * time.Minute // when GitHub couldn't be asked
	mostLate  = 6                // times in a row, and then the Lead hears that
	mostTags  = 10
	mostLooks = 120 // at what runs there, which is two hours
)

// Tool is how the Lead asks for it.
func (d *Desk) Tool(projects Projects, projectID string) mcpproxy.Internal {
	text := func(what string) map[string]any { return map[string]any{"type": "string", "description": what} }
	return mcpproxy.Internal{
		Name: "publish_version", Description: "Publish a version of the project. The app asks the customer with a card and, after their yes, puts the version's tag on what is merged online now. A release process of the repository that starts with a new version's tag then runs by itself. " +
			"Call it without anything first: it tells you the latest versions and what is new since then, and changes nothing.",
		InputSchema: map[string]any{
			"type": "object", "additionalProperties": false,
			"properties": map[string]any{
				"version": text("The new version's tag, in the form of the ones before it."),
				"notes":   text("What is new in it for those who use it: a few short lines in plain words, as a list. The customer reads them on the card, and they go out with the version."),
				"folder":  text("The name of the project's folder that it is of, when the project has several."),
			},
		},
		Handle: func(ctx context.Context, args json.RawMessage) (string, error) {
			var in struct{ Version, Notes, Folder string }
			if err := json.Unmarshal(args, &in); err != nil {
				return "", errors.New("version, notes and folder are texts")
			}
			return d.offer(ctx, projects, projectID, in.Version, in.Notes, in.Folder)
		},
	}
}

// offer puts the card in the chat, or says why there can't be such a version now.
func (d *Desk) offer(ctx context.Context, projects Projects, projectID, version, notes, folder string) (string, error) {
	if allowed, err := d.store.ProjectPushAllowed(ctx, projectID); err != nil {
		return "", err
	} else if !allowed {
		return "", errors.New("the customer hasn't allowed the app to put this project's work online. They can: Upload finished work, in the project's settings")
	}
	repo, err := projects.Folder(ctx, projectID, folder)
	if err != nil {
		return "", err
	}
	now, err := d.workspaces.Versions(ctx, repo)
	if err != nil {
		return "", fmt.Errorf("the app can't look at the project online: %w", err)
	}
	so := "No version is online yet."
	if len(now.Tags) != 0 {
		so = "The latest versions online: " + strings.Join(now.Tags[:min(len(now.Tags), mostTags)], ", ") + "."
	}
	if len(now.News) != 0 {
		so += "\nNew in " + now.Upstream + " since " + now.Tags[0] + ":\n" + workspace.Listed(now.News)
	}
	if len(now.Left) != 0 {
		so += "\nFinished, but not in " + now.Upstream + " online yet, and so in no version:\n" + workspace.Listed(now.Left)
	}
	sameForm := func(tag string) bool { return form(tag) == form(version) }
	switch {
	case version == "":
		return so, nil
	case slices.Contains(now.Tags, version):
		err = fmt.Errorf("%s is online already", version)
	case len(now.Tags) != 0 && !slices.ContainsFunc(now.Tags, sameForm):
		err = fmt.Errorf("no version here is called like %s, and a release process may not start with it", version)
	case len(now.Left) != 0:
		err = errors.New("finished work is still missing online. The app merges it by itself, and when it can't, the chat says why and what the customer can do. Tell the customer that, and publish the version once it is in")
	case strings.TrimSpace(notes) == "":
		err = errors.New("say in notes what is new in it for those who use it")
	}
	if err != nil {
		return "", fmt.Errorf("not published: %w.\n%s", err, so)
	}
	tag, err := d.workspaces.MakeTag(ctx, repo, version, notes, now.Main)
	if err == nil {
		err = d.store.AskToPublish(ctx, projectID, place(now.Publication), notes, store.Release{Version: version, Tag: tag, Folder: repo.Folder})
	}
	return "A card asks the customer now. When they press Publish, the app puts " + version + " online and tells you in the chat how it went. Don't wait for that.", err
}

// form is what comes before the number in a version's name.
func form(tag string) string { return tag[:max(0, strings.IndexAny(tag, "0123456789"))] }

func place(pub workspace.Publication) string {
	return cmp.Or(pub.Address, "the project's repository")
}

// Look starts on what the operator has said yes to, also before a restart. The project
// engine calls it when something is new, and ends with what it started.
func (d *Desk) Look(ctx context.Context, projects Projects, start func(func())) {
	if d == nil {
		return
	}
	cards, err := d.store.Publishing(ctx)
	if err != nil {
		slog.Warn("The app can't see which versions to publish", "error", err)
	}
	for _, card := range cards {
		if !d.busy[card.ID] {
			d.busy[card.ID] = true
			start(func() { d.publish(ctx, projects, card) })
		}
	}
}

func (d *Desk) publish(ctx context.Context, projects Projects, card store.Message) {
	asked := card.Card.Permission
	line := d.store.BeginActivity("Publishing "+asked.Version, card.ChannelID)
	defer line.Clear()
	var pub workspace.Publication
	repo, err := projects.Folder(ctx, asked.ProjectID, asked.Folder)
	if err == nil {
		pub, err = d.workspaces.PushTag(ctx, repo, asked.Version, asked.Tag)
	}
	text, detail := asked.Version+" is online in "+place(pub)+". The app can't see there whether a release process runs for it.", ""
	if err != nil {
		text, detail = asked.Version+" isn't published, because the app couldn't put it online. The Lead looks at it.", err.Error()
	} else if repo, ok := githubpr.At(pub.Address); ok {
		text, detail = d.onGitHub(ctx, repo, asked.Version, pub.Commit)
	}
	if ctx.Err() != nil {
		return // the next start goes on with it
	}
	if err := d.store.Published(ctx, card, text, detail); err != nil {
		slog.Warn("The chat can't say how publishing went", "version", asked.Version, "error", err)
	}
	projects.Wake()
}

// onGitHub waits until nothing runs there any more for the version's commit, and says
// how that went. What a new version starts shows only a moment later.
func (d *Desk) onGitHub(ctx context.Context, repo githubpr.Repository, version, commit string) (text, detail string) {
	at, wait, failures := "["+version+"]("+repo.Version(version)+")", d.Soon, 0
	for looks := 1; ; looks++ {
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return "", ""
		}
		checks, err := d.github.Checks(ctx, repo, commit)
		if err != nil {
			failures++
			if failures == mostLate || errors.Is(err, githubpr.ErrSignedOut) || errors.Is(err, githubpr.ErrNotAllowed) {
				return at + " is online, but the app can't see on GitHub how its release process goes.", err.Error()
			}
			wait = later
			continue
		}
		switch checks {
		case githubpr.ChecksPassed:
			return at + " is published, and all that GitHub ran for it passed.", ""
		case githubpr.ChecksNone:
			return at + " is online. GitHub runs nothing for it in this repository.", ""
		case githubpr.ChecksFailed:
			said, err := d.github.Feedback(ctx, repo, githubpr.PullRequest{}, commit)
			if err != nil {
				said = err.Error()
			}
			return at + " is online, but something that GitHub ran for it failed. The Lead looks at it.", said
		}
		if looks >= mostLooks {
			return at + " is online, but what GitHub runs for it hasn't ended after two hours. Perhaps it waits there for somebody's OK.", ""
		}
		wait, failures = d.Soon, 0
	}
}
