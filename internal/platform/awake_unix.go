//go:build !windows

package platform

import (
	"os"
	"os/exec"
	"strconv"
)

// holdAwake runs the system's own sleep blocker: caffeinate on macOS,
// systemd-inhibit elsewhere. Both also end when the app's process does. The
// returned function ends it and waits for that.
func holdAwake() (func(), error) {
	argv := awakeCommand(strconv.Itoa(os.Getpid()))
	cmd := exec.Command(argv[0], argv[1:]...)
	group := NewGroup(cmd)
	if err := group.Start(); err != nil {
		return nil, err
	}
	ended := make(chan struct{})
	go func() {
		_ = cmd.Wait()
		close(ended)
	}()
	return func() {
		select {
		case <-ended: // by itself, and its group's number can be another's now
		default:
			_ = group.End()
			<-ended
		}
	}, nil
}
