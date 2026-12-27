package transfer

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/TKrisee/slop-machine/internal/gittest"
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

// open starts an attempt that a server serves.
func (s *setup) open(attempt, begun string, writable ...string) (*Attempt, Assignment, Peer) {
	s.t.Helper()
	a, err := s.main.Open(s.t.Context(), Work{Project: "project-1", Attempt: attempt, Folders: s.folders, Writable: writable, Begun: begun})
	if err != nil {
		s.t.Fatal(err)
	}
	server := httptest.NewServer(http.StripPrefix("/attempt", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPut || r.Method == http.MethodGet && strings.Contains(r.URL.Path, "/lfs/") {
			s.requests.Add(1)
		}
		a.ServeHTTP(w, r)
	})))
	s.t.Cleanup(server.Close)
	return a, a.Assignment, Peer{URL: server.URL + "/attempt", Transport: http.DefaultTransport}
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
	tree, err := s.main.Workspaces.Prepare(s.t.Context(), s.folders[i].Project, "")
	if err != nil {
		s.t.Fatal(err)
	}
	return s.combine(tree, s.commitWith(s.main.Workspaces, tree, files))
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
	if err := s.client.Send(t.Context(), main, a, tree, tree.Base); err != nil {
		t.Fatal(err)
	}
	if taken, err := attempt.Take(t.Context(), tree.Base); err != nil || taken.Base != tree.Base {
		t.Fatalf("taken on %q: %v", taken.Base, err)
	}
}

// The other computer gets and changes nothing but its part.
func TestWhatAPartMayNotDoIsRefused(t *testing.T) {
	t.Parallel()
	s := start(t)
	attempt, a, main := s.open("attempt-1", "") // lib is read-only
	tree := s.prepare(main, a)
	repo := tree.Project.Folder
	address, stop, err := relay(main)
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	refused := func(what string, folder string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = folder
		if out, err := cmd.CombinedOutput(); err == nil {
			t.Errorf("%s was allowed: %s", what, out)
		}
	}
	good := s.commit(tree, gittest.Files{"a.txt": "mine\n"})
	before := gittest.Git(t, s.folders[0].Project.Folder, "rev-parse", s.folders[0].Commit+"~1")
	for _, version := range []string{"0", "2"} {
		refused("a commit from before", repo, "-c", "protocol.version="+version, "fetch", address+"/git/0", before)
	}
	refused("the history", repo, "fetch", "--shallow-since=2000-01-01", address+"/git/0", "refs/given/"+tree.Base)
	refused("another branch", repo, "push", address+"/git/0", good+":refs/heads/main")
	refused("a commit given", repo, "push", "--force", address+"/git/0", good+":refs/given/"+tree.Base)
	refused("a folder beside it", tree.Siblings[0].Project.Folder, "push", address+"/git/1", tree.Siblings[0].Base+":"+workRef)
	refused("a read-only submodule", tree.Project.Submodules[0].Repository.Folder, "push", address+"/git/0.0", tree.Submodules[0].Tree.Base+":"+workRef)
	refused("a repository of nobody", repo, "fetch", address+"/git/7", "refs/given/"+tree.Base)
	if gittest.Git(t, repo, "ls-remote", address+"/git/0") != tree.Base+"\trefs/given/"+tree.Base {
		t.Error("it hears of other commits than those given")
	}

	// What only a changed app could send is refused when it is taken over.
	raw := func(files gittest.Files, parents ...string) string {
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
	lib := gittest.Commit(t, tree.Project.Submodules[0].Repository.Folder, gittest.Files{"asset.txt": "mine\n"})
	for what, commit := range map[string]string{
		"where large files go":    raw(gittest.Files{".lfsconfig": "[lfs]\n\turl = https://example.invalid\n"}, tree.Base),
		"a private key":           raw(gittest.Files{"key.txt": "-----BEGIN RSA PRIVATE KEY-----\nabc\n"}, tree.Base),
		"a submodule it may read": raw(gittest.Files{"lib": lib}, tree.Base),
		"a merge":                 raw(gittest.Files{"a.txt": "x\n"}, tree.Base, good),
		"work on nothing":         raw(gittest.Files{"a.txt": "x\n"}),
	} {
		gittest.Git(t, repo, "push", "--quiet", "--force", address+"/git/0", commit+":"+workRef)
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
	if err != nil || !strings.Contains(r.URL.Path, "/lfs/") {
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
