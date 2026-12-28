package workspace

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// A program that runs in a folder keeps Windows from moving it.
func TestAFolderMovesOnceItsProgramsHaveEnded(t *testing.T) {
	from := filepath.Join(t.TempDir(), "from")
	if err := os.Mkdir(from, 0o700); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("ping", "-n", "2", "127.0.0.1")
	cmd.Dir = from
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Wait()
	if err := os.Rename(from, from+"-early"); err == nil {
		t.Fatal("Windows moves it at once")
	}
	if err := rename(from, from+"-moved"); err != nil {
		t.Error(err)
	}
}
