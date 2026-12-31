package bench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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

// servedBench is a bench whose project can have the servers "one" and "two",
// which have the tool "check". It gives their IDs and their address.
func servedBench(t *testing.T) (b *testBench, one, two, address string) {
	t.Helper()
	db, err := store.Open(filepath.Join(t.TempDir(), "mcp.sqlite"), credential.New(credentialtest.New(), t.TempDir()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	b = newTestBench(t)
	p, _, err := db.CreateProject(t.Context(), "", store.ProjectInput{Name: "Project", Folder: b.repo.Folder})
	if err != nil {
		t.Fatal(err)
	}
	upstream := mcp.NewServer(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
	upstream.AddTool(&mcp.Tool{Name: "check", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "checked"}}}, nil
	})
	fixture := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return upstream }, nil))
	t.Cleanup(fixture.Close)
	servers, err := db.SaveMCPServers(t.Context(), "", map[string]store.MCPEdit{"one": {URL: fixture.URL}, "two": {URL: fixture.URL}})
	if err != nil {
		t.Fatal(err)
	}
	proxy := mcpproxy.New(mcpproxy.Config{})
	t.Cleanup(func() { proxy.Close() })
	endpoint := httptest.NewServer(proxy)
	t.Cleanup(endpoint.Close)
	b.project, b.cfg.Store, b.cfg.MCPProxy, b.cfg.MCPProxyURL = p.ID, db, proxy, endpoint.URL
	return b, servers[0].ID, servers[1].ID, fixture.URL
}

// use has the operator set the project's servers.
func (b *testBench) use(roles map[string]store.MCPRoles) {
	b.t.Helper()
	if _, err := b.cfg.Store.UpdateProjectSettings(b.t.Context(), b.project, nil, roles, nil, nil); err != nil {
		b.t.Fatal(err)
	}
}

