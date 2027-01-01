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
	Cmd   *exec.Cmd
	Own   bool // the operator started it, so the agents' limit doesn't count for it
	Agent bool // it is an agent, which the limit doesn't slow down, only what it starts
}

// NewGroup puts cmd in a session and group of its own once Start runs it.
func NewGroup(cmd *exec.Cmd) *Group {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	return &Group{Cmd: cmd}
}

func (g *Group) Start() error {
	if err := g.start(); err != nil {
		return err
	}
	return g.Hold()
}

// Hold is for a command that something else has started just now.
func (g *Group) Hold() error {
	if !g.Own {
		agents.mu.Lock()
		defer agents.mu.Unlock()
		agents.first[g.Cmd.Process.Pid] = g.Agent
	}
	return nil
}

// End ends every process of the group, also those the command left running.
func (g *Group) End() error {
	if err := syscall.Kill(-g.Cmd.Process.Pid, syscall.SIGKILL); !errors.Is(err, syscall.ESRCH) {
		return err
	}
	return nil
}
