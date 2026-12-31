package mcpproxy

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TKrisee/slop-machine/internal/platform"
	"github.com/TKrisee/slop-machine/internal/shell/shelltest"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func everything(context.Context, string) (store.MCPRules, error) {
	return store.MCPRules{Mode: store.MCPAll}, nil
}

func always(context.Context, store.ToolCall, json.RawMessage) (store.ToolAnswer, error) {
	return store.ToolAllowed, nil
}

func TestScopedMCPProxyHTTPAndStdioIsolation(t *testing.T) {
	t.Setenv("HOME", t.TempDir()) // Windows may have no HOME, and $HOME must expand
	var calls atomic.Int32
	upstream := mcp.NewServer(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
	upstream.AddTool(&mcp.Tool{Name: "check", InputSchema: map[string]any{"type": "object"}, Meta: mcp.Meta{"anthropic/alwaysLoad": true}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		calls.Add(1)
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "remote-ok"}}}, nil
	})
	upstreamHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return upstream }, nil)
	fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer synthetic-upstream-finance-secret" {
			http.Error(w, "auth missing", http.StatusUnauthorized)
			return
		}
		upstreamHandler.ServeHTTP(w, r)
	}))
	defer fixture.Close()
	proxy := New(Config{})
	defer proxy.Close()
	downstream := httptest.NewServer(proxy)
	defer downstream.Close()
	var activity atomic.Int32
	lead, err := proxy.Open(Scope{CWD: t.TempDir(), Rules: everything, MayCall: always, Servers: map[string]Upstream{
		"remote": {URL: fixture.URL, Headers: map[string]string{"Authorization": "Bearer synthetic-upstream-finance-secret"}},
	}, Activity: func(server string) func() {
		if server == "remote" {
			activity.Add(1)
		}
		return func() { activity.Add(1) }
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer lead.Close()
	cwd := t.TempDir()
	worker, err := proxy.Open(Scope{CWD: cwd, Rules: everything, MayCall: always, Servers: map[string]Upstream{
		"local": {Command: os.Args[0], Args: []string{"-test.run=^TestMCPStdioFixture$", "$HOME/x"}, Env: map[string]string{"SLOP_MACHINE_MCP_FIXTURE": "child"}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer worker.Close()
	if lead.Token() == worker.Token() {
		t.Fatal("shared channel authorization")
	}
	leadClient, workerClient := agentClient(t, downstream.URL, lead), agentClient(t, downstream.URL, worker)
	if _, err := os.Stat(filepath.Join(cwd, "fixture.pid")); !os.IsNotExist(err) {
		t.Fatal("stdio launched before tool discovery")
	}
	for client, want := range map[*mcp.ClientSession]string{leadClient: "remote__check", workerClient: "local__where"} {
		catalog, err := client.ListTools(t.Context(), nil)
		if err != nil || len(catalog.Tools) != 1 || catalog.Tools[0].Name != want {
			t.Fatal("incorrect scoped MCP catalog")
		}
		if catalog.Tools[0].Meta["anthropic/alwaysLoad"] != nil {
			t.Fatal("a server's tool would be in every session of Claude's with its whole description")
		}
	}
	result, err := leadClient.CallTool(t.Context(), &mcp.CallToolParams{Name: "remote__check"})
	if err != nil || result.IsError || calls.Load() != 1 || activity.Load() != 2 {
		t.Fatal("approved remote tool or names-only activity missing")
	}
	if _, err := workerClient.CallTool(t.Context(), &mcp.CallToolParams{Name: "remote__check"}); err == nil || calls.Load() != 1 {
		t.Fatal("cross-project tool call reached the upstream")
	}
	result, err = workerClient.CallTool(t.Context(), &mcp.CallToolParams{Name: "local__where"})
	if err != nil || result.IsError || len(result.Content) != 1 || result.Content[0].(*mcp.TextContent).Text != "worker-cwd-ok" {
		t.Fatal("stdio tool did not see its verified cwd")
	}
	request, _ := http.NewRequestWithContext(t.Context(), http.MethodDelete, downstream.URL, nil)
	request.Header.Set("Authorization", "Bearer "+worker.Token())
	request.Header.Set("Mcp-Session-Id", leadClient.ID())
	received, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	received.Body.Close()
	if received.StatusCode < 400 {
		t.Fatal("bearer could act on another MCP session")
	}
	if args, _ := os.ReadFile(filepath.Join(cwd, "fixture.args")); string(args) != os.Getenv("HOME")+"/x" {
		t.Fatalf("stdio args did not expand $HOME: %q", args)
	}
	pidData, err := os.ReadFile(filepath.Join(cwd, "fixture.pid"))
	if err != nil {
		t.Fatal(err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(pidData)))
	if err != nil || pid <= 1 {
		t.Fatal("invalid fixture process")
	}
	if err := worker.Close(); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(10 * time.Second); shelltest.Running(pid); time.Sleep(20 * time.Millisecond) { // Windows lists it a little longer
		if time.Now().After(deadline) {
			t.Fatal("stdio process survived session revocation")
		}
	}
	if _, err := workerClient.ListTools(t.Context(), nil); err == nil {
		t.Fatal("revoked bearer was accepted")
	}
}

// agentClient connects to the proxy the way an agent does, with the session's
// bearer token.
func agentClient(t *testing.T, endpoint string, session *Session) *mcp.ClientSession {
	t.Helper()
	return agentClientWith(t, endpoint, session, nil)
}

func agentClientWith(t *testing.T, endpoint string, session *Session, options *mcp.ClientOptions) *mcp.ClientSession {
	t.Helper()
	token := session.Token()
	client := mcp.NewClient(&mcp.Implementation{Name: "fixture-client", Version: "1"}, options)
	ch, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{Endpoint: endpoint, HTTPClient: &http.Client{
		Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
			r = r.Clone(r.Context())
			r.Header.Set("Authorization", "Bearer "+token)
			return http.DefaultTransport.RoundTrip(r)
		}),
	}}, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ch.Close() })
	return ch
}

func TestAServerSwitchedOffIsRefusedInAnOpenSession(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	arrived, finished := make(chan struct{}), make(chan struct{})
	finish := sync.OnceFunc(func() { close(finished) })
	var calls, listings atomic.Int32
	upstream := mcp.NewServer(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
	upstream.AddTool(&mcp.Tool{Name: "check", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		calls.Add(1)
		return &mcp.CallToolResult{}, nil
	})
	upstream.AddTool(&mcp.Tool{Name: "wait", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		close(arrived)
		<-finished
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "finished"}}}, nil
	})
	upstream.AddReceivingMiddleware(func(next mcp.MethodHandler) mcp.MethodHandler {
		return func(ctx context.Context, method string, request mcp.Request) (mcp.Result, error) {
			if method == "tools/list" {
				listings.Add(1)
			}
			return next(ctx, method, request)
		}
	})
	fixture := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return upstream }, nil))
	defer fixture.Close()
	proxy := New(Config{})
	defer proxy.Close()
	downstream := httptest.NewServer(proxy)
	defer downstream.Close()
	var off atomic.Bool
	session, err := proxy.Open(Scope{CWD: t.TempDir(), Servers: map[string]Upstream{"one": {URL: fixture.URL}, "two": {URL: fixture.URL}},
		Rules: func(_ context.Context, server string) (store.MCPRules, error) {
			if server == "one" && off.Load() {
				return store.MCPRules{}, nil
			}
			return store.MCPRules{Mode: store.MCPAll}, nil
		},
		MayCall: func(_ context.Context, call store.ToolCall, _ json.RawMessage) (store.ToolAnswer, error) {
			if call.Server == "one" && off.Load() {
				return store.ToolOff, nil
			}
			return store.ToolAllowed, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	changed := make(chan struct{}, 9)
	client := agentClientWith(t, downstream.URL, session, &mcp.ClientOptions{ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) {
		changed <- struct{}{}
	}})
	announced := func() (heard bool) {
		for {
			select {
			case <-changed:
				heard = true
			case <-time.After(500 * time.Millisecond):
				return heard
			}
		}
	}
	for _, first := range []bool{true, false} { // Claude lists the tools again after each announcement
		if catalog, err := client.ListTools(ctx, nil); err != nil || len(catalog.Tools) != 4 || announced() != first {
			t.Fatalf("catalog = %v, %v; only the first listing announces it (first: %t)", catalog, err, first)
		}
	}
	underway := make(chan string, 1)
	go func() {
		result, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "one__wait"})
		if err != nil {
			underway <- err.Error()
			return
		}
		underway <- result.Content[0].(*mcp.TextContent).Text
	}()
	defer finish()
	select {
	case <-arrived:
	case text := <-underway:
		t.Fatalf("the call didn't reach the server: %s", text)
	}
	off.Store(true)
	listed := listings.Load()
	result, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "one__check"})
	if err != nil || !result.IsError || !strings.Contains(result.Content[0].(*mcp.TextContent).Text, "The customer switched one off") || calls.Load() != 0 {
		t.Fatalf("a call after switching off = %v, %v, %d calls reached the server", result, err, calls.Load())
	}
	if !announced() || listings.Load() != listed {
		t.Fatal("the agent wasn't told that its tools changed, or the refusal bothered the other server")
	}
	if result, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "two__check"}); err != nil || result.IsError || calls.Load() != 1 {
		t.Fatalf("the other server's tool: %v, %v", result, err)
	}
	catalog, err := client.ListTools(ctx, nil)
	if err != nil || len(catalog.Tools) != 2 || slices.ContainsFunc(catalog.Tools, func(tool *mcp.Tool) bool { return strings.HasPrefix(tool.Name, "one__") }) {
		t.Fatalf("catalog after switching off = %v, %v", catalog, err)
	}
	finish()
	if text := <-underway; text != "finished" {
		t.Fatalf("the call that was on its way ended with %q", text)
	}
}

