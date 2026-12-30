package store

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TKrisee/slop-machine/internal/credential/credentialtest"
)

// toolRoom is a project with the server "board", which both roles have to ask about.
type toolRoom struct {
	*Store
	t       *testing.T
	project Project
	chat    Channel
	server  MCPPermissionServer
}

func newToolRoom(t *testing.T) *toolRoom {
	t.Helper()
	s := openMCPStore(t, filepath.Join(t.TempDir(), "tools.sqlite"), credentialtest.New())
	p, chat := newProject(t, s, "Project")
	r := &toolRoom{s, t, p, chat, MCPPermissionServer{}}
	_, err := s.SaveMCPServers(t.Context(), "", map[string]MCPEdit{"board": {URL: "https://board.test/mcp"}})
	r.must(err)
	servers, err := s.MCPPermissionServers(t.Context(), p.ID)
	r.must(err)
	r.server = servers[0]
	r.set(MCPRoles{Lead: MCPAsk, Worker: MCPAsk})
	for _, name := range []string{"One", "Two"} {
		r.must(s.UpdateMember(t.Context(), Member{ID: "worker:" + name, ProjectID: p.ID, Kind: "worker", Name: "Worker " + name, State: "running"}))
	}
	r.must(s.SetProjectProgress(t.Context(), p.ID, ProjectProgress{Status: "running", StatusText: "Building milestone"}))
	return r
}

func (r *toolRoom) must(err error) {
	r.t.Helper()
	if err != nil {
		r.t.Fatal(err)
	}
}

func (r *toolRoom) set(roles MCPRoles) {
	r.t.Helper()
	_, err := r.UpdateProjectSettings(r.t.Context(), r.project.ID, nil, map[string]MCPRoles{r.server.ID: roles}, nil, nil)
	r.must(err)
}

func (r *toolRoom) worker(name, tool string) ToolCall {
	return ToolCall{ProjectID: r.project.ID, Role: "worker", Member: "worker:" + name, ServerID: r.server.ID, Revision: r.server.Revision, Server: "board", Tool: tool}
}

func (r *toolRoom) lead(tool string) ToolCall {
	call := r.worker("", tool)
	call.Role, call.Member = "lead", ""
	return call
}

type answered struct {
	ToolAnswer
	err error
}

// ask makes a call that waits, and returns once the wanted number of cards is open.
func (r *toolRoom) ask(ctx context.Context, call ToolCall, open int) <-chan answered {
	r.t.Helper()
	back := make(chan answered, 1)
	go func() {
		answer, err := r.MayCall(ctx, call)
		back <- answered{answer, err}
	}()
	r.open(open)
	return back
}

// open waits until so many cards are open and returns them.
func (r *toolRoom) open(want int) []Message {
	r.t.Helper()
	for deadline := time.Now().Add(5 * time.Second); ; time.Sleep(time.Millisecond) {
		cards, err := r.WaitingCalls(context.WithoutCancel(r.t.Context()), r.chat.ID)
		r.must(err)
		if len(cards) == want {
			return cards
		} else if time.Now().After(deadline) {
			r.t.Fatalf("%d cards are open, not %d", len(cards), want)
		}
	}
}

func (r *toolRoom) press(card Message, option string) {
	r.t.Helper()
	_, err := r.QueueAnswer(r.t.Context(), card.ID, "press-"+card.ID, "", option)
	r.must(err)
}

func (r *toolRoom) gets(what string, back <-chan answered, want ToolAnswer) {
	r.t.Helper()
	select {
	case got := <-back:
		if got.err != nil || got.ToolAnswer != want {
			r.t.Fatalf("%s: %q %v, not %q", what, got.ToolAnswer, got.err, want)
		}
	case <-time.After(5 * time.Second):
		r.t.Fatalf("%s: it still waits", what)
	}
}

