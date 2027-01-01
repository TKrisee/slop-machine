package platform

import (
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// The programs of all groups together keep below the share, also those that ran
// before it was set.
func TestTheProgramsOfAllGroupsShareTheProcessorsLimit(t *testing.T) {
	start(t, "spinner", t.TempDir())
	t.Cleanup(func() { _ = CapProcessor(1) })
	if err := CapProcessor(0.1); err != nil {
		t.Fatal(err)
	}
	start(t, "spinner", t.TempDir())
	share := func() float64 {
		before, began := AgentsUsed(), time.Now()
		time.Sleep(2 * time.Second)
		return float64(AgentsUsed()-before) / float64(time.Since(began)) / float64(windows.GetActiveProcessorCount(windows.ALL_PROCESSOR_GROUPS))
	}
	if got := share(); got > 0.2 || got < 0.02 {
		t.Errorf("they used %.2f of the processor", got)
	}
	if err := CapProcessor(1); err != nil {
		t.Fatal(err)
	}
	if got := share(); got < 0.25 {
		t.Errorf("without a limit they used %.2f of the processor", got)
	}
}
