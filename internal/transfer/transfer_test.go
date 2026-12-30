package transfer

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TKrisee/slop-machine/internal/gittest"
	"github.com/TKrisee/slop-machine/internal/platform"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

func TestMain(m *testing.M) { gittest.Main(m) }

// large has Git LFS keep the files that end in .bin.
const large = "*.bin filter=lfs diff=lfs merge=lfs -text\n"

// setup is a main computer with a project, and one that helps it.
type setup struct {
	t        *testing.T
	main     *Main
	folders  []workspace.Checkout // game, with the submodule lib, and notes beside it
	client   *Client
	requests atomic.Int64 // that send or fetch a file
}

func start(t *testing.T) *setup {
	t.Helper()
	if _, err := exec.LookPath("git-lfs"); err != nil {
		t.Skip("git-lfs is not installed")
	}
	root := t.TempDir()
	manager := func(name string) *workspace.Manager {
		m, err := workspace.New(filepath.Join(root, name, "worktrees"))
		if err != nil {
			t.Fatal(err)
		}
		return m
	}
	s := &setup{t: t, main: &Main{Root: filepath.Join(root, "main", "transfer"), Workspaces: manager("main"), Limit: 1 << 20},
		client: &Client{Root: filepath.Join(root, "helper", "repos"), Workspaces: manager("helper")}}
	game, notes := filepath.Join(root, "work", "game"), filepath.Join(root, "work", "notes")
	gittest.SubmoduleParent(t, game, "lib")
	gittest.Commit(t, game, gittest.Files{"old.txt": "history\n"})
	gittest.Commit(t, game, gittest.Files{".gitattributes": large, "map.bin": "large map", "a.txt": "one\n", "crlf.txt": "one\r\ntwo\r\n"})
	gittest.Repo(t, notes, gittest.Files{"notes.txt": "first\n"})
	for _, folder := range []string{game, notes} {
		p, err := s.main.Workspaces.Attach(t.Context(), folder, "project-1")
		if err != nil {
			t.Fatal(err)
		}
		s.folders = append(s.folders, workspace.Checkout{Project: p, Commit: p.InitialTip})
	}
	s.folders[0].Submodules = []string{"lib"}
	return s
}

// work is the folders as a part's tree, which has them all.
func (s *setup) work(writable ...string) (tree workspace.Worktree) {
	for i, folder := range s.folders {
		one := workspace.Worktree{Project: folder.Project, Base: folder.Commit}
		for _, path := range folder.Submodules {
			one.Submodules = append(one.Submodules, workspace.SubmoduleCheckout{Path: path})
		}
		if i == 0 {
			tree = one.Allow(writable)
		} else {
			tree.Siblings = append(tree.Siblings, one)
		}
	}
	return tree
}

// open starts an attempt that a server serves.
func (s *setup) open(attempt, begun string, writable ...string) (*Attempt, Assignment, Peer) {
	s.t.Helper()
	a, err := s.main.Open(s.t.Context(), "project-1", attempt, s.work(writable...), begun)
	if err != nil {
		s.t.Fatal(err)
	}
	server := httptest.NewServer(http.StripPrefix("/attempt", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut || r.Method == http.MethodGet && (strings.Contains(r.URL.Path, "/lfs/") || strings.Contains(r.URL.Path, "/received/")) {
			s.requests.Add(1)
		}
		a.ServeHTTP(w, r)
	})))
	s.t.Cleanup(server.Close)
	return a, a.Assignment, Peer{URL: server.URL + "/attempt", Transport: http.DefaultTransport}
}

// relay is the client's to a main computer, for the tests' own Git.
func (s *setup) relay(main Peer) relay {
	s.t.Helper()
	relay, err := startRelay(main)
	if err != nil {
		s.t.Fatal(err)
	}
	s.t.Cleanup(relay.stop)
	return relay
}

func (r relay) git(t *testing.T, folder string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", append([]string{"-c", "core.hooksPath=" + platform.NoHooks}, args...)...)
	cmd.Dir, cmd.Env = folder, append(os.Environ(), r.env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v: %s", args[0], err, out)
	}
	return strings.TrimSpace(string(out))
}

func (s *setup) prepare(main Peer, a Assignment) workspace.Worktree {
	s.t.Helper()
	tree, err := s.client.Prepare(s.t.Context(), main, a)
	if err != nil {
		s.t.Fatal(err)
	}
	return tree
}

// commit changes files in a worker's folder and commits them.
func (s *setup) commit(tree workspace.Worktree, files gittest.Files) string {
	s.t.Helper()
	return s.commitWith(s.client.Workspaces, tree, files)
}

func (s *setup) commitWith(m *workspace.Manager, tree workspace.Worktree, files gittest.Files) string {
	s.t.Helper()
	for name, body := range files {
		gittest.Write(s.t, tree.Path, name, body)
	}
	commit, err := m.Commit(s.t.Context(), tree, "The part")
	if err != nil {
		s.t.Fatal(err)
	}
	return commit
}

// combine puts a part's work on the project's tip, which moves to it.
func (s *setup) combine(tree workspace.Worktree, commit string) string {
	s.t.Helper()
	p, m := tree.Project, s.main.Workspaces
	tip, err := m.InternalTip(s.t.Context(), p)
	if err != nil {
		s.t.Fatal(err)
	}
	done, err := m.Combine(s.t.Context(), p, tip, tree.Base, commit, "The part")
	if err != nil {
		s.t.Fatal(err)
	}
	if err := m.Advance(s.t.Context(), p, tip, done.Commit); err != nil {
		s.t.Fatal(err)
	}
	return done.Commit
}

