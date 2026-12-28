package project

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TKrisee/slop-machine/internal/runner"
	"github.com/TKrisee/slop-machine/internal/store"
)

// earlyFixture is a chatFixture whose plan has these parts of milestone 2 as
// well. Every worker writes a file named after its part.
func earlyFixture(t *testing.T, early ...partSpec) *chatFixture {
	t.Helper()
	ids := make([]string, len(early))
	for i, part := range early {
		ids[i] = part.ID
	}
	f := newChatFixture(t, ids...)
	f.grace = 300 * time.Millisecond
	f.state.Requirements = append(f.state.Requirements, requirement{ID: "r3", Text: "It has a second command."})
	f.state.Roadmap = append(f.state.Roadmap, milestone{Number: 2, Title: "A second command", Goal: "The second command prints its name.", Requirements: []string{"r3"}, TryIt: "Run it."})
	for _, part := range early {
		part.Title, part.Goal, part.Requirements, part.Milestone = part.ID, "Build "+part.ID, []string{"r3"}, 2
		if part.Check.Command == "" {
			part.Check = f.state.Plan.Parts[0].Check
		}
		f.state.Plan.Parts = append(f.state.Plan.Parts, part)
	}
	f.uses = func(_ context.Context, id string, opts runner.SessionOptions) {
		if err := os.WriteFile(filepath.Join(opts.CWD, id+".txt"), []byte(id+"\n"), 0o600); err != nil {
			t.Error(err)
		}
	}
	f.state.Plan.Revision++
	if err := f.projectPlan(t.Context(), f.state); err != nil {
		t.Fatal(err)
	}
	if err := f.save(t.Context(), f.state); err != nil {
		t.Fatal(err)
	}
	return f
}

// began is how many of these parts have a worker's turn since the last forget.
func (f *chatFixture) began(parts ...string) bool {
	return !slices.ContainsFunc(parts, func(id string) bool { return f.workers[id] == "" })
}

// second accepts milestone 1 with this plan for milestone 2, and then that one.
func (f *chatFixture) second(prompt string, parts ...partSpec) leadTurn {
	s := loadState(f.t, f.Engine, f.state.ChannelID)
	revision := s.Plan.Revision
	if s.Plan.Milestone.Number == 2 {
		return leadTurn{Done: true, Review: &review{Milestone: 2, Revision: revision, Verdict: "accept", Summary: "Both commands work."}}
	}
	return leadTurn{Review: &review{Milestone: 1, Revision: revision, Verdict: "accept", Summary: "The first command works."},
		Plan: &plan{Milestone: s.Roadmap[1], Revision: revision + 1, BasedOn: &revision, Parts: parts}}
}

