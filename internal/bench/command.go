package bench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"time"

	"github.com/TKrisee/slop-machine/internal/checks"
	"github.com/TKrisee/slop-machine/internal/mcpproxy"
	"github.com/TKrisee/slop-machine/internal/secret"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

func (p *place) checkTool() mcpproxy.Internal {
	tool := mcpproxy.Internal{
		Name: "run_check", Timeout: p.request.Timeout + longestWait + 20*time.Second,
		Description: "Run the exact planned check once on your files as they are now, in your folder. What the check changes there is undone afterwards, except in folders Git ignores, so edit nothing until you have its result. Takes no arguments. Call after your last edit. Do not run that check separately in a shell.",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false},
		Handle: func(ctx context.Context, args json.RawMessage) (string, error) {
			const early = messageCame + "Then call run_check again for the result. Change no file before that: the folder is put back to how it was when the check began, so your change would be lost."
			var in struct{ Command string }
			if p.cfg.OwnChecks && json.Unmarshal(args, &in) != nil {
				return "", errors.New("command must be a shell command")
			}
			start := func(ctx context.Context) (string, error) { return p.runCheckTool(ctx, in.Command) }
			if !p.cfg.OwnChecks {
				in.Command = p.job.Check
			} else if strings.TrimSpace(in.Command) == "" {
				start = nil // it waits for the one that still runs
			}
			said, err := workplaceOf(ctx).commands.Run(ctx, "run_check", true, early, start)
			if err == nil && said != early {
				p.untold = false
			}
			return said, err
		},
	}
	if p.cfg.OwnChecks {
		tool.Description = fmt.Sprintf("Check your files as they are now, in your folder, with one line of POSIX shell. The plan's check was written for another computer: %q. Give the command that proves the same here, with paths as C:/folder/file on Windows, and leave out nothing that it checks. What the check changes in your folder is undone afterwards, except in folders Git ignores, so edit nothing until you have its result. Call it after your last edit; your part counts as done only with a check that passed on the final files. Leave command out to wait for a check that still runs. Do not run it separately in a shell.", p.job.Check)
		tool.InputSchema = map[string]any{"type": "object", "additionalProperties": false, "properties": map[string]any{
			"command": map[string]any{"type": []string{"string", "null"}, "maxLength": 128 << 10}}}
	}
	return tool
}

// messageCame is what a call returns when a message for the agent ends it early.
const messageCame = "It still runs and goes on by itself. A message came for you: read it, and answer it now if it needs an answer you haven't given. "

func (p *place) runCheckTool(ctx context.Context, command string) (string, error) {
	again := command == p.request.Command
	p.request.Command = command
	err := p.cfg.Workspaces.Check(ctx, p.tree, p.job.Subject, func(commit string) error {
		packed, err := p.cfg.Workspaces.Finished(p.tree)
		if err != nil {
			return err
		}
		if again && p.last.TreeID == commit && (!p.last.Passed && p.untold || p.last.Passed && len(packed) == 0 && !p.packed) {
			return nil // the worker hasn't read that it failed, or nothing changed since it passed
		}
		defer p.room(ctx, p.request.Timeout)()
		defer Step(ctx, " is trying out the finished work")()
		began := time.Now()
		result, err := p.runCheck(ctx, p.job.Project, commit, p.request)
		if err == nil && p.job.Checked != nil {
			err = p.job.Checked(ctx, commit)
		}
		if err == nil {
			p.last, p.took, p.untold = result, took(began), true
			packed, err = p.cfg.Workspaces.Finished(p.tree)
			p.packed = len(packed) != 0
		}
		return err
	})
	if err != nil {
		return "", err
	}
	return checkOutput(p.last, p.request.Timeout, p.took), nil
}