// here makes a part's commit on the main computer.
func (s *setup) here(i int, files gittest.Files) string {
	s.t.Helper()
	m, p := s.main.Workspaces, s.folders[i].Project
	tip, err := m.InternalTip(s.t.Context(), p)
	if err != nil {
		s.t.Fatal(err)
	}
	trees, err := m.PrepareFolders(s.t.Context(), []workspace.Checkout{{Project: p, Commit: tip}})
	if err != nil {
		s.t.Fatal(err)
	}
	return s.combine(trees[0], s.commitWith(m, trees[0], files))
}

func read(t *testing.T, path ...string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(path...))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// A part's work on another computer ends up in the project as if it had been
// done here, although the project moved on meanwhile.
func TestWorkComesBackFromAnotherComputer(t *testing.T) {
	t.Parallel()
	s := start(t)
	attempt, a, main := s.open("attempt-1", "", "lib")
	tree := s.prepare(main, a)
	if read(t, tree.Path, "map.bin") != "large map" || read(t, tree.Path, "lib", "asset.txt") != "original\n" || read(t, tree.Path, "crlf.txt") != "one\r\ntwo\r\n" ||
		read(t, tree.Path, "..", "notes", "notes.txt") != "first\n" {
		t.Fatal("the folder isn't as on the main computer")
	}
	s.commit(tree, gittest.Files{"a.txt": "one\ntwo\n", "windows.txt": "one\r\ntwo\r\n"})

	// The others finish something in both folders, and the worker wants it.
	tips := []string{s.here(0, gittest.Files{"b.txt": "theirs\n", "other.bin": "their large file"}), s.here(1, gittest.Files{"notes.txt": "second\n"})}
	if err := attempt.Update(t.Context(), tips); err != nil {
		t.Fatal(err)
	}
	a = attempt.Assignment
	if _, err := s.client.Fetch(t.Context(), main, a); err != nil {
		t.Fatal(err)
	}
	tree, files, err := s.client.Workspaces.Update(t.Context(), tree, "The part")
	if err != nil || !slices.Contains(files, "b.txt") || read(t, tree.Path, "other.bin") != "their large file" || read(t, tree.Path, "..", "notes", "notes.txt") != "second\n" {
		t.Fatalf("updated files %q: %v", files, err)
	}

	commit := s.commit(tree, gittest.Files{"new.bin": "my large file", "lib/asset.txt": "changed\n", "lib/.gitattributes": large, "lib/tile.bin": "a large tile",
		"Finished/game/play": "a program", "Finished/read me.txt": "hello"})
	if err := os.Chmod(filepath.Join(tree.Path, "Finished", "game", "play"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := s.client.Send(t.Context(), main, a, tree, commit); err != nil {
		t.Fatal(err)
	}
	if err := s.client.SendFinished(t.Context(), main, tree); err != nil {
		t.Fatal(err)
	}
	s.here(0, gittest.Files{"c.txt": "later\n"}) // the tip moves on once more

	if last := attempt.Last(t.Context()); last != commit {
		t.Fatalf("the last commit is %q, not %q", last, commit)
	}
	taken, err := attempt.Take(t.Context(), commit)
	if err != nil || taken.Base != tips[0] {
		t.Fatalf("taken on %q, not %q: %v", taken.Base, tips[0], err)
	}
	handed, err := s.main.Workspaces.HandOver(t.Context(), taken, "Game")
	if err != nil || read(t, handed.Folder, "game", "play") != "a program" || read(t, handed.Folder, "read me.txt") != "hello" {
		t.Fatalf("handed over %+v: %v", handed, err)
	}
	s.combine(taken, commit)
	if err := attempt.Close(t.Context(), true); err != nil {
		t.Fatal(err)
	}
	done, err := s.main.Workspaces.PrepareWork(t.Context(), []workspace.Checkout{{Project: s.folders[0].Project, Commit: s.tip(), Submodules: []string{"lib"}}})
	if err != nil {
		t.Fatal(err)
	}
	want := gittest.Files{"a.txt": "one\ntwo\n", "windows.txt": "one\ntwo\n", "crlf.txt": "one\r\ntwo\r\n", "b.txt": "theirs\n", "c.txt": "later\n",
		"new.bin": "my large file", "lib/asset.txt": "changed\n", "lib/tile.bin": "a large tile"}
	for name, want := range want {
		if got := read(t, done.Path, name); got != want {
			t.Errorf("%s in the project is %q, not %q", name, got, want)
		}
	}
	if refs := gittest.Git(t, s.folders[0].Project.Folder, "for-each-ref", "--format=%(refname)", "refs/agentchat/archives"); refs != "" {
		t.Errorf("kept after it was combined: %s", refs)
	}
	if err := s.client.Workspaces.Finish(tree); err != nil {
		t.Fatal(err)
	}
	if err := s.client.Workspaces.Drop(t.Context(), a.Project, append([]workspace.Worktree{tree}, tree.Siblings...)...); err != nil {
		t.Fatal(err)
	}
	if err := s.client.Forget(t.Context(), a); err != nil {
		t.Fatal(err)
	}
	var kept []string
	store := filepath.Join(tree.Project.Folder, ".git", "lfs", "objects")
	if err := filepath.WalkDir(store, func(path string, entry os.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			kept = append(kept, read(t, path))
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if slices.Sort(kept); !slices.Equal(kept, []string{"large map", "their large file"}) {
		t.Errorf("large files kept for the next part: %q", kept)
	}
	if err := s.client.Remove(t.Context(), a.Project); err != nil || exists(tree.Project.Folder) {
		t.Errorf("the project's repositories are still there: %v", err)
	}
}

func (s *setup) tip() string {
	s.t.Helper()
	tip, err := s.main.Workspaces.InternalTip(s.t.Context(), s.folders[0].Project)
	if err != nil {
		s.t.Fatal(err)
	}
	return tip
}

// When a computer drops out, another one goes on from the last commit it sent,
// and the result has the work of both.
func TestAnotherComputerTakesThePartOver(t *testing.T) {
	t.Parallel()
	s := start(t)
	first, a, main := s.open("attempt-1", "", "lib")
	tree := s.prepare(main, a)
	s.commit(tree, gittest.Files{"a.txt": "first\n"})
	commit := s.commit(tree, gittest.Files{"one.txt": "one\n", "one.bin": "one large", "lib/asset.txt": "first\n", "lib/.gitattributes": large, "lib/tile.bin": "a large tile"})
	if err := s.client.Send(t.Context(), main, a, tree, commit); err != nil {
		t.Fatal(err)
	}
	// It goes on, and is gone when it has sent only the submodule's next commit.
	lost := main
	lost.Transport = gone{main.Transport}
	if err := s.client.Send(t.Context(), lost, a, tree, s.commit(tree, gittest.Files{"lib/asset.txt": "lost\n"})); err == nil {
		t.Fatal("sent over a broken connection")
	}
	if _, err := first.Take(t.Context(), first.Last(t.Context())); err != nil {
		t.Fatal(err)
	}
	if err := first.Close(t.Context(), false); err != nil {
		t.Fatal(err)
	}

	second, b, main := s.open("attempt-2", commit, "lib")
	s.client = &Client{Root: filepath.Join(t.TempDir(), "repos"), Workspaces: s.client.Workspaces}
	tree = s.prepare(main, b)
	if tree.Base != s.folders[0].Commit || read(t, tree.Path, "one.bin") != "one large" || read(t, tree.Path, "lib", "asset.txt") != "first\n" ||
		read(t, tree.Path, "lib", "tile.bin") != "a large tile" {
		t.Fatalf("taken over on %s", tree.Base)
	}
	commit = s.commit(tree, gittest.Files{"two.txt": "two\n", "lib/more.txt": "second\n"})
	if err := s.client.Send(t.Context(), main, b, tree, commit); err != nil {
		t.Fatal(err)
	}
	taken, err := second.Take(t.Context(), commit)
	if err != nil {
		t.Fatal(err)
	}
	tip := s.combine(taken, commit)
	if err := second.Update(t.Context(), []string{tip}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.client.Prepare(t.Context(), main, second.Assignment); err == nil {
		t.Error("prepared with work on another base, which undoes what was combined since")
	}
	if got := gittest.Git(t, s.folders[0].Project.Folder, "diff", "--name-only", s.folders[0].Commit, tip); got != "a.txt\nlib\none.bin\none.txt\ntwo.txt" {
		t.Fatalf("combined: %s", got)
	}
}

// gone is a connection that ends when the project's own commit is sent.
type gone struct{ http.RoundTripper }

func (g gone) RoundTrip(r *http.Request) (*http.Response, error) {
	if strings.HasSuffix(r.URL.Path, "/git/0/git-receive-pack") {
		return nil, io.ErrUnexpectedEOF
	}
	return g.RoundTripper.RoundTrip(r)
}

// A part that doesn't get a submodule goes on when others change that.
func TestASubmoduleThePartDoesNotGetMovesOn(t *testing.T) {
	t.Parallel()
	s := start(t)
	theirs, err := s.main.Workspaces.PrepareWork(t.Context(), s.folders[:1])
	if err != nil {
		t.Fatal(err)
	}
	s.folders[0].Submodules = nil
	attempt, a, main := s.open("attempt-1", "")
	tree := s.prepare(main, a)
	// Its check may read Git's data, for which each has to be a folder.
	for _, folder := range tree.GitData() {
		if !filepath.IsAbs(folder) {
			t.Errorf("Git's data in %q", folder)
		}
	}
	s.commit(tree, gittest.Files{"a.txt": "mine\n"})
	tip := s.combine(theirs, s.commitWith(s.main.Workspaces, theirs, gittest.Files{"lib/asset.txt": "theirs\n"}))
	if err := attempt.Update(t.Context(), []string{tip}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.client.Fetch(t.Context(), main, attempt.Assignment); err != nil {
		t.Fatal(err)
	}
	tree, files, err := s.client.Workspaces.Update(t.Context(), tree, "The part")
	if err != nil || !slices.Equal(files, []string{"lib"}) {
		t.Fatalf("updated files %q: %v", files, err)
	}
	commit := s.commit(tree, gittest.Files{"b.txt": "mine\n"})
	if err := s.client.Send(t.Context(), main, a, tree, commit); err != nil {
		t.Fatal(err)
	}
	taken, err := attempt.Take(t.Context(), commit)
	if err != nil {
		t.Fatal(err)
	}
	if got := gittest.Git(t, s.folders[0].Project.Folder, "diff", "--name-only", tip, s.combine(taken, commit)); got != "a.txt\nb.txt" {
		t.Fatalf("combined: %s", got)
	}
}

// A part that changes nothing has no commit of its own.
func TestAPartWithoutAChange(t *testing.T) {
	t.Parallel()
	s := start(t)
	attempt, a, main := s.open("attempt-1", "")
	tree := s.prepare(main, a)
	// Nor is a change kept that it has undone since.
	for _, commit := range []string{s.commit(tree, gittest.Files{"new.txt": "new"}), tree.Base} {
		if err := s.client.Send(t.Context(), main, a, tree, commit); err != nil {
			t.Fatal(err)
		}
		if taken, err := attempt.Take(t.Context(), commit); err != nil || taken.Base != tree.Base {
			t.Fatalf("taken on %q: %v", taken.Base, err)
		}
	}
	if kept := gittest.Git(t, s.folders[0].Project.Folder, "for-each-ref", "refs/agentchat"); kept != "" {
		t.Errorf("still kept: %s", kept)
	}
}

// The other computer gets and changes nothing but its part.
func TestWhatAPartMayNotDoIsRefused(t *testing.T) {
	t.Parallel()
	s := start(t)
	attempt, a, main := s.open("attempt-1", "") // lib is read-only
	tree := s.prepare(main, a)
	repo := tree.Project.Folder
	relay := s.relay(main)
	refused := func(what string, folder string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir, cmd.Env = folder, append(os.Environ(), relay.env...)
		if out, err := cmd.CombinedOutput(); err == nil {
			t.Errorf("%s was allowed: %s", what, out)
		}
	}
	good := s.commit(tree, gittest.Files{"a.txt": "mine\n"})
	before := gittest.Git(t, s.folders[0].Project.Folder, "rev-parse", s.folders[0].Commit+"~1")
	for _, version := range []string{"0", "2"} {
		refused("a commit from before", repo, "-c", "protocol.version="+version, "fetch", relay.address+"/git/0", before)
	}
	refused("the history", repo, "fetch", "--shallow-since=2000-01-01", relay.address+"/git/0", "refs/given/"+tree.Base)
	refused("another branch", repo, "push", relay.address+"/git/0", good+":refs/heads/main")
	refused("a commit given", repo, "push", "--force", relay.address+"/git/0", good+":refs/given/"+tree.Base)
	refused("a folder beside it", tree.Siblings[0].Project.Folder, "push", relay.address+"/git/1", tree.Siblings[0].Base+":"+workRef)
	refused("a read-only submodule", tree.Project.Submodules[0].Repository.Folder, "push", relay.address+"/git/0.0", tree.Submodules[0].Tree.Base+":"+workRef)
	refused("a repository of nobody", repo, "fetch", relay.address+"/git/7", "refs/given/"+tree.Base)
	if relay.git(t, repo, "ls-remote", relay.address+"/git/0") != tree.Base+"\trefs/given/"+tree.Base {
		t.Error("it hears of other commits than those given")
	}

	// What only a changed app could send is refused when it is taken over.
	raw := func(files gittest.Files, parents ...string) string { return rawCommit(t, tree, files, parents...) }
	lib := gittest.Commit(t, tree.Project.Submodules[0].Repository.Folder, gittest.Files{"asset.txt": "mine\n"})
	for what, commit := range map[string]string{
		"where large files go":    raw(gittest.Files{".lfsconfig": "[lfs]\n\turl = https://example.invalid\n"}, tree.Base),
		"a private key":           raw(gittest.Files{"key.txt": "-----BEGIN RSA PRIVATE KEY-----\nabc\n"}, tree.Base),
		"a submodule it may read": raw(gittest.Files{"lib": lib}, tree.Base),
		"a merge":                 raw(gittest.Files{"a.txt": "x\n"}, tree.Base, good),
		"work on nothing":         raw(gittest.Files{"a.txt": "x\n"}),
	} {
		relay.git(t, repo, "push", "--quiet", "--force", relay.address+"/git/0", commit+":"+workRef)
		if _, err := attempt.Take(t.Context(), commit); err == nil {
			t.Errorf("%s was taken over", what)
		}
	}
	if refs := gittest.Git(t, s.folders[0].Project.Folder, "for-each-ref", "--format=%(refname)", "refs/agentchat"); refs != "" {
		t.Errorf("the project has it: %s", refs)
	}
	if _, err := attempt.Take(t.Context(), good); err == nil {
		t.Error("a commit that isn't the last was taken over")
	}
}

// rawCommit makes a commit with files on the work's base past the app, as a
// changed one could. lib is a commit of the submodule.
func rawCommit(t *testing.T, tree workspace.Worktree, files gittest.Files, parents ...string) string {
	t.Helper()
	gittest.Git(t, tree.Path, "read-tree", "--reset", "-u", tree.Base)
	for name, body := range files {
		if name == "lib" {
			gittest.Git(t, tree.Path, "update-index", "--cacheinfo", "160000,"+body+",lib")
			continue
		}
		gittest.Write(t, tree.Path, name, body)
		gittest.Git(t, tree.Path, "add", "--force", name)
	}
	args := []string{"commit-tree", gittest.Git(t, tree.Path, "write-tree"), "-m", "x"}
	for _, parent := range parents {
		args = append(args, "-p", parent)
	}
	return gittest.Git(t, tree.Path, args...)
}

// makeTree makes a Git tree of these entries, written as git ls-tree does.
func makeTree(t *testing.T, folder, entries string) string {
	t.Helper()
	cmd := exec.Command("git", "mktree")
	cmd.Dir, cmd.Stdin = folder, strings.NewReader(entries)
	out, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(out))
}

// A few folders in each other, each there twice, are millions of files. And no
// submodule gets one of its own, which the app couldn't work with later.
func TestATreeTheAppCannotWorkWithIsRefused(t *testing.T) {
	t.Parallel()
	s := start(t)
	attempt, a, main := s.open("attempt-1", "", "lib")
	tree := s.prepare(main, a)
	folder := makeTree(t, tree.Path, "100644 blob "+gittest.Git(t, tree.Path, "rev-parse", tree.Base+":a.txt")+"\tf\n")
	for range 23 {
		folder = makeTree(t, tree.Path, "040000 tree "+folder+"\ta\n040000 tree "+folder+"\tb\n")
	}
	deep := makeTree(t, tree.Path, gittest.Git(t, tree.Path, "ls-tree", tree.Base)+"\n040000 tree "+folder+"\tdeep\n")

	lib := tree.Project.Submodules[0].Repository.Folder
	gittest.Git(t, lib, "read-tree", "HEAD")
	gittest.Git(t, lib, "update-index", "--add", "--cacheinfo", "160000,"+tree.Base+",nested")
	gittest.Git(t, lib, "commit", "--quiet", "-m", "x")
	for what, commit := range map[string]string{
		"millions of files":            gittest.Git(t, tree.Path, "commit-tree", deep, "-m", "x", "-p", tree.Base),
		"a submodule in the submodule": rawCommit(t, tree, gittest.Files{"lib": gittest.Git(t, lib, "rev-parse", "HEAD")}, tree.Base),
	} {
		relay := s.relay(main)
		if what != "millions of files" {
			relay.git(t, lib, "push", "--quiet", "--force", relay.address+"/git/0.0", "HEAD:"+workRef)
		}
		relay.git(t, tree.Project.Folder, "push", "--quiet", "--force", relay.address+"/git/0", commit+":"+workRef)
		if _, err := attempt.Take(t.Context(), commit); err == nil {
			t.Errorf("%s was taken over", what)
		}
	}
}

// packets are Git's packet lines, one that only separates for "".
func packets(lines ...string) string {
	var all strings.Builder
	for _, line := range lines {
		if line == "" {
			all.WriteString("0000")
			continue
		}
		fmt.Fprintf(&all, "%04x%s\n", len(line)+5, line)
	}
	return all.String()
}

// Only the commits given go out, although Git finds all of the owner's files.
func TestNothingElseOfTheProjectGoesOut(t *testing.T) {
	t.Parallel()
	s := start(t)
	_, a, main := s.open("attempt-1", "")
	game := s.folders[0].Project.Folder
	old := s.folders[0].Commit + "~1"
	for what, object := range map[string]string{"a file": old + ":old.txt", "a folder": old + "^{tree}", "a commit": old} {
		for _, spell := range []func(string) string{strings.ToLower, strings.ToUpper} {
			hash := spell(gittest.Git(t, game, "rev-parse", object))
			if answer, err := main.do(t.Context(), http.MethodPost, "/git/0/git-upload-pack", strings.NewReader(packets("want "+hash, "", "done"))); err == nil {
				pack, _ := io.ReadAll(answer.Body)
				answer.Body.Close()
				if bytes.Contains(pack, []byte("PACK")) {
					t.Errorf("%s from before went out", what)
				}
			}
		}
	}
	// Work begun on an older commit has what came after that in its history.
	begun := gittest.Git(t, game, "commit-tree", old+"^{tree}", "-m", "x", "-p", old)
	beside := gittest.Git(t, game, "commit-tree", a.Folders[0].Commit+"^{tree}", "-m", "x", "-p", a.Folders[0].Commit, "-p", old)
	lib := s.folders[0].Project.Submodules[0].Repository.Folder
	older := gittest.Commit(t, lib, gittest.Files{"asset.txt": "other\n"})
	gittest.Git(t, game, "read-tree", s.folders[0].Commit)
	gittest.Git(t, game, "update-index", "--cacheinfo", "160000,"+gittest.Git(t, lib, "commit-tree", older+"^{tree}", "-m", "x")+",lib")
	inside := gittest.Git(t, game, "commit-tree", gittest.Git(t, game, "write-tree"), "-m", "x", "-p", s.folders[0].Commit)
	for what, commit := range map[string]string{"an older commit": begun, "an older commit too": beside, "another commit of a submodule": inside} {
		if _, err := s.main.Open(t.Context(), "project-1", "attempt-2", s.work("lib"), commit); err == nil {
			t.Errorf("work begun on %s was given", what)
		}
	}
}

// What comes before the files in a push counts too, and as it is unpacked.
func TestAPushStaysWithinTheLimit(t *testing.T) {
	t.Parallel()
	s := start(t)
	_, _, main := s.open("attempt-1", "")
	zero := strings.Repeat("0", 40)
	var commands []string
	for i := range 40_000 {
		commands = append(commands, fmt.Sprintf("%s %040x refs/heads/%d", zero, i+1, i))
	}
	push := packets(append(commands, "")...)
	var packed bytes.Buffer
	zip := gzip.NewWriter(&packed)
	_, _ = io.WriteString(zip, push)
	zip.Close()
	for encoding, body := range map[string]io.Reader{"": strings.NewReader(push), "gzip": &packed} {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, main.URL+"/git/0/git-receive-pack", body)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Encoding", encoding)
		if answer, err := main.Transport.RoundTrip(request); err == nil {
			if answer.Body.Close(); answer.StatusCode == http.StatusOK {
				t.Errorf("%d bytes were taken (%q)", len(push), encoding)
			}
		}
	}
}

// The helper speaks to its main computer only, also when that sends it on.
func TestTheHelperGoesNowhereElse(t *testing.T) {
	t.Parallel()
	s := start(t)
	_, a, main := s.open("attempt-1", "")
	tree := s.prepare(main, a)
	commit := s.commit(tree, gittest.Files{"new.bin": "my large file", "Finished/a.txt": "a"})
	var reached atomic.Int64
	elsewhere := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { reached.Add(1) }))
	defer elsewhere.Close()
	hacked := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodHead {
			http.NotFound(w, r)
			return
		}
		http.Redirect(w, r, elsewhere.URL+r.URL.RequestURI(), http.StatusTemporaryRedirect)
	}))
	defer hacked.Close()
	main.URL = hacked.URL
	fresh := &Client{Root: t.TempDir(), Workspaces: s.client.Workspaces}
	if _, err := fresh.Fetch(t.Context(), main, a); err == nil {
		t.Error("fetched from elsewhere")
	}
	if err := s.client.Send(t.Context(), main, a, tree, commit); err == nil {
		t.Error("sent elsewhere")
	}
	if err := s.client.SendFinished(t.Context(), main, tree); err == nil {
		t.Error("sent the finished files elsewhere")
	}
	relay := s.relay(main)
	cmd := exec.Command("git", "push", relay.address+"/git/0", commit+":"+workRef)
	cmd.Dir, cmd.Env = tree.Project.Folder, append(os.Environ(), relay.env...)
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Errorf("pushed elsewhere: %s", out)
	}
	if n := reached.Load(); n != 0 {
		t.Errorf("%d requests went to another server", n)
	}
}