// The next milestone's first parts are built on free places. When the current
// milestone is done, they stop, it is delivered with what is finished of them,
// and they go on in their folders.
func TestEarlyWorkStopsForTheReviewAndGoesOn(t *testing.T) {
	t.Parallel()
	f := earlyFixture(t, partSpec{ID: "p-next"}, partSpec{ID: "p-long"}, partSpec{ID: "p-after", Dependencies: []string{"p-next"}})
	review := make(chan struct{})
	goOn := sync.OnceFunc(func() { close(review) })
	defer goOn()
	f.answer = func(prompt string) leadTurn {
		if strings.HasPrefix(prompt, "Review milestone 1") {
			<-review
		}
		return f.second(prompt)
	}
	ctx := runEngine(t, f.Engine)
	f.waitFor("four workers", func() bool { return f.began("p-main", "p-tests", "p-next", "p-long") })
	f.finish["p-next"] <- "The second command is there."
	f.waitFor("what follows from it", func() bool { return f.began("p-after") })
	f.finish["p-after"] <- "Which name should it print?"
	waitFor(t, "the part to rest", func() bool {
		waits, err := f.waits(ctx, loadState(t, f.Engine, f.state.ChannelID))
		return err == nil && waits["p-after"] == store.MilestoneID(f.state.ProjectID, 2)
	})
	// The Lead answers the customer for it, and nothing starts it before.
	worker := store.Message{TargetMemberID: workerID(store.ProjectPartID(f.state.ProjectID, 2, "p-after")), Author: store.Author{Kind: "operator"}}
	f.mu.Lock()
	delete(f.workers, "p-after")
	f.mu.Unlock()
	if _, _, err := f.cfg.Store.Post(ctx, store.ChatPost{ProjectID: f.state.ProjectID, From: leadID(f.state.ProjectID), To: worker.TargetMemberID, Text: "Print its own name."}); err != nil {
		t.Fatal(err)
	}
	f.Wake()
	if states, err := f.load(ctx); err != nil || states[f.state.ChannelID].addressee(worker) != leadID(f.state.ProjectID) {
		t.Errorf("a message of the customer waits for the next milestone: %v", err)
	}
	f.mu.Lock()
	long, asked := f.folders["p-long"], len(f.lead)
	f.mu.Unlock()
	if asked != 0 {
		t.Fatal("the Lead was asked about work of the next milestone")
	}
	f.finish["p-main"] <- "Done."
	f.finish["p-tests"] <- "Done."
	f.milestoneEnds()
	for _, press := range []string{"pause", "resume"} { // which doesn't let the next milestone go on first
		if _, err := f.cfg.Store.QueueControl(ctx, f.state.ProjectID, press, press); err != nil {
			t.Fatal(err)
		}
		f.Wake()
	}
	f.waitFor("the review", func() bool { return len(f.lead) == 1 })
	f.mu.Lock()
	if f.began("p-after") {
		t.Error("a message started a part that waits for its milestone")
	}
	if !f.stopped["p-long"] || !strings.Contains(f.lead[0], "p-next (p-next)") || strings.Contains(f.lead[0], "p-long (") {
		t.Errorf("stopped=%v, the Lead reads:\n%s", f.stopped, f.lead[0])
	}
	clear(f.workers)
	f.mu.Unlock()
	if part, _ := storedPart(t, f, "p-long"); part.Status != "queued" || !strings.HasPrefix(part.Note, "It stopped, as") {
		t.Errorf("the page shows it as %q, %q", part.Status, part.Note)
	}
	goOn()
	f.waitFor("both to go on", func() bool { return f.began("p-long", "p-after") })
	f.mu.Lock()
	if f.folders["p-long"] != long || !strings.Contains(f.workers["p-long"], "What this part builds on has changed") || f.began("p-next") {
		t.Errorf("in %s after %s, with\n%s", f.folders["p-long"], long, f.workers["p-long"])
	}
	f.mu.Unlock()
	s := loadState(t, f.Engine, f.state.ChannelID)
	if s.Plan.Milestone.Number != 2 || len(s.Plan.current().Parts) != 3 || !s.Completed["p-next"].Early || s.Repository.Folder == "" {
		t.Errorf("milestone 2 began with %+v", s.Plan)
	}
	if _, err := os.Stat(filepath.Join(s.Repository.Folder, "p-next.txt")); err != nil {
		t.Errorf("what was finished wasn't delivered: %v", err)
	}
	f.finish["p-long"] <- "Done."
	f.finish["p-after"] <- "Done."
	waitFor(t, "the project", func() bool { return loadState(t, f.Engine, f.state.ChannelID).Done })
}

// Early work uses up no turns that this milestone may need.
func TestEarlyWorkTakesNoTurns(t *testing.T) {
	t.Parallel()
	f := earlyFixture(t, partSpec{ID: "p-next"})
	f.answer = func(prompt string) leadTurn { return f.second(prompt) }
	runEngine(t, f.Engine)
	f.waitFor("the workers", func() bool { return f.began("p-main", "p-tests", "p-next") })
	if s := loadState(t, f.Engine, f.state.ChannelID); s.Turns != 2 {
		t.Errorf("%d turns count", s.Turns)
	}
	for _, id := range []string{"p-next", "p-main", "p-tests"} {
		f.finish[id] <- "Done."
	}
	waitFor(t, "the project", func() bool { return loadState(t, f.Engine, f.state.ChannelID).Done })
}

