package platform

import (
	"runtime"
	"testing"

	"golang.org/x/sys/unix"
)

// The programs of all groups stay on the cores that the limit leaves them, also
// those that ran before it was set.
func TestTheProgramsOfAllGroupsShareTheLimitedCores(t *testing.T) {
	before, _ := start(t, "spinner", t.TempDir())
	t.Cleanup(func() { _ = CapProcessor(1) })
	if err := CapProcessor(0.01); err != nil {
		t.Fatal(err)
	}
	after, _ := start(t, "spinner", t.TempDir())
	check := func(want int) {
		t.Helper()
		for _, group := range []*Group{before, after} {
			var cores unix.CPUSet
			if err := unix.SchedGetaffinity(group.Cmd.Process.Pid, &cores); err != nil || cores.Count() != want {
				t.Errorf("it may run on %d cores, want %d: %v", cores.Count(), want, err)
			}
		}
	}
	check(1)
	if err := CapProcessor(1); err != nil {
		t.Fatal(err)
	}
	check(runtime.NumCPU())
}