// The main computer's answer can begin before the relay's connection to it has
// seen the end of Git's request. An error there would close that connection.
func TestARequestEndsWellAfterItsAnswerHasBegun(t *testing.T) {
	t.Parallel()
	end := lateEnd{begun: make(chan struct{}), seen: make(chan error, 1)}
	over := make(chan struct{})
	main := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.Copy(io.Discard, r.Body)
		_, _ = io.WriteString(flushing{w}, "one")
		<-over
	}))
	defer main.Close()
	defer close(over)
	relay := (&setup{t: t}).relay(Peer{URL: main.URL, Transport: end})
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, relay.address, strings.NewReader("1"))
	if err != nil {
		t.Fatal(err)
	}
	name, secret, _ := strings.Cut(strings.TrimPrefix(relay.env[2], "GIT_CONFIG_VALUE_0="), ": ")
	request.Header.Set(name, secret)
	answer, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatal(err)
	}
	defer answer.Body.Close()
	close(end.begun)
	if err := <-end.seen; err != io.EOF {
		t.Errorf("the request ended with %v", err)
	}
}

// lateEnd sends a request of one byte, and looks for its end only once the
// answer has begun.
type lateEnd struct {
	begun chan struct{}
	seen  chan error
}

func (l lateEnd) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Body = &lateBody{ReadCloser: r.Body, lateEnd: l}
	return http.DefaultTransport.RoundTrip(r)
}

