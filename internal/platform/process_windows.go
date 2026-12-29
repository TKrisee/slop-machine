package platform

import (
	"errors"
	"os/exec"
	"sync"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Group is a command and every process it starts, so that all of them can
// be ended together. It is a job object, which Windows also ends when the
// app itself ends.
type Group struct {
	Cmd *exec.Cmd
	mu  sync.Mutex
	job windows.Handle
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
