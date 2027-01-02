package project

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TKrisee/slop-machine/internal/checks"
	"github.com/TKrisee/slop-machine/internal/gittest"
	"github.com/TKrisee/slop-machine/internal/mcpproxy"
	"github.com/TKrisee/slop-machine/internal/runner"
	"github.com/TKrisee/slop-machine/internal/shell"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

type workerHostFixture struct {
	retainedCheckFixture
	host func(context.Context, checks.Request) (checks.Result, error)
}

func (f workerHostFixture) RunWorkerCommand(ctx context.Context, req checks.Request) (checks.Result, error) {
	return f.host(ctx, req)
}

func TestWorkerRunCheckEngineRequiresWorkerCall(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, provider string
		call, outside  bool
	}{
		{"missing proof never starts app check", "codex", false, false},
		{"worker tool uses proxy without connectors", "codex", true, false},
		{"Codex runs a command outside the sandbox", "codex", true, true},
		{"Claude runs a command outside the sandbox", "claude", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			call := tc.call
			ctx := t.Context()
			e, state, _ := checkedDelivery(t)
			limitWorkers(t, e, 1)
			state.Delivery, state.Allowance = nil, 10
			part := state.Plan.Parts[0]
			part.Check, part.Narrow = checkSpec{Command: "test -s candidate.txt", Timeout: 30}, true
			state.Plan.Parts[0] = part
			state.Attempts = make(map[string]workspace.Worktree)
			if err := e.projectPlan(ctx, state); err != nil {
				t.Fatal(err)
			}
			attempt, err := e.preparePartAttempt(ctx, state, part, e.computers()[0], workspace.Worktree{}, "")
			if err != nil {
				t.Fatal(err)
			}
			proxy := mcpproxy.New(mcpproxy.Config{})
			defer proxy.Close()
			const endpoint = "http://127.0.0.1:8412/api/mcp/proxy"
			e.cfg.MCPProxy, e.cfg.MCPProxyURL = proxy, endpoint
			turns, checksRun, hostCalls := 0, 0, 0
			setAccess := func(access store.Access) {
				t.Helper()
				if _, err := e.cfg.Store.UpdateProjectSettings(ctx, state.ProjectID, nil, nil, &access, nil); err != nil {
					t.Fatal(err)
				}
			}
			if tc.outside {
				setAccess(store.AccessMedium)
			}
			checker := retainedCheckFixture{run: func(req checks.Request) (checks.Result, error) {
				checksRun++
				if req.Worktree != attempt.Path || req.TreeID == "" || req.Command != part.Check.Command {
					t.Fatalf("wrong plan or checkout: %+v", req)
				}
				exit := 0
				return checks.Result{TreeID: req.TreeID, Command: req.Command, ExitCode: &exit, Passed: true, OutsideSandbox: tc.outside}, nil
			}}
			e.cfg.Checks = workerHostFixture{checker, func(ctx context.Context, req checks.Request) (checks.Result, error) {
				hostCalls++
				if !tc.outside || req.Command != "pwd" || req.Worktree != attempt.Path || req.TreeID != "" || req.UseHomeFolder ||
					req.Timeout != 120*time.Second || !req.ChecksOutsideSandbox {
					t.Fatal("host command escaped the worker scope")
				}
				if err := errors.Join(os.Remove(filepath.Join(attempt.Path, ".git")), os.Mkdir(filepath.Join(attempt.Path, ".git"), 0o700)); err != nil {
					t.Fatal(err)
				}
				exit := 0
				return checks.Result{ExitCode: &exit, OutsideSandbox: true, Stdout: "worker directory"}, nil
			}}
			var token string
			fixture := &policyFixtureRunner{response: `{"status":"done","summary":"wrote the candidate","blocker":null}`}
			adapter := scriptedRunner(func(_ context.Context, opts runner.SessionOptions) (runner.Channel, error) {
				if opts.MCPProxy == nil || opts.ToolTimeout < 55*time.Second {
					t.Fatal("worker did not receive the internal tool")
				}
				token = opts.MCPProxy.Token
				return scriptedChannel(func(_ context.Context, opts runner.TurnOptions) (*runner.Turn, error) {
					turns++
					if !strings.Contains(opts.Input, "run_check") {
						t.Fatal("worker was given a competing native check")
					}
					gittest.Write(t, attempt.Path, "candidate.txt", "worker output")
					if call {
						session := ""
						request := func(body string) *httptest.ResponseRecorder {
							t.Helper()
							r := httptest.NewRequest(http.MethodPost, endpoint, strings.NewReader(body))
							r.RemoteAddr = "127.0.0.1:33333"
							r.Header.Set("Authorization", "Bearer "+token)
							r.Header.Set("Content-Type", "application/json")
							r.Header.Set("Accept", "application/json, text/event-stream")
							r.Header.Set("MCP-Protocol-Version", "2025-03-26")
							if session != "" {
								r.Header.Set("Mcp-Session-Id", session)
							}
							w := httptest.NewRecorder()
							proxy.ServeHTTP(w, r)
							if w.Code >= 300 {
								t.Fatalf("MCP request rejected: HTTP %d: %s", w.Code, w.Body.String())
							}
							return w
						}
						hello := request(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"fixture","version":"1"}}}`)
						session = hello.Header().Get("Mcp-Session-Id")
						request(`{"jsonrpc":"2.0","method":"notifications/initialized"}`)
						list := request(`{"jsonrpc":"2.0","id":2,"method":"tools/list","params":{}}`)
						if !strings.Contains(list.Body.String(), "run_check") || strings.Contains(list.Body.String(), "run_host_command") != (tc.outside || store.AccessLow.Programs()) {
							t.Fatal("worker tools did not match project approval")
						}
						if tc.outside {
							resp := request(`{"jsonrpc":"2.0","id":11,"method":"tools/call","params":{"name":"run_host_command","arguments":{"command":"pwd"}}}`)
							if !strings.Contains(resp.Body.String(), "worker directory") || hostCalls != 1 {
								t.Fatalf("ordinary command after refusal failed: %s", resp.Body.String())
							}
							if head := gittest.Git(t, attempt.Path, "rev-parse", "HEAD"); head != attempt.Base {
								t.Fatalf("a repository the command made stayed in the copy, at %s", head)
							}
						}
						for _, call := range []string{
							`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"run_check","arguments":{}}}`,
							`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"run_check","arguments":{}}}`,
						} {
							result := request(call)
							if !strings.Contains(result.Body.String(), "Check passed") {
								t.Fatalf("missing check result in tool response: %s", result.Body.String())
							}
						}
					}
					return policyFixtureChannel{runner: fixture}.Start(ctx, opts)
				}), nil
			})
			e.cfg.Runner = &testRouter{
				Providers: map[string]runner.Runner{tc.provider: adapter},
				Resolve: func(ctx context.Context, opts runner.SessionOptions) (runner.SessionOptions, error) {
					opts.Provider = tc.provider
					return opts, nil
				},
			}
			result := e.runPart(ctx, state, part, beginning{tree: attempt}, filepath.Join(t.TempDir(), "packet"))
			if turns != 1 {
				t.Fatalf("worker used %d turns for the same proof", turns)
			}
			if !call {
				if result.err == nil || checksRun != 0 {
					t.Fatalf("missing worker proof caused an app run or passed: %v, checks %d", result.err, checksRun)
				}
				return
			}
			if result.err != nil || !result.check.Passed || checksRun != 1 {
				t.Fatalf("failed to capture worker proof: %v, checks %d", result.err, checksRun)
			}
		})
	}
}

// The check needs what another worker finished after this one began. The part
// is still combined as only its own work.
func TestAWorkerBuildsOnWhatTheOthersFinished(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	e, state, _ := checkedDelivery(t)
	e.cfg.Checks = shellChecks{}
	state.Delivery, state.Allowance, state.Attempts = nil, 10, map[string]workspace.Worktree{}
	part := state.Plan.Parts[0]
	part.Check, part.Narrow = checkSpec{Command: "test -s theirs.txt && test -s mine.txt", Timeout: 30}, true
	state.Plan.Parts[0] = part
	if err := e.projectPlan(ctx, state); err != nil {
		t.Fatal(err)
	}
	attempt, err := e.preparePartAttempt(ctx, state, part, e.computers()[0], workspace.Worktree{}, "")
	if err != nil {
		t.Fatal(err)
	}
	e.cfg.Runner = &testRouter{Providers: map[string]runner.Runner{"codex": scriptedRunner(func(_ context.Context, opts runner.SessionOptions) (runner.Channel, error) {
		return scriptedChannel(func(ctx context.Context, _ runner.TurnOptions) (*runner.Turn, error) {
			gittest.Write(t, attempt.Path, "mine.txt", "mine\n")
			integrateFiles(t, e.cfg.Workspaces, state.Repository, gittest.Files{"theirs.txt": "theirs\n"})
			if said, err := useTool(ctx, opts, "get_finished_work", map[string]any{}); err != nil || !strings.Contains(said, "theirs.txt") {
				t.Errorf("the worker was told %q, %v", said, err)
			}
			if err := callRunCheck(ctx, opts); err != nil {
				return nil, err
			}
			return jsonTurn(workerReport{Status: "done", Summary: "Done."})
		}), nil
	})}}
	result := e.runPart(ctx, state, part, beginning{tree: attempt}, filepath.Join(t.TempDir(), "packet"))
	if result.err != nil {
		t.Fatal(result.err)
	}
	own, err := e.cfg.Workspaces.ChangedFiles(ctx, state.Repository, result.tree.Base, result.commit)
	if err != nil || len(own) != 1 || own[0] != "mine.txt" || state.Attempts[part.ID].Base != result.tree.Base {
		t.Fatalf("the part's work is %v, %v", own, err)
	}
	// A new plan starts the part in another folder while the worker fetches.
	place, err := e.local.Sit(ctx, state.job(part, state.Repository), state.Attempts[part.ID])
	if err != nil {
		t.Fatal(err)
	}
	delete(state.Attempts, part.ID)
	integrateFiles(t, e.cfg.Workspaces, state.Repository, gittest.Files{"more.txt": "more\n"})
	if said, err := e.updateTool(state, part, place).Handle(ctx, nil); err == nil || len(state.Attempts) != 0 {
		t.Fatalf("a folder the plan dropped is the part's again: %q, %v", said, state.Attempts)
	}
}

// A worker that is told of a message once more has finished its part: what it does
// then changes nothing about that.
func TestAReminderLeavesThePartAsItIs(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	e, state, _ := checkedDelivery(t)
	e.cfg.Checks = shellChecks{}
	state.Delivery, state.Allowance, state.Attempts = nil, 10, map[string]workspace.Worktree{}
	part := state.Plan.Parts[0]
	part.Check, part.Narrow = checkSpec{Command: "test -s mine.txt", Timeout: 30}, true
	state.Plan.Parts[0] = part
	if err := e.projectPlan(ctx, state); err != nil {
		t.Fatal(err)
	}
	attempt, err := e.preparePartAttempt(ctx, state, part, e.computers()[0], workspace.Worktree{}, "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.cfg.Store.Send(ctx, store.SendInput{ClientID: "blue", ChannelID: state.ChannelID, Text: "Use blue.", TargetMemberIDs: []string{workerID(state.partID(part))}}); err != nil {
		t.Fatal(err)
	}
	turns := 0
	e.cfg.Runner = &testRouter{Providers: map[string]runner.Runner{"codex": scriptedRunner(func(_ context.Context, opts runner.SessionOptions) (runner.Channel, error) {
		return scriptedChannel(func(ctx context.Context, _ runner.TurnOptions) (*runner.Turn, error) {
			if turns++; turns > 1 {
				integrateFiles(t, e.cfg.Workspaces, state.Repository, gittest.Files{"theirs.txt": "theirs\n"})
				if said, err := useTool(ctx, opts, "get_finished_work", map[string]any{}); err != nil || !strings.Contains(said, "theirs.txt") {
					t.Errorf("the worker was told %q, %v", said, err)
				}
				return nil, errors.New("the model is out of order")
			}
			gittest.Write(t, attempt.Path, "mine.txt", "mine\n")
			if err := callRunCheck(ctx, opts); err != nil {
				return nil, err
			}
			return jsonTurn(workerReport{Status: "done", Summary: "Done."})
		}), nil
	})}}
	result := e.runPart(ctx, state, part, beginning{tree: attempt}, filepath.Join(t.TempDir(), "packet"))
	if result.err != nil || turns != 2 {
		t.Fatalf("%d turns, %v", turns, result.err)
	}
	own, err := e.cfg.Workspaces.ChangedFiles(ctx, state.Repository, result.tree.Base, result.commit)
	if err != nil || len(own) != 1 || own[0] != "mine.txt" {
		t.Fatalf("the part's work is %v, %v", own, err)
	}
}

// noWorkerCommands completes a check fixture that runs no worker commands.
type noWorkerCommands struct{}

func (noWorkerCommands) RunWorkerCommand(context.Context, checks.Request) (checks.Result, error) {
	return checks.Result{}, errors.New("unexpected worker command")
}

// shellChecks stands in for the installed check executor: it runs each check
// with the app's shell in the worker's folder. merged, when set, records and passes
// the app's merged checks instead.
type shellChecks struct {
	noWorkerCommands
	merged func(checks.Request)
}

func (f shellChecks) Run(ctx context.Context, req checks.Request) (checks.Result, error) {
	code := 0
	result := checks.Result{TreeID: req.TreeID, Command: req.Command, ExitCode: &code}
	if f.merged != nil {
		f.merged(req)
		result.Passed = true
		return result, nil
	}
	argv, err := shell.Argv(req.Command)
	if err != nil {
		return checks.Result{}, err
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = req.Worktree
	out, err := cmd.CombinedOutput()
	var exit *exec.ExitError
	if err != nil && !errors.As(err, &exit) {
		return checks.Result{}, err
	}
	code = cmd.ProcessState.ExitCode()
	result.Passed, result.Stdout = code == 0, string(out)
	return result, nil
}
