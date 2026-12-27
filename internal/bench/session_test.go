package bench

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/TKrisee/slop-machine/internal/credential"
	"github.com/TKrisee/slop-machine/internal/credential/credentialtest"
	"github.com/TKrisee/slop-machine/internal/mcpproxy"
	"github.com/TKrisee/slop-machine/internal/runner"
	"github.com/TKrisee/slop-machine/internal/store"
)

type bearer string

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+string(b))
	return http.DefaultTransport.RoundTrip(r)
}

// agentClient connects to a session's tools, as the agent's CLI does.
func agentClient(ctx context.Context, opts runner.SessionOptions) (*mcp.ClientSession, error) {
	return mcp.NewClient(&mcp.Implementation{Name: "agent", Version: "1"}, nil).Connect(ctx, &mcp.StreamableClientTransport{
		Endpoint: opts.MCPProxy.URL, HTTPClient: &http.Client{Transport: bearer(opts.MCPProxy.Token)}}, nil)
}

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
	b := newTestBench(t)
	b.cfg.Store, b.cfg.MCPProxy, b.cfg.MCPProxyURL = db, proxy, endpoint.URL
	agent := func(role string, writable bool) (call func(tool string) error) {
		t.Helper()
		channel, err := b.open(ctx, folder, role, "", "", writable, turnScope{ProjectID: p.ID, mcpDirectory: folder})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { Close(channel) })
		client, err := agentClient(ctx, b.opens[len(b.opens)-1])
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

