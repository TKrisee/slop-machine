package project

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"

	"github.com/TKrisee/slop-machine/internal/mcpproxy"
	"github.com/TKrisee/slop-machine/internal/runner"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// The engine tests' fake provider. A test scripts only what the provider
// answers; every assertion is about what the app does with that answer.

// scriptedRunner is a fake provider: each session the app opens gets the
// channel the function returns.
type scriptedRunner func(context.Context, runner.SessionOptions) (runner.Channel, error)

func (f scriptedRunner) Open(ctx context.Context, opts runner.SessionOptions) (runner.Channel, error) {
	return f(ctx, opts)
}

func (scriptedRunner) Close() error { return nil }

// testRouter opens each session with the provider that Resolve picks, or with
// its only one, and asks Validate before each turn, as the app does.
type testRouter struct {
	Providers map[string]runner.Runner
	Resolve   func(context.Context, runner.SessionOptions) (runner.SessionOptions, error)
	Validate  func(context.Context, runner.SessionOptions) error
}

func (r *testRouter) Open(ctx context.Context, opts runner.SessionOptions) (runner.Channel, error) {
	if r.Resolve != nil {
		var err error
		if opts, err = r.Resolve(ctx, opts); err != nil {
			return nil, err
		}
	} else if len(r.Providers) == 1 {
		opts.Provider = slices.Collect(maps.Keys(r.Providers))[0]
	}
	provider := r.Providers[opts.Provider]
	if provider == nil {
		return nil, fmt.Errorf("%w: %q", runner.ErrProviderUnavailable, opts.Provider)
	}
	channel, err := provider.Open(ctx, opts)
	if err != nil {
		return nil, err
	}
	validate := r.Validate
	if validate == nil {
		validate = func(context.Context, runner.SessionOptions) error { return nil }
	}
	return runner.Routed(channel, opts, validate), nil
}

func (*testRouter) Close() error { return nil }

// scriptedChannel is a fake provider session: each turn the app starts gets
// the turn the function returns.
type scriptedChannel func(context.Context, runner.TurnOptions) (*runner.Turn, error)

func (f scriptedChannel) Start(ctx context.Context, turn runner.TurnOptions) (*runner.Turn, error) {
	return f(ctx, turn)
}

func (scriptedChannel) Close(context.Context) error { return nil }

// scriptedTurn is a turn that sends events and closes.
func scriptedTurn(events ...runner.Event) *runner.Turn {
	sent := make(chan runner.Event, len(events))
	for _, event := range events {
		sent <- event
	}
	close(sent)
	return &runner.Turn{Events: sent}
}

// finalTurn is a completed turn whose final answer is the JSON text data.
func finalTurn(data []byte) *runner.Turn {
	return scriptedTurn(runner.Event{Kind: runner.EventFinal, Data: data},
		runner.Event{Kind: runner.EventEnd, Outcome: runner.OutcomeCompleted})
}

// jsonTurn is a completed turn whose final answer is answer as JSON.
func jsonTurn(answer any) (*runner.Turn, error) {
	data, err := json.Marshal(answer)
	if err != nil {
		return nil, err
	}
	return finalTurn(data), nil
}

// triedTurn answers after a command.
func triedTurn(answer any) (*runner.Turn, error) {
	data, err := json.Marshal(answer)
	return scriptedTurn(runner.Event{Kind: runner.EventActivity, ItemID: "look", Activity: &runner.Activity{Kind: "command", Active: true}},
		runner.Event{Kind: runner.EventFinal, Data: data}, runner.Event{Kind: runner.EventEnd, Outcome: runner.OutcomeCompleted}), err
}

// policyFixtureRunner records every session and turn and answers each turn
// with response, or with an empty Lead turn when response is empty.
type policyFixtureRunner struct {
	opens    []runner.SessionOptions
	turns    []runner.TurnOptions
	response string
	calls    int
}

func (r *policyFixtureRunner) Open(_ context.Context, opts runner.SessionOptions) (runner.Channel, error) {
	r.opens = append(r.opens, opts)
	return policyFixtureChannel{runner: r}, nil
}

func (r *policyFixtureRunner) Close() error { return nil }

type policyFixtureChannel struct{ runner *policyFixtureRunner }

func (c policyFixtureChannel) Start(_ context.Context, turn runner.TurnOptions) (*runner.Turn, error) {
	c.runner.calls++
	c.runner.turns = append(c.runner.turns, turn)
	response := c.runner.response
	if response == "" {
		response = `{"replies":[],"questions":[],"assumptions_changed":[],"review":null,"plan":null,"done":false}`
	}
	return finalTurn([]byte(response)), nil
}

func (policyFixtureChannel) Close(context.Context) error { return nil }

// recordedSteer is a running worker turn that takes every steered input.
type recordedSteer struct {
	mu     sync.Mutex // several messages can come at once
	inputs []string
}

func (r *recordedSteer) Steer(_ context.Context, input string) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.inputs = append(r.inputs, input)
	return nil
}

// agentsProxy serves the app's tools to the tests' agents, as in the app.
var agentsProxy = sync.OnceValues(func() (*mcpproxy.Proxy, string) {
	proxy := mcpproxy.New(mcpproxy.Config{})
	return proxy, httptest.NewServer(proxy).URL // until the tests are over
})

// serveTools gives the engine's sessions the app's tools.
func serveTools(e *Engine) { e.cfg.MCPProxy, e.cfg.MCPProxyURL = agentsProxy() }

type bearer string

func (b bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+string(b))
	return http.DefaultTransport.RoundTrip(r)
}

func agentClient(ctx context.Context, opts runner.SessionOptions) (*mcp.ClientSession, error) {
	if opts.MCPProxy == nil {
		return nil, errors.New("the session has none of the app's tools")
	}
	return mcp.NewClient(&mcp.Implementation{Name: "fixture", Version: "1"}, nil).Connect(ctx,
		&mcp.StreamableClientTransport{Endpoint: opts.MCPProxy.URL, HTTPClient: &http.Client{Transport: bearer(opts.MCPProxy.Token)}}, nil)
}

// useTool calls one of the app's tools the way an agent's CLI does.
func useTool(ctx context.Context, opts runner.SessionOptions, name string, args map[string]any) (string, error) {
	client, err := agentClient(ctx, opts)
	if err != nil {
		return "", err
	}
	defer client.Close()
	if _, err := client.ListTools(ctx, nil); err != nil {
		return "", err
	}
	result, err := client.CallTool(ctx, &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		return "", err
	}
	said, _ := result.Content[0].(*mcp.TextContent)
	if result.IsError {
		return "", fmt.Errorf("%s was refused: %v", name, said)
	}
	return said.Text, nil
}

// callRunCheck does what a worker does after its last edit: call run_check.
func callRunCheck(ctx context.Context, opts runner.SessionOptions) error {
	_, err := useTool(ctx, opts, "run_check", map[string]any{})
	return err
}

// leavesSandbox reports whether the agent has the app's tool for commands
// outside the sandbox.
func leavesSandbox(ctx context.Context, opts runner.SessionOptions) bool {
	client, err := agentClient(ctx, opts)
	if err != nil {
		return false
	}
	defer client.Close()
	list, err := client.ListTools(ctx, nil)
	return err == nil && slices.ContainsFunc(list.Tools, func(tool *mcp.Tool) bool { return tool.Name == "run_host_command" })
}
