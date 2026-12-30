// Package checks runs a part's check command and a worker's commands outside
// the sandbox. A sandboxed run goes through
// `codex sandbox` with a permission profile written for that run. A run
// outside the sandbox can write only its own folders (package fence), and so
// can every run on Windows.
package checks

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/TKrisee/slop-machine/internal/checkscratch"
	"github.com/TKrisee/slop-machine/internal/fence"
	"github.com/TKrisee/slop-machine/internal/platform"
	"github.com/TKrisee/slop-machine/internal/shell"
)

// MaxWorkerCommand is the longest a worker's command may run. Who works on a
// project for the first time on a computer has MaxFirstCommand: a build or
// import that has nothing to begin with can take most of an hour.
const MaxWorkerCommand, MaxFirstCommand = 10 * time.Minute, time.Hour

// outputLimit is how much of the end of each output stream a result keeps.
const outputLimit = 256 << 10

type Config struct {
	// DataDir holds each run's scratch folder while it runs. New empties it.
	DataDir string
	// TempOwner names the runs' TMPDIRs (checkscratch.Owner).
	TempOwner string
	// Programs is the folder with the programs the app installed, which every
	// run can read.
	Programs string
	// Private is an existing folder no sandboxed run can read.
	Private string
	// GitTools becomes a copy of Git's Unix tools on Windows, once a limited
	// command needs them.
	GitTools string
}

type Request struct {
	// TreeID is the commit the worktree is at.
	Worktree, TreeID, Command string
	// Cache is the folder of package caches the project's workers and checks
	// share. Empty keeps them in the run's scratch folder.
	Cache         string
	Timeout       time.Duration
	UseHomeFolder bool
	// Reads are folders the check can read but not change: the project's other
	// folders, and where Git keeps its data for all of them.
	Reads                []string
	ChecksOutsideSandbox bool
	// Unfenced lets the command write wherever the operator can.
	Unfenced bool
	// TurnHome and TurnTemp are the private home and the TMPDIR of the turn a
	// worker command belongs to, which its next commands see too.
	TurnHome, TurnTemp string
}

type Result struct {
	OutsideSandbox              bool
	TreeID, Command             string
	Passed, TimedOut, Cancelled bool
	// OutputLimited means earlier output was discarded; the exit status is unaffected.
	OutputLimited  bool
	ExitCode       *int
	Signal         string
	Duration       time.Duration
	Stdout, Stderr string
}

type Executor struct {
	dataDir, temp, programs, private string
	gitTools                         func() string // the folder of the copy
}

func New(config Config) (*Executor, error) {
	if !filepath.IsAbs(config.DataDir) {
		return nil, errors.New("checks data directory must be absolute")
	}
	// A scratch folder still there belongs to a run a crash ended.
	if err := checkscratch.RemoveAll(config.DataDir); err != nil {
		return nil, err
	}
	if err := os.MkdirAll(config.DataDir, 0o700); err != nil {
		return nil, err
	}
	data, err := filepath.EvalSymlinks(config.DataDir)
	if err != nil {
		return nil, err
	}
	if _, err := shell.Argv(""); err != nil {
		return nil, fmt.Errorf("checks run with a POSIX shell: %w", err)
	}
	gitTools := sync.OnceValue(func() string {
		if config.GitTools == "" {
			return ""
		}
		tools, err := shell.CopyGitTools(config.GitTools)
		if err != nil {
			slog.Warn("Git's tools could not be copied for limited commands", "error", err)
		}
		return tools
	})
	return &Executor{dataDir: data, temp: config.TempOwner, programs: config.Programs, private: config.Private, gitTools: gitTools}, nil
}

// Run runs a planned check in a worker's folder: in the sandbox, or on the
// host when the project allows running outside the sandbox.
func (e *Executor) Run(ctx context.Context, req Request) (Result, error) {
	if req.TreeID == "" {
		return Result{}, errors.New("a check runs only on committed files")
	}
	argv, err := shell.Argv(req.Command)
	if err != nil {
		return Result{}, err
	}
	run := launch{dir: req.Worktree, argv: argv, useHome: req.UseHomeFolder, cache: req.Cache, unfenced: req.Unfenced}
	if !req.ChecksOutsideSandbox {
		codex, err := exec.LookPath("codex")
		if err != nil {
			return Result{}, fmt.Errorf("checks run in Codex's sandbox: %w", err)
		}
		// On Linux Codex starts itself once more inside its sandbox. Its own
		// installer puts it in the home folder, behind a link in PATH.
		run.sandbox = &sandbox{codex: codex, reads: append([]string{argv[0], codex, e.programs}, req.Reads...), private: e.private}
	}
	return e.launch(ctx, req.Timeout, req.Command, req.TreeID, run)
}

