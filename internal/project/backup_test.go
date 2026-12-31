package project

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TKrisee/slop-machine/internal/backup"
	"github.com/TKrisee/slop-machine/internal/gittest"
	"github.com/TKrisee/slop-machine/internal/platform"
	"github.com/TKrisee/slop-machine/internal/runner"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

// backedUp is a backup in a folder: its own files in "own", and each of the
// others by its number.
type backedUp struct {
	dir      string
	contents backup.Contents
	paths    map[string]string
}

func backUp(t *testing.T, e *Engine, data, dir string) backedUp {
	t.Helper()
	b := backedUp{dir: dir, paths: map[string]string{}}
	var err error
	if b.contents, err = (backup.App{Store: e.cfg.Store, Workspaces: e.cfg.Workspaces, Data: data}).Take(t.Context(), filepath.Join(dir, "own")); err != nil {
		t.Fatal(err)
	}
	for i, path := range b.contents.Paths() {
		b.paths[path] = filepath.Join(dir, fmt.Sprint(i))
		err := fs.ErrNotExist
		for try := 0; try < 5 && errors.Is(err, fs.ErrNotExist); try++ { // Git may have just taken a temporary file away
			if err = os.RemoveAll(b.paths[path]); err == nil {
				err = os.CopyFS(b.paths[path], os.DirFS(path))
			}
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	return b
}

// elsewhere is the engine that goes on from the backup, with its folders in root.
func (b backedUp) elsewhere(t *testing.T, was *Engine, root string) *Engine {
	t.Helper()
	git, err := workspace.New(filepath.Join(root, "data", "worktrees"))
	if err != nil {
		t.Fatal(err)
	}
	data, projects := filepath.Join(root, "data"), filepath.Join(root, "projects")
	file := filepath.Join(data, "agentchat.sqlite3")
	fresh, err := store.Open(file, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := fresh.UpdateSettingsWithCatalog(t.Context(), store.SettingsPatch{ProjectsDir: &projects}, nil); err != nil {
		t.Fatal(err)
	}
	own := filepath.Join(b.dir, "own")
	b.paths[own] = own
	if err := (backup.App{Store: fresh, Workspaces: git, Data: data}).Restore(t.Context(), own, func(_ context.Context, from, to string) error {
		if b.paths[from] == "" {
			return nil
		}
		return os.CopyFS(to, os.DirFS(b.paths[from]))
	}); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(fresh.Close(), backup.Settle(data)); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(file, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	cfg := was.cfg
	cfg.Store, cfg.Workspaces = db, git
	e := New(cfg)
	e.grace, e.settling = was.grace, was.settling
	serveTools(e)
	return e
}

// saved is what each part at work had in its worker's last commit when the
// backup was made, read from the repositories it was made of.
func (b backedUp) saved(t *testing.T, s *projectState, away func(string) string) map[string]string {
	t.Helper()
	texts := map[string]string{}
	for id, tree := range s.Attempts {
		_, path, there := strings.Cut(filepath.ToSlash(tree.Path), "/data/worktrees/")
		if !there {
			t.Fatalf("the folder of %s is still the old one: %s", id, tree.Path)
		}
		folder, _, _ := strings.Cut(path, "/")
		set, found := workspace.ArchiveRef(s.ProjectID, folder), false
		for _, folder := range b.contents.Projects[0].Folders {
			if commit := folder.Repository.Refs[set]; commit != "" && filepath.Base(folder.Path) == filepath.Base(tree.Project.Folder) {
				found = true
				if file := gittest.Git(t, away(folder.Path), "ls-tree", "--name-only", commit, id+".txt"); file != "" {
					texts[id] = gittest.Git(t, away(folder.Path), "show", commit+":"+id+".txt")
				}
			}
		}
		if !found {
			t.Errorf("the backup has no commit for the folder of %s", id)
		}
	}
	return texts
}

// Whatever the agents are doing when a backup is made, the project goes on from
// it on another computer to the same end: every part is built, what was saved
// is kept, and each milestone is delivered once. The project has two folders,
// one of them with a submodule.
func TestAProjectGoesOnFromABackupOfAnyMoment(t *testing.T) {
	t.Parallel()
	f := earlyFixture(t, partSpec{ID: "p-next"}, partSpec{ID: "p-long"})
	root := filepath.Dir(f.state.Repository.Folder)
	withFolder(t, f, filepath.Join(root, "site"), "p-tests", "p-long")
	backups, taking, base := map[string]backedUp{}, sync.Mutex{}, t.TempDir()
	take := func(when string) {
		taking.Lock()
		defer taking.Unlock()
		if backups[when].dir == "" {
			backups[when] = backUp(t, f.Engine, root, filepath.Join(base, when))
		}
	}
	number := func() int { return loadState(t, f.Engine, f.state.ChannelID).Plan.Milestone.Number }
	f.reviews(func() { take(fmt.Sprintf("while the Lead reviews milestone %d", number())) })
	f.uses = func(_ context.Context, id string, opts runner.SessionOptions) {
		writeOnce(t, opts.CWD, id)
		if id == "p-long" { // it is committed in the submodule first, and the project doesn't know of it yet
			gittest.Git(t, filepath.Join(opts.CWD, "art"), "add", ".")
			gittest.Git(t, filepath.Join(opts.CWD, "art"), "commit", "--quiet", "--allow-empty", "--message", "Half of it")
			take("while a worker's work is saved")
		}
	}
	take("before the first task")

	first, cancel := context.WithCancel(t.Context())
	ended := make(chan error, 1)
	go func() { ended <- f.Run(first) }()
	for _, id := range []string{"p-next", "p-long"} { // built early, and saved until their milestone begins
		f.finish[id] <- "Done."
		waitFor(t, id+" to rest", func() bool {
			part, _ := storedPart(t, f, id)
			return part.Status == "queued" && strings.HasPrefix(part.Note, "It is ready")
		})
	}
	take("while early work rests")
	stop := make(chan struct{})
	defer close(stop)
	for _, finish := range f.finish {
		go func() {
			for {
				select {
				case <-stop:
					return
				case finish <- "Done.":
				}
				time.Sleep(20 * time.Millisecond)
			}
		}()
	}
	for s := loadState(t, f.Engine, f.state.ChannelID); !s.Done; s = loadState(t, f.Engine, f.state.ChannelID) {
		take(fmt.Sprintf("in milestone %d with %d parts done", s.Plan.Milestone.Number, len(s.Completed)))
		time.Sleep(20 * time.Millisecond)
	}
	take("at the end")
	cancel()
	<-ended
	away := root + "-away"
	if err := errors.Join(f.cfg.Store.Close(), platform.Rename(t.Context(), root, away)); err != nil { // so that nothing can use it any more
		t.Fatal(err)
	}
	defer func() { _ = os.Rename(away, root) }()
	t.Run("made", func(t *testing.T) {
		for when, b := range backups {
			t.Run(when, func(t *testing.T) {
				t.Parallel()
				f.goesOn(t, b, func(path string) string { return away + strings.TrimPrefix(path, root) })
			})
		}
	})
}

// writeOnce writes what a part's worker makes, where it isn't yet.
func writeOnce(t *testing.T, folder, id string) {
	for _, in := range []string{"", "art"} {
		_, noFolder := os.Stat(filepath.Join(folder, in))
		if _, err := os.Stat(filepath.Join(folder, in, id+".txt")); noFolder == nil && err != nil {
			gittest.Write(t, filepath.Join(folder, in), id+".txt", id+" "+rand.Text())
		}
	}
}

// reviews has the Lead accept both milestones, once it has looked at each and
// then was called.
func (f *chatFixture) reviews(then func()) {
	f.answer = func(prompt string) leadTurn {
		if strings.HasPrefix(prompt, "Review milestone") {
			for _, m := range loadState(f.t, f.Engine, f.state.ChannelID).Delivery.Members {
				if _, err := os.Stat(m.Candidate.Worktree.Path); err != nil {
					f.t.Errorf("the Lead can't look at what it reviews: %v", err)
				}
			}
			then()
		}
		return f.second(prompt)
	}
}

// goesOn has a project go on from the backup until it is done. away is where a
// folder of the first computer is now.
func (f *chatFixture) goesOn(t *testing.T, b backedUp, away func(string) string) {
	root := filepath.Join(t.TempDir(), "another place")
	g := &chatFixture{Engine: b.elsewhere(t, f.Engine, root), t: t, state: f.state, workers: map[string]string{}, folders: map[string]string{}, stopped: map[string]bool{}, finish: f.finish}
	g.cfg.Runner = g.agents()
	g.reviews(func() {})
	g.uses = func(_ context.Context, id string, opts runner.SessionOptions) { writeOnce(t, opts.CWD, id) }

	s := loadState(t, g.Engine, f.state.ChannelID)
	kept := b.saved(t, s, away)
	folders := map[string]string{"p-main": "project", "p-tests": "site", "p-next": "project", "p-long": "site"}
	for id := range s.Completed {
		text, err := os.ReadFile(filepath.Join(away(filepath.Dir(f.state.Repository.Folder)), folders[id], id+".txt"))
		if err != nil {
			t.Fatal(err)
		}
		kept[id] = string(text)
	}
	t.Logf("%d parts done, %d at work, %d saved, a delivery: %t", len(s.Completed), len(s.Attempts), len(kept), s.Delivery != nil)
	runEngine(t, g.Engine)
	for end := time.Now().Add(3 * time.Minute); time.Now().Before(end) && !loadState(t, g.Engine, f.state.ChannelID).Done; {
		time.Sleep(20 * time.Millisecond)
	}
	if log := g.read(); !loadState(t, g.Engine, f.state.ChannelID).Done || strings.Count(log, "Delivered: ") != 2 {
		t.Errorf("it isn't done, or not delivered twice:\n%s", log[max(0, len(log)-2000):])
	}
	for id, folder := range folders {
		at := filepath.Join(root, "projects", "project", folder)
		text, err := os.ReadFile(filepath.Join(at, id+".txt"))
		if err != nil || kept[id] != "" && kept[id] != string(text) {
			t.Errorf("%s is %q and not %q: %v", id, text, kept[id], err)
		}
		if _, err := os.Stat(filepath.Join(at, "art", id+".txt")); folder == "site" && err != nil {
			t.Error(err)
		}
	}
}

// withFolder gives the project a second folder with the submodule art, where
// these parts work.
func withFolder(t *testing.T, f *chatFixture, folder string, parts ...string) {
	t.Helper()
	ctx, s := t.Context(), f.state
	gittest.SubmoduleParent(t, folder, "art")
	added, err := f.cfg.Workspaces.InspectExisting(ctx, folder)
	if err != nil {
		t.Fatal(err)
	}
	s.Done = true // it can only change while nothing is built
	if err := f.save(ctx, s); err != nil {
		t.Fatal(err)
	}
	if err := f.cfg.Store.SetProjectProgress(ctx, s.ProjectID, store.ProjectProgress{Status: "done", StatusText: "Delivered"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.cfg.Store.AddProjectFolder(ctx, s.ProjectID, added.Folder, added.CommonDir, s.Repository.CommonDir); err != nil {
		t.Fatal(err)
	}
	if err := f.syncMembers(ctx, s); err != nil {
		t.Fatal(err)
	}
	s.Done = false
	for i := range s.Plan.Parts {
		s.Plan.Parts[i].Folder = store.MainFolderID
		for _, id := range parts {
			if s.Plan.Parts[i].ID == id {
				s.Plan.Parts[i].Folder, s.Plan.Parts[i].Submodules = s.Members[1].ID, []string{"art"}
			}
		}
	}
	if err := f.projectPlan(ctx, s); err != nil {
		t.Fatal(err)
	}
	if err := f.save(ctx, s); err != nil {
		t.Fatal(err)
	}
}

// An online project goes on from a backup after the old computer had gone on
// with it for a while: what went online since stays, also where the same work is
// done once more, and the rest goes online as ever.
func TestAnOnlineProjectGoesOnFromAnOlderBackup(t *testing.T) {
	t.Parallel()
	p := newOnlineProject(t, "ssh://git@github.com/owner/app.git", "p-one", "p-two", "p-three")
	root := filepath.Dir(p.folder)
	var b backedUp
	p.during = func(part string) {
		if part == "p-two" {
			p.waitOnline(t, "p-one.txt")
			b = backUp(t, p.engine, root, t.TempDir())
		}
	}
	p.run(t)
	since := gittest.Git(t, p.online, "rev-parse", "main")
	p.addOnline(t, "somebody.txt", "else\n")
	p.engine.closeLeads()

	place := filepath.Join(t.TempDir(), "another place")
	p.during = nil
	p.engine = b.elsewhere(t, p.engine, place)
	t.Cleanup(p.engine.closeLeads)
	p.db, p.folder = p.engine.cfg.Store, filepath.Join(place, "projects", "project")
	gittest.Git(t, p.folder, "config", "core.sshCommand", filepath.ToSlash(filepath.Join(root, "fake-ssh"))) // which a computer has in its own settings
	gittest.Git(t, p.folder, "config", "ssh.variant", "simple")
	p.state = loadState(t, p.engine, p.state.ChannelID)
	p.run(t)
	for _, name := range []string{"p-one.txt", "p-two.txt", "p-three.txt", "somebody.txt"} {
		p.waitOnline(t, name)
		if _, err := os.Stat(filepath.Join(p.folder, name)); err != nil {
			t.Errorf("the project's folder: %v", err)
		}
	}
	gittest.Git(t, p.online, "merge-base", "--is-ancestor", since, "main")
}
