package project

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"runtime"
	"slices"
	"strings"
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
	// taskShows is when the measured room shows what a task that was just given takes.
	taskShows = 2 * time.Minute
	// mostLost is how often in a row a part's work is lost with its computer
	// before another one gets it. The work itself may be what brings that down.
	mostLost = 3
)

// demand is what a part needs of its computer.
func (s *projectState) demand(part partSpec) bench.Demand {
	d := bench.Demand{System: part.System}
	if part.Model != nil {
		d.Provider, _ = bench.SplitModel(*part.Model)
	}
	if part.Image {
		d.Provider = "codex"
	}
	for _, need := range part.AccessNeeds {
		d.Access = max(d.Access, map[string]store.Access{"outside_sandbox": store.AccessMedium, "home_folder": store.AccessHigh, "full_access": store.AccessFull}[need.Access])
		d.Installs = d.Installs || need.Program != ""
	}
	for _, need := range part.Needs {
		if need.Role == "worker" {
			d.Servers = append(d.Servers, need.Server)
		}
	}
	known := s.known(part.ID)
	d.Not = known.not
	if known.limited != nil {
		d.Provider, d.Avoid = "", known.limited.Provider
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
	to       string             // the ID of the computer it is on its way to, until its folder is there
	waited   []string           // the computers it left because its turn didn't come
	moved    bool               // its folder is new on another computer, so only what Git keeps is there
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
	list := []bench.Computer{{ID: store.MainComputer, System: runtime.GOOS}}
	if e.cfg.Computers != nil {
		list = slices.Clone(e.cfg.Computers.List())
	}
	list[0].Bench, list[0].Reachable = e.local, true
	return list
}

// ownRules fills in what the project's workers may use on the main computer, and
// its web servers on the others, where they win over one of the same name.
func (e *Engine) ownRules(ctx context.Context, projectID string, list []bench.Computer) error {
	own, err := e.cfg.Store.ProjectWorkspace(ctx, projectID)
	servers, serversErr := e.cfg.Store.MCPPermissionServers(ctx, projectID)
	list[0].Access, list[0].Servers = own.Access, nil
	for _, server := range servers {
		for i, c := range list {
			if server.Roles.Worker != store.MCPOff && (i == 0 || server.Web) {
				list[i].Servers = append(slices.DeleteFunc(slices.Clone(c.Servers), func(own string) bool { return strings.EqualFold(own, server.Name) }), server.Name)
			}
		}
	}
	return errors.Join(err, serversErr)
}

// computerView is what the Lead knows of a computer that shares the work.
type computerView struct {
	Name        string   `json:"name"`
	System      string   `json:"system"`
	Connections []string `json:"connections,omitempty"`
	Away        bool     `json:"away,omitempty"`  // it can't be reached now
	Parts       []string `json:"parts,omitempty"` // begun there, not finished
}

// computerViews lists those that can do the project's work, or nothing when
// only this one can.
func (e *Engine) computerViews(ctx context.Context, s *projectState, settings store.Settings) (views []computerView, err error) {
	list := e.computers()
	if len(list) == 1 {
		return nil, nil
	}
	if err := e.ownRules(ctx, s.ProjectID, list); err != nil {
		return nil, err
	}
	begun := map[string][]string{}
	s.mu.Lock()
	for id, tree := range s.Attempts {
		begun[cmp.Or(tree.On, store.MainComputer)] = append(begun[cmp.Or(tree.On, store.MainComputer)], id)
	}
	s.mu.Unlock()
	for _, c := range list {
		if only := settings.ProjectComputers[s.ProjectID]; only == "" || only == c.ID {
			views = append(views, computerView{c.Name, c.System, c.Servers, !c.Reachable, slices.Sorted(slices.Values(begun[c.ID]))})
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
func (e *Engine) chooseFor(ctx context.Context, projectID string, d bench.Demand, files []string, give bool) (bench.Chosen, error) {
	list := e.computers()
	if len(list) == 1 && (d.System == "" || d.System == list[0].System) {
		return bench.Chosen{Computer: list[0]}, nil
	}
	settings, err := e.cfg.Store.Settings(ctx)
	if err := errors.Join(err, e.ownRules(ctx, projectID, list)); err != nil {
		return bench.Chosen{}, err
	}
	e.activeMu.Lock()
	defer e.activeMu.Unlock()
	given := map[string]int{}
	for id, times := range e.tasks { // those that the measured room can't show yet
		e.tasks[id] = slices.DeleteFunc(times, func(at time.Time) bool { return time.Since(at) > taskShows })
		given[id] = len(e.tasks[id])
	}
	c := bench.Choose(list, d, bench.Allocation{Only: settings.ProjectComputers[projectID], Ready: settings.ProjectReadiness[projectID], Files: files, Given: given, Since: e.since}, time.Now())
	if give {
		if c.ID != "" {
			e.tasks[c.ID] = append(e.tasks[c.ID], time.Now()) // under the same lock as the choice, for the next one
		}
		slog.Debug("a computer for a task", "project", projectID, "taken", c.Name, "room", c.Room, "just given", given[c.ID], "waits for", c.Awaited.Name, "not", c.Why)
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
func (e *Engine) partComputer(ctx context.Context, s *projectState, part partSpec, give bool) (bench.Chosen, error) {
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
		if on.Reachable && tree.Has(selectedSubmodules(part)) {
			return bench.Computer{}, time.Time{}, nil
		}
		if until := bench.GivenUp(on, e.since); !on.Reachable && until.After(time.Now()) {
			return on, until, nil
		}
	}
	c, err := e.partComputer(ctx, s, part, false)
	return c.Awaited, c.Until, err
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

// freer is the computer where a part goes on that only waits for its turn, if
// there is one: it can do the part and has at least two fewer of the project's
// unfinished parts, or none at all when the part hasn't waited there before. So
// they spread out and don't go back and forth.
func (e *Engine) freer(ctx context.Context, s *projectState, part partSpec) (bench.Computer, error) {
	d, on := s.demand(part), map[string]int{}
	s.mu.Lock()
	here := cmp.Or(s.Attempts[part.ID].On, store.MainComputer)
	for id, tree := range s.Attempts {
		if to := s.facts[id].to; to != "" && id != part.ID { // it is on its way
			on[to]++
		} else {
			on[cmp.Or(tree.On, store.MainComputer)]++
		}
	}
	s.mu.Unlock()
	d.Not = slices.Clone(d.Not)
	waited := s.known(part.ID).waited
	for _, c := range e.computers() {
		if on[c.ID]+2 > on[here] && (on[c.ID] != 0 || slices.Contains(waited, c.ID)) {
			d.Not = append(d.Not, c.ID)
		}
	}
	c, err := e.chooseFor(ctx, s.ProjectID, d, nil, false)
	if err != nil || c.ID == "" || d.Lacks(c.Computer) != "" {
		return bench.Computer{}, err
	}
	return c.Computer, nil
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