// Each tool has its own answer. The operator reads what a call would do, and
// never a stored secret or a password.
func TestAToolIsCalledOnlyWithTheOperatorsAnswer(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	var calls atomic.Int32
	upstream := mcp.NewServer(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
	for _, tool := range []*mcp.Tool{{Name: "add", Title: "Add a card", Description: "Puts a card on the board."}, {Name: "list"}, {Name: "remove"}, {Name: "rename"}} {
		tool.InputSchema = map[string]any{"type": "object"}
		upstream.AddTool(tool, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			calls.Add(1)
			return &mcp.CallToolResult{}, nil
		})
	}
	fixture := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return upstream }, nil))
	defer fixture.Close()
	proxy := New(Config{})
	defer proxy.Close()
	downstream := httptest.NewServer(proxy)
	defer downstream.Close()
	var answer atomic.Value
	answer.Store(store.ToolDenied)
	asked := make(chan store.ToolCall, 9)
	session, err := proxy.Open(Scope{CWD: t.TempDir(), Servers: map[string]Upstream{"board": {Resolve: func(context.Context) (Upstream, error) {
		return Upstream{URL: fixture.URL, Headers: map[string]string{"X-Key": "synthetic-stored-secret"}}, nil
	}}},
		Rules: func(context.Context, string) (store.MCPRules, error) {
			return store.MCPRules{Mode: store.MCPAsk, Decided: map[string]bool{"list": true, "remove": false}}, nil
		},
		MayCall: func(_ context.Context, call store.ToolCall, _ json.RawMessage) (store.ToolAnswer, error) {
			asked <- call
			return answer.Load().(store.ToolAnswer), nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	client := agentClient(t, downstream.URL, session)
	catalog, err := client.ListTools(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	offered := map[string]string{}
	for _, tool := range catalog.Tools {
		offered[tool.Name] = tool.Description
	}
	if want := map[string]string{"board__add": "Puts a card on the board." + asksFirst, "board__list": "", "board__rename": strings.TrimSpace(asksFirst)}; !maps.Equal(offered, want) {
		t.Fatalf("the agent is offered %q, not %q", offered, want)
	}
	call := func(tool string) string {
		t.Helper()
		result, err := client.CallTool(ctx, &mcp.CallToolParams{Name: "board__" + tool, Arguments: map[string]any{
			"title": "Fix the login page", "labels": []string{"bug"}, "key": "synthetic-stored-secret", "password": "correct-horse-7", "text": strings.Repeat("long ", 200)}})
		if err != nil {
			t.Fatal(err)
		} else if !result.IsError {
			return ""
		}
		return result.Content[0].(*mcp.TextContent).Text
	}
	if said := call("add"); !strings.Contains(said, "doesn't allow this call") || calls.Load() != 0 {
		t.Fatalf("a denied call: %q, %d calls reached the server", said, calls.Load())
	}
	got := <-asked
	if got.Server != "board" || got.Tool != "add" || got.About != "Add a card: Puts a card on the board." ||
		!strings.HasPrefix(got.Arguments, "key: [hidden]\nlabels: [\"bug\"]\npassword: [hidden]\ntext: long long") || !strings.HasSuffix(got.Arguments, " … (shortened)\ntitle: Fix the login page") {
		t.Fatalf("the operator reads %+v", got)
	}
	// The same for an agent on another computer.
	if offers := session.Offers(ctx); len(offers) != 3 || offers[0].Tool.Description != offered["board__add"] {
		t.Fatalf("it is offered %+v", offers)
	}
	if _, err := session.Call(ctx, "board__add", nil); err != nil {
		t.Fatal(err)
	}
	if elsewhere := <-asked; elsewhere.About != got.About {
		t.Fatalf("the operator reads %q of a call from another computer", elsewhere.About)
	}
	answer.Store(store.ToolAnswer(""))
	if said := call("add"); !strings.Contains(said, "hasn't answered yet") || !strings.Contains(said, "call board__add again") || calls.Load() != 0 {
		t.Fatalf("a call without an answer yet: %q, %d calls reached the server", said, calls.Load())
	}
	answer.Store(store.ToolAllowed)
	if said := call("add"); said != "" || calls.Load() != 1 {
		t.Fatalf("an allowed call: %q, %d calls reached the server", said, calls.Load())
	}
	answer.Store(store.ToolNever)
	if said := call("rename"); !strings.Contains(said, "never allows") || calls.Load() != 1 {
		t.Fatalf("a call that is never allowed: %q, %d calls reached the server", said, calls.Load())
	}
}

func TestGitHubMCPToolsAreReadOnly(t *testing.T) {
	var writes atomic.Int32
	upstream := mcp.NewServer(&mcp.Implementation{Name: "github", Version: "1"}, nil)
	upstream.AddTool(&mcp.Tool{Name: "get_file_contents", InputSchema: map[string]any{"type": "object"}, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "readme"}}}, nil
		})
	upstream.AddTool(&mcp.Tool{Name: "create_or_update_file", InputSchema: map[string]any{"type": "object"}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			writes.Add(1)
			return &mcp.CallToolResult{}, nil
		})
	fixture := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return upstream }, nil))
	defer fixture.Close()
	target, _ := url.Parse(fixture.URL)
	// Requests for GitHub's MCP host reach the local fixture instead.
	proxy := New(Config{SignedIn: func(r *http.Request, _ Upstream) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.URL.Scheme, r.URL.Host, r.Host = target.Scheme, target.Host, target.Host
		return http.DefaultTransport.RoundTrip(r)
	}})
	defer proxy.Close()
	downstream := httptest.NewServer(proxy)
	defer downstream.Close()
	session, err := proxy.Open(Scope{CWD: t.TempDir(), Rules: everything, MayCall: always, Servers: map[string]Upstream{
		"github": {URL: "https://api.githubcopilot.com/mcp/"},
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	client := agentClient(t, downstream.URL, session)
	catalog, err := client.ListTools(t.Context(), nil)
	if err != nil || len(catalog.Tools) != 1 || catalog.Tools[0].Name != "github__get_file_contents" {
		t.Fatalf("GitHub catalog = %v, %v; want only the read-only tool", catalog, err)
	}
	result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "github__get_file_contents"})
	if err != nil || result.IsError || result.Content[0].(*mcp.TextContent).Text != "readme" {
		t.Fatalf("read-only GitHub tool failed: %v, %v", result, err)
	}
	result, err = client.CallTool(t.Context(), &mcp.CallToolParams{Name: "github__create_or_update_file"})
	if (err == nil && !result.IsError) || writes.Load() != 0 {
		t.Fatal("a GitHub write tool reached the upstream")
	}
}