// at once is a call that no card is needed for.
func (r *toolRoom) atOnce(call ToolCall, want ToolAnswer) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(r.t.Context(), 5*time.Second)
	defer cancel()
	if got, err := r.MayCall(ctx, call); err != nil || got != want {
		r.t.Fatalf("%s for %s: %q %v, not %q", call.Tool, call.Role, got, err, want)
	}
	r.open(0)
}

func (r *toolRoom) status() string {
	r.t.Helper()
	project, _, err := lookupProjectChannel(r.t.Context(), r.db, r.project.ID)
	r.must(err)
	return project.Status + ": " + project.StatusText
}

func TestAServersModes(t *testing.T) {
	t.Parallel()
	r := newToolRoom(t)
	// What an earlier version had switched on is everything.
	_, err := r.db.ExecContext(t.Context(), "UPDATE project_mcp SET lead=true,worker=false")
	r.must(err)
	project, _, err := lookupProjectChannel(t.Context(), r.db, r.project.ID)
	r.must(err)
	if roles, _ := json.Marshal(project.MCPServers[r.server.ID]); string(roles) != `{"lead":"all","worker":"off"}` {
		t.Fatalf("a server that was on: %s", roles)
	}
	lead := r.lead("add")
	r.atOnce(lead, ToolAllowed)
	r.atOnce(r.worker("One", "add"), ToolOff)
	r.set(MCPRoles{Lead: MCPAsk, Worker: MCPAll})
	r.gets("a lead that has to ask", func() <-chan answered {
		back := r.ask(t.Context(), lead, 1)
		r.set(MCPRoles{Lead: MCPAll})
		return back
	}(), ToolAllowed)
	r.open(0)
	if json.Unmarshal([]byte(`{"lead":"maybe"}`), new(MCPRoles)) == nil {
		t.Fatal("an unknown mode was taken")
	}
}

func TestACardSaysWhereTheAppGotAServer(t *testing.T) {
	t.Parallel()
	r := newToolRoom(t)
	_, err := r.SaveMCPServers(t.Context(), "", map[string]MCPEdit{"chess": {Command: "npm:@example/chess@1.2.3 --key=secret"}})
	r.must(err)
	servers, err := r.MCPPermissionServers(t.Context(), r.project.ID)
	r.must(err)
	r.server = servers[slices.IndexFunc(servers, func(s MCPPermissionServer) bool { return s.Name == "chess" })]
	r.set(MCPRoles{Worker: MCPAsk})
	call := r.worker("Two", "move")
	call.Server = "chess"
	back := r.ask(t.Context(), call, 1)
	card := r.open(1)[0]
	if said := card.Card.Continuing; !strings.HasPrefix(said, "chess comes from `npm:@example/chess@1.2.3`. Worker Two waits") {
		t.Errorf("the card says %q", said)
	}
	r.press(card, "allow_permission")
	r.gets("the allowed call", back, ToolAllowed)
}

