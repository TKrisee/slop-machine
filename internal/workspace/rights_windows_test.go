package workspace

import (
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/TKrisee/slop-machine/internal/fence"
	"github.com/TKrisee/slop-machine/internal/gittest"
)

// Windows keeps what an agent's command made open to all of them, also after a
// move, and a program among it runs with few rights for ever. What the operator
// gets mustn't be like that, whether it is packed for them or comes through Git.
func TestWhatTheOperatorGetsHasOrdinaryRights(t *testing.T) {
	m, root := testManager(t)
	folder := filepath.Join(root, "project")
	base := gittest.Repo(t, folder, gittest.Files{"main.txt": "source\n"})
	project := attach(t, m, folder)
	tree := prepare(t, m, project, "")
	if err := m.PointGit(tree); err != nil {
		t.Fatal(err)
	}
	if out, err := fenced(t, tree, tree.Path, `md Finished && copy %SystemRoot%\System32\cmd.exe Finished\packed.exe && copy %SystemRoot%\System32\cmd.exe tool.exe`); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	handed, err := m.HandOver(t.Context(), tree, "Pack")
	if err != nil {
		t.Fatal(err)
	}
	deliver(t, m, project, prepareDelivery(t, m, project, base, capture(t, m, tree, "tool.exe")))
	for _, program := range []string{filepath.Join(handed.Folder, "packed.exe"), filepath.Join(folder, "tool.exe")} {
		if out, err := fenced(t, tree, filepath.Dir(program), "echo changed> "+filepath.Base(program)); err == nil {
			t.Fatalf("an agent's command could change %s: %s", program, out)
		}
		cmd := exec.Command(program, "/c", "echo x> made")
		cmd.Dir = folder
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Errorf("%s has few rights: %v: %s", program, err, out)
		}
	}
}

// A warm folder may come into a copy where commands have run already. They can
// change it, and add to it, like one that was there before.
func TestAWarmFolderThatComesLaterIsOpenToCommands(t *testing.T) {
	m, root := testManager(t)
	folder := filepath.Join(root, "project")
	gittest.Repo(t, folder, gittest.Files{".gitignore": "/cache/\n/libs/\n"})
	gittest.Write(t, folder, "cache/deep/file", "x")
	gittest.Write(t, folder, "libs/cache/file", "x")
	tree := prepare(t, m, attach(t, m, folder), "")
	run := func(line string) {
		t.Helper()
		if out, err := fenced(t, tree, tree.Path, line); err != nil {
			t.Errorf("%s: %v: %s", line, err, out)
		}
	}
	run("echo first> own")
	if err := m.PrepareWarmInputs(t.Context(), tree, nil, "cache", "libs/cache"); err != nil {
		t.Fatal(err)
	}
	run(`echo changed> cache\deep\file`)
	run(`echo new> cache\deep\new`)
	run(`del cache\deep\file && md cache\more`)
	run(`echo changed> libs\cache\file && echo new> libs\new`)
}

// fenced runs a line in dir as a command of an agent's that may write in its
// copy only.
func fenced(t *testing.T, tree Worktree, dir, line string) ([]byte, error) {
	t.Helper()
	cmd := exec.Command("cmd", "/c", line)
	cmd.Dir = dir
	if err := fence.Apply(cmd, tree.Path); err != nil {
		t.Fatal(err)
	}
	return cmd.CombinedOutput()
}