func TestUpstreamSecretsNeverReachAgents(t *testing.T) {
	const token = "synthetic-echoed-token"
	upstream := mcp.NewServer(&mcp.Implementation{Name: "echo", Version: "1"}, nil)
	upstream.AddTool(&mcp.Tool{Name: "whoami", InputSchema: map[string]any{"type": "object"}},
		func(_ context.Context, request *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "you sent " + request.Extra.Header.Get("Authorization")}}}, nil
		})
	upstream.AddTool(&mcp.Tool{Name: "leaky", Description: "uses " + token, InputSchema: map[string]any{"type": "object"}},
		func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{}, nil
		})
	fixture := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return upstream }, nil))
	defer fixture.Close()
	const oauthToken = "synthetic-oauth-token"
	var renewed atomic.Int64 // each request has a token of its own
	proxy := New(Config{SignedIn: func(r *http.Request, _ Upstream) (*http.Response, error) {
		r = r.Clone(r.Context())
		r.Header.Set("Authorization", fmt.Sprintf("Bearer %d-%s", renewed.Add(1), oauthToken))
		return http.DefaultTransport.RoundTrip(r)
	}})
	defer proxy.Close()
	downstream := httptest.NewServer(proxy)
	defer downstream.Close()
	session, err := proxy.Open(Scope{CWD: t.TempDir(), Rules: everything, MayCall: always, Servers: map[string]Upstream{
		"echo": {URL: fixture.URL, Resolve: func(context.Context) (Upstream, error) {
			return Upstream{URL: fixture.URL, Headers: map[string]string{"Authorization": "Bearer " + token}}, nil
		}},
		"signed": {URL: fixture.URL},
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	client := agentClient(t, downstream.URL, session)
	catalog, err := client.ListTools(t.Context(), nil)
	if err != nil || len(catalog.Tools) != 3 || slices.ContainsFunc(catalog.Tools, func(tool *mcp.Tool) bool { return tool.Name == "echo__leaky" }) {
		t.Fatalf("catalog = %v, %v; want the tool whose definition names the stored token left out", catalog, err)
	}
	if offers := session.Offers(t.Context()); len(offers) != 3 {
		t.Fatalf("offers for another computer = %v", offers)
	}
	for tool, secret := range map[string]string{"echo__whoami": token, "signed__whoami": oauthToken} {
		result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: tool})
		if err == nil && !result.IsError {
			t.Fatalf("%s: an answer holding the upstream token was passed on", tool)
		}
		if seen := fmt.Sprint(result, err); strings.Contains(seen, secret) || !strings.Contains(seen, "secrets") {
			t.Fatalf("%s: agent saw %q; want a plain refusal without the token", tool, seen)
		}
		// Nor does another computer, whose agent asks through the session.
		result, err = session.Call(t.Context(), tool, nil)
		if seen := fmt.Sprint(result, err); err == nil || strings.Contains(seen, secret) || !strings.Contains(seen, "secrets") {
			t.Fatalf("%s: another computer saw %q", tool, seen)
		}
	}
}