func TestACallAsksTheOperatorOnce(t *testing.T) {
	t.Parallel()
	r := newToolRoom(t)
	call := r.worker("Two", "add")
	call.About, call.Arguments = "Add a card", "title: Fix the login page"
	back := r.ask(t.Context(), call, 1)
	card := r.open(1)[0]
	ask := card.Card.Permission
	if card.Text != "Worker Two wants to use the tool `add` of the MCP server board." || ask.About != "Add a card" || ask.Arguments != "title: Fix the login page" || len(card.Card.Options) != 4 {
		t.Fatalf("the card: %q %+v", card.Text, ask)
	}
	if said := card.Card.Continuing; strings.Contains(said, "comes from") || !strings.HasSuffix(said, "set it to **Everything** for all workers under **Settings** > **Projects** > this project.") {
		t.Fatalf("how to be asked less: %q", said)
	}
	if got := r.status(); got != "waiting: Waiting for your answer" {
		t.Fatalf("while the card waits: %s", got)
	}
	// The engine goes on with the others' work meanwhile.
	r.must(r.SetProjectProgress(t.Context(), r.project.ID, ProjectProgress{Status: "running", StatusText: "Reviewing"}))
	if got := r.status(); got != "waiting: Waiting for your answer" {
		t.Fatalf("while the others go on: %s", got)
	}
	r.press(card, allowPermission)
	r.gets("allowed once", back, ToolAllowed)
	if got := r.status(); got != "running: Reviewing" {
		t.Fatalf("after the answer: %s", got)
	}
	back = r.ask(t.Context(), call, 1)
	r.press(r.open(1)[0], "decline_permission")
	r.gets("denied", back, ToolDenied)

	// The presses are on the cards and in the Inbox, and nobody's message.
	// What waits for an agent is only the news that the project can use the server.
	inputs, err := r.PendingProjectInputs(t.Context())
	r.must(err)
	snapshot, err := r.Snapshot(t.Context())
	r.must(err)
	for _, m := range snapshot.Messages[r.chat.ID] {
		if m.Author.Kind == "operator" {
			t.Fatalf("a press became a message: %q", m.Text)
		}
	}
	if len(inputs) != 1 || snapshot.Inbox[0].Answer != "Deny" || !snapshot.Inbox[0].Resolved || snapshot.Inbox[1].Answer != "Allow once" {
		t.Fatalf("inputs %+v, inbox %+v", inputs, snapshot.Inbox)
	}
	if _, err := r.QueueAnswer(t.Context(), card.ID, "again", "", neverAllow); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an answered card took another press: %v", err)
	}
}

func TestADecisionCountsForTheRole(t *testing.T) {
	t.Parallel()
	r := newToolRoom(t)
	first := r.ask(t.Context(), r.worker("One", "add"), 1)
	second := r.ask(t.Context(), r.worker("Two", "add"), 2)
	other := r.ask(t.Context(), r.worker("Two", "remove"), 3)
	r.press(r.open(3)[0], alwaysAllow)
	r.gets("who asked", first, ToolAllowed)
	r.gets("the other worker", second, ToolAllowed)
	if card := r.open(1)[0]; card.Card.Permission.Tool != "remove" {
		t.Fatalf("the open card is for %q", card.Card.Permission.Tool)
	}
	r.press(r.open(1)[0], neverAllow)
	r.gets("another tool", other, ToolNever)
	r.atOnce(r.worker("One", "add"), ToolAllowed)
	r.atOnce(r.worker("One", "remove"), ToolNever)
	r.set(MCPRoles{Lead: MCPAsk, Worker: MCPAll})
	r.atOnce(r.worker("One", "remove"), ToolNever)

	lead := r.ask(t.Context(), r.lead("add"), 1)
	r.press(r.open(1)[0], "decline_permission")
	r.gets("the lead", lead, ToolDenied)

	decide := func(tool string, allow, keep bool) {
		t.Helper()
		r.must(r.DecideTool(t.Context(), r.project.ID, ToolDecision{r.server.ID, "worker", tool, allow}, keep))
	}
	r.set(MCPRoles{Worker: MCPAsk})
	decide("remove", true, true)
	r.atOnce(r.worker("One", "remove"), ToolAllowed)
	decide("remove", true, false)
	asks := r.ask(t.Context(), r.worker("One", "remove"), 1)
	r.set(MCPRoles{})
	r.gets("a server that was switched off", asks, ToolOff)

	r.set(MCPRoles{Worker: MCPAsk})
	asks = r.ask(t.Context(), r.worker("One", "remove"), 1)
	_, err := r.SaveMCPServers(t.Context(), r.server.ID, map[string]MCPEdit{"board": {URL: "https://elsewhere.test/mcp"}})
	r.must(err)
	r.gets("a server that was changed", asks, ToolOff)
	if settings, err := r.Settings(t.Context()); err != nil || len(settings.ProjectTools) != 0 {
		t.Fatalf("another address kept what was decided about the last one: %+v %v", settings.ProjectTools, err)
	}
}

