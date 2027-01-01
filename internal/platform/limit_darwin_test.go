package platform

import (
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"
)

// A program above the limit goes to the background for moments, and not for good.
func TestABusyProgramIsSlowedDownOnlyUnderTheLimit(t *testing.T) {
	group, _ := start(t, "spinner", t.TempDir())
	t.Cleanup(func() { _ = CapProcessor(1) })
	until := func(slow bool) {
		t.Helper()
		for range 200 {
			priority, err := exec.Command("ps", "-o", "pri=", "-p", strconv.Itoa(group.Cmd.Process.Pid)).Output()
			if err == nil && slow == (strings.TrimSpace(string(priority)) == "4") { // what the background has
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatalf("it never had slow = %v", slow)
	}
	if err := CapProcessor(0.005); err != nil {
		t.Fatal(err)
	}
	until(true)
	until(false)
	until(true)
	if err := CapProcessor(1); err != nil {
		t.Fatal(err)
	}
	time.Sleep(3 * slice)
	until(false)
	time.Sleep(3 * slice)
	until(false)
}