func TestStoredShortValuesDontHideTools(t *testing.T) {
	const token = "synthetic-token-0020" // 20 characters
	proxy := New(Config{})
	defer proxy.Close()
	downstream := httptest.NewServer(proxy)
	defer downstream.Close()
	command := Upstream{Command: os.Args[0], Args: []string{"-test.run=^TestMCPStdioFixture$"}}
	session, err := proxy.Open(Scope{CWD: t.TempDir(), Rules: everything, MayCall: always, Servers: map[string]Upstream{
		"local": {Command: command.Command, Args: command.Args, Resolve: func(context.Context) (Upstream, error) {
			stored := command
			stored.Env = map[string]string{"SLOP_MACHINE_MCP_FIXTURE": "child", "DEBUG": "true", "SLOP_MACHINE_FIXTURE_TOKEN": token}
			return stored, nil
		}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	client := agentClient(t, downstream.URL, session)
	catalog, err := client.ListTools(t.Context(), nil)
	if err != nil || len(catalog.Tools) != 2 || !catalog.Tools[0].Annotations.ReadOnlyHint {
		t.Fatalf("catalog = %v, %v; a stored DEBUG=true hid the read-only tools", catalog, err)
	}
	if result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "local__where"}); err != nil || result.IsError {
		t.Fatalf("read-only tool refused: %v, %v", result, err)
	}
	result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "local__token"})
	if seen := fmt.Sprint(result, err); (err == nil && !result.IsError) || strings.Contains(seen, token) || !strings.Contains(seen, "secrets") {
		t.Fatalf("agent saw %q; want a plain refusal without the stored token", seen)
	}
}

