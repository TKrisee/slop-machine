package workspace

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/user"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/TKrisee/slop-machine/internal/debug"
	"golang.org/x/mod/semver"
)

var (
	ErrUnsafe   = errors.New("unsafe Git operation")
	ErrConflict = errors.New("Git conflict requires resolution")
	ErrPending  = errors.New("delivery is pending")
	ErrStale    = errors.New("Git reference moved")
	// ErrGit is a missing or old Git. merge-tree takes --merge-base since 2.40.
	ErrGit   = errors.New("Slop Machine needs Git 2.40 or newer. Install or update Git, then restart Slop Machine.")
	objectID = regexp.MustCompile(`^(?:[0-9a-f]{40}|[0-9a-f]{64})$`)
)

type Manager struct {
	root    string
	listing sync.Mutex // held to change Git's list of worktrees
	// Dropped, when set, hears of each folder that is removed.
	Dropped func(folder string) error
	// treeLimit is how long the list of a commit's files may be, in bytes.
	treeLimit int
}

type Project struct {
	Folder         string
	CommonDir      string
	TargetRef      string
	InitialTip     string
	AppCreated     bool
	AttachmentID   string
	IntegrationRef string      // the project's own branch, slop-machine/<AttachmentID>
	Submodules     []Submodule `json:",omitempty"`
}

type Worktree struct {
	Path string
	// On is the computer the folder is on, by its key's fingerprint, or "" for
	// this one.
	On string `json:",omitempty"`
	// GitDir is Git's data for the folder, in the operator's repository. For a
	// folder on another computer it is the app's own folder here for what comes
	// from there (package transfer).
	GitDir     string
	Base       string
	Project    Project
	Submodules []SubmoduleCheckout `json:",omitempty"`
	// Siblings are read-only checkouts of a multi-folder project's other
	// folders beside a worker's writable one.
	Siblings []Worktree `json:",omitempty"`
}

type Integration struct {
	Worktree  Worktree
	Commit    string
	Conflicts []string
}

type Delivery struct {
	Worktree  Worktree
	TargetRef string
	Parent    string
	Anchor    string
	Tip       string
	Candidate string
	Children  []ChildDelivery `json:"children,omitempty"`
	Open      []string        `json:"open,omitempty"` // write-protected folders that the operator lets it into
}

var gitVersion = regexp.MustCompile(`\d+\.\d+`)

func New(scratchRoot string) (*Manager, error) {
	version, err := exec.Command("git", "version").Output()
	if err != nil || semver.Compare("v"+gitVersion.FindString(string(version)), "v2.40") < 0 {
		return nil, ErrGit
	}
	if !filepath.IsAbs(scratchRoot) {
		return nil, ErrUnsafe
	}
	if err := os.MkdirAll(scratchRoot, 0700); err != nil {
		return nil, err
	}
	root, err := canonicalDir(scratchRoot)
	if err != nil {
		return nil, err
	}
	return &Manager{root: root, treeLimit: 256 << 20}, nil // over a million files
}

type gitError struct {
	args   []string
	detail string
	err    error
}

func (e *gitError) Error() string {
	return fmt.Sprintf("git %s: %v: %s", e.args[0], e.err, e.detail)
}

func (e *gitError) Unwrap() error { return e.err }

func exitCode(err error, code int) bool {
	var exit *exec.ExitError
	return errors.As(err, &exit) && exit.ExitCode() == code
}

func (m *Manager) git(ctx context.Context, dir string, stdin []byte, args ...string) ([]byte, error) {
	return execGit(ctx, dir, gitRun{stdin: stdin}, args...)
}

// gitRun is what one Git command needs besides its arguments.
type gitRun struct {
	env   []string // added to the operator's environment
	stdin []byte
	limit int       // > 0 keeps only that much output, marked as truncated
	out   io.Writer // gets the output instead
}

// unnamed reports whether the operator's account has no full name.
var unnamed = sync.OnceValue(func() bool {
	account, err := user.Current()
	return err != nil || account.Name == ""
})

