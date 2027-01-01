package workspace

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/TKrisee/slop-machine/internal/gittest"
	"github.com/TKrisee/slop-machine/internal/store"
)

// A plan names folders to copy along: ones that Git ignores, inside the project
// and none in another.
func TestWarmFoldersOfAPlan(t *testing.T) {
	t.Parallel()
	m, root := testManager(t)
	project, err := m.Create(t.Context(), filepath.Join(root, "project"))
	if err != nil {
		t.Fatal(err)
	}
	gittest.Write(t, project.Folder, ".gitignore", "cache/\nweb/built/\n")
	for _, test := range []struct {
		paths []string
		fits  bool
	}{{[]string{"cache", "web/built"}, true}, {[]string{"cache/a", "cache/ab"}, true}, {[]string{"src"}, false}, {[]string{"../cache"}, false},
		{[]string{"cache/.git"}, false}, {[]string{"cache", "Cache"}, false}, {[]string{"cache/a", "cache"}, false}} {
		var folders []store.WarmFolder
		for _, path := range test.paths {
			folders = append(folders, store.WarmFolder{Path: path})
		}
		if err := m.ValidateWarmFolders(t.Context(), project, folders); (err == nil) != test.fits {
			t.Errorf("%q: %v", test.paths, err)
		}
	}
}

func TestWarmInventoryListsIgnoredFolders(t *testing.T) {
	t.Parallel()
	m, root := testManager(t)
	ctx := t.Context()
	project, err := m.Create(ctx, filepath.Join(root, "project"))
	if err != nil {
		t.Fatal(err)
	}
	seed := prepare(t, m, project, project.InitialTip)
	gittest.Write(t, seed.Path, "web/tracked/keep.txt", "tracked")
	commit := capture(t, m, seed, "web/tracked/keep.txt")
	gittest.Git(t, project.Folder, "merge", "--ff-only", commit)
	gittest.Write(t, project.Folder, ".gitignore", "web/node_modules/\nweb/tracked/\nweb/credentials/\nignored/\nignored/child/\n")
	for _, name := range []string{"web/node_modules", "web/credentials", "ignored/child"} {
		if err = os.MkdirAll(filepath.Join(project.Folder, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	if err = os.Symlink("web", filepath.Join(project.Folder, "alias")); err != nil {
		t.Fatal(err)
	}
	got := m.WarmDirectoryCandidates(ctx, project)
	if want := []string{"ignored", "web/credentials", "web/node_modules"}; !slices.Equal(got, want) {
		t.Fatalf("warm candidates = %v, want %v", got, want)
	}
}

func TestManyFoldersDeepInOneDontHideTheOthers(t *testing.T) {
	t.Parallel()
	m, root := testManager(t)
	project, err := m.Create(t.Context(), filepath.Join(root, "project"))
	if err != nil {
		t.Fatal(err)
	}
	gittest.Write(t, project.Folder, ".gitignore", "results/*/\nzcache/\n")
	gittest.Write(t, project.Folder, "results/kept.txt", "x")
	gittest.Git(t, project.Folder, "add", "results/kept.txt")
	for i := range 40 {
		gittest.Write(t, project.Folder, fmt.Sprintf("results/%02d/log", i), "x")
	}
	gittest.Write(t, project.Folder, "zcache/built", "x")
	got := m.WarmDirectoryCandidates(t.Context(), project)
	if len(got) != 11 || got[0] != "zcache" || !strings.Contains(got[10], "31 more") {
		t.Fatalf("warm candidates = %v, without zcache or how many more there are", got)
	}
}
