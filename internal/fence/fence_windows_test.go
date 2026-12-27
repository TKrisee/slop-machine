package fence

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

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
	low, err := windows.SecurityDescriptorFromString(lowLabel)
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
