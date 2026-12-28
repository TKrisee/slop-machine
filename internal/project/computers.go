package project

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"slices"
	"time"

	"github.com/TKrisee/slop-machine/internal/bench"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

// Which computer does what. The chat, the plan, combining and the delivery are
// on the main computer. A part, with its checks and its Reviewer, and the
// Tester's run go to one that can do them and has the most room. A part stays
// on its computer. While that one can't be reached the part waits for it,
// without a worker's place, and then another computer goes on from the last
// commit that came here.

const (
	// awayLimit is how long work waits for a computer that can't be reached.
	awayLimit = 10 * time.Minute
	// A task that was just given takes this share of a computer's room until
	// the measurement can show what it really takes.
	taskShare, taskShows = 0.2, 2 * time.Minute
	// nearlyEqual is a difference in room that matters less than having the
	// project's files already.
	nearlyEqual = 0.1
	// mostLost is how often in a row a part's work is lost with its computer
	// before another one gets it. The work itself may be what brings that down.
	mostLost = 3
)

// demand is what a part or the Tester needs of the computer that does it.
type demand struct {
	system          string // a GOOS, or "" for any
	access          store.Access
	servers         []string // names of MCP servers
	provider, avoid string   // whose model it is, and whose it can't be. "" is anyone
	installs        bool     // a program that the app installs, which it does only on the main computer
	not             []string // the computers that turned out not to be able to do it
}

// allocation is what choose knows besides the computers themselves.
type allocation struct {
	only  string                     // the computer the operator chose for the project, or ""
	ready map[string]store.Readiness // what an agent found out on the others
	files []string                   // the others that have the project's files
	given map[string]int             // tasks that were just given out
	since time.Time                  // when the app started: before that nobody was reached
}

// chosen is the computer that gets the work. Without one, awaited is what may
// still come back until then, or nobody can do it. why says it of the others.
type chosen struct {
	bench.Computer
	awaited bench.Computer
	until   time.Time
	why     []string
}