// When early work clashes with what is finished, nobody sorts that out before its
// milestone begins.
func TestEarlyWorkThatClashesRests(t *testing.T) {
	t.Parallel()
	f := earlyFixture(t, partSpec{ID: "p-next"})
	f.writes = " was here\n"
	f.answer = func(prompt string) leadTurn { return f.second(prompt) }
	f.state.Plan.Parts = slices.Delete(f.state.Plan.Parts, 1, 2)
	f.state.Plan.Revision++
	more := f.state.Plan.Parts[0]
	more.ID, more.Dependencies = "p-tests", []string{"p-main"}
	f.state.Plan.Parts = append(f.state.Plan.Parts, more)
	if err := errors.Join(f.projectPlan(t.Context(), f.state), f.save(t.Context(), f.state)); err != nil {
		t.Fatal(err)
	}
	runEngine(t, f.Engine)
	f.waitFor("the first two", func() bool { return f.began("p-main", "p-next") })
	f.finish["p-main"] <- "Done."
	f.waitFor("the second part", func() bool { return f.began("p-tests") })
	f.finish["p-next"] <- "Done."
	waitFor(t, "the clash", func() bool {
		part, _ := storedPart(t, f, "p-next")
		return part.Status == "queued" && strings.HasPrefix(part.Note, "It stopped")
	})
	f.mu.Lock()
	if f.folders["conflict"] != "" {
		t.Error("an agent resolves a conflict of the next milestone")
	}
	delete(f.workers, "p-next")
	f.mu.Unlock()
	f.finish["p-tests"] <- "Done."
	f.waitFor("its worker to go on", func() bool { return f.began("p-next") })
	f.finish["p-next"] <- "Done."
	waitFor(t, "the project", func() bool { return loadState(t, f.Engine, f.state.ChannelID).Done })
}

// milestoneEnds waits until those who work on the next one are told to stop.
func (f *chatFixture) milestoneEnds() {
	f.t.Helper()
	waitFor(f.t, "the end of the milestone", func() bool {
		snapshot, err := f.cfg.Store.Snapshot(f.t.Context())
		return err == nil && slices.ContainsFunc(snapshot.Messages[f.state.ChannelID], func(m store.Message) bool {
			return strings.HasPrefix(m.Text, "Everything planned for milestone 1 is done.")
		})
	})
}

// A check that passed before the milestone began doesn't count after it, since
// the part goes on with other work around it.
func TestEarlyWorkHasToPassItsCheckAgain(t *testing.T) {
	t.Parallel()
	f := earlyFixture(t, partSpec{ID: "p-next"})
	f.grace = patience
	f.answer = func(prompt string) leadTurn { return f.second(prompt) }
	runEngine(t, f.Engine)
	f.waitFor("three workers", func() bool { return f.began("p-main", "p-tests", "p-next") })
	f.finish["p-main"] <- "Done."
	f.finish["p-tests"] <- "Done."
	f.milestoneEnds()
	f.mu.Lock()
	clear(f.workers)
	f.mu.Unlock()
	f.finish["p-next"] <- "It is done, and its check has passed."
	f.waitFor("its worker to go on", func() bool { return f.began("p-next") })
	// Also not after a restart now, nor when only a folder beside its own changed.
	if _, check, err := f.cfg.Store.PartReport(t.Context(), f.state.ProjectID, store.ProjectPartID(f.state.ProjectID, 2, "p-next")); err != nil || check.Passed || f.workersDone("p-next") {
		t.Errorf("the check from before counts: %+v, %v", check, err)
	}
	f.finish["p-next"] <- "Done."
	waitFor(t, "the project", func() bool { return loadState(t, f.Engine, f.state.ChannelID).Done })
}

func storedPart(t *testing.T, f *chatFixture, id string) (store.Part, bool) {
	t.Helper()
	snapshot, err := f.cfg.Store.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, part := range snapshot.Parts {
		if strings.HasSuffix(part.ID, ":"+id) {
			return part, true
		}
	}
	return store.Part{}, false
}