// RunWorkerCommand runs a worker's shell command outside the sandbox in its
// own copy, for a project that allows it.
func (e *Executor) RunWorkerCommand(ctx context.Context, req Request) (Result, error) {
	if !req.ChecksOutsideSandbox || req.TreeID != "" || req.Timeout > MaxFirstCommand {
		return Result{}, fmt.Errorf("a command outside the sandbox needs an approved worker and at most %v", MaxFirstCommand)
	}
	argv, err := shell.Argv(req.Command)
	if err != nil {
		return Result{}, err
	}
	run := launch{dir: req.Worktree, argv: argv, useHome: req.UseHomeFolder, cache: req.Cache, unfenced: req.Unfenced,
		home: req.TurnHome, temp: req.TurnTemp}
	return e.launch(ctx, req.Timeout, req.Command, "", run)
}

type launch struct {
	dir     string
	argv    []string
	useHome bool
	cache   string
	// home and temp are a turn's own folders. Empty makes new ones.
	home, temp string
	// sandbox is nil for a run outside the sandbox.
	sandbox  *sandbox
	unfenced bool
}

// launch runs one command with its own scratch folder and TMPDIR, and
// removes both afterwards, unless they are the turn's. The package caches
// outlive the run when the request names the project's cache folder.
// Whatever the command leaves running ends with it.
func (e *Executor) launch(ctx context.Context, timeout time.Duration, command, treeID string, run launch) (result Result, err error) {
	result = Result{TreeID: treeID, Command: command}
	if timeout <= 0 || strings.TrimSpace(command) == "" || len(command) > 128<<10 || strings.ContainsRune(command, 0) {
		return result, errors.New("a check needs a bounded command and a positive timeout")
	}
	// On Windows Codex's sandbox can't close a folder to reads without an
	// administrator's setup, so there a sandboxed run gets the fence instead.
	sandboxed := run.sandbox != nil && runtime.GOOS != "windows"
	fenced := !sandboxed && !run.unfenced
	own, err := e.furnish(run, fenced)
	if err != nil {
		return result, err
	}
	defer own.clear()
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	argv := run.argv
	if sandboxed {
		codexHome := filepath.Join(own.scratch, "codex")
		if err := os.Mkdir(codexHome, 0o700); err != nil {
			return result, err
		}
		profile, err := run.sandbox.profile(own.writes, codexHome, run.useHome)
		if err != nil {
			return result, err
		}
		if err := os.WriteFile(filepath.Join(codexHome, "config.toml"), profile, 0o600); err != nil {
			return result, err
		}
		argv = append([]string{run.sandbox.codex, "sandbox", "-P", "slop-machine", "-C", own.dir, "--"}, argv...)
		own.env = append(own.env, "CODEX_HOME="+codexHome)
	}
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = own.dir, own.env
	group := platform.NewGroup(cmd)
	cmd.Cancel = group.End
	if fenced {
		if err := own.fence(cmd); err != nil {
			return result, err
		}
	}
	cmd.WaitDelay = time.Second
	stdout, stderr := platform.Tail{Limit: outputLimit}, platform.Tail{Limit: outputLimit}
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	started := time.Now()
	if err := group.Start(); err != nil {
		return result, fmt.Errorf("start the command: %w", err)
	}
	result.OutsideSandbox = run.sandbox == nil
	waitErr := cmd.Wait()
	_ = group.End()
	result.Duration = time.Since(started)
	defer func() {
		slog.Debug("command", "command", command, "folder", own.dir, "took", result.Duration.Round(time.Millisecond), "passed", result.Passed, "timed out", result.TimedOut)
	}()
	result.TimedOut = errors.Is(ctx.Err(), context.DeadlineExceeded)
	result.Cancelled = errors.Is(ctx.Err(), context.Canceled)
	out, outCut := stdout.Text()
	errOut, errCut := stderr.Text()
	result.OutputLimited = outCut || errCut
	if status, ok := cmd.ProcessState.Sys().(syscall.WaitStatus); ok && status.Signaled() {
		result.Signal = status.Signal().String()
	} else {
		code := cmd.ProcessState.ExitCode()
		result.ExitCode = &code
	}
	names := []string{own.scratch, "<check scratch>", own.dir, "<worktree>"}
	if run.temp == "" {
		names = append(names, own.temp, "<check temp>")
	}
	redact := strings.NewReplacer(names...)
	result.Stdout, result.Stderr = redact.Replace(out), redact.Replace(errOut)
	result.Passed = ctx.Err() == nil && cmd.ProcessState.Success()
	var exit *exec.ExitError
	// A helper process that keeps the output open past the command's exit
	// (exec.ErrWaitDelay) doesn't change the command's own result.
	if waitErr != nil && ctx.Err() == nil && !errors.As(waitErr, &exit) && !errors.Is(waitErr, exec.ErrWaitDelay) {
		return result, waitErr
	}
	return result, nil
}

