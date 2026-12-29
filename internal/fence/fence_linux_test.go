package fence

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"testing"
	"time"
)

func init() { keepsTemp = landlocked() }

// Bubblewrap does it where the kernel has no Landlock. It is tried on every
// Linux that lets it start.
func TestBubblewrapIsAFenceToo(t *testing.T) {
	apply := func(cmd *exec.Cmd, roots ...string) error { return enclose(cmd, roots) }
	first := exec.Command("true")
	if err := errors.Join(apply(first), first.Run()); err != nil && landlocked() {
		t.Skip("bubblewrap can't start here:", err)
	}
	writesOnlyInItsFolders(t, apply, false)

	// It passes on how the command ended, which can't reach other programs, and
	// what it left running ends with it.
	other := exec.Command("sleep", "60")
	if err := other.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = other.Process.Kill(); _ = other.Wait() }()
	in := t.TempDir()
	cmd := exec.Command("/bin/sh", "-c", `kill "$1" 2>/dev/null && exit 1
setsid sh -c 'while sleep 0.02; do echo on >> on; done' >/dev/null 2>&1 & until test -s on; do sleep 0.01; done; exit 7`, "sh", strconv.Itoa(other.Process.Pid))
	cmd.Dir = in
	if err := apply(cmd, in); err != nil {
		t.Fatal(err)
	}
	if out, _ := cmd.CombinedOutput(); cmd.ProcessState.ExitCode() != 7 {
		t.Fatalf("%v: %s", cmd.ProcessState, out)
	}
	size := func() int64 {
		time.Sleep(500 * time.Millisecond)
		info, err := os.Stat(filepath.Join(in, "on"))
		if err != nil {
			t.Fatal(err)
		}
		return info.Size()
	}
	if size() != size() {
		t.Error("what the command left running went on")
	}
}
