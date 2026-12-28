package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/TKrisee/slop-machine/internal/gittest"
	"github.com/TKrisee/slop-machine/internal/store"
)

func TestWarmFolderIsCopiedWhenTheDiskCannotClone(t *testing.T) {
	m, root := testManager(t)
	project, err := m.Create(t.Context(), filepath.Join(root, "parent"))
	if err != nil {
		t.Fatal(err)
	}
	base := gittest.Commit(t, project.Folder, gittest.Files{".gitignore": "cache/\n"})
	gittest.Write(t, project.Folder, "cache/fixture", "cache data\n")
	tree := prepare(t, m, project, base)
	clone := cloneFile
	cloneFile = func(*os.File, *os.File, string) error { return errors.New("no copy-on-write here") }
	t.Cleanup(func() { cloneFile = clone })
	if err := m.PrepareWarmInputs(t.Context(), tree, []store.WarmFolder{{Path: "cache"}}); err != nil {
		t.Fatal(err)
	}
	expectFile(t, tree.Path, "cache/fixture", "cache data\n")
}

// A copy that was stopped halfway isn't taken for the whole folder later.
func TestHalfAWarmFolderDoesNotStay(t *testing.T) {
	m, root := testManager(t)
	project, err := m.Create(t.Context(), filepath.Join(root, "parent"))
	if err != nil {
		t.Fatal(err)
	}
	base := gittest.Commit(t, project.Folder, gittest.Files{".gitignore": "cache/\n"})
	gittest.Write(t, project.Folder, "cache/a", "a")
	gittest.Write(t, project.Folder, "cache/b", "b")
	tree := prepare(t, m, project, base)
	ctx, stop := context.WithCancel(t.Context())
	clone := cloneFile
	cloneFile = func(*os.File, *os.File, string) error { stop(); return errors.New("no copy-on-write here") }
	t.Cleanup(func() { cloneFile = clone })
	if err := m.PrepareWarmInputs(ctx, tree, nil, "cache"); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := m.PrepareWarmInputs(t.Context(), tree, nil, "cache"); err != nil {
		t.Fatal(err)
	}
	expectFile(t, tree.Path, "cache/b", "b")
}

// A cache that an agent filled may have links in it. They lead nobody there.
func TestAWarmFolderBehindALinkIsRefused(t *testing.T) {
	t.Parallel()
	m, root := testManager(t)
	project, err := m.Create(t.Context(), filepath.Join(root, "parent"))
	if err != nil {
		t.Fatal(err)
	}
	base := gittest.Commit(t, project.Folder, gittest.Files{".gitignore": "cache/\n"})
	mine := t.TempDir()
	gittest.Write(t, mine, "photos/one.txt", "mine\n")
	gittest.Write(t, project.Folder, "cache/a", "a")
	if err := os.Symlink(mine, filepath.Join(project.Folder, "cache", "link")); err != nil {
		t.Skip("no links here:", err)
	}
	tree := prepare(t, m, project, base)
	if err := m.PrepareWarmInputs(t.Context(), tree, nil, "cache/link/photos"); !errors.Is(err, ErrUnsafe) {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(tree.Path, "cache")); !os.IsNotExist(err) {
		t.Fatal("something came of it")
	}
}

// Only a real folder of the copy's moves, and only to where it can't take a
// repository's place.
func TestKeepWarmMovesNothingElse(t *testing.T) {
	t.Parallel()
	m, p, _ := submoduleProject(t, "libs/art")
	tree := prepare(t, m, p, "", "libs/art")
	mine := t.TempDir()
	gittest.Write(t, mine, "photos/one.txt", "mine\n")
	for _, path := range []string{"libs", "Libs/Art", ".git/hooks", "../elsewhere", "."} {
		if err := m.KeepWarm(t.Context(), tree, path); !errors.Is(err, ErrUnsafe) {
			t.Errorf("%s: %v", path, err)
		}
	}
	gittest.Write(t, tree.Path, "libs/art/cache/x", "x")
	if err := m.KeepWarm(t.Context(), tree, "libs/art/cache"); err != nil {
		t.Fatal(err)
	}
	expectFile(t, p.Folder, "libs/art/cache/x", "x")
	expectFile(t, p.Folder, "libs/art/asset.txt", "original\n")
	if err := os.Symlink(mine, filepath.Join(tree.Path, "link")); err != nil {
		t.Skip("this account can't make links")
	}
	for _, path := range []string{"link", "link/photos"} {
		if err := m.KeepWarm(t.Context(), tree, path); !errors.Is(err, ErrUnsafe) {
			t.Errorf("%s: %v", path, err)
		}
	}
	gittest.Write(t, tree.Path, "photos/two.txt", "of the agent\n")
	if err := os.Symlink(mine, filepath.Join(p.Folder, "kept")); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(tree.Path, "kept"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(filepath.Join(tree.Path, "photos"), filepath.Join(tree.Path, "kept", "photos")); err != nil {
		t.Fatal(err)
	}
	if err := m.KeepWarm(t.Context(), tree, "kept/photos"); !errors.Is(err, ErrUnsafe) {
		t.Errorf("through a link in the project's folder: %v", err)
	}
	expectFile(t, mine, "photos/one.txt", "mine\n")
}