// Server prepares a program that runs beside an agent and answers it, such as an
// MCP server, with what is in env besides. It can do what a command outside the
// sandbox can, at every access level: in the sandbox no browser starts. done
// ends what it started and removes its scratch folder, in which it runs when req
// has no worktree.
func (e *Executor) Server(req Request, argv, env []string) (group *platform.Group, done func(), err error) {
	own, err := e.furnish(launch{dir: req.Worktree, useHome: req.UseHomeFolder, cache: req.Cache}, !req.Unfenced)
	if err != nil {
		return nil, nil, err
	}
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = own.dir, append(own.env, env...)
	group = platform.NewGroup(cmd)
	if !req.Unfenced {
		if err := own.fence(cmd); err != nil {
			own.clear()
			return nil, nil, err
		}
	}
	return group, func() {
		if cmd.Process != nil {
			_ = group.End()
		}
		own.clear()
	}, nil
}

// furnished is what a run has of its own.
type furnished struct {
	dir, scratch, temp string
	env, writes        []string // writes are the folders it can write in
	clear              func()
}

// furnish makes a run's scratch folder and TMPDIR. clear removes both, unless
// they are the turn's.
func (e *Executor) furnish(run launch, fenced bool) (own furnished, err error) {
	var tools string
	if fenced {
		tools = e.gitTools()
	}
	scratch, err := os.MkdirTemp(e.dataDir, "run-")
	if err != nil {
		return own, err
	}
	dropTemp := func() error { return nil }
	clear := func() {
		_ = dropTemp()
		// A program that left the command's group can still be writing here.
		// The next start clears what stays.
		if err := checkscratch.RemoveAll(scratch); err != nil {
			slog.Warn("a command's scratch folder stayed", "error", err)
		}
	}
	defer func() {
		if err != nil {
			clear()
		}
	}()
	dir, err := fence.Folder(cmp.Or(run.dir, scratch))
	if err != nil {
		return own, err
	}
	temp := run.temp
	if temp == "" {
		made, err := checkscratch.NewTemp(e.temp)
		if err != nil {
			return own, err
		}
		temp, dropTemp = made.Path, made.Close
	}
	home := cmp.Or(run.home, filepath.Join(scratch, "home"))
	if run.useHome {
		if home, err = operatorHome(); err != nil {
			return own, err
		}
	} else if err := checkscratch.MakeHome(home); err != nil {
		return own, err
	}
	cache := cmp.Or(run.cache, filepath.Join(scratch, "cache"))
	if err := os.MkdirAll(cache, 0o700); err != nil {
		return own, err
	}
	if cache, err = fence.Folder(cache); err != nil {
		return own, err
	}
	// Of the operator's home folder a run can write only the caches.
	writes := []string{dir, scratch, temp, cache}
	if !run.useHome {
		writes = append(writes, home)
	}
	return furnished{dir: dir, scratch: scratch, temp: temp, env: environment(home, cache, temp, tools), writes: writes, clear: clear}, nil
}

// fence has cmd write only in the run's folders.
func (own furnished) fence(cmd *exec.Cmd) error {
	writes := own.writes
	// Programs of the operator's, such as a game engine's editor, fail when they
	// can't keep their caches. Windows has no folder that is for caches alone.
	if caches, err := os.UserCacheDir(); err == nil && runtime.GOOS != "windows" {
		if caches, err = fence.Folder(caches); err == nil {
			writes = append(writes, caches)
		}
	}
	return fence.Apply(cmd, writes...)
}