func checkOutput(result checks.Result, limit time.Duration, took string) string {
	status := "Check did not complete successfully."
	switch {
	case result.Passed:
		status = "Check passed."
	case result.TimedOut:
		status = fmt.Sprintf("Check stopped at its time limit of %s: something in it hangs or takes too long.", limit)
	}
	if result.ExitCode != nil {
		status += fmt.Sprintf(" Exit status %d.", *result.ExitCode)
	}
	status += took
	if result.OutputLimited {
		status += " Showing the end of the output."
	}
	return strings.TrimSpace(status + "\n" + result.Stdout + "\n" + result.Stderr)
}

// checkRequest is how commands and checks run in a job's folder.
func (l *Local) checkRequest(job Job, tree workspace.Worktree) (checks.Request, error) {
	cache, err := l.cfg.Workspaces.CacheFolder(job.Project)
	return checks.Request{
		Worktree: tree.Path, Command: job.Check, Cache: cache, Timeout: job.TimeLimit,
		Reads: append(tree.SiblingFolders(), tree.GitData()...),
	}, err
}

// currentAccess gives a command the access the project has as it starts: the
// operator can change it while an agent works.
func (l *Local) currentAccess(ctx context.Context, projectID string, req *checks.Request) error {
	settings, err := l.cfg.projects().ProjectWorkspace(ctx, projectID)
	level := settings.Access
	req.ChecksOutsideSandbox, req.UseHomeFolder, req.Unfenced = level.Programs(), level >= store.AccessHigh, level == store.AccessFull
	return err
}

// A command that may take longer than longCommand is a build, a full test or
// a game engine, which keeps several cores busy. Too many at once slow each
// other down until they run out of time, so they take turns.
const longCommand, longestWait = 2 * time.Minute, 10 * time.Minute

// room waits until the computer has room for a command with this time limit.
// The returned function gives the place back.
func (l *Local) room(ctx context.Context, limit time.Duration) func() {
	if limit <= longCommand {
		return func() {}
	}
	leave := func() { <-l.heavy }
	select {
	case l.heavy <- struct{}{}:
		return leave
	default:
	}
	defer Step(ctx, " waits until the computer has room for the next step")()
	select {
	case l.heavy <- struct{}{}:
		return leave
	case <-time.After(longestWait):
	case <-ctx.Done():
	}
	return func() {}
}

// runCheck runs a check on commit, where its folder is. The result keeps the
// output's tail.
func (l *Local) runCheck(ctx context.Context, projectID, commit string, req checks.Request) (checks.Result, error) {
	if err := l.currentAccess(ctx, projectID, &req); err != nil {
		return checks.Result{}, err
	}
	req.TreeID = commit
	result, err := l.cfg.Checks.Run(ctx, req)
	result.TreeID = commit
	result.Stdout, result.Stderr = Tail(result.Stdout, 1600), Tail(result.Stderr, 1600)
	return result, err
}

// Tail is the last limit bytes of text.
func Tail(text string, limit int) string {
	if len(text) > limit {
		return text[len(text)-limit:]
	}
	return text
}

// letOutside gives the Tester or the Reviewer the command tool in a project
// that allows commands outside the sandbox: Unity, for one, starts only there.
// It keeps its sandboxed shell for what has to keep running, except on
// Windows, where Claude's sandbox doesn't work.
func (p *place) letOutside(scope *turnScope) {
	if !p.access.Programs() {
		return
	}
	scope.place, scope.Cache, scope.mcpDirectory, scope.AllowOutsideWorkerCommands = p, p.request.Cache, p.tree.Path, runtime.GOOS == "windows"
	scope.appTools = append(scope.appTools, p.hostCommandTool())
}