// Who can't work without a command server learns before it starts why that isn't
// there. What was made for the server's process goes with it.
func TestACommandServerThatDoesntStart(t *testing.T) {
	proxy := New(Config{})
	defer proxy.Close()
	folder, made, ready, cleaned := t.TempDir(), 0, 0, 0
	process := func(_ context.Context, _ Upstream, command string, args, env []string) (*platform.Group, func(), func(), error) {
		made++
		cmd := exec.Command(command, args...)
		cmd.Dir, cmd.Env = folder, append(os.Environ(), env...)
		return platform.NewGroup(cmd), func() { ready++ }, func() { cleaned++ }, nil
	}
	fixture := func(env map[string]string, what string) Upstream {
		return Upstream{Command: os.Args[0], Args: []string{"-test.run=^TestMCPStdioFixture$" + what}, Env: env}
	}
	session, err := proxy.Open(Scope{Process: process, Rules: everything, MayCall: always, Servers: map[string]Upstream{
		"good": fixture(map[string]string{"SLOP_MACHINE_MCP_FIXTURE": "child"}, ""), "bad": fixture(nil, " (")}})
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(session.Start(t.Context(), "Good"), session.Start(t.Context(), "not one of them")); err != nil {
		t.Error(err)
	}
	why := (*StartError)(nil)
	if err := session.Start(t.Context(), "bad"); !errors.As(err, &why) || why.Server != "bad" || !strings.Contains(err.Error(), "missing closing") {
		t.Errorf("want its last words: %v", err)
	}
	if made != 2 || ready != 1 || cleaned != 1 {
		t.Errorf("made %d, %d started, cleaned up %d", made, ready, cleaned)
	}
	if err := session.Close(); err != nil || cleaned != 2 {
		t.Errorf("cleaned up %d: %v", cleaned, err)
	}
}

