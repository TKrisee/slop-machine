package runner

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/TKrisee/slop-machine/internal/checkscratch"
)

func TestWritableCodexWorkerLaunchPathKeepsAbsoluteEntries(t *testing.T) {
	bin := t.TempDir()
	t.Setenv("PATH", strings.Join([]string{"relative-bin", "", bin, "/usr/bin", bin}, string(os.PathListSeparator)))
	t.Setenv("SLOP_MACHINE_FIXTURE_PRIVATE_ENV", "private")
	t.Setenv("SLOP_MACHINE_FIXTURE_TOOL_DIR", bin)
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	work := t.TempDir()
	c := startCodex(t)
	for _, test := range []struct {
		name, instructions         string
		writable, network, useHome bool
	}{
		{"ordinary home opt-in", "worker launch path fixture", true, true, true},
		{"private home", "worker launch path fixture", true, false, false},
		{"read-only", "read-only shell path fixture", false, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			opts := SessionOptions{CWD: work, Role: "worker", DeveloperInstructions: test.instructions, AllowWorkerNetwork: test.network, UseHomeFolder: test.useHome}
			if test.writable {
				opts.WritableRoot = work
			}
			ch := openChannel(t, c, opts)
			defer ch.Close(t.Context())
		})
	}
	if err := checkscratch.Beside(work, work); err != nil {
		t.Fatal(err)
	}
	scratch, err := newTurnScratch("", work, "", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(scratch.close)
	if at, _ := filepath.EvalSymlinks(work); !strings.HasPrefix(scratch.env()["TMPDIR"], filepath.Join(at, "t")) {
		t.Errorf("the turn's TMPDIR is %s", scratch.env()["TMPDIR"])
	}
	want := slices.DeleteFunc([]string{bin, "/usr/bin", "/bin", "/usr/sbin", "/sbin"}, func(dir string) bool { return !filepath.IsAbs(dir) }) // on Windows just bin
	env := scratch.env()
	if len(env) != 5+len(checkscratch.Env("", "")) || env["SLOP_MACHINE_FIXTURE_PRIVATE_ENV"] != "" || env["SystemRoot"] != os.Getenv("SystemRoot") ||
		!slices.Equal(filepath.SplitList(env["PATH"]), want) {
		t.Fatal("worker PATH did not keep just absolute launch entries and system fallback")
	}
}

// A worker of either provider runs commands outside the sandbox only with the
// app's own tool: Claude gets no Bash, and on Windows Codex no shell.
func TestOutsideCommandsNeedAProjectWorkerAndTheAppsTool(t *testing.T) {
	c := startCodex(t)
	work := t.TempDir()
	opts := SessionOptions{
		CWD: work, WritableRoot: work, ProjectID: "fixture-project", Role: "worker", AllowWorkerNetwork: true,
		AllowOutsideWorkerCommands: true, DeveloperInstructions: "run_host_command fixture",
		MCPProxy: &MCPProxy{URL: "http://127.0.0.1:8080/api/mcp/proxy", Token: "synthetic-only-token"},
	}
	for _, disallow := range []func(*SessionOptions){
		func(opts *SessionOptions) { opts.Role = "lead" },
		func(opts *SessionOptions) { opts.WritableRoot = "" },
		func(opts *SessionOptions) { opts.ProjectID = "" },
		func(opts *SessionOptions) { opts.AllowWorkerNetwork = false },
		func(opts *SessionOptions) { opts.MCPProxy = nil },
	} {
		candidate := opts
		disallow(&candidate)
		if _, err := c.Open(t.Context(), candidate); err == nil {
			t.Fatal("out-of-scope host command turn was accepted")
		}
	}
	ch := openChannel(t, c, opts)
	defer ch.Close(t.Context())
	collect(t, startTurn(t, ch, "host-command-policy"), OutcomeCompleted)
	for _, outside := range []bool{true, false} {
		opts.AllowOutsideWorkerCommands = outside
		args, err := (&claudeChannel{parent: &Claude{}, opts: opts}).args([]byte(echoSchema))
		if err != nil {
			t.Fatal(err)
		}
		if tools := args[slices.Index(args, "--tools")+1]; strings.Contains(tools, "Bash") == outside {
			t.Fatalf("outside=%t: Claude's tools are %s", outside, tools)
		}
	}
}

// What a turn's last command still had open goes before the next turn.
func TestATurnFindsNothingOfTheLastOne(t *testing.T) {
	scratch, err := newTurnScratch("", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(scratch.close)
	if err := scratch.prepare(); err != nil {
		t.Fatal(err)
	}
	open, err := os.Create(filepath.Join(scratch.tmp(), "open"))
	if err = errors.Join(err, os.Chmod(scratch.temp.Path, 0o500)); err != nil { // Windows goes by the open file, the others by the folder
		t.Fatal(err)
	}
	scratch.clear()
	if _, err := os.Stat(scratch.tmp()); err != nil || scratch.left == nil {
		t.Fatalf("it doesn't know what is left: %v", err)
	}
	if err := errors.Join(open.Close(), os.Chmod(scratch.temp.Path, 0o700), scratch.prepare()); err != nil {
		t.Fatal(err)
	}
	if left, err := os.ReadDir(scratch.tmp()); err != nil || len(left) != 0 || scratch.left != nil {
		t.Fatalf("the next turn finds %v: %v", left, err)
	}
}