// choose is the one rule for who gets work. The operator may have chosen a
// computer for the project; when that can't be reached for a while, the main
// one does the work until it is back. Otherwise everyone who can do it counts,
// the main computer too, and the one with the most room gets it, however full
// they are. What only one can do that is away, or where an agent still tries
// the project out, waits for it. What nobody can do as things are goes to the
// main computer, where a card asks the operator for what is missing, unless it
// needs another system.
func choose(list []bench.Computer, d demand, a allocation, now time.Time) (c chosen) {
	only := slices.IndexFunc(list, func(c bench.Computer) bool { return c.ID == a.only })
	if only > 0 && !list[only].Reachable {
		if until := givenUp(list[only], a.since); until.After(now) {
			return chosen{awaited: list[only], until: until}
		}
		only = 0
	}
	if only >= 0 {
		d.not = nil // it may be able to by now
	}
	best := 0.0
	for i, computer := range list {
		found, tried := a.ready[computer.ID]
		why := d.lacks(computer)
		switch {
		case only >= 0 && i != only:
			why = "the project doesn't run there"
		case why != "" || i == 0 || only == i:
		case d.installs:
			why = "the app installs the program only on the main computer"
		case tried && !found.Ready:
			why = found.Missing
		case !tried && (d.system == "" || d.system == list[0].System):
			why = "no agent has tried the project there yet"
		}
		if why != "" {
			c.why = append(c.why, computer.Name+": "+why)
			continue
		}
		room := computer.Room - taskShare*float64(a.given[computer.ID])
		if i == 0 || slices.Contains(a.files, computer.ID) {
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
		there, until := computer, givenUp(computer, a.since)
		there.Reachable = true
		found, tried := a.ready[computer.ID]
		if only < 0 && !d.installs && (d.lacks(there) == "" || computer.Seen.IsZero() && cmp.Or(d.system, computer.System) == computer.System) && found.Ready == tried && until.After(now) && until.After(c.until) {
			c.awaited, c.until = computer, until
		}
	}
	if c.until.IsZero() && only <= 0 && (d.system == "" || d.system == list[0].System) {
		c.Computer = list[0]
	}
	return c
}

// givenUp is when work stops waiting for a computer that can't be reached. An
// app that has just started gives them time to connect again.
func givenUp(c bench.Computer, started time.Time) time.Time {
	if started.After(c.Seen) {
		return started.Add(awayLimit)
	}
	return c.Seen.Add(awayLimit)
}

// lacks says what a computer doesn't have of what work needs, or "".
func (d demand) lacks(c bench.Computer) string {
	access := c.Access
	if c.System == "windows" { // agents always have the command tool there, see Access.Programs
		access = max(access, store.AccessMedium)
	}
	missing := slices.IndexFunc(d.servers, func(name string) bool { return !slices.Contains(c.Servers, name) })
	switch {
	case d.system != "" && d.system != c.System:
		return "it has another system"
	case access < d.access:
		return "its access level is too low"
	case missing >= 0:
		return "it has no connection to " + d.servers[missing]
	case !c.Reachable:
		return "it can't be reached"
	case slices.Contains(d.not, c.ID):
		return "it couldn't do this before"
	case !slices.ContainsFunc(c.Providers, func(name string) bool { return name != d.avoid && (d.provider == "" || d.provider == name) }):
		return "nobody is signed in there who could do it"
	case !c.Disk:
		return "it doesn't have enough free disk space"
	}
	return ""
}

// demand is what a part needs of its computer.
func (s *projectState) demand(part partSpec) demand {
	d := demand{system: part.System}
	if part.Model != nil {
		d.provider, _ = bench.SplitModel(*part.Model)
	}
	if part.Image {
		d.provider = "codex"
	}
	for _, need := range part.AccessNeeds {
		d.access = max(d.access, map[string]store.Access{"outside_sandbox": store.AccessMedium, "home_folder": store.AccessHigh, "full_access": store.AccessFull}[need.Access])
		d.installs = d.installs || need.Program != ""
	}
	for _, need := range part.Needs {
		if need.Role == "worker" {
			d.servers = append(d.servers, need.Server)
		}
	}
	known := s.known(part.ID)
	d.not = known.not
	if known.limited != nil {
		d.provider, d.avoid = "", known.limited.Provider
	}
	return d
}

// partFacts is what turned out about a part, or a computer, since the app started.
type partFacts struct {
	limited  *modelOutcomeError // its usage limit, for its next attempt only
	not      []string           // the computers that couldn't do it
	lacked   []accessRequest    // what it needs, as it turned out there
	lost     int                // how often in a row its computer went away, or parts couldn't go on there
	gone     string             // the path of its folder that isn't there any more
	waitsFor string             // what it is shown to wait for
}

// known is what turned out about a part, after the changes.
func (s *projectState) known(id string, changes ...func(*partFacts)) partFacts {
	s.mu.Lock()
	defer s.mu.Unlock()
	facts := s.facts[id]
	for _, change := range changes {
		change(&facts)
	}
	if s.facts == nil {
		s.facts = map[string]partFacts{}
	}
	s.facts[id] = facts
	return facts
}

// computers lists the computers that share the work. The first is this one.
func (e *Engine) computers() []bench.Computer {
	here := bench.Computer{ID: store.MainComputer, System: runtime.GOOS}
	list := []bench.Computer{here}
	if e.cfg.Computers != nil {
		list = slices.Clone(e.cfg.Computers.List())
	}
	list[0].Bench, list[0].Reachable = e.local, true
	return list
}

// ownRules fills in what the project's workers may use on the main computer.
func (e *Engine) ownRules(ctx context.Context, projectID string, here *bench.Computer) error {
	own, err := e.cfg.Store.ProjectWorkspace(ctx, projectID)
	servers, serversErr := e.cfg.Store.MCPPermissionServers(ctx, projectID)
	here.Access, here.Servers = own.Access, nil
	for _, server := range servers {
		if server.Roles.Worker {
			here.Servers = append(here.Servers, server.Name)
		}
	}
	return errors.Join(err, serversErr)
}

// computerView is what the Lead knows of a computer that shares the work.
type computerView struct {
	Name        string   `json:"name"`
	System      string   `json:"system"`
	Connections []string `json:"connections,omitempty"`
	Away        bool     `json:"away,omitempty"` // it can't be reached now
}

// computerViews lists those that can do the project's work, or nothing when
// only this one can.
func (e *Engine) computerViews(ctx context.Context, projectID string, settings store.Settings) (views []computerView, err error) {
	list := e.computers()
	if len(list) == 1 {
		return nil, nil
	}
	if err := e.ownRules(ctx, projectID, &list[0]); err != nil {
		return nil, err
	}
	for _, c := range list {
		if only := settings.ProjectComputers[projectID]; only == "" || only == c.ID {
			views = append(views, computerView{c.Name, c.System, c.Servers, !c.Reachable})
		}
	}
	return views, nil
}

// validateSystems refuses a part for a system that no computer has.
func (e *Engine) validateSystems(next *plan) error {
	if next == nil {
		return nil
	}
	for _, part := range next.Parts {
		if part.System != "" && !slices.ContainsFunc(e.computers(), func(c bench.Computer) bool { return c.System == part.System }) {
			return fmt.Errorf("part %s: none of the customer's computers has the system %s, so leave system null", part.ID, part.System)
		}
	}
	return nil
}

// computersChanged closes once a computer comes or goes, or can do something else.
func (e *Engine) computersChanged() <-chan struct{} {
	if e.cfg.Computers == nil {
		return nil
	}
	return e.cfg.Computers.Changed()
}

// computer is one of them, and whether it is still one. "" is this one.
func (e *Engine) computer(id string) (bench.Computer, bool) {
	list := e.computers()
	i := slices.IndexFunc(list, func(c bench.Computer) bool { return c.ID == cmp.Or(id, store.MainComputer) })
	if i < 0 {
		return bench.Computer{ID: id, Name: "The other computer"}, false
	}
	return list[i], true
}

// benchOf is where a folder is. A computer that was removed is away for good.
func (e *Engine) benchOf(tree workspace.Worktree) (bench.Bench, error) {
	if c, listed := e.computer(tree.On); listed {
		return c.Bench, nil
	}
	return nil, bench.ErrAway
}

// computerName is what a member's row says of where it works: nothing on the
// main computer.
func (e *Engine) computerName(on string) string {
	if on == "" {
		return ""
	}
	c, _ := e.computer(on)
	return c.Name
}

// chooseFor is choose with what is known now. The work counts as given once
// it is asked for with give.
func (e *Engine) chooseFor(ctx context.Context, projectID string, d demand, files []string, give bool) (chosen, error) {
	list := e.computers()
	if len(list) == 1 && (d.system == "" || d.system == list[0].System) {
		return chosen{Computer: list[0]}, nil
	}
	settings, err := e.cfg.Store.Settings(ctx)
	if err := errors.Join(err, e.ownRules(ctx, projectID, &list[0])); err != nil {
		return chosen{}, err
	}
	e.activeMu.Lock()
	defer e.activeMu.Unlock()
	given := map[string]int{}
	for id, times := range e.tasks { // those that the measured room can't show yet
		e.tasks[id] = slices.DeleteFunc(times, func(at time.Time) bool { return time.Since(at) > taskShows })
		given[id] = len(e.tasks[id])
	}
	c := choose(list, d, allocation{only: settings.ProjectComputers[projectID], ready: settings.ProjectReadiness[projectID], files: files, given: given, since: e.since}, time.Now())
	if give {
		if c.ID != "" {
			e.tasks[c.ID] = append(e.tasks[c.ID], time.Now()) // under the same lock as the choice, for the next one
		}
		slog.Debug("a computer for a task", "project", projectID, "taken", c.Name, "room", c.Room, "just given", given[c.ID], "waits for", c.awaited.Name, "not", c.why)
	}
	return c, nil
}

// gave counts work that goes on where it was before.
func (e *Engine) gave(computer string) {
	e.activeMu.Lock()
	defer e.activeMu.Unlock()
	e.tasks[computer] = append(e.tasks[computer], time.Now())
}

// partComputer chooses the computer for a part that begins, or that can't go
// on where it was.
func (e *Engine) partComputer(ctx context.Context, s *projectState, part partSpec, give bool) (chosen, error) {
	s.mu.Lock()
	var files []string
	for _, tree := range s.Attempts {
		files = append(files, tree.On)
	}
	for _, receipt := range s.Completed {
		files = append(files, receipt.Attempt.On)
	}
	s.mu.Unlock()
	return e.chooseFor(ctx, s.ProjectID, s.demand(part), files, give)
}

// awaited is the computer a part waits for before it can start, and until
// when: the one with its work, or the one that has to do it.
func (e *Engine) awaited(ctx context.Context, s *projectState, part partSpec) (bench.Computer, time.Time, error) {
	s.mu.Lock()
	tree := s.Attempts[part.ID]
	s.mu.Unlock()
	stays, err := e.stays(ctx, s, part, tree)
	if err != nil {
		return bench.Computer{}, time.Time{}, err
	}
	if on, listed := e.computer(tree.On); stays && listed {
		if on.Reachable {
			return bench.Computer{}, time.Time{}, nil
		}
		if until := givenUp(on, e.since); until.After(time.Now()) {
			return on, until, nil
		}
	}
	c, err := e.partComputer(ctx, s, part, false)
	return c.awaited, c.until, err
}

// stays reports whether a part can go on in its folder. What couldn't be done
// on the computer that the operator chose may be possible there by now.
func (e *Engine) stays(ctx context.Context, s *projectState, part partSpec, tree workspace.Worktree) (bool, error) {
	settings, err := e.cfg.Store.Settings(ctx)
	if err != nil {
		return false, err
	}
	on, _ := e.computer(tree.On)
	known := s.known(part.ID)
	return tree.Path != "" && tree.Path != known.gone && (part.System == "" || part.System == on.System) &&
		(settings.ProjectComputers[s.ProjectID] == on.ID || !slices.Contains(known.not, on.ID)), nil
}

// awaitedParts counts the parts that wait for a computer. The Lead can't start
// anything in their place.
func (e *Engine) awaitedParts(ctx context.Context, s *projectState) (count int) {
	for _, part := range readyParts(s.Plan, s.Completed) {
		if _, until, err := e.awaited(ctx, s, part); err == nil && !until.IsZero() {
			count++
		}
	}
	return count
}

// withoutAwaited takes out the parts that wait for a computer, and says so in
// "At work". next is when the first of them stops waiting.
func (e *Engine) withoutAwaited(ctx context.Context, s *projectState, ready []partSpec) (now []partSpec, next time.Time, err error) {
	for _, part := range ready {
		c, until, err := e.awaited(ctx, s, part)
		if err != nil {
			return nil, next, err
		}
		note := "" // it may still wait for a worker's place
		if until.IsZero() {
			now = append(now, part)
		} else {
			note = "Waits for " + c.Name + ", which can’t be reached now"
			if c.Reachable {
				note = "Waits for " + c.Name + ", where an agent finds out if it can work on this project"
			}
			if next.IsZero() || until.Before(next) {
				next = until
			}
		}
		if s.known(part.ID).waitsFor == note {
			continue
		}
		s.known(part.ID, func(f *partFacts) { f.waitsFor = note })
		if err := e.partProgress(ctx, s, part, "queued", note, workspace.Worktree{}, "", ""); err != nil {
			return nil, next, err
		}
	}
	return now, next, nil
}

// notThere settles a part that stopped because of its computer and not
// because of the work, and reports whether it did. The part then starts again
// by itself: there, once the computer is back, or on another one. It is no
// failure of the part's.
func (e *Engine) notThere(ctx context.Context, s *projectState, item *startedPart) (bool, error) {
	r := &item.result
	err := errors.Join(r.err, item.setup)
	if item.on == "" || err == nil {
		return false, nil
	}
	c, _ := e.computer(item.on)
	again := func() (bool, error) {
		return true, e.partProgress(ctx, s, r.part, "queued", "", r.tree, r.provider, r.model)
	}
	settings, settingsErr := e.cfg.Store.Settings(ctx)
	only := settings.ProjectComputers[s.ProjectID] == item.on
	limited := len(limitedProviders(err)) != 0
	missing := "" // for the settings or the Lead
	var need *accessNeed
	switch {
	case errors.Is(err, bench.ErrAway) || errors.Is(err, bench.ErrGone) || !c.Reachable && !errors.Is(err, errBlocked):
		if s.known(r.part.ID, func(f *partFacts) { f.lost++ }).lost < mostLost {
			return again()
		}
		missing = "It went away again and again during this work."
	case errors.As(err, &need):
		missing = "The work there needs " + cmp.Or(need.what, "something that isn't there") + "."
		// One part's tool says nothing about the project, but the third part in a row does.
		if s.known(item.on, func(f *partFacts) { f.lost++ }).lost >= mostLost || only {
			_ = e.cfg.Store.SaveReadiness(ctx, s.ProjectID, item.on, store.Readiness{Missing: missing, At: time.Now()}) // the computer may have been removed
		}
	case e.switchProvider(ctx, s, *r):
		return again()
	case r.workerName != "" && !limited: // its worker began, so this is about the work
		return false, nil
	}
	if settingsErr != nil || only && missing == "" {
		return false, settingsErr
	}
	before := s.known(r.part.ID)
	s.known(r.part.ID, func(f *partFacts) {
		f.not, f.lost, f.limited = append(f.not, item.on), 0, nil // other computers have accounts of their own
		if need != nil && need.access != "program" {
			f.lacked = append(f.lacked, accessRequest{Access: need.access, What: need.what})
		}
	})
	if only { // no card on the main computer can change that
		r.err = fmt.Errorf("%w on %s, the computer the customer chose for all of the project's work. %s They can change that computer, or in the project's settings which one does the work", errBlocked, c.Name, missing)
		return false, nil
	}
	if limited {
		if next, err := e.partComputer(ctx, s, r.part, false); err != nil || next.ID == "" { // the project waits for the allowance there
			s.known(r.part.ID, func(f *partFacts) { *f = before })
			return false, err
		}
	}
	slog.Warn("A part goes to another computer", "project", s.ProjectID, "part", r.part.ID, "from", c.Name, "error", err)
	return again()
}