// Work of this milestone that finds no place takes that of early work, which goes
// on in its folder once there is one again.
func TestEarlyWorkMakesRoom(t *testing.T) {
	t.Parallel()
	f := earlyFixture(t, partSpec{ID: "p-next"})
	f.finish["p-more"] = make(chan string, 2)
	more := f.state.Plan.Parts[1]
	more.ID = "p-more"
	f.state.Plan.Parts = append(f.state.Plan.Parts, more)
	for _, i := range []int{1, 3} {
		f.state.Plan.Parts[i].Dependencies = []string{"p-main"}
	}
	f.state.Plan.Revision++
	if err := errors.Join(f.projectPlan(t.Context(), f.state), f.save(t.Context(), f.state)); err != nil {
		t.Fatal(err)
	}
	limitWorkers(t, f.Engine, 2)
	f.answer = func(prompt string) leadTurn { return f.second(prompt) }
	runEngine(t, f.Engine)
	f.waitFor("the first two", func() bool { return f.began("p-main", "p-next") })
	f.mu.Lock()
	was := f.folders["p-next"]
	delete(f.workers, "p-next")
	f.mu.Unlock()
	f.finish["p-main"] <- "Done."
	f.waitFor("both others", func() bool { return f.began("p-tests", "p-more") })
	if part, _ := storedPart(t, f, "p-next"); part.Status != "queued" || part.Note == "" || f.began("p-next") {
		t.Errorf("the page shows it as %q, %q", part.Status, part.Note)
	}
	f.finish["p-tests"] <- "Done."
	f.waitFor("the early one to go on", func() bool { return f.began("p-next") })
	if f.folders["p-next"] != was {
		t.Errorf("in %s after %s", f.folders["p-next"], was)
	}
	for _, id := range []string{"p-more", "p-next"} {
		f.finish[id] <- "Done."
	}
	waitFor(t, "the project", func() bool { return loadState(t, f.Engine, f.state.ChannelID).Done })
}

// The current milestone's work comes first, also what can begin only later.
func TestEarlyWorkTakesOnlyPlacesThatAreLeft(t *testing.T) {
	t.Parallel()
	f := earlyFixture(t, partSpec{ID: "p-next"})
	f.state.Plan.Parts[1].Dependencies = []string{"p-main"}
	if err := f.save(t.Context(), f.state); err != nil {
		t.Fatal(err)
	}
	limitWorkers(t, f.Engine, 1)
	f.answer = func(prompt string) leadTurn { return f.second(prompt) }
	runEngine(t, f.Engine)
	f.waitFor("the first worker", func() bool { return f.began("p-main") })
	f.finish["p-main"] <- "Done."
	f.waitFor("the second worker", func() bool { return f.began("p-tests") })
	f.mu.Lock()
	if f.began("p-next") {
		t.Error("work of the next milestone took the only place")
	}
	f.mu.Unlock()
	f.finish["p-tests"] <- "Done."
	f.finish["p-next"] <- "Done."
	waitFor(t, "the project", func() bool { return loadState(t, f.Engine, f.state.ChannelID).Done })
}

// A question that only the next milestone waits for doesn't hold up this one.
func TestAQuestionAboutEarlyWorkHoldsUpNothing(t *testing.T) {
	t.Parallel()
	f := earlyFixture(t, partSpec{ID: "p-next"})
	f.answer = func(prompt string) leadTurn {
		if strings.HasPrefix(prompt, "Review milestone") {
			return f.second(prompt)
		}
		return leadTurn{Questions: []question{{Text: "Which name should it print?", Blocking: true, Parts: []string{"p-next"}}}}
	}
	limitWorkers(t, f.Engine, 2)
	runEngine(t, f.Engine)
	f.waitFor("both workers", func() bool { return f.began("p-main", "p-tests") })
	f.send("Ask me for the name.", "")
	f.waitFor("the question", func() bool { return strings.Contains(f.read(), "Which name should it print?") })
	f.finish["p-main"] <- "Done."
	f.finish["p-tests"] <- "Done."
	waitFor(t, "the delivery", func() bool { return loadState(t, f.Engine, f.state.ChannelID).Plan.Milestone.Number == 2 })
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.began("p-next") {
		t.Error("the part didn't wait for the answer")
	}
}

