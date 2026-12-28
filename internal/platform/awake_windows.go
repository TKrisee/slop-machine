package platform

import (
	"runtime"
	"syscall"
)

const (
	esContinuous     = 0x80000000
	esSystemRequired = 0x00000001
)

// holdAwake asks Windows to stay awake with SetThreadExecutionState. The
// request belongs to one locked thread and ends when it clears it or the app
// exits. The returned function has it cleared and waits for that.
func holdAwake() (func(), error) {
	set := syscall.NewLazyDLL("kernel32.dll").NewProc("SetThreadExecutionState")
	if err := set.Find(); err != nil {
		return nil, err
	}
	release, ended := make(chan struct{}), make(chan struct{})
	started := make(chan error, 1)
	go func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(ended)
		if previous, _, err := set.Call(esContinuous | esSystemRequired); previous == 0 {
			started <- err
			return
		}
		started <- nil
		<-release
		_, _, _ = set.Call(esContinuous)
	}()
	if err := <-started; err != nil {
		return nil, err
	}
	return func() {
		close(release)
		<-ended
	}, nil
}
