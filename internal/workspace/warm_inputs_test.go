package workspace

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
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

// Each kind of thing in a folder arrives as it was.
func TestAFolderIsCopiedAsItIs(t *testing.T) {
	clone := cloneFile
	cloneFile = func(*os.File, *os.File, string) error { return errors.New("no copy-on-write here") }
	t.Cleanup(func() { cloneFile = clone })
	from, to := t.TempDir(), t.TempDir()
	large := strings.Repeat("0123456789abcdef", 100_000)
	gittest.Write(t, from, "a/deep/large", large)
	gittest.Write(t, from, "a/tool", "run")
	gittest.Write(t, from, "b", "")
	gittest.Write(t, from, "c/one", "")
	links := os.Symlink(filepath.Join("..", "a"), filepath.Join(from, "c", "link")) == nil // some accounts on Windows can't
	if err := errors.Join(os.Mkdir(filepath.Join(from, "empty"), 0o700), os.Chmod(filepath.Join(from, "a", "tool"), 0o755)); err != nil {
		t.Fatal(err)
	}
	if err := copyPath(t.Context(), from, to, filepath.Join("in", "here")); err != nil {
		t.Fatal(err)
	}
	here := filepath.Join(to, "in", "here")
	expectFile(t, here, "a/deep/large", large)
	expectFile(t, here, "b", "")
	if info, err := os.Stat(filepath.Join(here, "empty")); err != nil || !info.IsDir() {
		t.Errorf("the empty folder: %v", err)
	}
	if info, err := os.Stat(filepath.Join(here, "a", "tool")); err != nil || runtime.GOOS != "windows" && info.Mode()&0o100 == 0 {
		t.Errorf("the program: %v, %v", info, err)
	}
	if links {
		expectFile(t, here, "c/link/deep/large", large)
	}
	if err := copyPath(t.Context(), filepath.Join(from, "a", "tool"), to, "in/one"); err != nil {
		t.Fatal(err)
	}
	expectFile(t, to, "in/one", "run")
}
