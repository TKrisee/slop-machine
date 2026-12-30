package project

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/TKrisee/slop-machine/internal/bench"
	"github.com/TKrisee/slop-machine/internal/credential"
	"github.com/TKrisee/slop-machine/internal/credential/credentialtest"
	"github.com/TKrisee/slop-machine/internal/mcpproxy"
	"github.com/TKrisee/slop-machine/internal/runner"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

func TestMCPProjectSessionIsRoleScopedAndRevokedOnQuietRestart(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	folder, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	credentials := credentialtest.New()
	db, err := store.Open(filepath.Join(t.TempDir(), "mcp.sqlite"), credential.New(credentials, t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	chatter := "brief"
	if _, err := db.UpdateSettingsWithCatalog(ctx, store.SettingsPatch{Chatter: &chatter}, nil); err != nil {
		t.Fatal(err)
	}
	p, ch, err := db.CreateProject(ctx, "", store.ProjectInput{Name: "Project", Folder: folder})
	if err != nil {
		t.Fatal(err)
	}
	secret := "synthetic-upstream-secret"
	servers, err := db.SaveMCPServers(ctx, "", map[string]store.MCPEdit{"fixture": {URL: "https://upstream.example.test/mcp", Headers: map[string]*string{"Authorization": &secret}}})
	if err != nil {
		t.Fatal(err)
	}
	var promptReads atomic.Int32
	credentials.Before = func(op, _ string, _ []byte) error {
		if op == "get" {
			promptReads.Add(1)
			return credential.ErrUnavailable
		}
		return nil
	}
	id := servers[0].ID
	use := func(roles store.MCPRoles) {
		t.Helper()
		_, err := db.UpdateProjectSettings(ctx, p.ID, nil, map[string]store.MCPRoles{id: roles}, nil, nil)
		news, read := db.PendingProjectInputs(ctx) // the Lead hears about the server before it works on
		if err := errors.Join(err, read, db.MarkProjectInput(ctx, messageIDs(news)...)); err != nil {
			t.Fatal(err)
		}
	}
	use(store.MCPRoles{Lead: store.MCPAll})
	proxy := mcpproxy.New(mcpproxy.Config{})
	defer proxy.Close()
	const endpoint = "http://127.0.0.1:8412/api/mcp/proxy"
	backend := &policyFixtureRunner{}
	e := New(Config{Config: bench.Config{Skills: noSkills(t), Store: db, Runner: backend, MCPProxy: proxy, MCPProxyURL: endpoint}})
	defer e.closeLeads()
	s := &projectState{ProjectID: p.ID, ChannelID: ch.ID, Repository: workspace.Project{Folder: folder}}
	lead, err := e.leadSession(ctx, s, folder, nil)
	if err != nil {
		t.Fatal(err)
	}
	opts := backend.opens[0]
	if opts.MCPProxy == nil || opts.MCPProxy.URL != endpoint || opts.MCPProxy.Token == "" || opts.MCPProxy.Token == secret {
		t.Fatal("provider did not receive only the scoped proxy connection")
	}
	request := func(token string) int {
		r := httptest.NewRequest(http.MethodGet, endpoint, nil)
		r.RemoteAddr = "127.0.0.1:33333"
		r.Header.Set("Authorization", "Bearer "+token)
		rr := httptest.NewRecorder()
		proxy.ServeHTTP(rr, r)
		return rr.Code
	}
	if request(opts.MCPProxy.Token) == http.StatusUnauthorized {
		t.Fatal("current session rejected its token")
	}
	c, err := e.local.Open(ctx, bench.Session{Project: p.ID, Folder: folder, Servers: folder, Seat: bench.Seat{Role: "routing"}})
	if err != nil {
		t.Fatal(err)
	}
	bench.Close(c)
	if backend.opens[len(backend.opens)-1].MCPProxy != nil {
		t.Fatal("routing received MCP outside its authorization")
	}

	reused, err := e.leadSession(ctx, s, folder, nil)
	if err != nil || reused != lead {
		t.Fatalf("stable grants did not reuse the lead: %v", err)
	}
	use(store.MCPRoles{Worker: store.MCPAll})
	next, err := e.leadSession(ctx, s, folder, nil)
	if err != nil || next == lead || strings.Contains(backend.opens[len(backend.opens)-1].DeveloperInstructions, "role: fixture") {
		t.Fatalf("quiet lead restart did not apply revoked grants: reused=%v, err=%v", next == lead, err)
	}
	if request(opts.MCPProxy.Token) != http.StatusUnauthorized {
		t.Fatal("replaced session retained its bearer")
	}
	if promptReads.Load() != 0 {
		t.Fatal("opening or restarting a project channel read connector credentials")
	}
	profile := "budget"
	if _, err := db.UpdateProjectSettings(ctx, p.ID, &profile, nil, nil, nil); err != nil {
		t.Fatal(err)
	}
	if cheap, err := e.leadSession(ctx, s, folder, nil); err != nil || cheap == next {
		t.Fatalf("the Lead works on by the cost profile that was changed: %v", err)
	}
}

// A worker waits until the customer allows its call, and the others work on. A
// pause and a stop end the wait and leave no card behind.
func TestAWorkersCallWaitsForTheCustomer(t *testing.T) {
	t.Parallel()
	ctx, f := t.Context(), newChatFixture(t)
	board := mcp.NewServer(&mcp.Implementation{Name: "board", Version: "1"}, nil)
	board.AddTool(&mcp.Tool{Name: "add", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "added"}}}, nil
	})
	served := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return board }, nil))
	t.Cleanup(served.Close)
	servers, err := f.cfg.Store.SaveMCPServers(ctx, "", map[string]store.MCPEdit{"board": {URL: served.URL}})
	if err == nil {
		_, err = f.cfg.Store.UpdateProjectSettings(ctx, f.state.ProjectID, nil, map[string]store.MCPRoles{servers[0].ID: {Worker: store.MCPAsk}}, nil, nil)
	}
	if err != nil {
		t.Fatal(err)
	}
	calls, said := make(chan bool, 1), make(chan string, 9)
	f.uses = func(ctx context.Context, id string, opts runner.SessionOptions) {
		for id == "p-main" {
			select {
			case <-calls:
			case <-ctx.Done():
				return
			}
			text, err := useTool(ctx, opts, "board__add", map[string]any{"title": "Login"})
			if err != nil {
				text = err.Error()
			}
			said <- text
		}
	}
	press := func(action string) {
		t.Helper()
		if _, err := f.cfg.Store.QueueControl(ctx, f.state.ProjectID, action, action); err != nil {
			t.Fatal(err)
		}
		f.Wake()
	}
	card := func() store.Message {
		t.Helper()
		var cards []store.Message
		waitFor(t, "the card", func() bool {
			cards, err = f.cfg.Store.WaitingCalls(ctx, f.state.ChannelID)
			return err == nil && len(cards) == 1
		})
		return cards[0]
	}
	status := func() string {
		t.Helper()
		snapshot, err := f.cfg.Store.Snapshot(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return snapshot.Projects[0].Status + ": " + snapshot.Projects[0].StatusText
	}
	runEngine(t, f.Engine)
	calls <- true
	if text := card().Text; !strings.HasSuffix(text, " wants to use the tool `add` of the MCP server board.") || !strings.HasPrefix(text, "Worker ") {
		t.Fatalf("the card says %q", text)
	}
	f.finish["p-tests"] <- "Wrong input is refused now."
	waitFor(t, "the other worker to finish", func() bool { return f.workersDone("p-tests") })
	if now := status(); now != "waiting: Waiting for your answer" {
		t.Fatalf("the project is %s", now)
	}
	press("pause")
	if text := <-said; !strings.Contains(text, "The project is paused") {
		t.Fatalf("after a pause: %q", text)
	}
	waitFor(t, "the pause", func() bool { return status() == "paused: Paused" })
	press("resume")
	waitFor(t, "the project to go on", func() bool { return strings.HasPrefix(status(), "running") })
	calls <- true
	if _, err := f.cfg.Store.QueueAnswer(ctx, card().ID, "press", "", "allow_permission"); err != nil {
		t.Fatal(err)
	}
	if text := <-said; text != "added" {
		t.Fatalf("allowed: %q", text)
	}
	calls <- true
	last := card()
	press("stop")
	if text := <-said; text == "added" {
		t.Fatal("a call that nobody allowed was made")
	}
	waitFor(t, "the card to close", func() bool {
		last, err = f.cfg.Store.Message(ctx, last.ID)
		return err == nil && strings.HasPrefix(last.Card.Answered, "The work was paused or stopped.")
	})
	waitFor(t, "the stop", func() bool { return status() == "paused: Stopped" })
}