type lateBody struct {
	io.ReadCloser
	lateEnd
	sent bool
}

func (b *lateBody) Read(p []byte) (int, error) {
	if !b.sent {
		b.sent = true
		return b.ReadCloser.Read(p)
	}
	<-b.begun
	n, err := b.ReadCloser.Read(p)
	b.seen <- err
	return n, err
}

// Another program here finds the relay's address in Git's arguments. That
// isn't enough to use it.
func TestTheRelayIsForGitOnly(t *testing.T) {
	t.Parallel()
	s := start(t)
	_, _, main := s.open("attempt-1", "")
	answer, err := http.Get(s.relay(main).address + "/git/0/info/refs?service=git-upload-pack")
	if err != nil {
		t.Fatal(err)
	}
	if answer.Body.Close(); answer.StatusCode == http.StatusOK {
		t.Error("another program can use the relay")
	}
}

// What Take returned stays as it is, whatever is sent then.
func TestTakenFilesStayAsTheyAre(t *testing.T) {
	t.Parallel()
	s := start(t)
	attempt, a, main := s.open("attempt-1", "")
	tree := s.prepare(main, a)
	give := func(body string) {
		t.Helper()
		gittest.Write(t, tree.Path, "Finished/a.txt", body)
		if err := errors.Join(s.client.Send(t.Context(), main, a, tree, tree.Base), s.client.SendFinished(t.Context(), main, tree)); err != nil {
			t.Fatal(err)
		}
	}
	take := func(attempt *Attempt) string {
		t.Helper()
		taken, err := attempt.Take(t.Context(), tree.Base)
		if err != nil {
			t.Fatal(err)
		}
		return taken.Path
	}
	give("looked at")
	first := take(attempt)
	give("swapped")
	if got := read(t, first, "Finished", "a.txt"); got != "looked at" {
		t.Errorf("the taken file is %q", got)
	}
	again, _, _ := s.open("attempt-1", "")
	for range 2 {
		if got := read(t, take(again), "Finished", "a.txt"); got != "swapped" {
			t.Errorf("after a restart the file is %q", got)
		}
	}
}

