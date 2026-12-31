package platform

import (
	"testing"
	"time"
	"unsafe"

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
	job, err := together()
	if err != nil {
		t.Fatal(err)
	}
	used := func() time.Duration {
		var info struct {
			user, kernel, periodUser, periodKernel int64 // in 100 ns
			_                                      [4]uint32
		}
		if err := windows.QueryInformationJobObject(job, windows.JobObjectBasicAccountingInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)), nil); err != nil {
			t.Fatal(err)
		}
		return time.Duration(info.user+info.kernel) * 100
	}
	share := func() float64 {
		before, began := used(), time.Now()
		time.Sleep(2 * time.Second)
		return float64(used()-before) / float64(time.Since(began)) / float64(windows.GetActiveProcessorCount(windows.ALL_PROCESSOR_GROUPS))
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
