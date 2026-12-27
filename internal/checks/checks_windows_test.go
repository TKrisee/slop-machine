package checks

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Someone may have a Git Bash open. Its programs share an object with others
// from the same folder, which a limited one may not use.
func TestGitsToolsWorkBesideAnOpenGitBash(t *testing.T) {
	_, req, root := fixture(t)
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	tools := ""
	for _, up := range []string{"..", filepath.Join("..", "..")} {
		dir := filepath.Join(filepath.Dir(git), up, "usr", "bin")
		if _, err := os.Stat(filepath.Join(dir, "cat.exe")); err == nil {
			tools = dir
		}
	}
	executor, err := New(Config{DataDir: filepath.Join(root, "data"), GitTools: filepath.Join(root, "unix-tools")})
	if err != nil {
		t.Fatal(err)
	}
	open := exec.Command(filepath.Join(tools, "cat.exe"))
	in, inErr := open.StdinPipe()
	out, outErr := open.StdoutPipe()
	if inErr != nil || outErr != nil {
		t.Fatal(inErr, outErr)
	}
	if err := open.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { in.Close(); _ = open.Wait() }()
	if _, err := io.WriteString(in, "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(out, make([]byte, 1)); err != nil { // it has made the object
		t.Fatal(err)
	}
	path := os.Getenv("PATH")
	req.Command = `printf 'one\ntwo\nthree\n' | head -2 | tail -1 | grep -c two`
	for _, installed := range []string{path, tools + string(os.PathListSeparator) + path} { // Git's installer can put them in PATH
		t.Setenv("PATH", installed)
		if result, err := executor.Run(t.Context(), req); err != nil || !result.Passed || strings.TrimSpace(result.Stdout) != "1" {
			t.Fatalf("%+v %v", result, err)
		}
	}
}