// execGit is the app's one way to run Git: the operator's own Git (their
// environment, config, identity, hooks, credential helpers and git-lfs), the
// same flags for every command, and Git's output even on an error.
func execGit(ctx context.Context, dir string, run gitRun, args ...string) (out []byte, err error) {
	defer debug.Took("git", "args", args, "folder", dir)(&err)
	cfg := []string{
		// Paths the app passes are file names, never patterns.
		"--literal-pathspecs",
		// The app walks submodules itself, one repository at a time.
		"-c", "submodule.recurse=false",
		// Git on Windows ends a path at 260 characters unless told otherwise,
		// and a copy's paths are longer than the operator's own.
		"-c", "core.longpaths=true",
		// A connection that has gone dead ends in an error, not never.
		"-c", "http.lowSpeedLimit=1", "-c", "http.lowSpeedTime=120",
	}
	// check-ignore takes exact names too, but not with this flag. Git LFS finds
	// the large files with a pattern of its own, and with it none.
	if len(args) > 0 && (args[0] == "check-ignore" || args[0] == "lfs") {
		cfg = cfg[1:]
	}
	cmd := exec.CommandContext(ctx, "git", append(cfg, args...)...)
	// A stopped Git clears its locks before it goes. Windows can only kill it.
	cmd.Cancel = func() error {
		if cmd.Process.Signal(syscall.SIGTERM) != nil {
			return cmd.Process.Kill()
		}
		return nil
	}
	cmd.Dir, cmd.WaitDelay = dir, 5*time.Second
	// For an operator who has never set up Git: without an address and a name
	// it refuses to commit. EMAIL is its own last resort for the address. For
	// the name that is the account's full name, which some accounts don't have.
	// Their own environment comes after these, so it wins.
	cmd.Env = []string{"EMAIL=slop-machine@localhost"}
	if unnamed() {
		name := exec.CommandContext(ctx, "git", "config", "user.name")
		name.Dir = dir
		if name.Run() != nil {
			cmd.Env = append(cmd.Env, "GIT_AUTHOR_NAME=Slop Machine", "GIT_COMMITTER_NAME=Slop Machine")
		}
	}
	// Unattended: a prompt would hang the run, so Git fails with its own
	// error. Reads never take the index lock the operator's own Git may need.
	cmd.Env = slices.Concat(cmd.Env, os.Environ(), []string{"GIT_TERMINAL_PROMPT=0", "GIT_OPTIONAL_LOCKS=0"}, run.env)
	var diagnostics bytes.Buffer
	cmd.Stdin, cmd.Stderr = bytes.NewReader(run.stdin), &diagnostics
	if run.limit > 0 {
		capture := &boundedGitOutput{remaining: run.limit}
		cmd.Stdout = capture
		err := cmd.Run()
		if capture.truncated {
			return append(capture.Bytes(), []byte("\n[patch truncated]")...), nil
		}
		if err != nil {
			err = failedGit(ctx, args, diagnostics.String(), err)
		}
		return capture.Bytes(), err
	}
	if run.out != nil {
		cmd.Stdout = run.out
		err = cmd.Run()
	} else {
		out, err = cmd.Output()
	}
	if errors.Is(err, exec.ErrWaitDelay) {
		err = nil // Git is done; a helper it left running, such as a shared SSH connection, isn't
	}
	if err != nil {
		if diagnostics.Len() == 0 {
			diagnostics.Write(out)
		}
		return out, failedGit(ctx, args, diagnostics.String(), err)
	}
	return out, nil
}

// failedGit is a Git command's error. What a stopped one reports is no answer:
// on Windows it is always 1, which a merge also reports for a conflict.
func failedGit(ctx context.Context, args []string, detail string, err error) error {
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	return &gitError{args: args, detail: strings.TrimSpace(detail), err: err}
}

func (m *Manager) line(ctx context.Context, dir string, args ...string) (string, error) {
	out, err := execGit(ctx, dir, gitRun{}, args...)
	return strings.TrimSuffix(string(out), "\n"), err
}

func (m *Manager) resolve(ctx context.Context, dir, ref string) (string, error) {
	out, err := m.line(ctx, dir, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	if err == nil && !objectID.MatchString(out) {
		return "", ErrUnsafe
	}
	return out, err
}

func canonicalDir(path string) (string, error) {
	actual, err := filepath.EvalSymlinks(path)
	if err != nil {
		return "", err
	}
	actual, err = filepath.Abs(actual)
	if err != nil {
		return "", err
	}
	info, err := os.Stat(actual)
	if err != nil {
		return "", err
	}
	if !info.IsDir() {
		return "", ErrUnsafe
	}
	return actual, nil
}

func splitNUL(out []byte) []string {
	if len(out) == 0 {
		return []string{}
	}
	return strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
}

type boundedGitOutput struct {
	bytes.Buffer
	remaining int
	truncated bool
}

func (b *boundedGitOutput) Write(p []byte) (int, error) {
	if len(p) <= b.remaining {
		n, err := b.Buffer.Write(p)
		b.remaining -= n
		return n, err
	}
	n, _ := b.Buffer.Write(p[:b.remaining])
	b.remaining = 0
	b.truncated = true
	return n, io.ErrShortWrite
}
