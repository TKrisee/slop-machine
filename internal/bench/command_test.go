package bench

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/TKrisee/slop-machine/internal/checks"
	"github.com/TKrisee/slop-machine/internal/gittest"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

func TestRunCheckRunsInTheWorkersFolderAndLeavesItAsItWas(t *testing.T) {
	t.Parallel()
	b := newTestBench(t)
	b.allow(store.AccessMedium)
	p := b.sit("test -s candidate.txt")
	ctx, _ := inTurn(t, p.tree.Path)
	file := filepath.Join(p.tree.Path, "candidate.txt")
	if err := os.WriteFile(file, []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	calls := 0
	b.cfg.Checks = testChecks(func(req checks.Request) (checks.Result, error) {
		calls++
		if req.Command != p.job.Check || req.Worktree != p.tree.Path || !req.ChecksOutsideSandbox ||
			req.TreeID == "" || req.UseHomeFolder {
			t.Fatal("the check outside the sandbox did not run in the worker's folder with the separate HOME setting")
		}
		if data := gittest.Git(t, b.repo.Folder, "show", req.TreeID+":candidate.txt"); data != "before" {
			t.Fatalf("the check's commit does not hold the worker's files: %q", data)
		}
		if err := os.WriteFile(file, []byte("written by check"), 0600); err != nil {
			t.Fatal(err)
		}
		exit := 0
		return checks.Result{TreeID: req.TreeID, Command: req.Command, ExitCode: &exit, Passed: true, OutsideSandbox: true}, nil
	})
	for i := 0; i < 2; i++ {
		if output, err := p.checkTool().Handle(ctx, []byte(`{}`)); err != nil || !strings.Contains(output, "Check passed") || calls != 1 {
			t.Fatalf("the check failed or ran twice for the same files: %q, %v, %d", output, err, calls)
		}
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "before" {
		t.Fatalf("the check changed the worker's files: %v", err)
	}
	// Only a pass is reused: what was missing may be installed by now, in a
	// folder Git ignores.
	p.last.Passed = false
	if _, err := p.checkTool().Handle(ctx, []byte(`{}`)); err != nil || calls != 2 {
		t.Fatalf("a failed check wasn't run again: %v, %d", err, calls)
	}
	calls = 1
	if proof, err := p.Checked(ctx); err != nil || !proof.Passed || calls != 1 {
		t.Fatal("proof lookup did not reuse the submitted input evidence")
	}
	if err := os.WriteFile(file, []byte("edited after the check"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Checked(ctx); err == nil || calls != 1 {
		t.Fatal("proof lookup accepted changed files or reran the check")
	}
	b.cfg.Checks = testChecks(func(req checks.Request) (checks.Result, error) {
		return checks.Result{TreeID: req.TreeID, Command: req.Command, TimedOut: true}, nil
	})
	if output, err := p.checkTool().Handle(ctx, []byte(`{}`)); err != nil || !strings.Contains(output, "its time limit of 2m") {
		t.Fatalf("the worker doesn't hear that its check ran out of time: %q, %v", output, err)
	}
}

// What the customer may not get, the worker hears from run_check, also when
// only the check packs it: then it can still take it out.
func TestAWorkerHearsOfARepositoryAmongItsPackedFiles(t *testing.T) {
	t.Parallel()
	b := newTestBench(t)
	p := b.sit("make pack")
	ctx, _ := inTurn(t, p.tree.Path)
	b.cfg.Checks = testChecks(func(req checks.Request) (checks.Result, error) {
		for _, name := range []string{"HEAD", "objects/1", "refs/1", "read me.txt"} {
			gittest.Write(t, p.tree.Path, "Finished/site/"+name, "x")
		}
		return checks.Result{TreeID: req.TreeID, Command: req.Command, Passed: true}, nil
	})
	for range 2 {
		if output, err := p.checkTool().Handle(ctx, []byte(`{}`)); err == nil || !strings.Contains(err.Error(), "Finished/site is a Git repository") {
			t.Fatalf("the worker hears %q, %v", output, err)
		}
	}
}

// A check that passed counts no more once the worker brought in finished
// work, also when that is only in a folder beside its own, where the worker's
// commit stays the same.
func TestFinishedWorkBesideTheWorkersVoidsItsCheck(t *testing.T) {
	t.Parallel()
	b := newTestBench(t)
	other, err := b.cfg.Workspaces.Create(t.Context(), filepath.Join(t.TempDir(), "other"))
	if err != nil {
		t.Fatal(err)
	}
	p := b.sit("true", other)
	ctx, _ := inTurn(t, p.tree.Path)
	runs := 0
	b.cfg.Checks = testChecks(func(req checks.Request) (checks.Result, error) {
		runs++
		return checks.Result{Command: req.Command, Passed: true}, nil
	})
	check := func(want int) {
		t.Helper()
		if _, err := p.checkTool().Handle(ctx, []byte(`{}`)); err != nil || runs != want {
			t.Fatalf("%d runs instead of %d, %v", runs, want, err)
		}
	}
	check(1)
	git := b.cfg.Workspaces
	theirs, err := git.PrepareFolders(ctx, []workspace.Checkout{{Project: other, Commit: other.InitialTip}})
	if err != nil {
		t.Fatal(err)
	}
	gittest.Write(t, theirs[0].Path, "theirs.txt", "theirs\n")
	commit, err := git.Commit(ctx, theirs[0], "Theirs")
	if err != nil {
		t.Fatal(err)
	}
	if err := git.Advance(ctx, other, other.InitialTip, commit); err != nil {
		t.Fatal(err)
	}
	if files, conflicts, err := p.Update(ctx); err != nil || len(files) != 1 || len(conflicts) != 0 {
		t.Fatalf("brought in %q, %q, %v", files, conflicts, err)
	}
	if _, err := p.Checked(ctx); err == nil {
		t.Fatal("the check from before counts for files it didn't see")
	}
	check(2)
	if _, err := p.Checked(ctx); err != nil {
		t.Fatal(err)
	}
}

// The Reviewer reads what the work changed, whatever its files are called,
// and what it does in the folder is undone.
func TestALookShowsTheWorkAndLeavesItAsItWas(t *testing.T) {
	t.Parallel()
	b := newTestBench(t)
	p := b.sit("true")
	gittest.Write(t, p.tree.Path, "HEAD", "the head of the list\n")
	if err := p.Look(t.Context()); err != nil {
		t.Fatal(err)
	}
	file, err := p.Changes(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if text, err := os.ReadFile(file); err != nil || !strings.Contains(string(text), "+the head of the list") {
		t.Fatalf("the Reviewer reads %q, %v", text, err)
	}
	gittest.Write(t, p.tree.Path, "HEAD", "tried\n")
	gittest.Write(t, p.tree.Path, "left.txt", "tried\n")
	if err := p.PutBack(t.Context()); err != nil {
		t.Fatal(err)
	}
	if status := gittest.Git(t, p.tree.Path, "status", "--porcelain"); status != "" {
		t.Fatalf("left behind: %s", status)
	}
}

// A check that fails while its worker reads a message is not run once more to
// tell the worker so. The call after that runs it again.
func TestACheckThatEndedDuringAMessageIsToldNotRepeated(t *testing.T) {
	t.Parallel()
	b := newTestBench(t)
	p := b.sit("test -s candidate.txt")
	ctx, _ := inTurn(t, p.tree.Path)
	runs := 0
	b.cfg.Checks = testChecks(func(req checks.Request) (checks.Result, error) {
		runs++
		return checks.Result{TreeID: req.TreeID, Command: req.Command, Stdout: "no candidate"}, nil
	})
	if _, err := p.runCheckTool(ctx, p.job.Check); err != nil || runs != 1 { // its call returned early
		t.Fatalf("%v, %d runs", err, runs)
	}
	for _, want := range []int{1, 2} {
		if said, err := p.checkTool().Handle(ctx, []byte(`{}`)); err != nil || !strings.Contains(said, "no candidate") || runs != want {
			t.Fatalf("%q %v, %d runs instead of %d", said, err, runs, want)
		}
	}
}

// Commands that may take long take turns, and others don't wait for them.
func TestLongCommandsWaitForRoomOnTheComputer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		l := &Local{heavy: make(chan struct{}, 1)}
		leave := l.room(t.Context(), time.Hour)
		l.room(t.Context(), longCommand)()
		began, started := time.Now(), make(chan func(), 1)
		next := func() { started <- l.room(t.Context(), time.Hour) }
		go next()
		synctest.Wait()
		if len(started) != 0 {
			t.Fatal("a second long command didn't wait")
		}
		leave()
		leave = <-started
		go next()
		(<-started)()
		if waited := time.Since(began); waited != longestWait {
			t.Fatalf("a command waited %v", waited)
		}
		leave()
	})
}

// What the operator allows or takes back counts from an agent's next command,
// without a new session.
func TestCommandsUseTheAccessOfTheMoment(t *testing.T) {
	t.Parallel()
	b := newTestBench(t)
	b.allow(store.AccessMedium)
	p := b.sit("true")
	ctx, _ := inTurn(t, p.tree.Path)
	var got []checks.Request
	exit := 0
	b.cfg.Checks = testChecks(func(req checks.Request) (checks.Result, error) {
		got = append(got, req)
		return checks.Result{ExitCode: &exit}, nil
	})
	command := func() error {
		_, err := p.hostCommandTool().Handle(ctx, []byte(`{"command":"true","doing":"Trying"}`))
		return err
	}
	for _, access := range []store.Access{store.AccessMedium, store.AccessHigh, store.AccessFull} {
		b.allow(access)
		if err := command(); err != nil {
			t.Fatal(err)
		}
		if _, err := p.checkTool().Handle(ctx, []byte(`{}`)); err != nil {
			t.Fatal(err)
		}
		for _, req := range got {
			if req.UseHomeFolder != (access >= store.AccessHigh) || !req.ChecksOutsideSandbox || req.Unfenced != (access == store.AccessFull) {
				t.Fatalf("access %v: ran with %+v", access, req)
			}
		}
		got = nil
	}
	b.allow(store.AccessLow)
	if store.AccessLow.Programs() {
		return
	}
	if err := command(); err == nil || len(got) != 0 {
		t.Fatalf("a command ran outside the sandbox after that was turned off: %v", err)
	}
	if _, err := p.checkTool().Handle(ctx, []byte(`{}`)); err != nil || len(got) != 1 || got[0].ChecksOutsideSandbox {
		t.Fatalf("the check didn't go back into the sandbox: %+v %v", got, err)
	}
}
