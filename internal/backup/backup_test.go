package backup

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/TKrisee/slop-machine/internal/gittest"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

// newApp is an installation with its data and its projects in root.
func newApp(t *testing.T, root string) App {
	t.Helper()
	data, projects := filepath.Join(root, "data"), filepath.Join(root, "projects")
	if err := os.MkdirAll(data, 0o700); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(data, databaseFile), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	if _, err := db.UpdateSettingsWithCatalog(t.Context(), store.SettingsPatch{ProjectsDir: &projects}, nil); err != nil {
		t.Fatal(err)
	}
	git, err := workspace.New(filepath.Join(data, "worktrees"))
	if err != nil {
		t.Fatal(err)
	}
	return App{Version: "v0.0.1", Store: db, Workspaces: git, Data: data}
}

// settled starts an installation again, and has the projects it knows then.
func settled(t *testing.T, a App) []string {
	t.Helper()
	if err := errors.Join(a.Store.Close(), Settle(a.Data)); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(a.Data, databaseFile), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	names, err := db.ProjectNames(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	return slices.Sorted(maps.Values(names))
}

// Wherever a backup is cut off on its way, the new installation is as it was
// after its next start, and can begin from it again.
func TestABackupArrivesWholeOrNotAtAll(t *testing.T) {
	was := t.TempDir()
	from := newApp(t, was)
	for _, name := range []string{"one", "two"} {
		gittest.Repo(t, filepath.Join(was, name), gittest.Files{"a.txt": name})
		if _, _, err := from.Store.CreateProject(t.Context(), "", store.ProjectInput{Name: name, Folder: filepath.Join(was, name)}); err != nil {
			t.Fatal(err)
		}
	}
	gittest.Write(t, from.Data, "context/said.txt", "hello")
	gittest.Write(t, from.Data, "allowed/programs.json", "{}")
	if _, _, err := from.Store.CreateProject(t.Context(), "", store.ProjectInput{Name: "far", Folder: filepath.Join(was, "on a disk that isn't connected")}); err != nil {
		t.Fatal(err)
	}
	own := filepath.Join(from.Data, "own")
	if _, err := from.Take(t.Context(), own); err != nil {
		t.Fatal(err)
	}
	// all names what is in a folder, but for what each start writes in a database.
	all := func(root string) (names []string) {
		_ = filepath.WalkDir(root, func(path string, _ fs.DirEntry, _ error) error {
			if !strings.Contains(path, databaseFile+"-") {
				names = append(names, path)
			}
			return nil
		})
		return names
	}
	cut := errors.New("cut off")
	for steps := 0; ; steps++ {
		root := t.TempDir()
		here := newApp(t, root)
		gittest.Write(t, filepath.Join(root, "projects"), "one/mine.txt", "a folder of the operator's")
		before, left := all(root), 0
		get := func(_ context.Context, from, to string) error {
			if left--; left < 0 {
				return cut
			}
			if _, err := os.Stat(from); err != nil {
				return nil
			}
			return os.CopyFS(to, os.DirFS(from))
		}
		asBefore := func(when string) {
			t.Helper()
			if after := all(root); !slices.Equal(before, after) {
				t.Fatalf("%s after %d steps, and this stayed:\n%s", when, steps, strings.Join(after, "\n"))
			}
		}
		left = steps
		if err := here.bring(t.Context(), own, filepath.Join(here.Data, coming), get); err != nil && !errors.Is(err, cut) {
			t.Fatal(err)
		}
		if names := settled(t, here); len(names) != 0 { // the app ended there
			t.Fatalf("ended after %d steps, and it has %v", steps, names)
		}
		asBefore("ended")
		here, left = newApp(t, root), steps
		if err := here.Restore(t.Context(), own, get); errors.Is(err, cut) {
			asBefore("failed")
			continue
		} else if err != nil {
			t.Fatal(err)
		}
		// The start that puts it in place can be cut off too.
		if err := errors.Join(os.RemoveAll(filepath.Join(here.Data, "context")), os.Rename(filepath.Join(here.Data, arrived, "context"), filepath.Join(here.Data, "context"))); err != nil {
			t.Fatal(err)
		}
		if names := settled(t, here); !slices.Equal(names, []string{"far", "one", "two"}) {
			t.Fatalf("it has %v", names)
		}
		said, err := newApp(t, root).Store.FilterMessages(t.Context(), store.ShopID, "", false, 0, 10)
		if err != nil || len(said) != 1 || !strings.Contains(said[0].Text, "**far**") || !strings.Contains(said[0].Text, filepath.Join("projects", "on a disk that isn't connected")) {
			t.Errorf("it doesn't say where the missing folder goes: %+v, %v", said, err)
		}
		for name, want := range map[string]string{"projects/one/mine.txt": "a folder of the operator's", "projects/one 2/a.txt": "one", "projects/two/a.txt": "two", "data/context/said.txt": "hello", "data/allowed/programs.json": "{}"} {
			if text, err := os.ReadFile(filepath.Join(root, name)); err != nil || string(text) != want {
				t.Errorf("%s has %q, %v", name, text, err)
			}
		}
		if _, err := os.Stat(filepath.Join(here.Data, arrived)); err == nil {
			t.Error("the backup's folder is still there")
		}
		break
	}

	if err := from.Restore(t.Context(), own, nil); err == nil || !strings.Contains(err.Error(), "projects on this computer already") {
		t.Errorf("a backup would take the place of projects: %v", err)
	}
	for _, c := range []Contents{{App: "v0.0.1", Version: store.Version - 1, System: runtime.GOOS}, {Version: store.Version, System: map[bool]string{true: "linux", false: "windows"}[runtime.GOOS == "windows"]}} {
		if c.fits() == nil {
			t.Errorf("the app would begin from %+v", c)
		}
	}
	for was, want := range map[string]string{`C:\Users\me\backup\now`: "/C/Users/me/backup/now", `\\nas\work\me\backup\now`: `/\\nas\work/me/backup/now`, "/Users/me/backup/now": "/Users/me/backup/now"} {
		if kept := (Kept{Paths: []string{"/other", was}}); inside(kept.Dir()) != want { // a folder can have backups of every system
			t.Errorf("%s is %s", was, inside(kept.Dir()))
		}
	}
	if err := (Contents{Version: store.Version, System: map[string]string{"darwin": "linux", "linux": "darwin", "windows": "windows"}[runtime.GOOS]}).fits(); err != nil {
		t.Error(err)
	}
}

// While one folder of a backup that was cut off can't be removed, such as one
// with an open file on Windows, a new project may get the place of another.
func TestWhatIsLeftOfABackupTakesNoNewProjectWithIt(t *testing.T) {
	data := t.TempDir()
	gone, inTheWay := filepath.Join(data, "gone"), filepath.Join(data, "file")
	var made strings.Builder
	for _, folder := range []string{gone, filepath.Join(inTheWay, "stays")} {
		if err := json.NewEncoder(&made).Encode(folder); err != nil {
			t.Fatal(err)
		}
	}
	for path, text := range map[string]string{filepath.Join(gone, "old"): "", inTheWay: "", filepath.Join(data, coming, madeFile): made.String()} {
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, []byte(text), 0o600)); err != nil {
			t.Fatal(err)
		}
	}
	if err := undo(data); err == nil {
		t.Fatal("a folder that can't be removed is no error")
	}
	if _, err := os.Stat(gone); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the folder that could be removed is still there: %v", err)
	}
	if err := errors.Join(os.Mkdir(gone, 0o700), os.Remove(inTheWay), undo(data)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(gone); err != nil {
		t.Error("the new project is gone")
	}
	if _, err := os.Stat(filepath.Join(data, coming)); err == nil {
		t.Error("something is still left of the backup")
	}
}
