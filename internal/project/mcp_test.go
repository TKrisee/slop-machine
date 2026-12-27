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

	"github.com/TKrisee/slop-machine/internal/credential"
	"github.com/TKrisee/slop-machine/internal/credential/credentialtest"
	"github.com/TKrisee/slop-machine/internal/mcpproxy"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/workspace"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestSwitchingAServerOffReachesAnAgentAtWork(t *testing.T) {
	t.Parallel()
	ctx, folder := t.Context(), t.TempDir()
	db, err := store.Open(filepath.Join(t.TempDir(), "mcp.sqlite"), credential.New(credentialtest.New(), t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	p, _, err := db.CreateProject(ctx, "", store.ProjectInput{Name: "Project", Folder: folder})
	if err != nil {
		t.Fatal(err)
	}
	upstream := mcp.NewServer(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
	upstream.AddTool(&mcp.Tool{Name: "check", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{}, nil
	})
	fixture := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return upstream }, nil))
	t.Cleanup(fixture.Close)
	servers, err := db.SaveMCPServers(ctx, "", map[string]store.MCPEdit{"one": {URL: fixture.URL}, "two": {URL: fixture.URL}})
	if err != nil {
		t.Fatal(err)
	}
	one, two := servers[0].ID, servers[1].ID
	use := func(roles map[string]store.MCPRoles) {
		t.Helper()
		if _, err := db.UpdateProjectSettings(ctx, p.ID, nil, roles, nil, nil); err != nil {
			t.Fatal(err)
		}
	}
	both := store.MCPRoles{Lead: true, Worker: true}
	use(map[string]store.MCPRoles{one: both, two: both})
	proxy := mcpproxy.New(mcpproxy.Config{})
	t.Cleanup(func() { proxy.Close() })
	endpoint := httptest.NewServer(proxy)
	t.Cleanup(endpoint.Close)
	backend := &policyFixtureRunner{}
	e := newEngine(Config{Skills: noSkills(t), Store: db, Runner: backend, MCPProxy: proxy, MCPProxyURL: endpoint.URL})
	agent := func(role string, writable bool) (call func(tool string) error) {
		t.Helper()
		channel, err := e.open(ctx, folder, role, "", "", writable, turnScope{ProjectID: p.ID, mcpDirectory: folder})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { closeChannel(channel) })
		client, err := mcp.NewClient(&mcp.Implementation{Name: "agent", Version: "1"}, nil).Connect(ctx, &mcp.StreamableClientTransport{
			Endpoint: endpoint.URL, HTTPClient: &http.Client{Transport: bearer(backend.opens[len(backend.opens)-1].MCPProxy.Token)}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = client.Close() })
		if _, err := client.ListTools(ctx, nil); err != nil {
			t.Fatal(err)
		}
		return func(tool string) error {
			result, err := client.CallTool(ctx, &mcp.CallToolParams{Name: tool})
			if err == nil && result.IsError {
				err = errors.New(result.Content[0].(*mcp.TextContent).Text)
			}
			return err
		}
	}
	lead, worker := agent("lead", false), agent("worker", true)
	refused := func(when string, err error) {
		t.Helper()
		if err == nil || !strings.Contains(err.Error(), "The customer switched") {
			t.Fatalf("%s: %v", when, err)
		}
	}
	works := func(when string, errs ...error) {
		t.Helper()
		if err := errors.Join(errs...); err != nil {
			t.Fatalf("%s: %v", when, err)
		}
	}
	works("switched on", lead("one__check"), lead("two__check"), worker("one__check"), worker("two__check"))
	use(map[string]store.MCPRoles{one: {Lead: true}, two: both})
	refused("switched off for the workers", worker("one__check"))
	works("the lead's and the other server", lead("one__check"), worker("two__check"))

	if _, err := db.SaveMCPServers(ctx, one, map[string]store.MCPEdit{"one": {URL: fixture.URL + "/other"}}); err != nil {
		t.Fatal(err)
	}
	use(map[string]store.MCPRoles{one: both, two: both})
	refused("another address, switched on again", lead("one__check"))
	if err := db.RemoveMCPServer(ctx, two); err != nil {
		t.Fatal(err)
	}
	refused("removed from the app", worker("two__check"))
}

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
	use(store.MCPRoles{Lead: true})
	proxy := mcpproxy.New(mcpproxy.Config{})
	defer proxy.Close()
	const endpoint = "http://127.0.0.1:8412/api/mcp/proxy"
	backend := &policyFixtureRunner{}
	e := newEngine(Config{Skills: noSkills(t), Store: db, Runner: backend, MCPProxy: proxy, MCPProxyURL: endpoint})
	defer e.closeLeads()
	s := &projectState{ProjectID: p.ID, ChannelID: ch.ID, Repository: workspace.Project{Folder: folder}}
	lead, at, err := e.lead(ctx, s, folder)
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
	for _, turn := range []struct {
		role     string
		writable bool
	}{{"worker", true}, {"routing", false}} {
		c, err := e.open(ctx, folder, turn.role, "", "", turn.writable, turnScope{ProjectID: p.ID, mcpDirectory: folder})
		if err != nil {
			t.Fatal(err)
		}
		closeChannel(c)
		if backend.opens[len(backend.opens)-1].MCPProxy != nil {
			t.Fatalf("%s received MCP outside its authorization", turn.role)
		}
	}

	e.leave(at)
	reused, at, err := e.lead(ctx, s, folder)
	if err != nil || reused != lead {
		t.Fatalf("stable grants did not reuse the lead: %v", err)
	}
	use(store.MCPRoles{Worker: true})
	e.leave(at)
	next, _, err := e.lead(ctx, s, folder)
	if err != nil || next == lead || strings.Contains(backend.opens[len(backend.opens)-1].DeveloperInstructions, "role: fixture") {
		t.Fatalf("quiet lead restart did not apply revoked grants: reused=%v, err=%v", next == lead, err)
	}
	if request(opts.MCPProxy.Token) != http.StatusUnauthorized {
		t.Fatal("replaced session retained its bearer")
	}
	worker, err := e.open(ctx, folder, "worker", "", "", true, turnScope{ProjectID: p.ID, mcpDirectory: folder})
	if err != nil {
		t.Fatal(err)
	}
	latest := backend.opens[len(backend.opens)-1].MCPProxy
	if latest == nil || latest.Token == opts.MCPProxy.Token {
		t.Fatal("worker did not receive an independent session token")
	}
	workerOptions := backend.opens[len(backend.opens)-1]
	if guide := workerOptions.DeveloperInstructions; !strings.Contains(guide, "role: fixture") ||
		!strings.Contains(guide, "Do not probe a separate native connector") || strings.Contains(guide, secret) {
		t.Fatal("worker did not get names-only guidance for the scoped app connection")
	}
	closeChannel(worker)
	if request(latest.Token) != http.StatusUnauthorized {
		t.Fatal("closed worker retained its bearer")
	}
	if promptReads.Load() != 0 {
		t.Fatal("opening or restarting a project channel read connector credentials")
	}
}