// A file is sent once, but the project folder gets it under each name.
func TestAFileCountsForEachOfItsNames(t *testing.T) {
	t.Parallel()
	s := start(t)
	_, a, main := s.open("attempt-1", "")
	tree := s.prepare(main, a)
	most := strings.Repeat("a", int(s.main.Limit)*2/3)
	gittest.Write(t, tree.Path, "Finished/a.txt", most)
	if err := s.client.SendFinished(t.Context(), main, tree); err != nil {
		t.Fatal(err)
	}
	gittest.Write(t, tree.Path, "Finished/b.txt", most)
	if err := s.client.SendFinished(t.Context(), main, tree); err == nil {
		t.Fatal("more was taken than one part may make")
	}
}

// Close doesn't wait for an upload that stands still.
func TestCloseEndsWhatIsBeingReceived(t *testing.T) {
	t.Parallel()
	for _, upload := range []struct{ method, path, begins string }{
		{http.MethodPut, "/sent/" + strings.Repeat("0", 64), "half"},
		{http.MethodPost, "/git/0/git-receive-pack", packets(strings.Repeat("0", 40)+" "+strings.Repeat("1", 40)+" "+workRef, "") + "PACK"},
		{http.MethodPut, "/finished", "["},
	} {
		t.Run(upload.path, func(t *testing.T) {
			t.Parallel()
			s := start(t)
			attempt, _, main := s.open("attempt-1", "")
			body, rest := io.Pipe()
			defer rest.Close()
			ended := make(chan struct{})
			go func() {
				defer close(ended)
				_, _ = main.do(t.Context(), upload.method, upload.path, body)
			}()
			if _, err := io.WriteString(rest, upload.begins); err != nil {
				t.Fatal(err)
			}
			for len(attempt.receiving) == 0 {
				time.Sleep(time.Millisecond)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
			defer cancel()
			if err := attempt.Close(ctx, false); err != nil || exists(attempt.dir) {
				t.Fatalf("still there: %v", err)
			}
			rest.Close() // Go's client waits for the rest, also after the connection has gone
			<-ended
		})
	}
}

// Finished files go nowhere but into the attempt's own folder.
func TestFinishedFilesStayInTheirFolder(t *testing.T) {
	t.Parallel()
	s := start(t)
	attempt, _, main := s.open("attempt-1", "")
	const hash = "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824" // hello
	hello := func() (io.ReadCloser, error) { return io.NopCloser(strings.NewReader("hello")), nil }
	if err := main.send(t.Context(), "/sent/", hash, hello); err != nil {
		t.Fatal(err)
	}
	list := func(files ...File) error {
		body, _ := json.Marshal(files)
		answer, err := main.do(t.Context(), http.MethodPut, "/finished", bytes.NewReader(body))
		if err == nil {
			answer.Body.Close()
		}
		return err
	}
	for _, files := range [][]File{
		{{Name: "../out.txt", Hash: hash}}, {{Name: "/out.txt", Hash: hash}}, {{Name: "", Hash: hash}}, {{Name: "a/../../out.txt", Hash: hash}}, {{Name: "a/.GIT/config", Hash: hash}},
		{{Name: "out", Link: "../../sent"}}, {{Name: "out", Link: "/tmp"}}, {{Name: "out", Link: "."}, {Name: "out/x", Hash: hash}},
		{{Name: "d/up", Link: ".."}, {Name: "d/up/x/y", Link: "../../../etc"}}, {{Name: "here", Link: "."}, {Name: "out", Link: "here/.."}},
		{{Name: "a.txt", Hash: "../../../0/in/.git/config"}}, {{Name: "a.txt", Hash: strings.Repeat("0", 64)}},
	} {
		if err := list(files...); err == nil {
			t.Errorf("%+v was allowed", files)
		}
	}
	many := make([]File, 200_001)
	for i := range many {
		many[i] = File{Name: fmt.Sprint(i), Hash: hash}
	}
	for what, files := range map[string][]File{
		"too many files":           many,
		"folders without end":      {{Name: strings.Repeat("a/", 100) + "a", Hash: hash}},
		"a repository":             {{Name: "x/HEAD", Hash: hash}, {Name: "x/objects/1", Hash: hash}, {Name: "x/refs/1", Hash: hash}, {Name: "x/config", Hash: hash}},
		"a repository in capitals": {{Name: "X/refs/1", Hash: hash}, {Name: "X/Objects", Link: "refs"}, {Name: "X/head", Hash: hash}},
		"a repository elsewhere":   {{Name: "x/HEAD", Hash: hash}, {Name: "x/commondir", Hash: hash}},
	} {
		if err := list(files...); err == nil {
			t.Errorf("%s was allowed", what)
		}
	}
	if err := list(File{Name: "a/b.txt", Hash: hash}, File{Name: "a/current", Link: "b.txt"}); err != nil {
		t.Fatal(err)
	}
	if err := main.send(t.Context(), "/sent/", strings.Repeat("1", 64), hello); err == nil {
		t.Error("a file with another content was allowed")
	}
	s.main.Limit = 1
	if err := main.send(t.Context(), "/sent/", strings.Repeat("2", 64), hello); err == nil {
		t.Error("more than the limit was allowed")
	}
	if got := read(t, attempt.dir, "files", "Finished", "a", "current"); got != "hello" {
		t.Errorf("the finished file is %q", got)
	}
}

// cut is a connection that breaks in the middle of the file number at.
type cut struct {
	http.RoundTripper
	at, files int
}

func (c *cut) RoundTrip(r *http.Request) (*http.Response, error) {
	answer, err := c.RoundTripper.RoundTrip(r)
	if err != nil || !strings.Contains(r.URL.Path, "/lfs/") && !strings.Contains(r.URL.Path, "/received/") {
		return answer, err
	}
	if c.files++; c.files == c.at {
		answer.Body = struct {
			io.Reader
			io.Closer
		}{io.MultiReader(io.LimitReader(answer.Body, 3), broken{}), answer.Body}
	}
	return answer, nil
}

type broken struct{}

func (broken) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

// After a break only what hasn't arrived is sent again, and half a file is
// never taken for a whole one.
func TestABrokenTransferGoesOn(t *testing.T) {
	t.Parallel()
	s := start(t)
	s.folders[0].Commit = s.here(0, gittest.Files{"1.bin": "one large", "2.bin": "two large"})
	_, a, main := s.open("attempt-1", "")
	broken := main
	broken.Transport = &cut{RoundTripper: main.Transport, at: 2}
	if _, err := s.client.Prepare(t.Context(), broken, a); err == nil {
		t.Fatal("prepared without all files")
	}
	if n := s.requests.Swap(0); n != 2 {
		t.Fatalf("%d files before the break", n)
	}
	tree := s.prepare(main, a)
	if n := s.requests.Swap(0); n != 2 {
		t.Fatalf("%d of 3 files fetched after the break, not the 2 that were missing", n)
	}
	commit := s.commit(tree, gittest.Files{"mine.bin": "mine", "Finished/a.txt": "a", "Finished/b.txt": "b"})
	for range 2 {
		if err := s.client.Send(t.Context(), main, a, tree, commit); err != nil {
			t.Fatal(err)
		}
		if err := s.client.SendFinished(t.Context(), main, tree); err != nil {
			t.Fatal(err)
		}
	}
	if n := s.requests.Load(); n != 3+2 {
		t.Fatalf("%d requests for 3 files and 2 lists", n)
	}
}

// What the parts that one builds on finished for the customer is beside its
// work on the other computer, as it was made last. Only what isn't there yet
// goes over, also after a break, and nothing of it comes back.
func TestTheFilesOfOtherPartsGoAlong(t *testing.T) {
	t.Parallel()
	s := start(t)
	given := t.TempDir()
	for name, text := range map[string]string{"1/Tower.app/run": "tower", "1/Tower.app/data/a.dat": "one", "1/Tower.app/data/b.dat": "two", "1/Notes.txt": "notes", "2/Tower.app/run": "tower", "2/Tower.app/data/c.dat": "three"} {
		gittest.Write(t, given, name, text)
	}
	if err := errors.Join(os.Chmod(filepath.Join(given, "1/Tower.app/run"), 0o755), os.Symlink("data/b.dat", filepath.Join(given, "1/Tower.app/last"))); err != nil {
		t.Fatal(err)
	}
	offer := func(attempt *Attempt, names ...string) {
		t.Helper()
		for i, name := range names {
			names[i] = filepath.Join(given, name)
		}
		if err := attempt.Offer(t.Context(), names); err != nil {
			t.Fatal(err)
		}
	}
	files := func(tree workspace.Worktree) string {
		var list []string
		_ = fs.WalkDir(os.DirFS(tree.Path), workspace.ReceivedFolder, func(path string, entry fs.DirEntry, err error) error {
			if err == nil {
				list = append(list, strings.TrimPrefix(path, workspace.ReceivedFolder+"/"))
			}
			return nil
		})
		return strings.Join(list[min(1, len(list)):], " ")
	}
	first, a, main := s.open("attempt-1", "")
	tree := s.prepare(main, a)
	if err := s.client.Receive(t.Context(), main, a.Project, tree, nil); err != nil || files(tree) != "" {
		t.Fatalf("without files it has %q: %v", files(tree), err)
	}
	offer(first, "1/Tower.app", "1/Notes.txt", "1/Gone.zip")
	broken := main
	broken.Transport = &cut{RoundTripper: main.Transport, at: 3}
	s.requests.Store(0)
	if err := s.client.Receive(t.Context(), broken, a.Project, tree, nil); err == nil {
		t.Fatal("the files came through a broken connection")
	}
	if err := s.client.Receive(t.Context(), main, a.Project, tree, nil); err != nil {
		t.Fatal(err)
	}
	if n := s.requests.Swap(0); n != 3+2 {
		t.Errorf("%d files were sent for 4 with one break", n)
	}
	const all = "Notes.txt Tower.app Tower.app/data Tower.app/data/a.dat Tower.app/data/b.dat Tower.app/last Tower.app/run"
	if got := files(tree); got != all || read(t, tree.Path, ".received/Tower.app/last") != "two" {
		t.Errorf("it has %q", got)
	}
	if info, err := os.Stat(filepath.Join(tree.Path, ".received/Tower.app/run")); err != nil || runtime.GOOS != "windows" && info.Mode().Perm()&0o100 == 0 {
		t.Errorf("the program can't run: %v %v", info, err)
	}

	// Another part there takes them from this one, except what its worker changed.
	gittest.Write(t, tree.Path, ".received/Notes.txt", "changed")
	gittest.Write(t, tree.Path, ".received/Tower.app/run.log", "it ran")
	second, b, main2 := s.open("attempt-2", "")
	offer(second, "1/Tower.app", "1/Notes.txt")
	next := s.prepare(main2, b)
	if err := s.client.Receive(t.Context(), main2, b.Project, next, []workspace.Worktree{tree}); err != nil || files(next) != all || read(t, next.Path, ".received/Notes.txt") != "notes" {
		t.Errorf("the second one has %q: %v", files(next), err)
	}
	if n := s.requests.Swap(0); n != 1 {
		t.Errorf("%d files were sent again, not the 1 that has changed", n)
	}

	// The part before was done anew.
	offer(first, "2/Tower.app")
	if err := s.client.Receive(t.Context(), main, a.Project, tree, nil); err != nil || files(tree) != "Tower.app Tower.app/data Tower.app/data/c.dat Tower.app/run" {
		t.Errorf("it has %q: %v", files(tree), err)
	}
	if n := s.requests.Swap(0); n != 1 {
		t.Errorf("%d files were sent, not the new one", n)
	}
	if commit := s.commit(tree, nil); commit != tree.Base {
		t.Error("Git took the others' files in")
	}
	if err := s.client.SendFinished(t.Context(), main, tree); err != nil {
		t.Fatal(err)
	}
	if sent, err := os.ReadDir(filepath.Join(first.dir, "files", "Finished")); err != nil || len(sent) != 0 {
		t.Errorf("%v came back: %v", sent, err)
	}
	if answer, err := main.do(t.Context(), http.MethodGet, "/received/"+strings.Repeat("0", 64), nil); err == nil {
		answer.Body.Close()
		t.Error("a file that isn't offered was given out")
	}
}
