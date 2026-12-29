package fence

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"syscall"

	"github.com/landlock-lsm/go-landlock/landlock"
	ll "github.com/landlock-lsm/go-landlock/landlock/syscall"
)

// helperArg makes the app's own binary limit itself and become the command,
// because Landlock limits the process that asks for it.
const helperArg = "--slop-machine-internal-fence"

// add is what a command may do in the shared /tmp. Landlock can't tell what
// was there before, so nothing there can be removed or moved.
const add landlock.AccessFSSet = ll.AccessFSWriteFile | ll.AccessFSTruncate | ll.AccessFSMakeDir |
	ll.AccessFSMakeReg | ll.AccessFSMakeSock | ll.AccessFSMakeFifo | ll.AccessFSMakeSym

const writes = add | ll.AccessFSRefer | ll.AccessFSRemoveDir | ll.AccessFSRemoveFile |
	ll.AccessFSMakeChar | ll.AccessFSMakeBlock

func init() {
	if len(os.Args) < 2 || os.Args[1] != helperArg {
		return
	}
	err := become(os.Args[2:])
	fmt.Fprintln(os.Stderr, "Slop Machine could not limit where the command writes:", err)
	os.Exit(126)
}

// become limits this process to the folders before "--" and runs the
// command after it.
func become(args []string) error {
	split := slices.Index(args, "--")
	if split < 0 || split+1 == len(args) {
		return errors.New("no command")
	}
	limits := []any{writes}
	// Signals stay inside the fence from version 6 on.
	if abi, err := ll.LandlockGetABIVersion(); err == nil && abi >= 6 {
		limits = append(limits, landlock.ScopedSet(ll.ScopeSignal))
	}
	config, err := landlock.NewConfig(limits...)
	if err != nil {
		return err
	}
	// A program removes its shared memory by name as soon as it is open.
	err = config.Restrict(landlock.PathAccess(writes, args[:split]...),
		landlock.PathAccess(add, "/dev", "/proc", "/tmp").IgnoreIfMissing(),
		landlock.PathAccess(add|ll.AccessFSRemoveFile, "/dev/shm").IgnoreIfMissing())
	if err != nil {
		return err
	}
	return syscall.Exec(args[split+1], args[split+1:], os.Environ())
}

// landlocked reports whether Landlock can refuse every write: truncating a file
// from version 3 on.
func landlocked() bool {
	abi, err := ll.LandlockGetABIVersion()
	return err == nil && abi >= 3
}

func apply(cmd *exec.Cmd, roots []string) error {
	if !landlocked() {
		return enclose(cmd, roots)
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	args := append([]string{self, helperArg}, roots...)
	cmd.Args = append(append(args, "--", cmd.Path), cmd.Args[1:]...)
	cmd.Path = self
	return nil
}

// enclose is for a kernel without Landlock. Bubblewrap, which the agents'
// sandboxes need too, starts the command with a disk that is read-only outside
// the folders and /tmp, and among processes of its own, which end with it.
func enclose(cmd *exec.Cmd, roots []string) error {
	bwrap, err := exec.LookPath("bwrap")
	if err != nil {
		return errors.New("it needs bubblewrap, or Linux 6.2 or newer with Landlock on")
	}
	args := []string{bwrap, "--die-with-parent", "--unshare-pid", "--ro-bind", "/", "/", "--dev-bind", "/dev", "/dev", "--proc", "/proc"}
	for _, dir := range append([]string{"/tmp"}, roots...) {
		args = append(args, "--bind", dir, dir)
	}
	cmd.Args = append(append(args, "--", cmd.Path), cmd.Args[1:]...)
	cmd.Path = bwrap
	// A drive that is plugged in meanwhile would come along, and not read-only.
	// Go closes what it unshares to that.
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	cmd.SysProcAttr.Unshareflags |= syscall.CLONE_NEWUSER | syscall.CLONE_NEWNS
	cmd.SysProcAttr.UidMappings = []syscall.SysProcIDMap{{ContainerID: os.Getuid(), HostID: os.Getuid(), Size: 1}}
	cmd.SysProcAttr.GidMappings = []syscall.SysProcIDMap{{ContainerID: os.Getgid(), HostID: os.Getgid(), Size: 1}}
	return nil
}

func closeFolder(string) error { return nil }

func shareFolder(string, string) error { return nil }