func TestSwitchingAServerOffReachesAnAgentAtWork(t *testing.T) {
	t.Parallel()
	b, one, two, address := servedBench(t)
	ctx, folder, db, use := t.Context(), t.TempDir(), b.cfg.Store, b.use
	both := store.MCPRoles{Lead: store.MCPAll, Worker: store.MCPAll}
	use(map[string]store.MCPRoles{one: both, two: both})
	agent := func(role string, writable bool) (call func(tool string) error) {
		t.Helper()
		channel, err := b.open(ctx, folder, role, "", "", writable, turnScope{ProjectID: b.project, mcpDirectory: folder})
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
	use(map[string]store.MCPRoles{one: {Lead: store.MCPAll}, two: both})
	refused("switched off for the workers", worker("one__check"))
	works("the lead's and the other server", lead("one__check"), worker("two__check"))

	if _, err := db.SaveMCPServers(ctx, one, map[string]store.MCPEdit{"one": {URL: address + "/other"}}); err != nil {
		t.Fatal(err)
	}
	use(map[string]store.MCPRoles{one: both, two: both})
	refused("another address, switched on again", lead("one__check"))
	if err := db.RemoveMCPServer(ctx, two); err != nil {
		t.Fatal(err)
	}
	refused("removed from the app", worker("two__check"))
}

// An agent waits in its turn until the operator allows its call. A message
// doesn't wait for that, and the end of the turn ends the wait.
func TestAnAgentWaitsUntilItsCallIsAllowed(t *testing.T) {
	t.Parallel()
	b, one, _, _ := servedBench(t)
	db := b.cfg.Store
	b.use(map[string]store.MCPRoles{one: {Worker: store.MCPAsk}})
	if err := db.UpdateMember(t.Context(), store.Member{ID: "worker:3", ProjectID: b.project, Kind: "worker", Name: "Worker 3", State: "running"}); err != nil {
		t.Fatal(err)
	}
	channel, err := b.Local.open(t.Context(), t.TempDir(), "worker", "", "", true, turnScope{ProjectID: b.project, member: "worker:3", mcpDirectory: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { Close(channel) }) // when no call waits any more
	if opts := b.opens[0]; opts.ToolTimeout <= answerTime {
		t.Fatalf("the agent gives up after %s", opts.ToolTimeout)
	}
	client, err := agentClient(t.Context(), b.opens[0])
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = client.Close() })
	if _, err := client.ListTools(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	var send func(runner.Event)
	b.turn = func(context.Context, runner.SessionOptions, string) (inner *runner.Turn, err error) {
		inner, send = runner.NewTurn(func(context.Context, string) error { return nil }, func(context.Context) error { return nil })
		return inner, nil
	}
	turn, err := channel.Start(t.Context(), runner.TurnOptions{})
	if err != nil {
		t.Fatal(err)
	}
	call := func(arguments string) <-chan string {
		said := make(chan string, 1)
		go func() {
			result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "one__check", Arguments: json.RawMessage(arguments)})
			if err != nil {
				said <- err.Error()
				return
			}
			said <- result.Content[0].(*mcp.TextContent).Text
		}()
		return said
	}
	snapshot, err := db.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	chat := snapshot.Channels[len(snapshot.Channels)-1].ID
	card := func() store.Message {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
			cards, err := db.WaitingCalls(t.Context(), chat)
			if err != nil {
				t.Fatal(err)
			} else if len(cards) == 1 {
				return cards[0]
			}
		}
		t.Fatal("nobody was asked")
		return store.Message{}
	}
	first := call(`{"id":9007199254740993,"title":"Login"}`)
	asked := card()
	if asked.Text != "Worker 3 wants to use the tool `check` of the MCP server one." || asked.Card.Permission.Arguments != "id: 9007199254740993\ntitle: Login" {
		t.Fatalf("the card says %q with %q", asked.Text, asked.Card.Permission.Arguments)
	}
	if err := turn.Steer(t.Context(), "Use green."); err != nil {
		t.Fatal(err)
	}
	if said := <-first; !strings.Contains(said, "hasn't answered yet") {
		t.Fatalf("after a message: %q", said)
	}
	if _, err := db.QueueAnswer(t.Context(), asked.ID, "press", "", "allow_permission"); err != nil {
		t.Fatal(err)
	}
	// Another call isn't the one that was allowed, however little differs.
	other := call(`{"id":9007199254740992,"title":"Login"}`)
	asked = card()
	if said := <-call(`{"title":"Login", "id":9007199254740993}`); said != "checked" {
		t.Fatalf("the call that was allowed: %q", said)
	}
	// What was allowed for good and taken back again allows no later call.
	if err := turn.Steer(t.Context(), "Use blue."); err != nil {
		t.Fatal(err)
	}
	if said := <-other; !strings.Contains(said, "hasn't answered yet") {
		t.Fatalf("after another message: %q", said)
	}
	if _, err := db.QueueAnswer(t.Context(), asked.ID, "always", "", "always_allow"); err != nil {
		t.Fatal(err)
	}
	if said := <-call(`{"id":9007199254740992,"title":"Login"}`); said != "checked" {
		t.Fatalf("a call that is always allowed: %q", said)
	}
	if err := db.DecideTool(t.Context(), b.project, store.ToolDecision{Server: one, Role: "worker", Tool: "check"}, false); err != nil {
		t.Fatal(err)
	}
	other = call(`{"id":9007199254740992,"title":"Login"}`)
	asked = card()
	send(runner.Event{Kind: runner.EventEnd, Outcome: runner.OutcomeCompleted})
	if event := <-turn.Events; event.Outcome != runner.OutcomeCompleted {
		t.Fatalf("%+v", event)
	}
	if asked, err = db.Message(t.Context(), asked.ID); err != nil || !strings.HasPrefix(asked.Card.Answered, "Worker 3 isn't waiting") {
		t.Fatalf("the turn is over and the card isn't: %q %v", asked.Card.Answered, err)
	}
	if said := <-other; said == "checked" {
		t.Fatal("a call that nobody allowed was made")
	}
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
	if _, err := db.UpdateProjectSettings(ctx, p.ID, nil, map[string]store.MCPRoles{servers[0].ID: {Worker: store.MCPAll}}, nil, nil); err != nil {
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
		if said, err := s.commands.Run(t.Context(), "run_check", true, "a message", nil, func(ctx context.Context) (string, error) {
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

// The settings list what a server has, also while it is off in every project.
func TestTheSettingsListAServersTools(t *testing.T) {
	t.Parallel()
	b, one, _, _ := servedBench(t)
	tools, err := b.cfg.ServerTools(t.Context(), b.project, one)
	if err != nil || len(tools) != 1 || tools[0].Name != "check" {
		t.Fatalf("tools: %+v, %v", tools, err)
	}
	if _, err := b.cfg.ServerTools(t.Context(), b.project, "gone"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("a server that is gone: %v", err)
	}
	refuses := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var asked struct{ ID, Method any }
		_ = json.NewDecoder(r.Body).Decode(&asked)
		w.Header().Set("Content-Type", "application/json")
		switch {
		case asked.ID == nil:
			w.WriteHeader(http.StatusAccepted)
		case asked.Method == "initialize":
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%v,"result":{"protocolVersion":"2025-06-18","capabilities":{"tools":{}},"serverInfo":{"name":"refuses","version":"1"}}}`, asked.ID)
		default:
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%v,"error":{"code":-32603,"message":"no list today"}}`, asked.ID)
		}
	}))
	t.Cleanup(refuses.Close)
	servers, err := b.cfg.Store.SaveMCPServers(t.Context(), "", map[string]store.MCPEdit{"broken": {Command: "/nowhere/server"}, "refuses": {URL: refuses.URL}})
	if err != nil {
		t.Fatal(err)
	}
	for _, server := range servers {
		if _, err := b.cfg.ServerTools(t.Context(), b.project, server.ID); (server.Name == "broken" || server.Name == "refuses") && !errors.Is(err, mcpproxy.ErrNoAnswer) {
			t.Fatalf("the server that is %s: %v", server.Name, err)
		}
	}
}
