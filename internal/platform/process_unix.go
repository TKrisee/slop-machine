//go:build !windows

package platform

import (
	"errors"
	"os/exec"
	"syscall"
)

// Group is a command and every process it starts, so that all of them can
// be ended together.
type Group struct {
	Cmd *exec.Cmd
	Own bool // the operator started it, so the agents' limit doesn't count for it
}

// NewGroup puts cmd in a session and group of its own once Start runs it.
func NewGroup(cmd *exec.Cmd) *Group {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return &Group{Cmd: cmd}
}

func (g *Group) Start() error { return g.Cmd.Start() }

// Hold is for a command that something else has started just now.
func (g *Group) Hold() error { return nil }

// CapProcessor does nothing: only Windows can keep programs below a share of the
// processor together without rights that the app doesn't have.
func CapProcessor(float64) error { return nil }

// End ends every process of the group, also those the command left running.
func (g *Group) End() error {
	if err := syscall.Kill(-g.Cmd.Process.Pid, syscall.SIGKILL); !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}
