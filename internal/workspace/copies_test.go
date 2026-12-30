package workspace

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/TKrisee/slop-machine/internal/gittest"
)

// CleanCopies removes every folder of the project that isn't in use, saves
// a worker's unsaved work on an archive ref first, discards its ignored
// output, forgets a folder that is gone, and leaves the operator's alone.
func TestCleanCopiesSavesUnsavedWorkThenRemovesTheCopy(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	m, root := testManager(t)
	src := filepath.Join(root, "parent")
	gittest.SubmoduleParent(t, src, "art")
	gittest.Commit(t, src, gittest.Files{".gitignore": "cache/\n*.generated\n"})
	gittest.Write(t, src, "operator.generated", "untouched")
	gittest.Write(t, src, "draft.md", "local change")
	p := attach(t, m, src)
	own := filepath.Join(root, "operators-own-worktree")
	gittest.Git(t, src, "worktree", "add", "--quiet", "--detach", own)
	tree := prepare(t, m, p, "", "art")
	gittest.Write(t, tree.Path, "part.md", "checked change")
	capture(t, m, tree, "part.md")
	gittest.Write(t, tree.Path, "cache/output", "generated")
	gittest.Write(t, tree.Path, "scratch.generated", "generated")
	gittest.Write(t, tree.Path, "extra.txt", "unsaved")
	gittest.Write(t, tree.Path, "part.md", "unsaved")
	gittest.Write(t, tree.Path, "art/sketch.txt", "unsaved")
	kept, gone := prepare(t, m, p, ""), prepare(t, m, p, "")
	if err := os.RemoveAll(gone.Path); err != nil {
		t.Fatal(err)
	}
	for range 2 { // A retry finds nothing left to do.
		if err := m.CleanCopies(ctx, []Project{p}, "project-1", []string{kept.Path}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := os.Stat(tree.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the copy still exists: %v", err)
	}
	list := gittest.Git(t, src, "worktree", "list", "--porcelain")
	for _, path := range []string{kept.Path, own} {
		if _, err := os.Stat(path); err != nil || !strings.Contains(list, filepath.Base(path)) {
			t.Fatalf("%s was removed: %v\n%s", path, err, list)
		}
	}
	if strings.Count(list, "worktree ") != 3 {
		t.Fatalf("Git still lists a removed copy:\n%s", list)
	}
	ref := "refs/agentchat/archives/project-1/" + filepath.Base(m.set(tree.Path))
	expectIn(t, src, ref, "extra.txt", "unsaved")
	expectIn(t, src, ref, "part.md", "unsaved")
	expectIn(t, filepath.Join(src, "art"), ref, "sketch.txt", "unsaved")
	if out := gittest.Git(t, src, "ls-tree", "-r", "--name-only", ref); strings.Contains(out, "generated") || strings.Contains(out, "cache/") {
		t.Fatalf("ignored output was archived:\n%s", out)
	}
	expectFile(t, src, "operator.generated", "untouched")
	expectFile(t, src, "draft.md", "local change")
	expectFile(t, src, "art/asset.txt", "original\n")
}

// An agent can leave a server running that nothing else ends.
func TestDroppingACopyEndsWhatStillRunsInIt(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("no sh")
	}
	m, root := testManager(t)
	src := filepath.Join(root, "project")
	gittest.Repo(t, src, gittest.Files{"a.txt": "a"})
	tree := prepare(t, m, attach(t, m, src), "")
	read, write, err := os.Pipe() // which the sleep keeps open
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	cmd := exec.Command("sh", "-c", "sleep 60 &")
	cmd.Dir, cmd.Stdout = tree.Path, write
	if err := errors.Join(cmd.Run(), write.Close()); err != nil {
		t.Fatal(err)
	}
	if err := m.Drop(t.Context(), "project-1", tree); err != nil {
		t.Fatal(err)
	}
	dropped := time.Now()
	if _, err := read.Read(make([]byte, 1)); err != io.EOF || time.Since(dropped) > 10*time.Second {
		t.Fatalf("it ended by itself %v later: %v", time.Since(dropped), err)
	}
}

// What needs no saving leaves no archive ref: a combined part's folder, one
// nothing was done in, and one the app set up for itself.
func TestCleanCopiesArchivesNothingThatIsSaved(t *testing.T) {
	t.Parallel()
	m, p := operatorFixture(t)
	finished := prepare(t, m, p, "")
	gittest.Write(t, finished.Path, "part.md", "checked change")
	integrate(t, m, p, capture(t, m, finished, "part.md"))
	if err := m.Finish(finished); err != nil {
		t.Fatal(err)
	}
	prepare(t, m, p, "")
	scratch, err := m.PrepareFolders(t.Context(), []Checkout{{Project: p, Commit: finished.Base}})
	if err != nil {
		t.Fatal(err)
	}
	gittest.Write(t, scratch[0].Path, "output.txt", "output")
	clean(t, m, p)
	expectNoCopies(t, m, p)
	if refs := gittest.Git(t, p.Folder, "for-each-ref", "refs/agentchat/archives/"); refs != "" {
		t.Fatalf("work Git already holds was archived:\n%s", refs)
	}
}

// At the next start, the folders of a project that is gone go too, their
// unsaved work saved first. Those of a repository Git can't reach stay.
func TestCleanLeftoversSavesTheWorkOfAProjectThatIsGone(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	m, p, _ := submoduleProject(t, "art")
	tree := prepare(t, m, p, "", "art")
	gittest.Write(t, tree.Path, "unsaved.txt", "work")
	gittest.Write(t, tree.Path, "art/unsaved.txt", "sketch")
	gittest.Write(t, m.root, "worktree-half/made.txt", "a stopped run's")
	unplugged := p.Folder + "-unplugged"
	if err := os.Rename(p.Folder, unplugged); err != nil {
		t.Fatal(err)
	}
	if err := m.CleanLeftovers(ctx, nil, nil); err == nil {
		t.Fatal("a folder whose repository is gone was called clean")
	}
	expectFile(t, tree.Path, "unsaved.txt", "work")
	if err := os.Rename(unplugged, p.Folder); err != nil {
		t.Fatal(err)
	}
	if err := m.CleanLeftovers(ctx, nil, nil); err != nil {
		t.Fatal(err)
	}
	ref := "refs/agentchat/archives/removed-project/" + filepath.Base(m.set(tree.Path))
	expectIn(t, p.Folder, ref, "unsaved.txt", "work")
	expectIn(t, filepath.Join(p.Folder, "art"), ref, "unsaved.txt", "sketch")
	expectNoCopies(t, m, p)
}

// Two app folders on one repository, such as a preview build beside the
// installed app, keep each other's copies.
func TestTwoAppFoldersKeepEachOthersCopies(t *testing.T) {
	t.Parallel()
	m, p := operatorFixture(t)
	other, err := New(filepath.Join(t.TempDir(), "other-app"))
	if err != nil {
		t.Fatal(err)
	}
	mine, theirs := prepare(t, m, p, ""), prepare(t, other, p, "")
	clean(t, m, p)
	if err := m.CleanLeftovers(t.Context(), nil, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(mine.Path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("this app's copy stayed: %v", err)
	}
	gittest.Write(t, theirs.Path, "part.txt", "checked\n")
	capture(t, other, theirs, "part.txt")
}

// A sweep whose context ends, such as the shutdown pass running out of time
// or the app quitting during the startup pass, stops and deletes nothing:
// the leftover copy and its unsaved work stay for the next start.
func TestCleanLeftoversStopsWhenTheContextEnds(t *testing.T) {
	t.Parallel()
	m, p := operatorFixture(t)
	tree := prepare(t, m, p, "")
	gittest.Write(t, tree.Path, "unsaved.txt", "unsaved work")
	ended, cancel := context.WithCancel(t.Context())
	cancel()
	if err := m.CleanLeftovers(ended, nil, nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("the sweep went on after its context ended: %v", err)
	}
	expectFile(t, tree.Path, "unsaved.txt", "unsaved work")
}

// Packages have paths of up to about 180 characters, and most programs on
// Windows stop at 260.
func TestACacheFolderHasAShortNameOfItsOwn(t *testing.T) {
	m, _ := testManager(t)
	one, err := m.CacheFolder("project-ABCDEFGHIJKLMNOPQRSTUVWXYZ", "")
	other, otherErr := m.CacheFolder("project-ABCDEFGHIJKLMNOPQRSTUVWXYA", "")
	server, serverErr := m.CacheFolder("project-ABCDEFGHIJKLMNOPQRSTUVWXYZ", "npx one")
	if name := filepath.Base(one); err != nil || otherErr != nil || serverErr != nil || one == other || one == server || len(name) > 10+len(Unindexed) {
		t.Errorf("the caches are %s and %s: %v, %v", one, other, err, otherErr)
	}
}

// The Lead's server can run while the project's last copy goes.
func TestAServersCacheStaysWithTheProject(t *testing.T) {
	m, _ := testManager(t)
	own, err := m.CacheFolder("project-one", "")
	server, serverErr := m.CacheFolder("project-one", "npx one")
	if err := errors.Join(err, serverErr); err != nil {
		t.Fatal(err)
	}
	gittest.Write(t, own, "module.zip", "module")
	gittest.Write(t, server, "started", "")
	if err := errors.Join(m.RemoveCache("project-one"), m.CleanLeftovers(t.Context(), []string{"project-one"}, nil)); err != nil {
		t.Fatal(err)
	}
	expectFile(t, server, "started", "")
	if _, err := os.Stat(own); !os.IsNotExist(err) {
		t.Errorf("the project's packages are still there: %v", err)
	}
	if err := m.CleanLeftovers(t.Context(), []string{"project-two"}, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(server); !os.IsNotExist(err) {
		t.Errorf("the removed project's server is still there: %v", err)
	}
}
