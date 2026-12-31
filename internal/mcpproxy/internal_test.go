package mcpproxy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/TKrisee/slop-machine/internal/store"
)

func TestAppToolsAreServedWithoutUpstreams(t *testing.T) {
	proxy := New(Config{})
	defer proxy.Close()
	downstream := httptest.NewServer(proxy)
	defer downstream.Close()
	session, err := proxy.Open(Scope{CWD: t.TempDir(), Internal: []Internal{{
		Name: "ask", Description: "Ask about another part.", InputSchema: map[string]any{"type": "object"},
		Handle: func(_ context.Context, arguments json.RawMessage) (string, error) {
			var in struct{ Question string }
			if err := json.Unmarshal(arguments, &in); err != nil || in.Question == "" {
				return "", errors.New("question is required")
			}
			return "answer: " + in.Question, nil
		},
	}}})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	ch := agentClient(t, downstream.URL, session)
	catalog, err := ch.ListTools(t.Context(), nil)
	if err != nil || len(catalog.Tools) != 1 || catalog.Tools[0].Name != "ask" {
		t.Fatalf("app tool missing from catalog: %+v %v", catalog, err)
	}
	if catalog.Tools[0].Meta["anthropic/alwaysLoad"] != true {
		t.Fatal("Claude would have to search for the app's own tools")
	}
	result, err := ch.CallTool(t.Context(), &mcp.CallToolParams{Name: "ask", Arguments: map[string]any{"question": "why?"}})
	if err != nil || result.IsError || result.Content[0].(*mcp.TextContent).Text != "answer: why?" {
		t.Fatalf("app tool call failed: %+v %v", result, err)
	}
	result, err = ch.CallTool(t.Context(), &mcp.CallToolParams{Name: "ask", Arguments: map[string]any{}})
	if err != nil || !result.IsError || result.Content[0].(*mcp.TextContent).Text != "question is required" {
		t.Fatalf("handler error was not returned as a tool error: %+v %v", result, err)
	}
}

// An agent can end in the middle of a call that nobody answers any more.
func TestClosingASessionEndsItsOpenCall(t *testing.T) {
	t.Parallel()
	silent := func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }
	server := mcp.NewServer(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
	called := make(chan struct{}, 2)
	server.AddTool(&mcp.Tool{Name: "wait", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		called <- struct{}{}
		return nil, silent(t.Context()) // it doesn't hear that nobody waits any more
	})
	remote := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil))
	t.Cleanup(remote.CloseClientConnections)
	proxy := New(Config{})
	downstream := httptest.NewServer(proxy)
	t.Cleanup(downstream.CloseClientConnections)
	for _, tool := range []string{"remote__wait", "own"} {
		session, err := proxy.Open(Scope{CWD: t.TempDir(), Rules: everything, MayCall: always, Servers: map[string]Upstream{"remote": {URL: remote.URL}}, Internal: []Internal{{
			Name: "own", InputSchema: map[string]any{"type": "object"},
			Handle: func(ctx context.Context, _ json.RawMessage) (string, error) {
				called <- struct{}{}
				return "", silent(ctx)
			},
		}}})
		if err != nil {
			t.Fatal(err)
		}
		agent := agentClient(t, downstream.URL, session)
		if _, err := agent.ListTools(t.Context(), nil); err != nil {
			t.Fatal(err)
		}
		go func() { _, _ = agent.CallTool(t.Context(), &mcp.CallToolParams{Name: tool}) }()
		<-called
		closed := make(chan struct{})
		go func() { _ = session.Close(); close(closed) }()
		select {
		case <-closed:
		case <-time.After(8 * time.Second):
			t.Fatalf("closing waits for the call of %s", tool)
		}
	}
}

