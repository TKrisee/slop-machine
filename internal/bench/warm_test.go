package bench

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/TKrisee/slop-machine/internal/checks"
	"github.com/TKrisee/slop-machine/internal/gittest"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

// helper is a bench on a computer that helps another one, with a project whose
// folder "a/cache" Git ignores.
func helper(t *testing.T) (b *testBench, begin func() workspace.Worktree) {
	t.Helper()
	b = newTestBench(t)
	b.cfg.KeepWarm = true
	base := gittest.Commit(t, b.repo.Folder, gittest.Files{".gitignore": "cache/\n"})
	job := Job{Project: b.project, Part: "one", Folders: []workspace.Checkout{{Project: b.repo, Commit: base}}, Seeds: []string{"a/cache"}, Subject: "Part"}
	return b, func() workspace.Worktree {
		t.Helper()
		tree, err := b.Folder(t.Context(), job)
		if err == nil {
			_, err = b.Sit(t.Context(), job, tree)
		}
		if err != nil {
			t.Fatal(err)
		}
		return tree
	}
}

func (b *testBench) end(tree workspace.Worktree, well bool) {
	b.t.Helper()
	if well {
		if err := b.Finish(b.t.Context(), tree); err != nil {
			b.t.Fatal(err)
		}
	}
	if err := b.Drop(b.t.Context(), b.project, tree); err != nil {
		b.t.Fatal(err)
	}
	if _, err := os.Stat(tree.Path); !errors.Is(err, fs.ErrNotExist) {
		b.t.Fatalf("the copy is still there: %v", err)
	}
}

func build(t *testing.T, tree workspace.Worktree, text string) {
	t.Helper()
	gittest.Write(t, tree.Path, "a/cache/built", text)
}

// begins fails unless a copy began with this in its warm folder, "" for none.
func begins(t *testing.T, tree workspace.Worktree, with string) {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(tree.Path, "a", "cache", "built"))
	if string(body) != with || with != "" && err != nil {
		t.Fatalf("the work began with %q, not %q: %v", body, with, err)
	}
}

// On a computer that helps, work begins with what the work before has built.
// Only work that ended well leaves something, and the newest wins.
func TestWorkBeginsWithWhatTheWorkBeforeBuilt(t *testing.T) {
	t.Parallel()
	b, begin := helper(t)
	failed := begin()
	build(t, failed, "half")
	b.end(failed, false)
	first := begin()
	begins(t, first, "")
	build(t, first, "one")
	b.end(first, true)
	second, third := begin(), begin()
	begins(t, second, "one")
	begins(t, third, "one")
	build(t, second, "two")
	build(t, third, "three")
	b.end(third, true)
	failed = begin()
	begins(t, failed, "three")
	build(t, failed, "half")
	b.end(second, true)
	b.end(failed, false)
	begins(t, begin(), "two")
	if entries, err := os.ReadDir(filepath.Join(b.repo.Folder, "a")); err != nil || len(entries) != 1 {
		t.Fatalf("more is left in the project's folder: %v, %v", entries, err)
	}
}

// The main computer has the operator's own folder, which stays as it is.
func TestTheOperatorsWarmFolderStays(t *testing.T) {
	t.Parallel()
	b, begin := helper(t)
	b.cfg.KeepWarm = false
	gittest.Write(t, b.repo.Folder, "a/cache/built", "the operator's")
	tree := begin()
	build(t, tree, "a worker's")
	b.end(tree, true)
	begins(t, begin(), "the operator's")
}

// Nothing is replaced while somebody copies it. The end of the work doesn't
// wait for that, and work that waits for its turn can be stopped.
func TestWarmFoldersAreCopiedAndReplacedInTurn(t *testing.T) {
	t.Parallel()
	b, begin := helper(t)
	tree := begin()
	build(t, tree, "one")
	over, err := b.warmTurn(t.Context(), tree)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Finish(t.Context(), tree); err != nil {
		t.Fatal(err)
	}
	soon, stop := context.WithTimeout(t.Context(), 20*time.Millisecond)
	defer stop()
	if err := b.Drop(soon, b.project, tree); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("it didn't wait: %v", err)
	}
	begins(t, tree, "one")
	over()
	begins(t, begin(), "one") // moved by who needs it first
	b.end(tree, false)
	var all sync.WaitGroup
	for range 6 {
		tree := begin()
		all.Go(func() {
			build(t, tree, "more")
			b.end(tree, true)
		})
	}
	all.Wait()
	begins(t, begin(), "more")
}

// A program that is still there can keep a folder where it is. The work counts
// all the same, and the next begins with the folder of the work before.
func TestAFolderThatCannotMoveIsNotKept(t *testing.T) {
	t.Parallel()
	b, begin := helper(t)
	first := begin()
	build(t, first, "one")
	b.end(first, true)
	second := begin()
	build(t, second, "two")
	free := func() {}
	if runtime.GOOS == "windows" {
		file, err := os.Open(filepath.Join(second.Path, "a", "cache", "built"))
		if err != nil {
			t.Fatal(err)
		}
		free = func() { _ = file.Close() }
	} else if err := os.Chmod(filepath.Join(second.Path, "a"), 0o500); err != nil {
		t.Fatal(err)
	}
	if err := b.Finish(t.Context(), second); err != nil {
		t.Fatal(err)
	}
	begins(t, begin(), "one")
	free()
	b.end(second, false)
}

// Who gets a project to run for the first time can let one command run for an
// hour, as nothing is built there yet.
func TestTheFirstCommandsMayTakeLong(t *testing.T) {
	t.Parallel()
	b := newTestBench(t)
	b.allow(store.AccessMedium)
	var limit time.Duration
	b.cfg.Checks = testChecks(func(req checks.Request) (checks.Result, error) {
		limit = req.Timeout
		return checks.Result{}, nil
	})
	at := b.sit("true")
	for role, want := range map[string]time.Duration{"ready": time.Hour, "tester": checks.MaxWorkerCommand} {
		if _, err := at.Open(t.Context(), Seat{Role: role}); err != nil {
			t.Fatal(err)
		}
		ctx, _ := inTurn(t, at.tree.Path)
		if _, err := at.runHostCommand(ctx, []byte(`{"command": "build", "doing": "Building", "timeout_s": 3600}`)); err != nil || limit != want {
			t.Errorf("%s: %v, %v", role, limit, err)
		}
	}
}