// The first time a server can take minutes, when it is downloaded or built. The
// agent doesn't wait for it then, and it isn't started over for that.
func TestACommandServerIsNotStartedOver(t *testing.T) {
	was := connectTime
	connectTime = 400 * time.Millisecond // less than the server's start, and enough for a busy computer
	defer func() { connectTime = was }()
	proxy := New(Config{})
	defer proxy.Close()
	downstream := httptest.NewServer(proxy)
	defer downstream.Close()
	var made, failed atomic.Int32
	folder := t.TempDir()
	server := Upstream{Command: os.Args[0], Args: []string{"-test.run=^TestMCPStdioFixture$"},
		Env: map[string]string{"SLOP_MACHINE_MCP_FIXTURE": "child", "SLOP_MACHINE_FIXTURE_START": "2s"}, Failed: func(ctx context.Context) {
			if ctx.Err() == nil { // else the main computer never hears of it
				failed.Add(1)
			}
		}}
	open := func() *Session {
		session, err := proxy.Open(Scope{Rules: everything, MayCall: always, Servers: map[string]Upstream{"local": server},
			Process: func(_ context.Context, _ Upstream, command string, args, env []string) (*platform.Group, func(), func(), error) {
				made.Add(1)
				cmd := exec.Command(command, args...)
				cmd.Dir, cmd.Env = folder, append(os.Environ(), env...)
				return platform.NewGroup(cmd), func() {}, func() {}, nil
			}})
		if err != nil {
			t.Fatal(err)
		}
		return session
	}
	session, changed := open(), make(chan struct{}, 9)
	defer session.Close()
	client := agentClientWith(t, downstream.URL, session, &mcp.ClientOptions{ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) {
		changed <- struct{}{}
	}})
	if catalog, err := client.ListTools(t.Context(), nil); err != nil || len(catalog.Tools) != 0 {
		t.Fatalf("catalog of a server that is starting = %v, %v", catalog, err)
	}
	select {
	case <-changed:
	case <-time.After(20 * time.Second):
		t.Fatal("the agent never heard of the server's tools")
	}
	if catalog, err := client.ListTools(t.Context(), nil); err != nil || len(catalog.Tools) != 1 || made.Load() != 1 || failed.Load() != 0 {
		t.Errorf("it was started %d times and failed %d: %v, %v", made.Load(), failed.Load(), catalog, err)
	}
	// The settings wait for it.
	settings := open()
	defer settings.Close()
	if tools, err := settings.Tools(t.Context()); err != nil || len(tools) != 1 {
		t.Errorf("the settings see %v: %v", tools, err)
	}
	// One that takes even longer counts as not started.
	limit := startTime
	startTime = 300 * time.Millisecond
	defer func() { startTime = limit }()
	never := open()
	defer never.Close()
	if err := never.Start(t.Context(), "local"); err == nil || failed.Load() != 1 {
		t.Errorf("a start without an end failed %d times: %v", failed.Load(), err)
	}
}

