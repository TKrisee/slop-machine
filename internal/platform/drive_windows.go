package platform

import (
	"cmp"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"
)

// Offer says where such a drive would be and how large, or "" when this
// computer can't have one. However full it gets, its disk keeps 20 GB more than
// the floor, below which the app begins nothing new.
func (SystemDrives) Offer(folder string, floorGB *int) (root string, gb int) {
	const least, most, spare = 60, 200, 20
	if windows.RtlGetVersion().BuildNumber < 26100 { // Windows 11 24H2
		return "", 0
	}
	disk, err := windows.UTF16PtrFromString(filepath.VolumeName(folder) + `\`)
	if err != nil || windows.GetDriveType(disk) != windows.DRIVE_FIXED {
		return "", 0
	}
	usage, err := Disk(folder)
	gb = min(int(usage.Free/GB)-int(usage.WithFreeFloor(floorGB).Floor/GB)-spare, most)
	if err != nil || gb < least {
		return "", 0
	}
	for _, letter := range "WVUTSRQPON" {
		if !letterTaken(letter) {
			return string(letter) + `:\`, gb
		}
	}
	return "", 0
}

// letterTaken asks nothing of the drives themselves. Windows also remembers
// network drives that aren't connected now.
func letterTaken(letter rune) bool {
	used, err := windows.GetLogicalDrives()
	if err != nil || used>>(letter-'A')&1 != 0 {
		return true
	}
	key, err := registry.OpenKey(registry.CURRENT_USER, `Network\`+string(letter), registry.QUERY_VALUE)
	if err == nil {
		_ = key.Close()
	}
	return err == nil
}

const driveStep = "drive-step"

func (d Drive) problem() string { return filepath.Join(d.Folder, "problem.txt") }

// Do has this program make the drive ("make"), bring it back ("attach") or take
// it away ("remove"). Only an administrator may do that, so Windows asks the
// operator, and another process of this program does just this one step.
func (SystemDrives) Do(step string, d Drive) error {
	program, err := os.Executable()
	if err != nil {
		return err
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	if err := errors.Join(os.MkdirAll(d.Folder, 0o700), os.RemoveAll(d.problem())); err != nil {
		return err
	}
	// PowerShell also takes the curly ones for quotes, which a user's name can have.
	twice := strings.NewReplacer("'", "''", "‘", "‘‘", "’", "’’", "‚", "‚‚", "‛", "‛‛")
	quoted := func(text string) string { return "'" + twice.Replace(text) + "'" }
	args := windows.ComposeCommandLine([]string{driveStep, step, d.Folder, d.Root, d.Mark, strconv.Itoa(d.GB), user.User.Sid.String()})
	err = powershell(fmt.Sprintf(`try { $step = Start-Process -FilePath %s -ArgumentList %s -Verb RunAs -WindowStyle Hidden -Wait -PassThru } catch { exit 3 }
if ($step.ExitCode) { exit 4 }`, quoted(program), quoted(args)))
	if failed := (*exec.ExitError)(nil); errors.As(err, &failed) {
		if failed.ExitCode() == 3 {
			return ErrNotAllowed
		}
		if why, noted := os.ReadFile(d.problem()); noted == nil {
			return errors.New(string(why))
		}
	}
	return err
}

// DriveStep is that one step, if this process was started for it.
func DriveStep(args []string) (asked bool, code int) {
	if len(args) != 7 || args[0] != driveStep {
		return false, 0
	}
	gb, err := strconv.Atoi(args[5])
	d := Drive{Folder: args[2], Root: args[3], Mark: args[4], GB: gb}
	if err == nil {
		switch args[1] {
		case "make":
			err = d.make(args[6])
		case "attach":
			err = d.attach()
		case "remove":
			err = d.remove()
		default:
			err = errors.ErrUnsupported
		}
	}
	if err != nil {
		_ = os.WriteFile(d.problem(), []byte(err.Error()), 0o600)
		return true, 1
	}
	return true, 0
}

// task is the name of Windows' hourly task for the drive.
func (d Drive) task() string { return "Slop Machine drive " + d.Root[:1] }

// make leaves nothing behind when it fails.
func (d Drive) make(user string) (err error) {
	if d.Made() {
		return fs.ErrExist
	}
	defer func() {
		if err != nil && d.Made() {
			err = errors.Join(err, d.remove())
		}
	}()
	var size struct { // CREATE_VIRTUAL_DISK_PARAMETERS, its first version
		version        uint32
		id             windows.GUID
		bytes          uint64
		block, sector  uint32
		parent, source *uint16
	}
	// In blocks of the usual 32 MB the file never uses room again that was freed on
	// the drive, so it grew with all that was ever written. In the smallest ones it
	// does, once Windows was told which room is free: the task below does that.
	size.version, size.bytes, size.block, size.sector = 1, uint64(d.GB)*GB, 1<<20, 512
	path, err := windows.UTF16PtrFromString(d.file())
	if err != nil {
		return err
	}
	var disk windows.Handle
	if err := virtualDisk("CreateVirtualDisk", uintptr(unsafe.Pointer(&vhdx)), uintptr(unsafe.Pointer(path)), anyAccess, 0, 0, 0, uintptr(unsafe.Pointer(&size)), 0, uintptr(unsafe.Pointer(&disk))); err != nil {
		return err
	}
	defer windows.CloseHandle(disk)
	number, err := attachDisk(disk)
	if err != nil {
		return err
	}
	// Only a disk that is new and empty is ever formatted. It gets its letter
	// last, or Windows would ask the operator what to do with an unknown drive.
	err = powershell(fmt.Sprintf(`$disk = Get-Disk -Number %[1]d
if ($disk.PartitionStyle -ne 'RAW' -or $disk.Size -ne %[2]d) { throw 'This is another disk.' }
Initialize-Disk -Number %[1]d -PartitionStyle GPT
$part = New-Partition -DiskNumber %[1]d -UseMaximumSize
$null = Format-Volume -Partition $part -DevDrive -AllocationUnitSize %[3]d -NewFileSystemLabel 'Slop Machine' -Confirm:$false
$part | Set-Partition -NewDriveLetter %[4]s
$null = mkdir %[4]s:\%[6]s
icacls %[4]s:\%[6]s /inheritance:r /grant:r '*%[5]s:(OI)(CI)F' '*S-1-5-18:(OI)(CI)F' '*S-1-5-32-544:(OI)(CI)F'
if ($LASTEXITCODE) { throw 'The rights could not be set.' }
$null = Register-ScheduledTask -Force -TaskName '%[7]s' -Description 'Lets the file of this drive use room again that was freed on it.' -Action (New-ScheduledTaskAction -Execute "$env:SystemRoot\System32\defrag.exe" -Argument '%[4]s: /L') -Trigger (New-ScheduledTaskTrigger -Once -At (Get-Date) -RepetitionInterval (New-TimeSpan -Hours 1)) -Principal (New-ScheduledTaskPrincipal -UserId 'S-1-5-18') -Settings (New-ScheduledTaskSettingsSet -AllowStartIfOnBatteries -DontStopIfGoingOnBatteries)`, number, size.bytes, cluster, d.Root[:1], user, driveFolder, d.task()))
	if err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(d.Root, driveMark), []byte(d.Mark), 0o600)
}

func (d Drive) attach() error {
	disk, err := d.open()
	if err != nil {
		return err
	}
	defer windows.CloseHandle(disk)
	number, err := attachDisk(disk) // also of one that is there without its letter
	if err != nil {
		return err
	}
	for range 50 { // Windows knows the letter, and gives it again in a moment
		if d.There() {
			return nil
		}
		time.Sleep(100 * time.Millisecond)
	}
	if letterTaken(rune(d.Root[0])) {
		return fmt.Errorf("another drive is %s now. Take it out, or give it another letter", d.Root[:2])
	}
	return powershell(fmt.Sprintf(`Get-Partition -DiskNumber %d | Where-Object Type -eq Basic | Set-Partition -NewDriveLetter %s`, number, d.Root[:1]))
}

func (d Drive) remove() error {
	defer func() {
		if !d.Made() && d.Root != "" { // or the notes on it can't be read
			_ = powershell(fmt.Sprintf(`Unregister-ScheduledTask -TaskName '%s' -Confirm:$false`, d.task()))
		}
	}()
	if !d.Made() {
		return nil
	}
	var detached error
	if disk, err := d.open(); err == nil { // or it isn't a disk at all
		detached = virtualDisk("DetachVirtualDisk", uintptr(disk), 0, 0)
		_ = windows.CloseHandle(disk)
	}
	for try := 0; ; try++ {
		err := os.Remove(d.file())
		if err == nil || try == 50 {
			if err != nil {
				return errors.Join(err, detached)
			}
			return nil
		}
		time.Sleep(200 * time.Millisecond)
	}
}

// vhdx is such a file's kind (VIRTUAL_STORAGE_TYPE): the system's own.
var vhdx = struct {
	device uint32
	vendor windows.GUID
}{3, windows.GUID{Data1: 0xEC984AEC, Data2: 0xA0F9, Data3: 0x47E9, Data4: [8]byte{0x90, 0x1F, 0x71, 0x41, 0x5A, 0x66, 0x34, 0x5B}}}

const anyAccess = 0x3f0000

//go:uintptrescapes
func virtualDisk(call string, args ...uintptr) error {
	if code, _, _ := windows.NewLazySystemDLL("virtdisk.dll").NewProc(call).Call(args...); code != 0 {
		return fmt.Errorf("%s: %w", call, syscall.Errno(code))
	}
	return nil
}

func (d Drive) open() (disk windows.Handle, err error) {
	path, err := windows.UTF16PtrFromString(d.file())
	if err != nil {
		return 0, err
	}
	err = virtualDisk("OpenVirtualDisk", uintptr(unsafe.Pointer(&vhdx)), uintptr(unsafe.Pointer(path)), anyAccess, 0, 0, uintptr(unsafe.Pointer(&disk)))
	return disk, err
}

// attachDisk attaches the file unless it is, has Windows do so at each of its
// starts, and returns the disk's number.
func attachDisk(disk windows.Handle) (number int, err error) {
	const stays, atStart = 0x4, 0x400
	how := struct { // ATTACH_VIRTUAL_DISK_PARAMETERS
		version, _ uint32
		_, _       uint64
	}{version: 1}
	attached := virtualDisk("AttachVirtualDisk", uintptr(disk), 0, stays|atStart, 0, uintptr(unsafe.Pointer(&how)), 0)
	var path [windows.MAX_PATH]uint16
	size := uint32(unsafe.Sizeof(path))
	if err := virtualDisk("GetVirtualDiskPhysicalPath", uintptr(disk), uintptr(unsafe.Pointer(&size)), uintptr(unsafe.Pointer(&path))); err != nil {
		return 0, cmp.Or(attached, err)
	}
	return strconv.Atoi(strings.TrimPrefix(windows.UTF16ToString(path[:]), `\\.\PhysicalDrive`))
}

func powershell(script string) error {
	system, err := windows.GetSystemDirectory()
	if err != nil {
		return err
	}
	cmd := exec.Command(filepath.Join(system, `WindowsPowerShell\v1.0\powershell.exe`), "-NoProfile", "-NonInteractive", "-ExecutionPolicy", "Bypass", "-Command", "$ErrorActionPreference = 'Stop'\n"+script)
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NO_WINDOW}
	if out, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%w: %s", err, strings.TrimSpace(string(out)))
	}
	return nil
}

// cluster is the unit in which files on such a drive share their content.
const cluster = 4096

// ShareContent gives out, which is new and empty, the content of in without
// writing it again. On most disks that fails, and out is as it was. It also does
// for a small file: to share it makes the disk write no less than its content
// does, and in some folders more, and more often.
func ShareContent(in, out *os.File) error {
	const canShare, small = 0x08000000, 16 << 10 // FILE_SUPPORTS_BLOCK_REFCOUNTING
	info, err := in.Stat()
	if err != nil || info.Size() < small {
		return cmp.Or(err, errors.ErrUnsupported)
	}
	to := windows.Handle(out.Fd())
	var can uint32
	if err := windows.GetVolumeInformationByHandle(to, nil, 0, nil, nil, &can, nil, 0); err != nil || can&canShare == 0 {
		return errors.ErrUnsupported
	}
	// Unless it is sparse meanwhile, a file gets space of its own for its whole
	// size first. That is several times slower, and writes most of it after all.
	if err = sparse(to, true); err == nil {
		err = out.Truncate(info.Size())
	}
	if is, ok := info.Sys().(*syscall.Win32FileAttributeData); ok && is.FileAttributes&windows.FILE_ATTRIBUTE_SPARSE_FILE == 0 {
		defer func() { _ = sparse(to, false) }() // one with gaps keeps the mark, or they would be filled
	}
	const most = 1 << 30 // it takes less than 4 GB at once
	for at := int64(0); err == nil && at < info.Size(); at += most {
		piece := struct { // DUPLICATE_EXTENTS_DATA
			from           windows.Handle
			source, target int64
			bytes          int64
		}{windows.Handle(in.Fd()), at, at, min(most, (info.Size()-at+cluster-1)/cluster*cluster)}
		var n uint32
		err = windows.DeviceIoControl(to, windows.FSCTL_DUPLICATE_EXTENTS_TO_FILE, (*byte)(unsafe.Pointer(&piece)), uint32(unsafe.Sizeof(piece)), nil, 0, &n, nil)
	}
	if err != nil {
		return errors.Join(err, out.Truncate(0))
	}
	return nil
}

func sparse(file windows.Handle, on bool) error {
	var n uint32
	return windows.DeviceIoControl(file, windows.FSCTL_SET_SPARSE, (*byte)(unsafe.Pointer(&on)), 1, nil, 0, &n, nil)
}
