package backup

import (
	"cmp"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TKrisee/slop-machine/internal/gittest"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/tools"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

func TestMain(m *testing.M) { gittest.Main(m) }

// Backups are made while a project's work goes on, in the folder the customer
// chose, and each gives back what there was. Needs restic on the PATH, or CI set.
// BACKUP_FOLDER names another folder, such as one on a network storage.
func TestBackupsAreKeptAndGotAgain(t *testing.T) {
	root := t.TempDir()
	if os.Getenv("CI") != "" { // as the app gets it, on every system
		programs, err := tools.Open(t.Context(), filepath.Join(root, "tools"))
		if err == nil {
			err = programs.Install(t.Context(), Program)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	restic, err := exec.LookPath("restic")
	if err != nil {
		t.Skip("restic isn't on this computer")
	}
	game, disk, data := filepath.Join(root, "the game"), filepath.Join(root, "disk"), filepath.Join(root, "data")
	if err := os.MkdirAll(filepath.Join(data, "backup"), 0o700); err != nil {
		t.Fatal(err)
	}
	nas, err := os.MkdirTemp(cmp.Or(os.Getenv("BACKUP_FOLDER"), root), "trial")
	if err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(nas)
	db, err := store.Open(filepath.Join(data, "agentchat.sqlite3"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	git, err := workspace.New(filepath.Join(data, "worktrees"))
	if err != nil {
		t.Fatal(err)
	}
	gittest.Repo(t, game, gittest.Files{"a.txt": "one"})
	gittest.Write(t, game, "Finished/game.zip", "built")
	gittest.Repo(t, disk, gittest.Files{"b.txt": "on a disk"})
	for name, folder := range map[string]string{"Game": game, "Disk": disk} {
		if _, _, err := db.CreateProject(t.Context(), "", store.ProjectInput{Name: name, Folder: folder}); err != nil {
			t.Fatal(err)
		}
	}
	k := Keeper{Restic: restic, ID: "this", Place: nas, Own: filepath.Join(data, "backup")}
	from := App{Store: db, Workspaces: git, Data: data}
	if _, err := k.Save(t.Context(), from); err == nil {
		t.Fatal("made a backup where the place for them is gone")
	}
	for range 2 { // choosing the same folder again keeps what is there
		if err := k.Begin(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	for _, text := range []string{"two", "three"} {
		for after := 500 * time.Millisecond; after < 3*time.Second; after += 600 * time.Millisecond { // the computer is switched off
			interrupted, cancel := context.WithTimeout(t.Context(), after)
			_, _ = k.Save(interrupted, from)
			cancel()
		}
		gittest.Commit(t, game, gittest.Files{"a.txt": text})
		began := time.Now()
		if left, err := k.Save(t.Context(), from); err != nil || len(left) != 0 {
			t.Fatal(left, err)
		}
		t.Log("made in", time.Since(began).Round(time.Millisecond))
	}
	// Without the disk the rest is backed up, and the backup that has it stays.
	// Another app's backups in the same folder stay too.
	if err := os.Rename(disk, disk+" that isn't connected"); err != nil {
		t.Fatal(err)
	}
	if left, err := k.Save(t.Context(), from); err != nil || !slices.Equal(left, []string{disk + ": the folder can't be reached"}) {
		t.Fatal(left, err)
	}
	another := k
	another.ID, another.Place = "another", k.folder() // the folder with the backups in it was chosen
	if err := os.Mkdir(disk, 0); err != nil {         // and the disk is there, but may not be read
		t.Fatal(err)
	}
	if left, err := another.Save(t.Context(), from); err != nil || len(left) != 1 || !strings.HasPrefix(left[0], disk+": ") {
		t.Fatal(left, err)
	}
	list, err := k.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	kept := map[string]Kept{}
	for _, one := range slices.Backward(list) { // the last of each
		kept[one.Of+" "+one.Tags[0]] = one
	}
	if len(kept) != 3 {
		t.Fatalf("kept %+v", list)
	}

	// A new installation finds them all, and begins from the whole one.
	here := newApp(t, filepath.Join(root, "new"))
	here.Install = func(context.Context, string) error { return nil }
	restarts := 0
	b := &Beginning{App: here, Context: t.Context(), Restart: func() { restarts++ }}
	wait := func() Begun {
		t.Helper()
		for {
			if now := b.Now(); now.Doing != looking && now.Doing != bringing {
				return now
			}
			time.Sleep(20 * time.Millisecond)
		}
	}
	b.Look(root)
	if now := wait(); !strings.Contains(now.Problem, "no backups in "+root) {
		t.Fatalf("found in a folder without any: %+v", now)
	}
	b.Look(k.folder())
	found := wait()
	if len(found.Found) != len(list) || found.Folder != k.folder() || found.Problem != "" {
		t.Fatalf("found %+v of %d", found, len(list))
	}
	for i, one := range found.Found {
		slices.Sort(one.Projects)
		if one.ID != list[i].ID || one.Problem != "" || !slices.Equal(one.Projects, []string{"Disk", "Game"}) || (len(one.Left) == 0) != (list[i].Tags[0] == complete) {
			t.Errorf("found %+v", one)
		}
	}
	b.Begin(kept["this "+complete].ID)
	if now := wait(); now.Doing != starting || restarts != 1 {
		t.Fatalf("it doesn't begin: %+v", now)
	}
	names := settled(t, here)
	if len(names) != 2 {
		t.Fatalf("the new installation has %v", names)
	}
	for name, want := range map[string]string{"the game/a.txt": "three", "the game/Finished/game.zip": "built", "disk/b.txt": "on a disk"} {
		if text, err := os.ReadFile(filepath.Join(root, "new", "projects", name)); err != nil || string(text) != want {
			t.Errorf("%s has %q, %v", name, text, err)
		}
	}
}
