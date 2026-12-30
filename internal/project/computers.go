package project

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"runtime"
	"slices"
	"strings"
	"time"

	"github.com/TKrisee/slop-machine/internal/bench"
	"github.com/TKrisee/slop-machine/internal/mcpproxy"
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
	d := bench.Demand{System: part.System, Asked: part.Computer}
	if part.Model != nil {
		d.Provider, _ = bench.SplitModel(*part.Model)
	}
	if part.Image {
		d.Provider = "codex"
	}
	for _, need := range part.AccessNeeds {
		d.Access = max(d.Access, map[string]store.Access{"outside_sandbox": store.AccessMedium, "home_folder": store.AccessHigh, "full_access": store.AccessFull}[need.Access])
		if need.Program != "" {
			d.Programs = append(d.Programs, need.Program)
		}
	}
	for _, need := range part.Needs {
		if need.Role == "worker" && need.Command == "" { // one that isn't there yet can be anywhere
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
	not      map[string]string  // why a computer couldn't do it, by its ID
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
// its MCP servers on the others, but for those that don't start there. One that is
// off counts too, because a card asks for it (partAccess).
func (e *Engine) ownRules(ctx context.Context, projectID string, list []bench.Computer) error {
	own, err := e.cfg.Store.ProjectWorkspace(ctx, projectID)
	servers, serversErr := e.cfg.Store.MCPPermissionServers(ctx, projectID)
	list[0].Access, list[0].Servers = own.Access, nil
	for _, server := range servers {
		for i, c := range list {
			if i == 0 || !slices.Contains(c.Broken, server.Revision) {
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
	Away        bool     `json:"away,omitempty"`            // it can't be reached now
	Parts       []string `json:"parts,omitempty"`           // begun there, not finished
	OnlyAsked   bool     `json:"only_when_asked,omitempty"` // the customer chose another one for all of the project's work
}

// computerViews lists the computers that share the work, or nothing when there
// is only this one.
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
		only := settings.ProjectComputers[s.ProjectID]
		views = append(views, computerView{c.Name, c.System, c.Servers, !c.Reachable, slices.Sorted(slices.Values(begun[c.ID])), only != "" && only != c.ID})
	}
	return views, nil
}

// validateComputers refuses an unfinished part for a computer or a system that
// there isn't.
func (e *Engine) validateComputers(s *projectState, next *plan) error {
	for _, part := range next.Parts {
		_, done := s.Completed[part.ID]
		if !(done && slices.Contains(next.Changes.Keep, part.ID)) && !slices.ContainsFunc(e.computers(), func(c bench.Computer) bool {
			return (part.System == "" || part.System == c.System) && (part.Computer == "" || strings.EqualFold(part.Computer, c.Name))
		}) {
			return fmt.Errorf("part %s: the customer has no computer with system %q and computer %q. The project's state file lists what they have; null is any", part.ID, part.System, part.Computer)
		}
	}
	return nil
}

// computersChanged closes once a computer comes or goes, or can do something else.
func (e *Engine) computersChanged() <-chan struct{} {
	if e.cfg.Computers == nil {
		return nil
	}
	return e.cfg.Computers.Listed()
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
// on the computer that the operator chose may be possible there by now. The one
// they asked for in the chat gets it as soon as that is there.
func (e *Engine) stays(ctx context.Context, s *projectState, part partSpec, tree workspace.Worktree) (bool, error) {
	settings, err := e.cfg.Store.Settings(ctx)
	if err != nil {
		return false, err
	}
	on, _ := e.computer(tree.On)
	known, chosen := s.known(part.ID), e.chosen(settings, s, part)
	if part.Computer != "" && strings.EqualFold(part.Computer, chosen.Name) && chosen.ID != on.ID && (chosen.Reachable || bench.GivenUp(chosen, e.since).After(time.Now())) {
		return false, nil
	}
	return tree.Path != "" && tree.Path != known.gone && (part.System == "" || part.System == on.System) &&
		(chosen.ID == on.ID || known.not[on.ID] == "" && on.Installable(s.demand(part).Programs) == nil), nil
}

// chosen is the computer that the customer chose for a part, in the chat or for
// all of the project's work, if they did.
func (e *Engine) chosen(settings store.Settings, s *projectState, part partSpec) (c bench.Computer) {
	list := e.computers()
	if i := bench.Only(list, part.Computer, settings.ProjectComputers[s.ProjectID]); i >= 0 {
		c = list[i]
	}
	return c
}

// freer is the computer where a part goes on that only waits for its turn, if
// there is one: it can do the part and has at least two fewer of the project's
// unfinished parts, or none at all when the part hasn't waited there before. So
// they spread out and don't go back and forth.
func (e *Engine) freer(ctx context.Context, s *projectState, part partSpec) (bench.Computer, error) {
	on := map[string]int{}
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
	waited := s.known(part.ID).waited
	return e.other(ctx, s, part, func(c bench.Computer) bool {
		return on[c.ID]+2 <= on[here] || on[c.ID] == 0 && !slices.Contains(waited, c.ID)
	})
}

// other is the computer that can do a part now among those that suit, if there is
// one.
func (e *Engine) other(ctx context.Context, s *projectState, part partSpec, suits func(bench.Computer) bool) (bench.Computer, error) {
	d := s.demand(part)
	d.Not = maps.Collect(maps.All(d.Not))
	for _, c := range e.computers() {
		if !suits(c) {
			d.Not[c.ID] = "it doesn't suit"
		}
	}
	c, err := e.chooseFor(ctx, s.ProjectID, d, nil, false)
	if err != nil || c.ID == "" || d.Lacks(c.Computer) != "" {
		return bench.Computer{}, err
	}
	return c.Computer, nil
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

// alsoNeeds adds to the plan what a part turned out to need, and reports
// whether that is new.
func (s *projectState) alsoNeeds(part string, need *accessNeed) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	i := slices.IndexFunc(s.Plan.Parts, func(planned partSpec) bool { return planned.ID == part })
	if need.access == "mcp" {
		added := i >= 0 && !slices.ContainsFunc(s.Plan.Parts[i].Needs, func(known connectorNeed) bool { return known.Server == need.server && known.Role == need.role })
		if added {
			s.Plan.Parts[i].Needs = append(slices.Clone(s.Plan.Parts[i].Needs), connectorNeed{need.server, need.role, need.NewServer, need.what})
		}
		return added
	}
	also := accessRequest{Access: need.access, What: need.what, Program: need.program}
	if i < 0 || (also.Access == "program") != (also.Program != "") || slices.ContainsFunc(s.Plan.Parts[i].AccessNeeds, func(known accessRequest) bool { return known.Access == also.Access && known.Program == also.Program }) {
		return false
	}
	s.Plan.Parts[i].AccessNeeds = append(slices.Clone(s.Plan.Parts[i].AccessNeeds), also)
	return true
}

// notThere settles a part that stopped because of its computer and not
// because of the work, and reports whether it did. The part then starts again
// by itself: there, once the computer is back, or on another one. It is no
// failure of the part's.
func (e *Engine) notThere(ctx context.Context, s *projectState, item *startedPart) (bool, error) {
	r := &item.result
	err := errors.Join(r.err, item.setup)
	again := func() (bool, error) {
		return true, errors.Join(e.save(ctx, s), e.partProgress(ctx, s, r.part, "queued", "", r.tree, r.provider, r.model))
	}
	var need *accessNeed
	card := errors.As(err, &need) && need.program != "" && e.cfg.Programs.Missing(ctx, need.program)
	if need != nil && need.access == "mcp" { // one that is on may only be missing on that computer
		wait, err := e.accessWait(ctx, s, need)
		if err != nil {
			return false, err
		}
		card = wait != nil
		s.alsoNeeds(r.part.ID, need)
	}
	// The app installs a program where the part is. The yes to one that was
	// known may just have come.
	if need != nil && need.program != "" && (s.alsoNeeds(r.part.ID, need) || r.workerName == "") && !card {
		return again()
	}
	if item.on == "" && errors.As(err, new(*mcpproxy.StartError)) { // it may start on another one
		to, err := e.other(ctx, s, r.part, func(c bench.Computer) bool { return c.ID != store.MainComputer })
		if err != nil || to.ID == "" {
			return false, err
		}
		s.known(r.part.ID, func(f *partFacts) {
			f.not = maps.Collect(maps.All(f.not))
			f.not[store.MainComputer] = r.err.Error()
		})
		return again()
	}
	if item.on == "" || err == nil || card {
		return false, nil
	}
	c, _ := e.computer(item.on)
	settings, settingsErr := e.cfg.Store.Settings(ctx)
	only := e.chosen(settings, s, r.part).ID == item.on
	limited, missing := limitedProviders(err), "" // missing is for the settings or the Lead
	switch {
	case errors.Is(err, bench.ErrAway) || errors.Is(err, bench.ErrGone) || !c.Reachable && !errors.Is(err, errBlocked):
		if s.known(r.part.ID, func(f *partFacts) { f.lost++ }).lost < mostLost {
			return again()
		}
		missing = "It went away again and again during this work."
	case need != nil:
		s.alsoNeeds(r.part.ID, need)
		missing = "The work there needs " + cmp.Or(need.what, "something that isn't there") + "."
		// One part's tool says nothing about the project, but the third part in a row
		// does. A connection never does: parts that need none go on there.
		if need.access != "mcp" && (s.known(item.on, func(f *partFacts) { f.lost++ }).lost >= mostLost || settings.ProjectComputers[s.ProjectID] == item.on) {
			_ = e.cfg.Store.SaveReadiness(ctx, s.ProjectID, item.on, store.Readiness{Missing: missing, At: time.Now()}) // the computer may have been removed
		}
	case len(limited) != 0: // all have the same accounts, so only another provider helps
		to, err := e.other(ctx, s, r.part, func(other bench.Computer) bool {
			return slices.ContainsFunc(other.Providers, func(name string) bool { return !slices.Contains(c.Providers, name) })
		})
		if err != nil || to.ID == "" {
			return false, err
		}
	case r.workerName != "":
		return false, nil // about the work
	}
	if settingsErr != nil || only && missing == "" {
		return false, settingsErr
	}
	s.known(r.part.ID, func(f *partFacts) {
		f.not, f.lost = maps.Collect(maps.All(f.not)), 0
		f.not[item.on] = err.Error()
	})
	if only { // no card on the main computer can change that
		r.err = fmt.Errorf("%w on %s, the computer the customer chose for this. %s They can change that computer, or choose another one: in the chat when they asked for it there, else in the project's settings", errBlocked, c.Name, missing)
		return false, e.save(ctx, s)
	}
	slog.Warn("A part goes to another computer", "project", s.ProjectID, "part", r.part.ID, "from", c.Name, "error", err)
	return again()
}
