package workspace

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TKrisee/slop-machine/internal/gittest"
)

// A repository made from its picture and its objects has everything the first
// one had: branches, tags, stashes, where it is online and who commits. What
// could start programs or sign in stays out.
func TestARepositoryIsMadeAgainFromItsPicture(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	folder, second := filepath.Join(root, "first"), filepath.Join(root, "second")
	files := gittest.Files{"a.txt": "one\n"}
	_, noLFS := exec.LookPath("git-lfs")
	if noLFS == nil {
		files[".gitattributes"], files["film.mov"] = "*.mov filter=lfs diff=lfs merge=lfs -text\n", "a large file\n"
	}
	gittest.Repo(t, folder, files)
	git := func(args ...string) string { return gittest.Git(t, folder, args...) }
	if noLFS == nil {
		git("lfs", "install", "--local", "--skip-repo")
	}
	gittest.Write(t, root, "config", "[user]\n\tname = Slop Machine Test\n\temail = test@example.invalid\n")
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(root, "config")) // as on a new computer, where nobody switched Git LFS on
	git("tag", "--annotate", "--message", "The first", "v1")
	git("branch", "another")
	git("remote", "add", "origin", "https://somebody:secret@git.example/app.git")
	git("update-ref", "refs/remotes/origin/main", "HEAD")
	git("symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	git("config", "branch.main.remote", "origin")
	git("config", "branch.main.merge", "refs/heads/main")
	git("remote", "add", "token", "https://token@git.example/app.git")
	git("remote", "add", "ssh", "ssh://git@git.example/app.git")
	git("config", "user.name", "Somebody Else")
	git("config", "core.sshCommand", "touch started")
	for _, text := range []string{"older\n", "newer\n"} {
		gittest.Write(t, folder, "a.txt", text)
		git("stash", "push", "--quiet", "--message", strings.TrimSpace(text))
	}
	gittest.Write(t, folder, ".git/info/exclude", "/notes/\n")

	m, err := New(filepath.Join(root, "worktrees"))
	if err != nil {
		t.Fatal(err)
	}
	p, err := m.Picture(t.Context(), "project-one", folder)
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Rebuild(t.Context(), p, second, func(old Picture, commonDir string) error {
		for _, objects := range Stores {
			if from := filepath.Join(old.CommonDir, objects); isFolder(from) {
				if err := os.CopyFS(filepath.Join(commonDir, objects), os.DirFS(from)); err != nil {
					return err
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{
		{"for-each-ref", "--format=%(objectname) %(refname) %(symref)"}, {"stash", "list", "--format=%H %gs"}, {"symbolic-ref", "HEAD"},
		{"status", "--porcelain"}, {"rev-parse", "--abbrev-ref", "main@{upstream}"}, {"config", "--local", "user.name"}, {"remote", "get-url", "ssh"},
	} {
		if was, is := git(args...), gittest.Git(t, second, args...); was != is {
			t.Errorf("git %s: %q, and not %q", strings.Join(args, " "), is, was)
		}
	}
	if config := gittest.Git(t, second, "config", "--local", "--list"); strings.Contains(config, "secret") || strings.Contains(config, "token@") || strings.Contains(config, "started") {
		t.Errorf("its settings have a password or start a program:\n%s", config)
	}
	for name, want := range files {
		if text, err := os.ReadFile(filepath.Join(second, name)); err != nil || string(text) != want {
			t.Errorf("%s is %q: %v", name, text, err)
		}
	}
	if text, err := os.ReadFile(filepath.Join(second, ".git", "info", "exclude")); err != nil || string(text) != "/notes/\n" {
		t.Errorf("what Git leaves out is %q: %v", text, err)
	}

	gittest.Write(t, folder, ".git/objects/info/alternates", filepath.Join(second, ".git", "objects")+"\n")
	if _, err := m.Picture(t.Context(), "project-one", folder); err != ErrBorrows {
		t.Errorf("a repository that borrows from another one gives %v", err)
	}
}

func isFolder(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}
