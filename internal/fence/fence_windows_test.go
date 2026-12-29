package fence

import (
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// A folder outside the user's home, such as one directly in C:\, may let them
// change files only. A command has to be able to write there all the same.
func TestACommandWritesInAFolderWithFewRights(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "old"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	modify, err := windows.SecurityDescriptorFromString("D:P(A;OICI;0x1301bf;;;AU)(A;OICI;FA;;;SY)")
	if err != nil {
		t.Fatal(err)
	}
	access, _, err := modify.DACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, access, nil); err != nil {
		t.Fatal(err)
	}
	low, err := windows.SecurityDescriptorFromString("S:" + lowLabel)
	if err != nil {
		t.Fatal(err)
	}
	label, _, err := low.SACL()
	if err != nil {
		t.Fatal(err)
	}
	if err := windows.SetNamedSecurityInfo(dir, windows.SE_FILE_OBJECT, windows.LABEL_SECURITY_INFORMATION, nil, nil, nil, label); !errors.Is(err, windows.ERROR_ACCESS_DENIED) {
		t.Fatalf("this folder has more rights than the test means: %v", err)
	}
	cmd := exec.Command("cmd", "/c", "echo new> new && echo changed> old")
	cmd.Dir = dir
	if err := Apply(cmd, dir); err != nil {
		t.Fatal(err)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}

// A program that a fenced command wrote would run with few rights for ever, and
// every fenced command could change it. Closing its folder ends that for every
// file, also for one that was moved.
func TestAClosedFolderIsLikeBefore(t *testing.T) {
	dir := t.TempDir()
	cmd := exec.Command("cmd", "/c", `md new\deep && (for /L %i in (1,1,2000) do @echo x> new\deep\%i) && move new moved`)
	cmd.Dir = dir
	if err := Apply(cmd, dir); err != nil {
		t.Fatal(err)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	began := time.Now()
	if err := Close(dir); err != nil {
		t.Fatal(err)
	}
	took, count := time.Since(began), 0
	err := filepath.WalkDir(dir, func(path string, _ fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		count++
		low, err := labelled(path, ";;;LW)")
		if low {
			t.Errorf("%s still has few rights", path)
		}
		return err
	})
	if err != nil || count < 2000 {
		t.Fatalf("%d files: %v", count, err)
	}
	t.Logf("closing a folder with %d files took %v", count, took)
	cmd = exec.Command("cmd", "/c", "echo changed> moved\\deep\\1")
	cmd.Dir = dir
	if err := Apply(cmd); err != nil {
		t.Fatal(err)
	}
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Fatalf("a command could still write in a closed folder: %s", out)
	}
}