// Work that was finished early was checked without the rest. Its check runs
// again with all of it, and a failure is repaired like any other.
func TestEarlyWorkIsCheckedAgain(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		main, next string // their checks
		fails      string // whose check fails then
	}{
		"when its milestone ends":  {"true", "test ! -e p-more.txt", "p-next"},
		"beside the milestone now": {"test ! -e p-next.txt", "true", "p-main"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := earlyFixture(t, partSpec{ID: "p-next", Check: checkSpec{Command: tc.next, Timeout: 15}})
			f.finish["p-more"] = make(chan string, 2)
			f.state.Plan.Parts = slices.Delete(f.state.Plan.Parts, 1, 2) // so the milestone has one last part
			f.state.Plan.Parts[0].Check.Command = tc.main
			more := f.state.Plan.Parts[0]
			more.ID, more.Requirements, more.Check.Command = "p-more", []string{"r3"}, "true"
			if err := f.save(t.Context(), f.state); err != nil {
				t.Fatal(err)
			}
			f.answer = func(prompt string) leadTurn {
				if strings.HasPrefix(prompt, "Review milestone") {
					return f.second(prompt, more)
				}
				s := loadState(t, f.Engine, f.state.ChannelID)
				again, revision := s.Plan.part(tc.fails), s.Plan.Revision
				again.Check.Command = "true"
				next := &plan{Milestone: s.Plan.Milestone, Revision: revision + 1, BasedOn: &revision, Parts: []partSpec{again}, Changes: planChanges{Cancel: []string{tc.fails}}}
				for _, part := range s.Plan.Parts {
					if part.ID != tc.fails {
						next.Changes.Keep = append(next.Changes.Keep, part.ID)
					}
				}
				return leadTurn{Plan: next}
			}
			runEngine(t, f.Engine)
			f.waitFor("both workers", func() bool { return f.began("p-main", "p-next") })
			f.finish["p-next"] <- "Done."
			waitFor(t, "the early part", func() bool { return f.workersDone("p-next") })
			f.finish["p-main"] <- "Done."
			f.finish["p-more"] <- "Done."
			f.waitFor("the Lead to hear of it", func() bool {
				return slices.ContainsFunc(f.lead, func(prompt string) bool { return strings.Contains(prompt, "a part was checked again") })
			})
			f.finish[tc.fails] <- "It works beside the other now."
			waitFor(t, "the project", func() bool { return loadState(t, f.Engine, f.state.ChannelID).Done })
		})
	}
}

// A new copy lacks what a worker installed in its own. So a check doesn't run
// again when that copy was on another computer, and the review hears that nobody
// checked it all together.
func TestAPartDoneElsewhereIsNotCheckedAgain(t *testing.T) {
	t.Parallel()
	f := earlyFixture(t, partSpec{ID: "p-next"})
	f.state.Plan.Parts = slices.Delete(f.state.Plan.Parts, 1, 2) // so the milestone has one last part
	pc := withPC(t, f.Engine, f.state)
	f.state.Plan.Parts[0].Check.Command = fmt.Sprintf(`case "$PWD" in '%s'*) ;; *) exit 1;; esac`, filepath.Dir(pc.there.Folder))
	if err := f.save(t.Context(), f.state); err != nil {
		t.Fatal(err)
	}
	f.answer = func(prompt string) leadTurn { return f.second(prompt) }
	runEngine(t, f.Engine)
	f.waitFor("both workers", func() bool { return f.began("p-main", "p-next") })
	f.finish["p-next"] <- "Done."
	waitFor(t, "the early part", func() bool { return f.workersDone("p-next") })
	f.finish["p-main"] <- "Done."
	waitFor(t, "the delivery", func() bool { return loadState(t, f.Engine, f.state.ChannelID).Plan.Milestone.Number == 2 })
	f.waitFor("the review", func() bool {
		return slices.ContainsFunc(f.lead, func(prompt string) bool { return strings.Contains(prompt, "no part checked the combined work") })
	})
}