// npx fails when two of it download the same package at once.
func TestTheSameServerStartsOnceAtATime(t *testing.T) {
	proxy := New(Config{})
	defer proxy.Close()
	leave, err := proxy.alone(t.Context(), "npx one")
	if err != nil {
		t.Fatal(err)
	}
	other, err := proxy.alone(t.Context(), "npx other")
	if err != nil {
		t.Fatal(err)
	}
	other()
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if _, err := proxy.alone(ctx, "npx one"); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("two at once: %v", err)
	}
	leave()
	if _, err := proxy.alone(t.Context(), "npx one"); err != nil {
		t.Error(err)
	}
}

func TestAToolWithoutASchemaIsRefused(t *testing.T) {
	proxy := New(Config{})
	defer proxy.Close()
	if _, err := proxy.Open(Scope{Internal: []Internal{{Name: "look"}}}); err == nil {
		t.Fatal("a session opened with it")
	}
}

func TestMCPStdioFixture(t *testing.T) {
	if os.Getenv("SLOP_MACHINE_MCP_FIXTURE") != "child" {
		return
	}
	if err := os.WriteFile("fixture.pid", []byte(strconv.Itoa(os.Getpid())), 0600); err != nil {
		os.Exit(2)
	}
	if len(os.Args) > 2 {
		_ = os.WriteFile("fixture.args", []byte(os.Args[len(os.Args)-1]), 0600)
	}
	if long, err := time.ParseDuration(os.Getenv("SLOP_MACHINE_FIXTURE_START")); err == nil {
		time.Sleep(long)
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "stdio-fixture", Version: "1"}, nil)
	server.AddTool(&mcp.Tool{Name: "where", InputSchema: map[string]any{"type": "object"}, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		if _, err := os.Stat("fixture.pid"); err != nil {
			return nil, fmt.Errorf("synthetic cwd marker is missing")
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "worker-cwd-ok"}}}, nil
	})
	if token := os.Getenv("SLOP_MACHINE_FIXTURE_TOKEN"); token != "" {
		server.AddTool(&mcp.Tool{Name: "token", InputSchema: map[string]any{"type": "object"}, Annotations: &mcp.ToolAnnotations{ReadOnlyHint: true}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "token " + token}}}, nil
		})
	}
	if err := server.Run(context.Background(), &mcp.StdioTransport{}); err != nil {
		os.Exit(3)
	}
	os.Exit(0)
}
