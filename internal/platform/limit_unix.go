//go:build !windows

package platform

import (
	"os"
	"sync"
	"time"
)

// agents finds the programs of all groups but the operator's own, and how much
// of the processor they use.
var agents = &programTree{first: map[int]bool{}}

type programTree struct {
	mu    sync.Mutex
	first map[int]bool // the first programs of new groups; true for an agent itself
	seen  map[int]program
	used  time.Duration
	stop  chan struct{} // ends keepBelow
}

type program struct {
	parent int
	group  int           // as the system has them
	start  int64         // tells it from a later program with the same number
	agent  bool          // itself
	used   time.Duration // of the processor, also by its ended children
	lately time.Duration // of that, since the last look
}

// AgentsUsed is how much time of the processor all these programs have used.
func AgentsUsed() time.Duration {
	agents.mu.Lock()
	defer agents.mu.Unlock()
	if agents.stop == nil { // or keepBelow looks often enough
		agents.look()
	}
	return agents.used
}

// look finds these programs and adds up what they used since the last time. One
// that is known stays, also when its parent has ended. The caller holds mu.
func (a *programTree) look() {
	all, now, self := programs(), map[int]program{}, os.Getpid()
	groups := map[int]bool{} // for those whose parent ended before it was seen
	for _, p := range a.seen {
		groups[p.group] = p.group != all[self].group
	}
	for pid := range a.first {
		groups[pid] = true
	}
	var ours func(pid int) bool
	ours = func(pid int) bool {
		if _, found := now[pid]; found {
			return true
		}
		p, runs := all[pid]
		if !runs || pid == self {
			return false
		}
		before := a.seen[pid]
		p.agent = before.agent
		if before.start != p.start {
			agent, first := a.first[pid]
			if !(first && p.parent == self) && !groups[p.group] && !(p.parent > 1 && ours(p.parent)) {
				return false
			}
			before, p.agent = program{}, first && agent
			joined(pid)
		}
		if used, err := processorTime(pid); err == nil {
			p.used = used
		} else { // it has just ended
			p.used = before.used
		}
		p.lately = p.used - before.used
		now[pid] = p
		return true
	}
	for pid := range all {
		ours(pid)
	}
	for _, p := range now {
		a.used += p.lately
	}
	// What an ended program had used counts for the one above it from now on.
	ended := func(pid int) bool { p, was := a.seen[pid]; return was && now[pid].start != p.start }
	for pid, p := range a.seen {
		if !ended(pid) {
			continue
		}
		above := p.parent
		for ended(above) {
			above = a.seen[above].parent
		}
		if _, there := now[above]; there {
			a.used -= p.used
		}
	}
	clear(a.first)
	a.seen = now
}
