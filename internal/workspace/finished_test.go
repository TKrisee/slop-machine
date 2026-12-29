package workspace

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/TKrisee/slop-machine/internal/gittest"
)

// What a worker packs reaches the customer whole. Git never sees it, and
// nothing that is there already is touched.
func TestPackedFilesGoToTheCustomerWhole(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	m, root := testManager(t)
	folder := filepath.Join(root, "game")
	gittest.Repo(t, folder, gittest.Files{"main.txt": "source\n"})
	gittest.Write(t, folder, ".git/info/exclude", "/notes") // the customer's own, without a line end
	gittest.Write(t, folder, "Finished/mine.txt", "mine\n")
	tree := prepare(t, m, attach(t, m, folder), "")
	if err := m.PointGit(tree); err != nil {
		t.Fatal(err)
	}
	if handed, err := m.HandOver(ctx, tree, "Nothing"); err != nil || handed.Folder != "" {
		t.Fatalf("gave %+v without a file: %v", handed, err)
	}
	var folders []string
	for _, title := range []string{"Pack: the game", "Pack: the game again"} {
		gittest.Write(t, tree.Path, "Finished/Game.app/Contents/run", title+"\n")
		if err := os.Symlink("Contents/run", filepath.Join(tree.Path, "Finished/Game.app/start")); err != nil && !os.IsExist(err) {
			t.Fatal(err)
		}
		if commit, err := m.Commit(ctx, tree, "Pack"); err != nil || commit != tree.Base {
			t.Fatalf("Git took the packed game in as %s: %v", commit, err)
		}
		handed, err := m.HandOver(ctx, tree, title)
		if err != nil || !slices.Equal(handed.Names, []string{"Game.app"}) {
			t.Fatalf("gave %+v: %v", handed, err)
		}
		expectFile(t, handed.Folder, "Game.app/start", title+"\n")
		expectFile(t, tree.Path, "Finished/Game.app/start", title+"\n") // its check may run again
		folders = append(folders, handed.Folder)
	}
	expectFile(t, folders[0], "Game.app/start", "Pack: the game\n")
	expectFile(t, folder, "Finished/mine.txt", "mine\n")
	gittest.Write(t, folders[1], ".DS_Store", "")
	if given := Given(folder); len(given) != 2 || !slices.Contains(given, "Finished/"+filepath.Base(folders[0])+"/Game.app") {
		t.Fatalf("the customer has %q", given)
	}
	for i := range 5 {
		gittest.Write(t, folder, fmt.Sprintf("Finished/3%d later/a.dll", i), "")
		gittest.Write(t, folder, fmt.Sprintf("Finished/3%d later/tower.exe", i), "")
	}
	if given := Given(folder); len(given) != 10 || given[0] != "Finished/30 later/a.dll" || given[9] != "Finished/34 later/tower.exe" {
		t.Fatalf("the last five times gave %q", given)
	}
	if name := filepath.Base(folders[0]); !strings.HasSuffix(name, " Pack the game") {
		t.Fatalf("the folder is called %q", name)
	}
	if status := gittest.Git(t, folder, "status", "--porcelain"); status != "" {
		t.Fatalf("the customer's Git shows %q", status)
	}
	if seeds := m.WarmDirectoryCandidates(ctx, tree.Project); slices.Contains(seeds, FinishedFolder) {
		t.Fatal("the Lead can have it copied to workers, who would give it again")
	}
	expectFile(t, folder, ".git/info/exclude", "/notes\n/Finished/\n")
}

// A worker's link to a folder elsewhere isn't something it packed.
func TestALinkedFinishedFolderIsNotGiven(t *testing.T) {
	t.Parallel()
	m, root := testManager(t)
	folder := filepath.Join(root, "game")
	gittest.Repo(t, folder, gittest.Files{"main.txt": "source\n"})
	tree := prepare(t, m, attach(t, m, folder), "")
	gittest.Write(t, root, "elsewhere/letter.txt", "mine\n")
	if err := os.Symlink(filepath.Join(root, "elsewhere"), filepath.Join(tree.Path, "Finished")); err != nil {
		t.Fatal(err)
	}
	if handed, err := m.HandOver(t.Context(), tree, "Pack"); err == nil {
		t.Fatalf("gave %+v", handed)
	}
	expectFile(t, root, "elsewhere/letter.txt", "mine\n")
}

// After a Stop the work goes on later and gives the files then.
func TestAStopWhileFilesAreCopiedGivesNothing(t *testing.T) {
	t.Parallel()
	m, root := testManager(t)
	folder := filepath.Join(root, "game")
	gittest.Repo(t, folder, gittest.Files{"main.txt": "source\n"})
	tree := prepare(t, m, attach(t, m, folder), "")
	gittest.Write(t, tree.Path, "Finished/Game.zip", "game\n")
	stopped, stop := context.WithCancel(t.Context())
	stop()
	if handed, err := m.HandOver(stopped, tree, "Pack"); err == nil {
		t.Fatalf("gave %+v", handed)
	}
	if left, err := os.ReadDir(filepath.Join(folder, "Finished")); err != nil || len(left) != 0 {
		t.Fatalf("left %v: %v", left, err)
	}
}

// Git takes a folder for a repository without a .git too, and then does what
// its settings say. The worker hears of it while it can still take it out.
func TestARepositoryIsNotGivenToTheCustomer(t *testing.T) {
	t.Parallel()
	m, root := testManager(t)
	folder := filepath.Join(root, "game")
	gittest.Repo(t, folder, gittest.Files{"main.txt": "source\n"})
	for _, files := range [][]string{
		{"x/.git/config"}, {"x/.Git"}, {"HEAD", "objects/1", "refs/1"}, {"deep/in/x/head", "deep/in/x/Objects/1", "deep/in/x/REFS/1"}, {"x/HEAD", "x/commondir"},
	} {
		tree := prepare(t, m, attach(t, m, folder), "")
		for _, name := range files {
			gittest.Write(t, tree.Path, "Finished/"+name, "x")
		}
		if names, err := m.Finished(tree); err == nil {
			t.Errorf("%q can be given, as %q", files, names)
		}
		if handed, err := m.HandOver(t.Context(), tree, "Pack"); err == nil {
			t.Errorf("%q was given, as %+v", files, handed)
		}
	}
	tree := prepare(t, m, attach(t, m, folder), "")
	for _, name := range []string{"head/objects/1", "refs/1", "site.git/HEAD", ".gitignore"} {
		gittest.Write(t, tree.Path, "Finished/"+name, "x")
	}
	if _, err := m.HandOver(t.Context(), tree, "Pack"); err != nil {
		t.Error(err)
	}
}
