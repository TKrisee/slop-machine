package platform

import (
	"errors"
	"os/exec"
	"sync"
	"syscall"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Group is a command and every process it starts, so that all of them can
// be ended together. It is a job object, which Windows also ends when the
// app itself ends.
type Group struct {
	Cmd   *exec.Cmd
	Own   bool // the operator started it, so the agents' limit doesn't count for it
	Agent bool // it is an agent
	mu    sync.Mutex
	job   windows.Handle
}

// NewGroup puts cmd in a group of its own once Start runs it.
func NewGroup(cmd *exec.Cmd) *Group {
	cmd.SysProcAttr = &syscall.SysProcAttr{CreationFlags: windows.CREATE_NEW_PROCESS_GROUP}
	return &Group{Cmd: cmd}
}

func (g *Group) Start() error { return g.hold(g.Cmd.Start) }

// Hold is for a command that something else has started just now. It ends the
// command if it can't be in the group.
func (g *Group) Hold() error { return g.hold(func() error { return nil }) }

func (g *Group) hold(start func() error) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	job, err := windows.CreateJobObject(nil, nil)
	if err == nil {
		var limits windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
		limits.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE
		_, err = windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation,
			uintptr(unsafe.Pointer(&limits)), uint32(unsafe.Sizeof(limits)))
	}
	if err == nil {
		err = start()
	}
	// This takes less time than the new process needs to start one itself.
	var assigned error
	if err == nil {
		err = g.Cmd.Process.WithHandle(func(process uintptr) {
			if all, err := together(); err == nil && !g.Own {
				_ = windows.AssignProcessToJobObject(all, windows.Handle(process)) // before its own, which is then inside that one
			}
			assigned = windows.AssignProcessToJobObject(job, windows.Handle(process))
		})
	}
	if err = errors.Join(err, assigned); err != nil {
		if g.Cmd.Process != nil {
			_ = g.Cmd.Process.Kill()
			_ = g.Cmd.Wait()
		}
		return errors.Join(err, windows.CloseHandle(job))
	}
	g.job = job
	return nil
}

// together has the programs of all groups but the operator's own, so that one limit counts for them.
var together = sync.OnceValues(func() (windows.Handle, error) { return windows.CreateJobObject(nil, nil) })

// CapProcessor keeps the programs of all these groups together below a share of the
// processor, also those that run already. 1 is no limit.
func CapProcessor(share float64) error {
	job, err := together()
	if err != nil {
		return err
	}
	const enable, hardCap = 0x1, 0x4
	var rate struct{ flags, of10000 uint32 } // JOBOBJECT_CPU_RATE_CONTROL_INFORMATION
	if share < 1 {
		rate.flags, rate.of10000 = enable|hardCap, uint32(max(1, share*10000))
	}
	_, err = windows.SetInformationJobObject(job, windows.JobObjectCpuRateControlInformation, uintptr(unsafe.Pointer(&rate)), uint32(unsafe.Sizeof(rate)))
	return err
}

// AgentsUsed is how much time of the processor all these programs have used.
func AgentsUsed() time.Duration {
	var info struct { // JOBOBJECT_BASIC_ACCOUNTING_INFORMATION
		user, kernel, _, _ int64 // in 100 ns
		_                  [4]uint32
	}
	if job, err := together(); err == nil {
		_ = windows.QueryInformationJobObject(job, windows.JobObjectBasicAccountingInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)), nil)
	}
	return time.Duration(info.user+info.kernel) * 100
}

// End ends every process of the group, also those the command left running.
func (g *Group) End() error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.job == 0 {
		return nil
	}
	job := g.job
	g.job = 0
	return windows.CloseHandle(job)
}
