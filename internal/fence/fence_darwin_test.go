package fence

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// A folder with a browser's kind of name that was there before is another
// program's, or an app's own.
func TestAFencedCommandLeavesOtherProgramsTemporaryFolders(t *testing.T) {
	in := folder(t, "/tmp", "slop-machine-fence-")
	temp, err := accountTemp()
	if err != nil {
		t.Fatal(err)
	}
	theirs := filepath.Join(temp, "com.example.Browser.Theirs")
	if err := os.Mkdir(theirs, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(theirs) })
	cmd := exec.Command("/bin/sh", "-c", `! touch "$1/x" && ! rmdir "$1"`, "sh", theirs)
	cmd.Dir, cmd.Env = in, os.Environ()
	if err := Apply(cmd, in); err != nil {
		t.Fatal(err)
	}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("it can write in another program's folder: %v: %s", err, out)
	}
}
