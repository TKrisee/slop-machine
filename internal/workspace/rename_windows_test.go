package workspace

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Whoever has something in a folder open keeps Windows from moving it.
func TestAFolderMovesOnceNobodyUsesIt(t *testing.T) {
	from := filepath.Join(t.TempDir(), "from")
	if err := os.Mkdir(from, 0o700); err != nil {
		t.Fatal(err)
	}
	file, err := os.Create(filepath.Join(from, "open"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(from, from+"-early"); err == nil {
		t.Error("Windows moves it at once")
	}
	time.AfterFunc(300*time.Millisecond, func() { file.Close() })
	if err := rename(t.Context(), from, from+"-moved"); err != nil {
		t.Error(err)
	}
}
