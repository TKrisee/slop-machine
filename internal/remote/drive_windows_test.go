package remote

import (
	"crypto/rand"
	"os"
	"os/exec"
	"strings"
	"testing"

	"github.com/shirou/gopsutil/v4/disk"
	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"github.com/TKrisee/slop-machine/internal/platform"
)

// realDrives makes real ones, also where there isn't enough room to offer it.
type realDrives struct{ platform.SystemDrives }

func (realDrives) Offer(string, *int) (string, int) { return `W:\`, 60 }

func (realDrives) Full(platform.Drive) bool { return false }

// Windows asks nobody who is an administrator already, as on GitHub.
func TestARealDrive(t *testing.T) {
	if _, err := os.Stat(`W:\`); err == nil || !windows.GetCurrentProcessToken().IsElevated() || windows.RtlGetVersion().BuildNumber < 26100 {
		t.Skip("no drive can be made here without a question")
	}
	t.Parallel()
	o := withDrives(t, realDrives{})
	drive := platform.Drive{Folder: o.helper.driveFolder(), Root: `W:\`}
	file := drive.Folder + `\drive.vhdx`
	t.Cleanup(func() { // after a test that failed
		if drive.Made() {
			_ = realDrives{}.Do("remove", drive)
		}
	})
	written := func() uint64 {
		name, _ := windows.UTF16PtrFromString(`\\.\W:`)
		volume, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, 0, 0)
		if err == nil {
			err = windows.FlushFileBuffers(volume)
			_ = windows.CloseHandle(volume)
		}
		count, countErr := disk.IOCounters("W:")
		if err != nil || countErr != nil {
			t.Fatal(err, countErr)
		}
		return count["W:"].WriteBytes
	}
	warm := make([]byte, 300<<20)
	_, _ = rand.Read(warm)
	onADrive(t, o, string(warm), func() {
		if out, err := exec.Command("powershell", "-NoProfile", "-Command", "Dismount-DiskImage -ImagePath '"+file+"'").CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}, func(run func()) {
		if !atStart(t, file) {
			t.Error("Windows doesn't attach it at its next start")
		}
		rights, err := windows.GetNamedSecurityInfo(drive.Copies(), windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
		if all := rights.String(); err != nil || !strings.HasPrefix(all, "D:P") || strings.Contains(all, ";WD)") || strings.Contains(all, ";BU)") || strings.Contains(all, ";AU)") {
			t.Errorf("who can open the copies: %v %v", rights, err)
		}
		before := written()
		run()
		if more := written() - before; more > 30<<20 {
			t.Errorf("a copy of %d MB wrote %d MB", len(warm)>>20, more>>20)
		} else {
			t.Logf("a copy of %d MB wrote %d MB", len(warm)>>20, more>>20)
		}
	})
	if atStart(t, file) {
		t.Error("Windows still looks for it at its start")
	}
	if _, err := os.Stat(`W:\`); err == nil {
		t.Error("there is still a drive W:")
	}
}

func atStart(t *testing.T, file string) bool {
	all, err := registry.OpenKey(registry.LOCAL_MACHINE, `SYSTEM\CurrentControlSet\Control\AutoAttachVirtualDisks`, registry.ENUMERATE_SUB_KEYS)
	if err != nil {
		return false
	}
	defer all.Close()
	names, err := all.ReadSubKeyNames(-1)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		if one, err := registry.OpenKey(all, name, registry.QUERY_VALUE); err == nil {
			path, _, _ := one.GetStringValue("Path")
			_ = one.Close()
			if strings.EqualFold(strings.TrimPrefix(path, `\\?\`), file) {
				return true
			}
		}
	}
	return false
}