// What a milestone packs for the customer has what is delivered with it, also
// what was finished early while its worker packed. When it can't be given to them,
// nothing is lost, and Resume tries that again.
func TestThePackageHasTheEarlyWork(t *testing.T) {
	t.Parallel()
	f := earlyFixture(t, partSpec{ID: "p-next"})
	f.state.Plan.Parts = slices.Delete(f.state.Plan.Parts, 1, 2) // so the milestone has one last part
	// The first time after the customer has a package, their folder is locked.
	theirs, once := filepath.Join(f.state.Repository.Folder, "Finished"), filepath.Join(t.TempDir(), "once")
	f.state.Plan.Parts[0].Check.Command = fmt.Sprintf("mkdir -p Finished && ls *.txt > Finished/list && if [ -d '%s' ] && ! [ -e '%s' ]; then touch '%s' && chmod 500 '%s'; fi", theirs, once, once, theirs)
	if err := f.save(t.Context(), f.state); err != nil {
		t.Fatal(err)
	}
	f.answer = func(prompt string) leadTurn { return f.second(prompt) }
	runEngine(t, f.Engine)
	f.waitFor("both workers", func() bool { return f.began("p-main", "p-next") })
	f.finish["p-next"] <- "Done."
	waitFor(t, "the early part", func() bool { return f.workersDone("p-next") })
	f.finish["p-main"] <- "Done."
	waitFor(t, "the pause", func() bool { return loadState(t, f.Engine, f.state.ChannelID).Wait != nil })
	if s := loadState(t, f.Engine, f.state.ChannelID); len(s.Completed) != 2 || s.Delivery != nil {
		t.Fatalf("%d parts are finished still, and the delivery is %+v", len(s.Completed), s.Delivery)
	}
	if err := os.Chmod(theirs, 0o700); err != nil {
		t.Fatal(err)
	}
	press(t, f.Engine, f.state.ProjectID, "resume")
	waitFor(t, "the delivery", func() bool { return loadState(t, f.Engine, f.state.ChannelID).Plan.Milestone.Number == 2 })
	messages, err := f.cfg.Store.FilterMessages(t.Context(), f.state.ChannelID, "", false, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	given := ""
	for _, m := range messages {
		given = cmp.Or(m.Folder, given)
	}
	if list, err := os.ReadFile(filepath.Join(given, "list")); err != nil || !strings.Contains(string(list), "p-next.txt") {
		t.Fatalf("the customer's last package has %q: %v", list, err)
	}
}

// What of a plan the app takes when a part begins early, or its milestone does.
func TestWhatAPlanCanSayAboutEarlyParts(t *testing.T) {
	t.Parallel()
	base, first := initialPlan()
	base.Parts = append(base.Parts, partSpec{ID: "p-next", Goal: "a", Milestone: 2, Requirements: []string{"r3"}, Dependencies: []string{"p-main"}, Check: base.Parts[0].Check},
		partSpec{ID: "p-after", Goal: "b", Milestone: 2, Requirements: []string{"r3"}, Dependencies: []string{"p-next"}, Check: base.Parts[0].Check})
	s := &projectState{Plan: base, Completed: map[string]partReceipt{"p-main": {ID: "p-main"}, "p-tests": {ID: "p-tests"}, "p-next": {ID: "p-next"}},
		Requirements: []requirement{{ID: "r1"}, {ID: "r2"}, {ID: "r3"}, {ID: "r4"}},
		Roadmap:      []milestone{first, {Number: 2, Requirements: []string{"r3"}}, {Number: 3, Requirements: []string{"r4"}}}}
	part := func(id, requirement string, change func(*partSpec)) partSpec {
		part := partSpec{ID: id, Requirements: []string{requirement}, Check: base.Parts[0].Check}
		if change != nil {
			change(&part)
		}
		return part
	}
	all := []string{"p-main", "p-tests", "p-next", "p-after"}
	for name, tc := range map[string]struct {
		number  int
		parts   []partSpec
		changes planChanges
		wrong   string // what the refusal says, "" for a plan that is fine
	}{
		"another early part":        {1, []partSpec{part("p-new", "r3", func(p *partSpec) { p.Milestone = 2 })}, planChanges{Keep: all}, ""},
		"the current number":        {1, []partSpec{part("p-new", "r1", func(p *partSpec) { p.Milestone = 1 })}, planChanges{Keep: all}, ""},
		"a later milestone":         {1, []partSpec{part("p-new", "r4", func(p *partSpec) { p.Milestone = 3 })}, planChanges{Keep: all}, "of its own milestone and of the next one"},
		"another's requirement":     {1, []partSpec{part("p-new", "r1", func(p *partSpec) { p.Milestone = 2 })}, planChanges{Keep: all}, "unknown requirement r1"},
		"the current one needs it":  {1, []partSpec{part("p-new", "r1", func(p *partSpec) { p.Dependencies = []string{"p-next"} })}, planChanges{Keep: all}, "for the next milestone"},
		"without the finished one":  {1, nil, planChanges{Keep: []string{"p-main", "p-tests", "p-after"}, Cancel: []string{"p-next"}}, "is finished already"},
		"its milestone begins":      {2, nil, planChanges{}, ""},
		"with more parts":           {2, []partSpec{part("p-new", "r3", func(p *partSpec) { p.Dependencies = []string{"p-next"} })}, planChanges{}, ""},
		"without the open one":      {2, nil, planChanges{Cancel: []string{"p-after"}}, ""},
		"with another open one":     {2, []partSpec{part("p-after", "r3", nil)}, planChanges{}, ""},
		"without the delivered one": {2, nil, planChanges{Cancel: []string{"p-next"}}, "is finished already"},
		"the delivered one anew":    {2, []partSpec{part("p-next", "r3", nil)}, planChanges{}, "is finished already"},
	} {
		revision := base.Revision
		next := plan{Milestone: milestone{Number: tc.number}, Revision: revision + 1, BasedOn: &revision, Parts: tc.parts, Changes: tc.changes}
		next.fillKept(s.before(tc.number), tc.number == 2)
		err := s.validateRevision(leadTurn{Plan: &next}, tc.number)
		if (err == nil) != (tc.wrong == "") || err != nil && !strings.Contains(err.Error(), tc.wrong) {
			t.Errorf("%s: %v", name, err)
		}
	}
	short := base
	s.Roadmap = s.Roadmap[:1]
	accept := leadTurn{Done: true, Review: &review{Milestone: 1, Revision: short.Revision, Verdict: "accept", Summary: "Ready."}}
	if err := validateReview(s, accept); err == nil || !strings.Contains(err.Error(), "cancel there") {
		t.Errorf("the project ended with an open part: %v", err)
	}
	s.Completed["p-after"] = partReceipt{ID: "p-after"}
	if err := validateReview(s, accept); err != nil {
		t.Errorf("finished early parts keep it from ending: %v", err)
	}
}

// A used-up allowance pauses the project only when this milestone needs it.
func TestEarlyWorkWithoutAllowanceRests(t *testing.T) {
	t.Parallel()
	f := earlyFixture(t, partSpec{ID: "p-next"})
	limited := &modelOutcomeError{Outcome: runner.OutcomeLimited, Provider: "codex"}
	for _, part := range f.state.Plan.Parts { // the other provider's is used up, too
		f.state.known(part.ID, func(f *partFacts) { f.limited = limited })
	}
	if err := f.settlePart(t.Context(), f.state, startedPart{result: partResult{part: f.state.Plan.part("p-next"), err: limited}}, ""); err != nil {
		t.Fatal(err)
	}
	if part, _ := storedPart(t, f, "p-next"); part.Status != "queued" || part.WaitsFor != store.MilestoneID(f.state.ProjectID, 2) || len(f.waiting()) != 0 {
		t.Errorf("it is %q and waits for %q", part.Status, part.WaitsFor)
	}
	if err := f.settlePart(t.Context(), f.state, startedPart{result: partResult{part: f.state.Plan.part("p-main"), err: limited}}, ""); len(limitedProviders(err)) != 1 {
		t.Errorf("this milestone's own part: %v", err)
	}
}

// One that has asked the customer something waits for that, also once its
// milestone has begun.
func TestEarlyWorkWaitsForItsAnswer(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := earlyFixture(t, partSpec{ID: "p-next"})
	part := f.state.Plan.part("p-next")
	question, _, err := f.say(ctx, store.ChatPost{ProjectID: f.state.ProjectID, From: workerID(f.state.partID(part)), Text: "Which name should it print?", Ask: []string{"Any"}})
	if err := errors.Join(err, f.partStopped(ctx, f.state, partResult{part: part, workerName: "Worker 3", err: errBlocked})); err != nil {
		t.Fatal(err)
	}
	if part, _ := storedPart(t, f, "p-next"); part.Note != "Waits for your answer" {
		t.Errorf("the page shows %q", part.Note)
	}
	next := f.state.before(2)
	next.Revision++
	next.Changes = planChanges{Keep: []string{"p-next"}}
	applyRevision(f.state, next)
	if err := f.projectPlan(ctx, f.state); err != nil {
		t.Fatal(err)
	}
	if !f.hasOpenQuestion(ctx, f.state) {
		t.Error("the part goes on without the answer")
	}
	if _, err := f.cfg.Store.QueueAnswer(ctx, question.ID, "press", "", "1"); err != nil {
		t.Fatal(err)
	}
	if f.hasOpenQuestion(ctx, f.state) {
		t.Error("the part waits for an answer that is there")
	}
}

// What only another system can check begins with its milestone, as the check of
// early work has to run here once more. A finished part needs no computer.
func TestEarlyWorkOfAnotherSystemWaits(t *testing.T) {
	t.Parallel()
	f := earlyFixture(t, partSpec{ID: "p-next", System: runtime.GOOS}, partSpec{ID: "p-there", System: "another"})
	can := func(id string) bool {
		return slices.ContainsFunc(f.state.ready(), func(part partSpec) bool { return part.ID == id })
	}
	if !can("p-next") || can("p-there") {
		t.Errorf("ready are %v", f.state.ready())
	}
	next := f.state.before(2)
	next.Changes = planChanges{Keep: []string{"p-next", "p-there"}}
	applyRevision(f.state, next)
	if !can("p-there") {
		t.Error("it doesn't begin with its milestone")
	}
	if f.validateSystems(f.state, &next) == nil {
		t.Error("it needs no computer")
	}
	f.state.Completed["p-there"] = partReceipt{ID: "p-there"}
	if err := f.validateSystems(f.state, &next); err != nil {
		t.Errorf("a finished part needs a computer: %v", err)
	}
	next.Changes = planChanges{}
	if f.validateSystems(f.state, &next) == nil {
		t.Error("a new part with the ID of a finished one needs none")
	}
}

// The goal a milestone was reviewed against stays, and a project that ends
// keeps nothing planned for a milestone that it doesn't have any more.
func TestTheEndOfAProjectWithEarlyWork(t *testing.T) {
	t.Parallel()
	e, s, _ := checkedDelivery(t)
	s.Roadmap[0].Goal = "It takes three words."
	s.Plan.Parts = append(s.Plan.Parts, partSpec{ID: "p-next", Milestone: 2})
	easier := s.Roadmap[0]
	easier.Goal = "It starts."
	s.Delivery.Review.Roadmap = &roadmapChange{Milestones: []milestone{easier}}
	if err := e.deliver(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	if !s.Done || s.Roadmap[0].Goal != "It takes three words." || len(s.Plan.Parts) != 2 {
		t.Errorf("done=%v with the goal %q and %d parts", s.Done, s.Roadmap[0].Goal, len(s.Plan.Parts))
	}
}

// Nothing of this milestone waits for a part that has time until the next.
func TestNoWaitForEarlyWork(t *testing.T) {
	t.Parallel()
	f := earlyFixture(t, partSpec{ID: "p-next"})
	if f.state.canWait(map[string]string{"p-main": "p-next"}, "p-main", nil) || !f.state.canWait(map[string]string{"p-next": "p-main"}, "p-next", nil) {
		t.Fatal("the wrong one can wait")
	}
}