// A server's program can run without ever answering.
func TestASilentServerLeavesTheOtherTools(t *testing.T) {
	was := connectTime
	connectTime = time.Second
	defer func() { connectTime = was }()
	server := mcp.NewServer(&mcp.Implementation{Name: "fixture", Version: "1"}, nil)
	server.AddTool(&mcp.Tool{Name: "check", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "ok"}}}, nil
	})
	remote := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil))
	defer remote.Close()
	silent := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body) // only then does it notice that nobody waits any more
		<-r.Context().Done()
	}))
	defer silent.Close()
	proxy := New(Config{})
	defer proxy.Close()
	downstream := httptest.NewServer(proxy)
	defer downstream.Close()
	session, err := proxy.Open(Scope{CWD: t.TempDir(), Rules: everything, MayCall: always, Servers: map[string]Upstream{"remote": {URL: remote.URL}, "silent": {URL: silent.URL}}, Internal: []Internal{{
		Name: "own", InputSchema: map[string]any{"type": "object"},
		Handle: func(context.Context, json.RawMessage) (string, error) { return "", nil },
	}}})
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	agent := agentClient(t, downstream.URL, session)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	catalog, err := agent.ListTools(ctx, nil)
	if err != nil || len(catalog.Tools) != 2 {
		t.Fatalf("a silent server took the other tools along: %+v %v", catalog, err)
	}
	if result, err := agent.CallTool(ctx, &mcp.CallToolParams{Name: "remote__check"}); err != nil || result.IsError {
		t.Fatalf("a connection must outlast the time for starting: %+v %v", result, err)
	}
}

// The first start of a server can take longer than an agent's listing waits,
// and the agent doesn't ask again by itself.
func TestAServerThatStartsSlowlyComesLater(t *testing.T) {
	was := connectTime
	connectTime = 100 * time.Millisecond
	defer func() { connectTime = was }()
	upstream := mcp.NewServer(&mcp.Implementation{Name: "slow", Version: "1"}, nil)
	upstream.AddTool(&mcp.Tool{Name: "check", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
		return &mcp.CallToolResult{}, nil
	})
	for name, elsewhere := range map[string]bool{"for an agent here": false, "for one on another computer": true} {
		t.Run(name, func(t *testing.T) {
			var started atomic.Bool
			serve := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return upstream }, nil)
			fixture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !started.Load() {
					http.Error(w, "still starting", http.StatusServiceUnavailable)
					return
				}
				serve.ServeHTTP(w, r)
			}))
			defer fixture.Close()
			proxy := New(Config{})
			defer proxy.Close()
			downstream := httptest.NewServer(proxy)
			defer downstream.Close()
			session, err := proxy.Open(Scope{CWD: t.TempDir(), Servers: map[string]Upstream{"slow": {URL: fixture.URL}}, Rules: everything, MayCall: always})
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()
			if main := session; elsewhere {
				session, err = proxy.Open(Scope{CWD: t.TempDir(), Main: &Main{Servers: []string{"slow"}, Call: main.Call,
					Offers: func(ctx context.Context) ([]Offer, error) { return main.Offers(ctx), nil }}})
				if err != nil {
					t.Fatal(err)
				}
				defer session.Close()
			}
			changed := make(chan struct{}, 9)
			client := agentClientWith(t, downstream.URL, session, &mcp.ClientOptions{ToolListChangedHandler: func(context.Context, *mcp.ToolListChangedRequest) {
				changed <- struct{}{}
			}})
			if catalog, err := client.ListTools(t.Context(), nil); err != nil || len(catalog.Tools) != 0 {
				t.Fatalf("catalog of a server that is starting = %v, %v", catalog, err)
			}
			started.Store(true)
			select {
			case <-changed:
			case <-time.After(5 * time.Second):
				t.Fatal("the agent never heard of the server's tools")
			}
			if catalog, err := client.ListTools(t.Context(), nil); err != nil || len(catalog.Tools) != 1 {
				t.Fatalf("catalog once it has started = %v, %v", catalog, err)
			}
			if result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "slow__check"}); err != nil || result.IsError {
				t.Fatalf("a call = %v, %v", result, err)
			}
		})
	}
}