// hostCommandTool is how an agent of either provider runs a command outside
// the sandbox, in a project that allows it.
func (p *place) hostCommandTool() mcpproxy.Internal {
	writes := "the system refuses every other write, also in the operator's home folder"
	if p.access == store.AccessFull {
		writes = "nothing refuses other writes, so take care never to change or delete anything else of the operator's"
	}
	longest := int(p.longest() / time.Second)
	return mcpproxy.Internal{
		Name: "run_host_command", Timeout: p.longest() + longestWait + 20*time.Second,
		Description: fmt.Sprintf("Run a line of POSIX shell in your working copy outside the sandbox, with network access. On Windows too: write its paths as C:/folder/file, because \\ is the shell's escape, and PowerShell as powershell -NoProfile -Command '...', in single quotes because $ is the shell's too. It can read the whole computer but write only in the working copy, $TMPDIR and cache folders; %s. Use $TMPDIR for temporary files: what is already in /tmp can't be removed. Leave nothing running: it ends with the command. One command at a time; leave command out to wait for one that still runs. %d seconds unless timeout_s says otherwise, at most %d. One with more than that may wait for its turn behind the others' long commands, so ask for no more than it needs. Never run git or gh: the app does that. Use run_check for the planned check.", writes, longCommand/time.Second, longest),
		InputSchema: map[string]any{
			"type": "object", "additionalProperties": false, "required": []string{"doing"},
			"properties": map[string]any{
				"command":   map[string]any{"type": []string{"string", "null"}, "maxLength": 128 << 10},
				"doing":     text("What you do with the command, as a few plain words for the customer, who reads them while it runs: Playing the second level with two players."),
				"timeout_s": map[string]any{"type": []string{"integer", "null"}, "minimum": 1, "maximum": longest},
			},
		},
		Handle: p.runHostCommand,
	}
}

// longest is how long a command of the agent's may run.
func (p *place) longest() time.Duration {
	if p.first {
		return checks.MaxFirstCommand
	}
	return checks.MaxWorkerCommand
}

func (p *place) runHostCommand(ctx context.Context, args json.RawMessage) (string, error) {
	var in struct {
		Command, Doing string
		Timeout        *int `json:"timeout_s"`
	}
	if json.Unmarshal(args, &in) != nil {
		return "", errors.New("command must be a shell command")
	}
	// Its sandboxed commands use the turn's folders too.
	req, at := p.request, workplaceOf(ctx)
	req.Command, req.Timeout, req.TurnHome, req.TurnTemp = in.Command, longCommand, at.home, at.temp
	if in.Timeout != nil {
		req.Timeout = min(time.Duration(*in.Timeout)*time.Second, p.longest())
	}
	wait := strings.TrimSpace(in.Command) == ""
	start := func(ctx context.Context) (string, error) {
		defer p.room(ctx, req.Timeout)()
		if err := p.currentAccess(ctx, p.job.Project, &req); err != nil {
			return "", err
		}
		if !req.ChecksOutsideSandbox {
			return "", errors.New("the work needs access: outside_sandbox")
		}
		doing := stepWords["command"]
		if in.Doing != "" {
			doing = ": " + secret.Hide(in.Doing)
		}
		defer Step(ctx, doing)()
		return p.hostCommand(ctx, req)
	}
	if wait {
		start = nil
	}
	return at.commands.Run(ctx, "run_host_command", wait, messageCame+"Then call run_host_command without a command for the result.", start)
}

// took is what an agent goes by when it says how long something takes.
func took(began time.Time) string {
	return " It took " + time.Since(began).Round(time.Second).String() + "."
}

func (p *place) hostCommand(ctx context.Context, req checks.Request) (string, error) {
	began := time.Now()
	result, err := p.cfg.Checks.RunWorkerCommand(ctx, req)
	// Before the agent's CLI looks at Git in the copy again.
	if err = errors.Join(err, p.cfg.Workspaces.PointGit(p.tree)); err != nil {
		return "", fmt.Errorf("the command couldn't run normally: %w", err)
	}
	status := "Command ended."
	switch {
	case result.TimedOut:
		status = "Command timed out."
	case result.Cancelled:
		status = "Command cancelled."
	case result.ExitCode != nil:
		status = fmt.Sprintf("Exit status %d.", *result.ExitCode)
	}
	status += took(began)
	const shown = 16 << 10
	if result.OutputLimited || len(result.Stdout) > shown || len(result.Stderr) > shown {
		status += " Showing the end of the output."
	}
	return strings.TrimSpace(status + "\n" + Tail(result.Stdout, shown) + "\n" + Tail(result.Stderr, shown)), nil
}
