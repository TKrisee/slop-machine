package project

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TKrisee/slop-machine/internal/gittest"
	"github.com/TKrisee/slop-machine/internal/mcpproxy"
	"github.com/TKrisee/slop-machine/internal/runner"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/toolproject"
	"github.com/TKrisee/slop-machine/internal/workspace"
	"github.com/TKrisee/slop-machine/prompts"
)

// The Lead offers a tool from the finished work. The customer's yes, also one from before a
// restart, makes a project of a copy, whose Lead and Tester get to know it, and nothing is
// built. What can't be copied, the Lead hears about, and no folder is left of it.
func TestAToolBecomesAProjectOfItsOwn(t *testing.T) {
	t.Parallel()
	e, _, root := shop(t)
	e.cfg.Prompts, e.cfg.ToolProjects = prompts.Files, toolproject.New(e.cfg.Store, e.cfg.Workspaces, func(string) error { return nil })
	turns := make(chan string, 20)
	e.cfg.Runner = scriptedRunner(func(_ context.Context, opts runner.SessionOptions) (runner.Channel, error) {
		return scriptedChannel(func(_ context.Context, turn runner.TurnOptions) (*runner.Turn, error) {
			if strings.HasPrefix(opts.DeveloperInstructions, "# Tester turn") {
				return jsonTurn(testerReport{Summary: "I heard both sounds."})
			}
			turns <- turn.Input
			return jsonTurn(leadTurn{Done: true, Replies: []reply{{Text: "It is ready."}}})
		}), nil
	})
	game := filepath.Join(root, "game")
	gittest.Repo(t, game, gittest.Files{"main.txt": "the game\n", "docs/sounds/index.html": "<h1>Sounds</h1>\n", "docs/sounds/door.txt": "a door\n", "docs/plan.txt": "\n"})
	repo, err := e.cfg.Workspaces.InspectExisting(t.Context(), game)
	if err != nil {
		t.Fatal(err)
	}
	name := "Harbour game"
	if err := e.openProject(t.Context(), say(t, e, store.ShopID, "Work on my game."), destination{Name: &name}, false, "Work on my game.", nil, []workspace.Project{repo}); err != nil {
		t.Fatal(err)
	}
	first := onlyState(t, e)
	offer := func(title, top string, files ...string) string {
		t.Helper()
		tools := e.leadTools(t.Context(), first)
		args, err := json.Marshal(map[string]any{"title": title, "what": "You hear two sounds side by side.", "top": top, "files": files, "handover": "Open index.html.", "asked": false})
		if err != nil {
			t.Fatal(err)
		}
		said, err := tools[slices.IndexFunc(tools, func(tool mcpproxy.Internal) bool { return tool.Name == "offer_project" })].Handle(t.Context(), args)
		if err != nil {
			return err.Error()
		}
		return said
	}
	if said := offer("Sound review", "docs/sounds", "index.html", "gone.js"); !strings.Contains(said, `there is no "docs/sounds/gone.js"`) {
		t.Fatalf("a file that isn't there: %s", said)
	}
	if said := offer("Sound review", "docs/sounds/"); !strings.Contains(said, "A card asks the customer now") {
		t.Fatal(said)
	}
	card := openCard(t, e, first.ChannelID)
	if card.Card.Blocking {
		t.Fatalf("the work waits for it: %+v", card.Card.QuestionCard)
	}
	replyOnCard(t, e, card, "", "allow_permission")
	before := gittest.Git(t, game, "for-each-ref") + gittest.Git(t, game, "status", "--porcelain")

	ctx := runEngine(t, e)
	var tool *projectState
	for ; ctx.Err() == nil && (tool == nil || !tool.Done); time.Sleep(10 * time.Millisecond) {
		states, err := e.load(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for _, state := range states {
			if state.ProjectID != first.ProjectID {
				tool = state
			}
		}
	}
	if tool == nil || !tool.Done || tool.Plan.Revision != 0 {
		t.Fatalf("the new project: %+v", tool)
	}
	folder := filepath.Join(root, "projects", "sound-review")
	if tool.Repository.Folder != folder || tool.Repository.AppCreated || gittest.Git(t, folder, "ls-files") != "door.txt\nindex.html" {
		t.Fatalf("the new project's folder: %+v", tool.Repository)
	}
	for _, part := range []string{"“Harbour game”", "You hear two sounds side by side.", "Open index.html.", "nothing built now"} {
		if !strings.Contains(tool.Request, part) {
			t.Errorf("its Lead doesn't read %q: %s", part, tool.Request)
		}
	}
	if after := gittest.Git(t, game, "for-each-ref") + gittest.Git(t, game, "status", "--porcelain"); after != before {
		t.Fatalf("the first project changed:\n%s\n%s", before, after)
	}

	// The second time the tool is no longer there when the customer says yes.
	gittest.Git(t, game, "update-ref", first.Repository.IntegrationRef, gittest.Commit(t, game, gittest.Files{"docs/levels/index.html": "<h1>Levels</h1>\n"}))
	if said := offer("Levels", "docs/levels"); !strings.Contains(said, "A card asks the customer now") {
		t.Fatal(said)
	}
	gittest.Git(t, game, "update-ref", first.Repository.IntegrationRef, first.Repository.InitialTip)
	replyOnCard(t, e, openCard(t, e, first.ChannelID), "", "allow_permission")
	e.Wake()
	for heard := false; !heard; {
		select {
		case input := <-turns:
			heard = strings.Contains(input, "“Levels” isn't a project of its own yet") && strings.Contains(input, `there is no "docs/levels"`)
		case <-ctx.Done():
			t.Fatal("the Lead doesn't hear that it couldn't be copied")
		}
	}
	if _, err := os.Lstat(filepath.Join(root, "projects", "levels")); !os.IsNotExist(err) {
		t.Fatalf("a folder is left: %v", err)
	}
}
