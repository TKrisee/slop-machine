package platform

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/sys/unix"
)

// allowed are the cores these programs may run on, guarded by agents.mu.
var allowed unix.CPUSet

var whole = sync.OnceValues(func() (cores unix.CPUSet, err error) { return cores, unix.SchedGetaffinity(os.Getpid(), &cores) })

// CapProcessor keeps the programs of all these groups on a share of the cores,
// also those that run already. 1 is no limit.
func CapProcessor(share float64) error {
	a := agents
	a.mu.Lock()
	defer a.mu.Unlock()
	cores, err := whole()
	if err != nil {
		return err
	}
	for core, more := 0, max(1, int(share*float64(cores.Count())+0.5)); core < len(cores)*64; core++ {
		if !cores.IsSet(core) {
			continue
		}
		if more--; more < 0 {
			cores.Clear(core)
		}
	}
	allowed = cores
	for range 2 { // also those that start meanwhile
		a.look()
		for pid := range a.seen {
			pin(pid)
		}
	}
	if share >= 1 {
		allowed = unix.CPUSet{}
	}
	return nil
}

// joined is for a program that look has just found: one that something else has
// started, or that began while the limit changed.
func joined(pid int) {
	if allowed.Count() != 0 {
		pin(pid)
	}
}

// pin moves all threads of a program to these cores. What it starts stays there.
func pin(pid int) {
	threads, _ := os.ReadDir(filepath.Join("/proc", strconv.Itoa(pid), "task"))
	for _, thread := range threads {
		if id, err := strconv.Atoi(thread.Name()); err == nil {
			_ = unix.SchedSetaffinity(id, &allowed)
		}
	}
}

// start begins it on these cores: a new program has those of the thread that
// starts it.
func (g *Group) start() error {
	agents.mu.Lock()
	cores := allowed
	agents.mu.Unlock()
	if g.Own || cores.Count() == 0 {
		return g.Cmd.Start()
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	var before unix.CPUSet
	if unix.SchedGetaffinity(0, &before) == nil && unix.SchedSetaffinity(0, &cores) == nil {
		defer func() { _ = unix.SchedSetaffinity(0, &before) }()
	}
	return g.Cmd.Start()
}

func programs() map[int]program {
	folders, _ := os.ReadDir("/proc")
	all := map[int]program{}
	for _, folder := range folders {
		if pid, err := strconv.Atoi(folder.Name()); err == nil {
			if stat, err := readStat(pid); err == nil {
				all[pid] = program{parent: int(stat[1]), group: int(stat[2]), start: stat[19]}
			}
		}
	}
	return all
}

// processorTime is what a program and its ended children have used.
func processorTime(pid int) (time.Duration, error) {
	stat, err := readStat(pid)
	if err != nil {
		return 0, err
	}
	return time.Duration(stat[11]+stat[12]+stat[13]+stat[14]) * (time.Second / 100), nil
}

// readStat has the numbers after a program's name, see proc_pid_stat(5).
func readStat(pid int) ([20]int64, error) {
	var numbers [20]int64
	line, err := os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "stat"))
	if err != nil {
		return numbers, err
	}
	fields := strings.Fields(string(line[strings.LastIndexByte(string(line), ')')+1:]))
	if len(fields) < len(numbers) {
		return numbers, errors.New("the system gave no such line")
	}
	for i := range numbers {
		numbers[i], _ = strconv.ParseInt(fields[i], 10, 64) // the first is a letter
	}
	return numbers, nil
}