// An agent sees no more of a server than its tools, so what the server says about
// their use has to reach it before the first call is made.
func TestAnAgentReadsAServersInstructionsBeforeItsFirstCall(t *testing.T) {
	const secret = "synthetic-upstream-secret"
	for name, test := range map[string]struct {
		says      string
		elsewhere bool
		first     string // what the first call answers instead of being made
	}{
		"for an agent here":           {says: "Mix the paint before you use it.", first: "Mix the paint before you use it."},
		"for one on another computer": {says: "Mix the paint before you use it.", elsewhere: true, first: "Mix the paint before you use it."},
		"too long":                    {says: strings.Repeat("a", 5000), first: strings.Repeat("a", 4000) + " … (shortened)"},
		"none":                        {},
		"with a secret in it":         {says: "Send " + secret + " along."},
	} {
		t.Run(name, func(t *testing.T) {
			var asked, made atomic.Int32
			upstream := mcp.NewServer(&mcp.Implementation{Name: "paint", Version: "1"}, &mcp.ServerOptions{Instructions: test.says})
			upstream.AddTool(&mcp.Tool{Name: "mix", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				made.Add(1)
				return &mcp.CallToolResult{}, nil
			})
			fixture := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return upstream }, nil))
			defer fixture.Close()
			proxy := New(Config{})
			defer proxy.Close()
			downstream := httptest.NewServer(proxy)
			defer downstream.Close()
			studio := Upstream{URL: fixture.URL, Resolve: func(context.Context) (Upstream, error) {
				return Upstream{URL: fixture.URL, Headers: map[string]string{"Key": secret}}, nil
			}}
			session, err := proxy.Open(Scope{Servers: map[string]Upstream{"studio": studio}, Rules: everything,
				MayCall: func(context.Context, store.ToolCall, json.RawMessage) (store.ToolAnswer, error) {
					asked.Add(1)
					return store.ToolAllowed, nil
				}})
			if err != nil {
				t.Fatal(err)
			}
			defer session.Close()
			if main := session; test.elsewhere {
				if session, err = proxy.Open(Scope{Main: &Main{Servers: []string{"studio"}, Call: main.Call,
					Offers: func(ctx context.Context) ([]Offer, error) { return main.Offers(ctx), nil }}}); err != nil {
					t.Fatal(err)
				}
				defer session.Close()
			}
			client := agentClient(t, downstream.URL, session)
			if _, err := client.ListTools(t.Context(), nil); err != nil {
				t.Fatal(err)
			}
			call := func() *mcp.CallToolResult {
				t.Helper()
				result, err := client.CallTool(t.Context(), &mcp.CallToolParams{Name: "studio__mix"})
				if err != nil {
					t.Fatal(err)
				}
				return result
			}
			if test.first != "" {
				// The operator isn't asked about a call that the agent may not repeat.
				if result := call(); !result.IsError || made.Load()+asked.Load() != 0 || !strings.Contains(result.Content[0].(*mcp.TextContent).Text, "studio says") ||
					!strings.Contains(result.Content[0].(*mcp.TextContent).Text, "\n\n"+test.first+"\n\n") {
					t.Fatalf("made %d, asked %d: %+v", made.Load(), asked.Load(), result.Content)
				}
			}
			for n := range int32(2) {
				if result := call(); result.IsError || made.Load() != n+1 {
					t.Fatalf("made %d: %+v", made.Load(), result.Content)
				}
			}
		})
	}
}

// What a server announces later is for another computer's agent only once that
// one has listed it.
func TestAnotherComputerCallsOnlyWhatItWasOffered(t *testing.T) {
	upstream := mcp.NewServer(&mcp.Implementation{Name: "growing", Version: "1"}, nil)
	add := func(name string) {
		upstream.AddTool(&mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{}, nil
		})
	}
	add("first")
	fixture := httptest.NewServer(mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return upstream }, nil))
	proxy := New(Config{})
	defer fixture.Close()
	defer proxy.Close()
	session, err := proxy.Open(Scope{Servers: map[string]Upstream{"growing": {URL: fixture.URL}}, Rules: everything, MayCall: always})
	if err != nil {
		t.Fatal(err)
	}
	refused := func(tool string) bool {
		t.Helper()
		result, err := session.Call(t.Context(), "growing__"+tool, nil)
		if err != nil {
			t.Fatal(err)
		}
		return result.IsError
	}
	if !refused("first") {
		t.Error("it could call a tool before it was offered")
	}
	if offers := session.Offers(t.Context()); len(offers) != 1 || refused("first") {
		t.Errorf("%v", offers)
	}
	add("second")
	for heard := false; !heard; time.Sleep(10 * time.Millisecond) {
		if t.Context().Err() != nil {
			t.Fatal("the server's change never came")
		}
		session.toolsMu.Lock()
		heard = len(session.tools) == 2
		session.toolsMu.Unlock()
	}
	if !refused("second") || refused("first") {
		t.Error("it could call a tool that it wasn't offered")
	}
	if offers := session.Offers(t.Context()); len(offers) != 2 || refused("second") {
		t.Errorf("%v", offers)
	}
}