func TestNoCardOutlivesItsCall(t *testing.T) {
	t.Parallel()
	r := newToolRoom(t)
	ctx, stop := context.WithCancel(t.Context())
	back := r.ask(ctx, r.worker("One", "add"), 1)
	card := r.open(1)[0]
	// The lead's next start card replaces its last one, and leaves the calls alone.
	_, err := r.SaveQuestion(t.Context(), QuestionInput{ChannelID: r.chat.ID, ClientID: "start", Question: "A game", Start: &StartCard{First: "A level"}, Replaces: true})
	r.must(err)
	r.open(1)
	if cards, err := r.OpenQuestions(t.Context(), r.chat.ID); err != nil || len(cards) != 1 || cards[0].Card.Start == nil {
		t.Fatalf("what the project's work waits for: %+v %v", cards, err)
	}
	stop()
	if got := <-back; !errors.Is(got.err, context.Canceled) || got.ToolAnswer != "" {
		t.Fatalf("a call that was given up: %+v", got)
	}
	r.open(0)
	if card, err = r.Message(t.Context(), card.ID); err != nil || !strings.Contains(card.Card.Answered, "isn't waiting") {
		t.Fatalf("the card of a call that was given up: %q %v", card.Card.Answered, err)
	}

	// A crash leaves the card of a call that nobody waits for.
	left, err := r.askForCall(t.Context(), r.worker("One", "add"), "Worker One")
	r.must(err)
	r.must(r.ResetPresence(t.Context()))
	if card, err = r.Message(t.Context(), left); err != nil || card.Card.Answered == "" || card.Card.PermissionGranted {
		t.Fatalf("the card from before a restart: %+v %v", card.Card, err)
	}
	if snapshot, err := r.Snapshot(t.Context()); err != nil || !snapshot.Inbox[0].Resolved && snapshot.Inbox[0].ID == left || snapshot.Inbox[0].Answer != "" {
		t.Fatalf("the inbox after a restart: %+v %v", snapshot.Inbox, err)
	}
}

// A pause ends every wait, so that whoever is at work can finish. Only the Lead
// asks in a paused project: it answers the operator there.
func TestAPauseEndsTheWaits(t *testing.T) {
	t.Parallel()
	for _, control := range []string{"pause", "pause-now"} {
		t.Run(control, func(t *testing.T) { pauseEndsTheWaits(t, control) })
	}
}

func pauseEndsTheWaits(t *testing.T, control string) {
	r := newToolRoom(t)
	worker := r.ask(t.Context(), r.worker("One", "add"), 1)
	lead := r.ask(t.Context(), r.lead("add"), 2)
	pause, err := r.QueueControl(t.Context(), r.project.ID, "press", control)
	r.must(err)
	r.gets("a worker", worker, ToolPaused)
	r.gets("the lead, whose turn the pause waits for", lead, ToolPaused)
	r.atOnce(r.lead("add"), ToolPaused) // it still does
	r.must(r.MarkProjectInput(t.Context(), pause.ID))
	r.must(r.SetProjectProgress(t.Context(), r.project.ID, ProjectProgress{Status: "paused", StatusText: "Paused"}))
	r.atOnce(r.worker("One", "add"), ToolPaused)
	lead = r.ask(t.Context(), r.lead("add"), 1)
	r.press(r.open(1)[0], alwaysAllow)
	r.gets("the lead in a paused project", lead, ToolAllowed)
	r.atOnce(r.lead("add"), ToolAllowed)

	r.must(r.SetProjectProgress(t.Context(), r.project.ID, ProjectProgress{Status: "running", StatusText: "Building"}))
	worker = r.ask(t.Context(), r.worker("One", "add"), 1)
	r.must(r.SetProjectProgress(t.Context(), r.project.ID, ProjectProgress{Status: "paused", StatusText: "Waiting for free disk space"}))
	r.gets("a worker, when the app pauses the project", worker, ToolPaused)

	lead = r.ask(t.Context(), r.lead("remove"), 1)
	_, err = r.QueueControl(t.Context(), r.project.ID, "stop", "stop")
	r.must(err)
	r.gets("the lead, when the work is stopped", lead, ToolPaused)
	r.open(0)
}