// environment is what a run sees: its own home (unless the project uses the
// operator's), its own TMPDIR, and the operator's PATH and locale. Nothing
// else from the app's environment is passed on. tools is one more folder with
// programs, or "".
func environment(home, cache, temp, tools string) []string {
	var path []string
	for _, dir := range append(filepath.SplitList(os.Getenv("PATH")), tools) {
		// The copy of Git's Unix tools comes before all others of their kind.
		if _, err := os.Stat(filepath.Join(dir, "msys-2.0.dll")); err == nil && tools != "" && !slices.Contains(path, tools) {
			path = append(path, tools)
		}
		// A relative entry would resolve inside the project's copy.
		if filepath.IsAbs(dir) && !slices.Contains(path, dir) {
			path = append(path, dir)
		}
	}
	env := []string{
		"TMPDIR=" + temp, "TMP=" + temp, "TEMP=" + temp,
		"TMPPREFIX=" + filepath.Join(temp, "zsh"), // zsh keeps the text of a << there, and otherwise in /tmp
		"PATH=" + strings.Join(path, string(os.PathListSeparator)),
		// A Git prompt would hang an unattended run, so Git fails instead.
		"GIT_TERMINAL_PROMPT=0",
		// .NET would build in servers it shares with builds outside this run.
		"UseSharedCompilation=false", "MSBUILDDISABLENODEREUSE=1",
		// On Windows, Python would take text files to be in an old code page.
		"PYTHONUTF8=1",
	}
	for name, value := range checkscratch.Env(home, cache) {
		env = append(env, name+"="+value)
	}
	for _, name := range []string{"LANG", "LC_ALL", "LC_CTYPE", "TZ", "TERM"} {
		if value, ok := os.LookupEnv(name); ok {
			env = append(env, name+"="+value)
		}
	}
	return env
}

func operatorHome() (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	home, err = filepath.EvalSymlinks(home)
	if err != nil || home == filepath.Dir(home) {
		return "", errors.New("the operator's home folder is unavailable")
	}
	return home, nil
}

type sandbox struct {
	codex   string // the program that makes it
	reads   []string
	private string
}

// profile is the run's Codex permission profile. A sandboxed run can read
// the computer, apart from the home folder when the project doesn't use it,
// and writes only its own folders. /tmp is readable because the run's TMPDIR
// is in there: Node resolves a script's path folder by folder.
func (s *sandbox) profile(writes []string, codexHome string, useHome bool) ([]byte, error) {
	home, err := operatorHome()
	if err != nil {
		return nil, err
	}
	grants := map[string]string{}
	for _, read := range s.reads {
		read, err := filepath.EvalSymlinks(read)
		if err != nil {
			return nil, err
		}
		grants[read] = "read"
	}
	for _, write := range writes {
		grants[write] = "write"
	}
	grants[codexHome] = "deny"
	if s.private != "" {
		private, err := filepath.EvalSymlinks(s.private)
		if err != nil {
			return nil, err
		}
		grants[private] = "deny"
	}
	if !useHome {
		for _, root := range toolRoots(home) {
			grants[root] = "read"
		}
		if err := closeHome(grants, home); err != nil {
			return nil, err
		}
	}
	var p strings.Builder
	p.WriteString("default_permissions = \"slop-machine\"\n\n[permissions.slop-machine.filesystem]\n\":root\" = \"read\"\n\":slash_tmp\" = \"read\"\n")
	for _, path := range slices.Sorted(maps.Keys(grants)) {
		fmt.Fprintf(&p, "%s = %q\n", strconv.Quote(path), grants[path])
	}
	p.WriteString("\n[permissions.slop-machine.network]\nenabled = true\n")
	return []byte(p.String()), nil
}

// closeHome denies everything in the home folder except the paths the run
// is granted. The folders on the way to them stay open, because tools
// resolve a path one folder at a time; their other entries are denied.
func closeHome(grants map[string]string, home string) error {
	var open []string
	for path := range grants {
		if path != home && platform.Inside(home, path) {
			open = append(open, path)
		}
	}
	var walk func(string) error
	walk = func(dir string) error {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return err
		}
		for _, entry := range entries {
			// The sandbox judges what a link leads to by its own place, and on
			// Linux it doesn't start with a rule for the link itself.
			if entry.Type() == os.ModeSymlink {
				continue
			}
			path := filepath.Join(dir, entry.Name())
			if _, granted := grants[path]; granted {
				continue
			}
			if slices.ContainsFunc(open, func(granted string) bool { return platform.Inside(path, granted) }) {
				if err := walk(path); err != nil {
					return err
				}
				continue
			}
			grants[path] = "deny"
		}
		return nil
	}
	return walk(home)
}

// toolRoots are the folders inside home that PATH runs programs from, such
// as nvm's Node or a Go SDK. A bin folder brings its parent, which holds the
// tool's libraries; the home folder itself never opens this way.
func toolRoots(home string) []string {
	var roots []string
	for _, dir := range filepath.SplitList(os.Getenv("PATH")) {
		dir, err := filepath.EvalSymlinks(dir)
		if err != nil || dir == home || !platform.Inside(home, dir) {
			continue
		}
		if parent := filepath.Dir(dir); filepath.Base(dir) == "bin" && parent != home {
			dir = parent
		}
		roots = append(roots, dir)
	}
	return roots
}
