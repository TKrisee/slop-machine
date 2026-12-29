package platform

import (
	"path/filepath"
	"testing"
)

func TestPreviewRuntimeDoesNotManageLoginOrStartSleepKeeperWhenDisabled(t *testing.T) {
	runtime := New(Config{Executable: "/private/tmp/preview/slop-machine", DataDirectory: "/private/tmp/preview/data"})
	if err := runtime.SetLoginPreference(true); err != nil {
		t.Fatal(err)
	}
	runtime.WorkActivity(true)
	if runtime.sleepAgain != nil {
		t.Fatal("work kept the computer awake with the setting off")
	}
	runtime.Close()
}

func TestDiskUsesExistingAncestorForPendingDataPath(t *testing.T) {
	if _, err := Disk("relative"); err == nil {
		t.Fatal("relative admission path accepted")
	}
	data, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	actual, err := Disk(filepath.Join(data, "candidate", "nested"))
	if err != nil {
		t.Skipf("disk capacity unavailable on this platform: %v", err)
	}
	if actual.Capacity == 0 || actual.Free > actual.Capacity || actual.Floor != automaticFloor(actual.Capacity) {
		t.Fatalf("wrong volume floor: %+v", actual)
	}
	gb := 10
	if explicit := actual.WithFreeFloor(&gb); explicit.Free != actual.Free || explicit.Capacity != actual.Capacity || explicit.Floor != 10*GB {
		t.Fatalf("10 GB override: %+v", explicit)
	}
	if automatic := actual.WithFreeFloor(nil); automatic != actual {
		t.Fatalf("automatic floor changed: %+v", automatic)
	}
}

func TestTheFloorLeavesASmallDiskRoomForWork(t *testing.T) {
	for capacity, want := range map[uint64]uint64{30 * GB: 6 * GB, 128 * GB: 20 * GB, 1000 * GB: 100 * GB} {
		if floor := automaticFloor(capacity); floor != want {
			t.Errorf("a disk of %d GB keeps %d GB free, want %d", capacity/GB, floor/GB, want/GB)
		}
	}
}

func TestKeepAwakeHoldsOnlyWhileAgentsWork(t *testing.T) {
	sleepAgain, err := holdAwake()
	if err != nil {
		t.Skipf("no sleep blocker on this system: %v", err)
	}
	sleepAgain() // it returns once the hold has ended
	runtime := New(Config{})
	defer runtime.Close()
	runtime.KeepAwake(true)
	if runtime.sleepAgain != nil {
		t.Fatal("awake without work")
	}
	runtime.WorkActivity(true)
	if runtime.sleepAgain == nil {
		t.Fatal("work did not keep the computer awake")
	}
	runtime.WorkActivity(false)
	if runtime.sleepAgain != nil {
		t.Fatal("the hold outlived the work")
	}
}
