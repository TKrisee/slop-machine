package platform

import (
	"runtime"
	"sync"
	"time"

	"github.com/ebitengine/purego"
	"golang.org/x/sys/unix"
)

// CapProcessor keeps the programs of all these groups together at a share of the
// processor. 1 is no limit.
func CapProcessor(share float64) error {
	a := agents
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.stop != nil {
		close(a.stop)
		a.stop = nil
	}
	if share < 1 {
		a.look()
		a.stop = make(chan struct{})
		go a.keepBelow(share*float64(runtime.NumCPU()), a.stop)
	}
	return nil
}

// macOS has no such limit. But a program in the background mode of the system has
// only its efficiency cores, and those only when nothing else wants them. So
// whenever the programs have used more than their cores allow, the busy ones spend
// some slices in it. Unlike a stopped program, no shell takes one for ended, and
// should this app be killed, it goes on, if slowly.
const slice, longestSlow = 100 * time.Millisecond, 20

func (a *programTree) keepBelow(cores float64, stop <-chan struct{}) {
	tick := time.NewTicker(slice)
	defer tick.Stop()
	left, slow, last := 0.0, 0, time.Now() // left is what they may still use, in seconds
	for {
		select {
		case <-stop:
			for range 2 { // also those that a slow one starts meanwhile
				a.mu.Lock()
				a.look()
				a.background(false)
				a.mu.Unlock()
				time.Sleep(slice)
			}
			return
		case <-tick.C:
		}
		a.mu.Lock()
		before := a.used
		a.look()
		passed := time.Since(last)
		last = last.Add(passed)
		left = min(left+cores*passed.Seconds()-(a.used-before).Seconds(), cores*2*slice.Seconds())
		if slow == longestSlow { // the agents themselves can use more than that
			left = 0
		}
		if left < 0 {
			slow++
		} else {
			slow = 0
		}
		a.background(slow > 0)
		a.mu.Unlock()
	}
}

// background moves the busy programs there, or all of them back. A program begins
// where the one that started it is. The agents themselves stay out of it.
func (a *programTree) background(on bool) {
	const process, background = 4, 0x1000 // PRIO_DARWIN_PROCESS, PRIO_DARWIN_BG
	for pid, p := range a.seen {
		if !on {
			_ = unix.Setpriority(process, pid, 0)
		} else if p.lately > slice/100 && !p.agent {
			_ = unix.Setpriority(process, pid, background)
		}
	}
}

func (g *Group) start() error { return g.Cmd.Start() }

func joined(int) {}

func programs() map[int]program {
	list, _ := unix.SysctlKinfoProcSlice("kern.proc.all")
	all := make(map[int]program, len(list))
	for _, p := range list {
		all[int(p.Proc.P_pid)] = program{parent: int(p.Eproc.Ppid), group: int(p.Eproc.Pgid), start: p.Proc.P_starttime.Nano()}
	}
	return all
}

// usage is struct rusage_info_v1.
type usage struct {
	_                            [16]byte
	user, system                 uint64
	_                            [8]uint64
	childrenUser, childrenSystem uint64
	_                            [4]uint64
}

var kernel = sync.OnceValue(func() (calls struct {
	usage func(pid, version int32, into *usage) int32
	unit  float64 // of its times, in nanoseconds
}) {
	lib, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_LAZY|purego.RTLD_GLOBAL)
	if err != nil {
		return calls
	}
	var timebase func(*[2]uint32) int32
	purego.RegisterLibFunc(&calls.usage, lib, "proc_pid_rusage")
	purego.RegisterLibFunc(&timebase, lib, "mach_timebase_info")
	var unit [2]uint32
	timebase(&unit)
	calls.unit = float64(unit[0]) / float64(unit[1])
	return calls
})

// processorTime is what a program and its ended children have used.
func processorTime(pid int) (time.Duration, error) {
	var u usage
	calls := kernel()
	if calls.usage == nil || calls.usage(int32(pid), 1, &u) != 0 {
		return 0, unix.ESRCH
	}
	return time.Duration(float64(u.user+u.system+u.childrenUser+u.childrenSystem) * calls.unit), nil
}
