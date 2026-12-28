package bench

import (
	"cmp"
	"slices"
	"time"

	"github.com/TKrisee/slop-machine/internal/store"
)

const (
	// AwayLimit is how long work waits for a computer that can't be reached.
	AwayLimit = 10 * time.Minute
	// taskShare is what a task that was just given takes of a computer's room
	// until the measurement can show what it really takes.
	taskShare = 0.2
	// nearlyEqual is a difference in room that matters less than having the
	// project's files already.
	nearlyEqual = 0.1
)

// Demand is what a part or the Tester needs of the computer that does it.
type Demand struct {
	System          string // a GOOS, or "" for any
	Access          store.Access
	Servers         []string // names of MCP servers
	Provider, Avoid string   // whose model it is, and whose it can't be. "" is anyone
	Installs        bool     // a program that the app installs, which it does only on the main computer
	Not             []string // the computers that turned out not to be able to do it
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

// Choose is the one rule for who gets work. The operator may have chosen a
// computer for the project; when that can't be reached for a while, the main
// one does the work until it is back. Otherwise everyone who can do it counts,
// the main computer too, and the one with the most room gets it, however full
// they are. What only one can do that is away, or where an agent still tries
// the project out, waits for it. What nobody can do as things are goes to the
// main computer, where a card asks the operator for what is missing, unless it
// needs another system.
func Choose(list []Computer, d Demand, a Allocation, now time.Time) (c Chosen) {
	only := slices.IndexFunc(list, func(c Computer) bool { return c.ID == a.Only })
	if only > 0 && !list[only].Reachable {
		if until := GivenUp(list[only], a.Since); until.After(now) {
			return Chosen{Awaited: list[only], Until: until}
		}
		only = 0
	}
	if only >= 0 {
		d.Not = nil // it may be able to by now
	}
	best := 0.0
	for i, computer := range list {
		found, tried := a.Ready[computer.ID]
		why := d.Lacks(computer)
		switch {
		case only >= 0 && i != only:
			why = "the project doesn't run there"
		case why != "" || i == 0 || only == i:
		case d.Installs:
			why = "the app installs the program only on the main computer"
		case tried && !found.Ready:
			why = found.Missing
		case !tried && (d.System == "" || d.System == list[0].System):
			why = "no agent has tried the project there yet"
		}
		if why != "" {
			c.Why = append(c.Why, computer.Name+": "+why)
			continue
		}
		room := computer.Room - taskShare*float64(a.Given[computer.ID])
		if i == 0 || slices.Contains(a.Files, computer.ID) {
			room += nearlyEqual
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
		if only < 0 && !d.Installs && (d.Lacks(there) == "" || computer.Seen.IsZero() && cmp.Or(d.System, computer.System) == computer.System) && found.Ready == tried && until.After(now) && until.After(c.Until) {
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

// Beyond reports whether one of these computers can take work that ran into a
// usage limit on c. All have the same accounts, so that is only one where a
// provider is signed in that c doesn't have.
func (d Demand) Beyond(c Computer, list []Computer) bool {
	return slices.ContainsFunc(list, func(other Computer) bool {
		return other.Reachable && cmp.Or(d.System, other.System) == other.System &&
			slices.ContainsFunc(other.Providers, func(name string) bool { return !slices.Contains(c.Providers, name) })
	})
}

// Lacks says what a computer doesn't have of what work needs, or "".
func (d Demand) Lacks(c Computer) string {
	access := c.Access
	if c.System == "windows" { // agents always have the command tool there, see Access.Programs
		access = max(access, store.AccessMedium)
	}
	missing := slices.IndexFunc(d.Servers, func(name string) bool { return !slices.Contains(c.Servers, name) })
	switch {
	case d.System != "" && d.System != c.System:
		return "it has another system"
	case access < d.Access:
		return "its access level is too low"
	case missing >= 0:
		return "it has no connection to " + d.Servers[missing]
	case !c.Reachable:
		return "it can't be reached"
	case slices.Contains(d.Not, c.ID):
		return "it couldn't do this before"
	case !slices.ContainsFunc(c.Providers, func(name string) bool { return name != d.Avoid && (d.Provider == "" || d.Provider == name) }):
		return "nobody is signed in there who could do it"
	case !c.Disk:
		return "it doesn't have enough free disk space"
	}
	return ""
}
