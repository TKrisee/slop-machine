package bench

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/TKrisee/slop-machine/internal/store"
)

const (
	// AwayLimit is how long work waits for a computer that can't be reached.
	AwayLimit = 10 * time.Minute
	// nearlyEqual is the share of its room, or of one task's, that matters less
	// than having the project's files already.
	nearlyEqual = 0.1
)

// Demand is what a part or the Tester needs of the computer that does it.
type Demand struct {
	System          string // a GOOS, or "" for any
	Asked           string // the name of the computer that the operator asked for in the chat, or ""
	Access          store.Access
	Servers         []string          // names of MCP servers
	Programs        []string          // that the app installs for it
	Provider, Avoid string            // whose model it is, and whose it can't be. "" is anyone
	Not             map[string]string // why a computer turned out not to be able to do it, by its ID
}

// Allocation is what Choose knows besides the computers themselves.
type Allocation struct {
	Only  string                     // the computer the operator chose for the project, or ""
	Ready map[string]store.Readiness // what an agent found out on the others
	Files []string                   // the others that have the project's files
	Given map[string]int             // tasks that were just given out
	Since time.Time                  // when the app started: before that nobody was reached
}

// Chosen is the computer that gets the work. Without one, Awaited is what may
// still come back Until then, or nobody can do it. Why says it of the others.
type Chosen struct {
	Computer
	Awaited Computer
	Until   time.Time
	Why     []string
}

// Only is the index of the computer that the operator chose for work, or -1: the
// one asked for in the chat, by its name, before the project's own, by its ID.
func Only(list []Computer, asked, project string) int {
	i := slices.IndexFunc(list, func(c Computer) bool { return asked != "" && strings.EqualFold(c.Name, asked) })
	if i < 0 {
		i = slices.IndexFunc(list, func(c Computer) bool { return c.ID == project })
	}
	return i
}

// Choose is the one rule for who gets work. The operator may have chosen a
// computer for it (Only); when that can't be reached for a while, the main
// one does the work until it is back. Otherwise everyone who can do it counts,
// the main computer too, and the one with the most room gets it, however full
// they are. What only one can do that is away, or where an agent still tries
// the project out, waits for it. What nobody can do as things are goes to the
// main computer, where a card asks the operator for what is missing, unless it
// needs another system.
func Choose(list []Computer, d Demand, a Allocation, now time.Time) (c Chosen) {
	only := Only(list, d.Asked, a.Only)
	if only > 0 && !list[only].Reachable {
		if until := GivenUp(list[only], a.Since); until.After(now) {
			return Chosen{Awaited: list[only], Until: until}
		}
		only = 0
	}
	if only >= 0 {
		d.Not, d.Programs = nil, nil // it may be able to by now
	}
	best := 0.0
	for i, computer := range list {
		found, tried := a.Ready[computer.ID]
		why := d.Lacks(computer)
		switch {
		case only >= 0 && i != only:
			why = "the customer chose another computer"
		case why != "" || i == 0 || only == i:
		case tried && !found.Ready:
			why = found.Missing
		case !tried && (d.System == "" || d.System == list[0].System):
			why = "no agent has tried the project there yet"
		}
		if why != "" {
			c.Why = append(c.Why, computer.Name+": "+why)
			continue
		}
		room := computer.Room - float64(a.Given[computer.ID])
		if i == 0 || slices.Contains(a.Files, computer.ID) {
			room += nearlyEqual * max(room, 1)
		}
		if c.ID == "" || room > best {
			c.Computer, best = computer, room
		}
	}
	if c.ID != "" {
		return c
	}
	for _, computer := range list[1:] { // the only one that can may be away, still tried out, or not heard of since the start
		there, until := computer, GivenUp(computer, a.Since)
		there.Reachable = true
		found, tried := a.Ready[computer.ID]
		if only < 0 && (d.Lacks(there) == "" || computer.Seen.IsZero() && cmp.Or(d.System, computer.System) == computer.System) && found.Ready == tried && until.After(now) && until.After(c.Until) {
			c.Awaited, c.Until = computer, until
		}
	}
	if c.Until.IsZero() && only <= 0 && (d.System == "" || d.System == list[0].System) {
		c.Computer = list[0]
	}
	return c
}

// GivenUp is when work stops waiting for a computer that can't be reached. An
// app that has just started gives them time to connect again.
func GivenUp(c Computer, started time.Time) time.Time {
	if started.After(c.Seen) {
		return started.Add(AwayLimit)
	}
	return c.Seen.Add(AwayLimit)
}

// Lacks says what a computer doesn't have of what work needs, or "".
func (d Demand) Lacks(c Computer) string {
	access := c.Access
	if c.System == "windows" { // agents always have the command tool there, see Access.Programs
		access = max(access, store.AccessMedium)
	}
	missing := slices.IndexFunc(d.Servers, func(name string) bool { return !slices.Contains(c.Servers, name) })
	program := slices.IndexFunc(d.Programs, func(name string) bool { return slices.Contains(c.NoPrograms, name) })
	switch {
	case d.System != "" && d.System != c.System:
		return "it has another system"
	case access < d.Access:
		return "its access level is too low"
	case missing >= 0:
		return "it has no connection to " + d.Servers[missing]
	case !c.Reachable:
		return "it can't be reached"
	case d.Not[c.ID] != "":
		return "it couldn't do this before: " + d.Not[c.ID]
	case program >= 0:
		return "the app couldn't install " + d.Programs[program] + " there"
	case !slices.ContainsFunc(c.Providers, func(name string) bool { return name != d.Avoid && (d.Provider == "" || d.Provider == name) }):
		return "nobody is signed in there who could do it"
	case c.Small:
		return "it has less memory than a task takes"
	case !c.Disk:
		return "it doesn't have enough free disk space"
	}
	return ""
}
