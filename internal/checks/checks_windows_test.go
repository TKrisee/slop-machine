package checks

import (
	"os/exec"
	"path/filepath"
	"testing"
)

// Someone may have a Git Bash open. Its programs share an object with others
// from the same folder, which a limited one may not use.
func TestGitsToolsWorkBesideAnOpenGitBash(t *testing.T) {
	executor, req, _ := fixture(t)
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	open := ""
	for _, up := range []string{"..", filepath.Join("..", "..")} {
		if found, err := exec.LookPath(filepath.Join(filepath.Dir(git), up, "usr", "bin", "sleep.exe")); err == nil {
			open = found
		}
	}
	bash := exec.Command(open, "60")
	if err := bash.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = bash.Process.Kill(); _ = bash.Wait() })
	req.Command = `printf 'one\ntwo\nthree\n' | head -2 | tail -1 | grep -c two`
	for range 2 { // the second finds the copy
		if result, err := executor.Run(t.Context(), req); err != nil || !result.Passed || result.Stdout != "1\n" {
			t.Fatalf("%+v %v", result, err)
		}
	}
}