// A worker reads the names of its servers and never their secrets, and its
// access to them ends with its session.
func TestAWorkersSessionKeepsItsServersSecretsAndEndsWithIt(t *testing.T) {
	t.Parallel()
	ctx, folder := t.Context(), t.TempDir()
	const secret = "synthetic-upstream-secret"
	b := newTestBench(t)
	db, err := store.Open(filepath.Join(t.TempDir(), "mcp.sqlite"), credential.New(credentialtest.New(), t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	p, _, err := db.CreateProject(ctx, "", store.ProjectInput{Name: "Project", Folder: folder})
	if err != nil {
		t.Fatal(err)
	}
	value := secret
	servers, err := db.SaveMCPServers(ctx, "", map[string]store.MCPEdit{"fixture": {URL: "https://upstream.example.test/mcp", Headers: map[string]*string{"Authorization": &value}}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.UpdateProjectSettings(ctx, p.ID, nil, map[string]store.MCPRoles{servers[0].ID: {Worker: true}}, nil, nil); err != nil {
		t.Fatal(err)
	}
	proxy := mcpproxy.New(mcpproxy.Config{})
	t.Cleanup(func() { proxy.Close() })
	b.cfg.Store, b.cfg.MCPProxy, b.cfg.MCPProxyURL = db, proxy, "http://127.0.0.1:8412/api/mcp/proxy"
	worker, err := b.open(ctx, folder, "worker", "", "", true, turnScope{ProjectID: p.ID, mcpDirectory: folder})
	if err != nil {
		t.Fatal(err)
	}
	opts := b.opens[0]
	if guide := opts.DeveloperInstructions; !strings.Contains(guide, "role: fixture") ||
		!strings.Contains(guide, "Do not probe a separate native connector") || strings.Contains(guide, secret) {
		t.Fatal("worker did not get names-only guidance for the scoped app connection")
	}
	refused := func() bool {
		r := httptest.NewRequest(http.MethodGet, b.cfg.MCPProxyURL, nil)
		r.RemoteAddr = "127.0.0.1:33333"
		r.Header.Set("Authorization", "Bearer "+opts.MCPProxy.Token)
		w := httptest.NewRecorder()
		proxy.ServeHTTP(w, r)
		return w.Code == http.StatusUnauthorized
	}
	if refused() {
		t.Fatal("the worker's token doesn't work")
	}
	Close(worker)
	if !refused() {
		t.Fatal("closed worker retained its bearer")
	}
}

// A message sets a long call of the app's aside before the provider gets it,
// and the turn is over only once what that call started has ended.
func TestATurnTakesItsCommandsAlong(t *testing.T) {
	t.Parallel()
	b := newTestBench(t)
	channel, err := b.Local.Open(t.Context(), Session{Folder: t.TempDir(), Seat: Seat{Role: "intake"}})
	if err != nil {
		t.Fatal(err)
	}
	s := channel.(*session)
	var send func(runner.Event)
	early := make(chan struct{})
	b.turn = func(context.Context, runner.SessionOptions, string) (inner *runner.Turn, err error) {
		inner, send = runner.NewTurn(func(context.Context, string) error {
			<-early // the call must be back, or the agent couldn't read the message
			return nil
		}, func(context.Context) error { return nil })
		return inner, nil
	}
	turn, err := s.Start(t.Context(), runner.TurnOptions{})
	if err != nil {
		t.Fatal(err)
	}
	began, ended := make(chan struct{}), false
	go func() {
		defer close(early)
		if said, err := s.commands.Run(t.Context(), "run_check", true, "a message", func(ctx context.Context) (string, error) {
			close(began)
			<-ctx.Done()
			time.Sleep(50 * time.Millisecond)
			ended = true
			return "", nil
		}); err != nil || said != "a message" {
			t.Errorf("the call returned %q, %v", said, err)
		}
	}()
	<-began
	if err := turn.Steer(t.Context(), "Use green."); err != nil {
		t.Fatal(err)
	}
	send(runner.Event{Kind: runner.EventEnd, Outcome: runner.OutcomeCompleted})
	if event := <-turn.Events; event.Kind != runner.EventEnd || event.Outcome != runner.OutcomeCompleted || !ended {
		t.Fatalf("%+v came while a command still ran: %v", event, !ended)
	}
}

// A provider that doesn't confirm that it stopped holds nobody up for good,
// also when it doesn't even answer.
func TestATurnThatDoesNotStopEndsUnconfirmed(t *testing.T) {
	t.Parallel()
	b := newTestBench(t)
	b.turn = func(context.Context, runner.SessionOptions, string) (*runner.Turn, error) {
		inner, _ := runner.NewTurn(nil, func(context.Context) error { select {} })
		return inner, nil
	}
	channel, err := b.Local.Open(t.Context(), Session{Folder: t.TempDir(), Seat: Seat{Role: "intake"}})
	if err != nil {
		t.Fatal(err)
	}
	turn, err := channel.Start(t.Context(), runner.TurnOptions{})
	if err != nil {
		t.Fatal(err)
	}
	soon, cancel := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer cancel()
	_ = turn.Interrupt(soon)
	if event := <-turn.Events; event.Outcome != runner.OutcomeFailed || event.Text != Unconfirmed {
		t.Fatalf("ended with %+v", event)
	}
}

// An answer counts when the time ran out while the turn's commands ended.
func TestAnAnswerAtTheLastMomentCounts(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	var out struct{ Answer string }
	err := Turn(ctx, testChannel(func(context.Context, runner.TurnOptions) (*runner.Turn, error) {
		cancel()
		return answers(map[string]string{"answer": "It works."}, "")
	}), runner.TurnOptions{}, &out, nil)
	if err != nil || out.Answer != "It works." {
		t.Fatalf("%q, %v", out.Answer, err)
	}
}

// An agent attaches files from the folders it works in and its TMPDIR, except
// hidden ones.
func TestAgentsAttachOnlyFilesOfTheirOwn(t *testing.T) {
	t.Parallel()
	ctx, at := inTurn(t, t.TempDir())
	for path, data := range map[string]string{"shots/after.png": "a picture", ".env": "KEY=1", "a/.config/token": "secret"} {
		path = filepath.Join(at.folders[0], path)
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(data), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	outside, times := filepath.Join(t.TempDir(), "other.txt"), filepath.Join(at.temp, "times.csv")
	if err := errors.Join(os.WriteFile(outside, nil, 0o600), os.WriteFile(times, []byte("9:00,free"), 0o600), os.Symlink(outside, filepath.Join(at.folders[0], "link.txt"))); err != nil {
		t.Fatal(err)
	}
	ctx = WithFiles(ctx, at.readFile)
	for _, refused := range []string{outside, "../" + filepath.Base(at.temp) + "/times.csv", "link.txt", "./.env", "a/.config/token", "shots", "missing.png"} {
		if _, err := Files(ctx, []string{refused}); err == nil {
			t.Errorf("%s was attached", refused)
		}
	}
	if files, err := Files(ctx, []string{"./shots/after.png", "$TMPDIR/times.csv"}); err != nil || len(files) != 2 {
		t.Fatalf("%d files, %v", len(files), err)
	}
	windows := WithFiles(t.Context(), func(string, int) ([]byte, error) { return []byte("a,b"), nil })
	if files, err := Files(windows, []string{`C:\work\times.csv`}); err != nil || len(files) != 1 {
		t.Fatalf("a file on another computer: %v", err)
	}
}
