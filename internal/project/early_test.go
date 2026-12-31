package project

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TKrisee/slop-machine/internal/gittest"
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

// The next milestone's first parts are built on free places. One that stops goes
// on with the Lead's word. When the current milestone is done, they stop, it is
// delivered without what is ready of them, and they go on in their folders.
func TestEarlyWorkStopsForTheReviewAndGoesOn(t *testing.T) {
	t.Parallel()
	f := earlyFixture(t, partSpec{ID: "p-next"}, partSpec{ID: "p-long"}, partSpec{ID: "p-after"}, partSpec{ID: "p-last", Dependencies: []string{"p-next"}})
	review := make(chan struct{})
	goOn := sync.OnceFunc(func() { close(review) })
	defer goOn()
	after := workerID(store.ProjectPartID(f.state.ProjectID, 2, "p-after"))
	f.answer = func(prompt string) leadTurn {
		if !strings.HasPrefix(prompt, "Review milestone") {
			worker, err := f.cfg.Store.Member(t.Context(), f.state.ProjectID, after)
			if err != nil {
				t.Error(err)
			}
			return leadTurn{Replies: []reply{{To: []string{worker.Name}, Text: "Print its own name."}}}
		}
		if strings.HasPrefix(prompt, "Review milestone 1") {
			<-review
		}
		return f.second(prompt)
	}
	ctx := runEngine(t, f.Engine)
	f.waitFor("four workers", func() bool { return f.began("p-main", "p-tests", "p-next", "p-long") })
	f.finish["p-next"] <- "The second command is there."
	waitFor(t, "it to rest", func() bool {
		part, _ := storedPart(t, f, "p-next")
		return part.Status == "queued" && strings.HasPrefix(part.Note, "It is ready")
	})
	f.waitFor("another one", func() bool { return f.began("p-after") })
	f.finish["p-after"] <- "Which name should it print?"
	f.waitFor("it to go on at once", func() bool { return strings.Contains(f.workers["p-after"], "Print its own name.") })
	// The Lead answers the customer for the one that is ready, and nothing starts it.
	worker := store.Message{TargetMemberID: workerID(store.ProjectPartID(f.state.ProjectID, 2, "p-next")), Author: store.Author{Kind: "operator"}}
	f.mu.Lock()
	delete(f.workers, "p-next")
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
	if asked != 1 {
		t.Fatalf("the Lead had %d turns for the part that stopped", asked)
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
	f.waitFor("the review", func() bool { return len(f.lead) == 2 })
	f.mu.Lock()
	if f.began("p-next") || f.began("p-last") {
		t.Error("a part that waits for its milestone started")
	}
	if !f.stopped["p-long"] || !f.stopped["p-after"] || strings.Contains(f.lead[1], "p-next (p-next)") {
		t.Errorf("stopped=%v, the Lead reads:\n%s", f.stopped, f.lead[1])
	}
	clear(f.workers)
	f.mu.Unlock()
	if part, _ := storedPart(t, f, "p-long"); part.Status != "queued" || !strings.HasPrefix(part.Note, "It stopped, as") {
		t.Errorf("the page shows it as %q, %q", part.Status, part.Note)
	}
	goOn()
	f.waitFor("all to go on", func() bool { return f.began("p-long", "p-after", "p-next") })
	f.mu.Lock()
	if f.folders["p-long"] != long || !strings.Contains(f.workers["p-long"], "What this part builds on has changed") || f.began("p-last") {
		t.Errorf("in %s after %s, with\n%s", f.folders["p-long"], long, f.workers["p-long"])
	}
	f.mu.Unlock()
	s := loadState(t, f.Engine, f.state.ChannelID)
	if s.Plan.Milestone.Number != 2 || len(s.Plan.current().Parts) != 4 || s.Repository.Folder == "" {
		t.Errorf("milestone 2 began with %+v", s.Plan)
	}
	if _, err := os.Stat(filepath.Join(s.Repository.Folder, "p-next.txt")); err == nil {
		t.Error("work of the next milestone was delivered")
	}
	for _, id := range []string{"p-next", "p-long", "p-after", "p-last"} {
		f.finish[id] <- "Done."
	}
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
	for _, id := range []string{"p-next", "p-main", "p-tests", "p-next"} { // once more in its milestone
		f.finish[id] <- "Done."
	}
	waitFor(t, "the project", func() bool { return loadState(t, f.Engine, f.state.ChannelID).Done })
}

// Early work that clashes with the milestone before it is sorted out by its own
// worker, once that is delivered.
func TestEarlyWorkThatClashes(t *testing.T) {
	t.Parallel()
	f := earlyFixture(t, partSpec{ID: "p-next"})
	f.writes = " was here\n"
	f.answer = func(prompt string) leadTurn { return f.second(prompt) }
	f.state.Plan.Parts = slices.Delete(f.state.Plan.Parts, 1, 2)
	f.state.Plan.Revision++
	if err := errors.Join(f.projectPlan(t.Context(), f.state), f.save(t.Context(), f.state)); err != nil {
		t.Fatal(err)
	}
	runEngine(t, f.Engine)
	f.waitFor("both", func() bool { return f.began("p-main", "p-next") })
	f.finish["p-next"] <- "Done."
	waitFor(t, "it to rest", func() bool {
		part, _ := storedPart(t, f, "p-next")
		return part.Status == "queued" && strings.HasPrefix(part.Note, "It is ready")
	})
	f.mu.Lock()
	delete(f.workers, "p-next")
	f.mu.Unlock()
	f.finish["p-main"] <- "Done."
	f.waitFor("its worker to go on", func() bool { return f.began("p-next") })
	f.mu.Lock()
	if f.folders["conflict"] != "" || !strings.Contains(f.workers["p-next"], "What this part builds on has changed") {
		t.Errorf("its worker reads:\n%s", f.workers["p-next"])
	}
	f.mu.Unlock()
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

// One that needs the customer's answer when the milestone ends waits for it, also
// once its own milestone has begun.
func TestEarlyWorkThatAsksAtTheEndWaits(t *testing.T) {
	t.Parallel()
	f := earlyFixture(t, partSpec{ID: "p-next"}, partSpec{ID: "p-other"})
	f.grace = patience
	f.answer = func(prompt string) leadTurn { return f.second(prompt) }
	runEngine(t, f.Engine)
	f.waitFor("four workers", func() bool { return f.began("p-main", "p-tests", "p-next", "p-other") })
	f.finish["p-main"] <- "Done."
	f.finish["p-tests"] <- "Done."
	f.milestoneEnds()
	f.mu.Lock()
	clear(f.workers)
	f.mu.Unlock()
	if _, _, err := f.say(t.Context(), store.ChatPost{ProjectID: f.state.ProjectID, From: workerID(f.state.partID(f.state.Plan.part("p-next"))), Text: "Which name should it print?", Ask: []string{"Any"}}); err != nil {
		t.Fatal(err)
	}
	f.finish["p-next"] <- "Which name should it print?"
	f.finish["p-other"] <- "Done."
	f.waitFor("the other one to go on", func() bool { return f.began("p-other") })
	if part, _ := storedPart(t, f, "p-next"); part.Status != "queued" || part.Note != "Waits for your answer" {
		t.Errorf("the page shows it as %q, %q", part.Status, part.Note)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.began("p-next") {
		t.Error("it goes on without the answer")
	}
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
	for _, id := range []string{"p-next", "p-more", "p-next"} { // once more in its milestone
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

// What of a plan the app takes when a part begins early, or its milestone does.
func TestWhatAPlanCanSayAboutEarlyParts(t *testing.T) {
	t.Parallel()
	base, first := initialPlan()
	base.Parts = append(base.Parts, partSpec{ID: "p-next", Goal: "a", Milestone: 2, Requirements: []string{"r3"}, Dependencies: []string{"p-main"}, Check: base.Parts[0].Check},
		partSpec{ID: "p-after", Goal: "b", Milestone: 2, Requirements: []string{"r3"}, Dependencies: []string{"p-next"}, Check: base.Parts[0].Check})
	s := &projectState{Plan: base, Completed: map[string]partReceipt{"p-main": {ID: "p-main"}, "p-tests": {ID: "p-tests"}},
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
		"another early part":       {1, []partSpec{part("p-new", "r3", func(p *partSpec) { p.Milestone = 2 })}, planChanges{Keep: all}, ""},
		"the current number":       {1, []partSpec{part("p-new", "r1", func(p *partSpec) { p.Milestone = 1 })}, planChanges{Keep: all}, ""},
		"a later milestone":        {1, []partSpec{part("p-new", "r4", func(p *partSpec) { p.Milestone = 3 })}, planChanges{Keep: all}, "of its own milestone and of the next one"},
		"another's requirement":    {1, []partSpec{part("p-new", "r1", func(p *partSpec) { p.Milestone = 2 })}, planChanges{Keep: all}, "unknown requirement r1"},
		"the current one needs it": {1, []partSpec{part("p-new", "r1", func(p *partSpec) { p.Dependencies = []string{"p-next"} })}, planChanges{Keep: all}, "for the next milestone"},
		"its milestone begins":     {2, nil, planChanges{}, ""},
		"with more parts":          {2, []partSpec{part("p-new", "r3", func(p *partSpec) { p.Dependencies = []string{"p-next"} })}, planChanges{}, ""},
		"without the open one":     {2, nil, planChanges{Cancel: []string{"p-after"}}, ""},
		"with another open one":    {2, []partSpec{part("p-after", "r3", nil)}, planChanges{}, ""},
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
}

// A used-up allowance pauses the project only when this milestone needs it. The
// Lead isn't asked about early work without one either: it rests until any other
// part is finished or a new message comes.
func TestEarlyWorkWithoutAllowanceRests(t *testing.T) {
	t.Parallel()
	f := earlyFixture(t, partSpec{ID: "p-next"})
	limited := &modelOutcomeError{Outcome: runner.OutcomeLimited, Provider: "codex"}
	for _, part := range f.state.Plan.Parts { // the other provider's is used up, too
		f.state.known(part.ID, func(f *partFacts) { f.limited = limited })
	}
	next := f.state.Plan.part("p-next")
	writes := func(text string) {
		t.Helper()
		if _, err := f.cfg.Store.SendAppMessage(t.Context(), store.AppMessageInput{ChannelID: f.state.ChannelID, ClientID: text, TargetMemberID: workerID(f.state.partID(next)), Text: text}); err != nil {
			t.Fatal(err)
		}
	}
	rests := func(when string, want bool) {
		t.Helper()
		if held, _ := f.heldParts(t.Context(), f.state); held["p-next"] != "" != want {
			t.Errorf("%s it %q", when, held["p-next"])
		}
	}
	writes("Make it blue.")
	if err := errors.Join(f.projectPlan(t.Context(), f.state), f.settlePart(t.Context(), f.state, startedPart{result: partResult{part: next, err: limited}}, "")); err != nil {
		t.Fatal(err)
	}
	if part, _ := storedPart(t, f, "p-next"); part.Status != "queued" || len(f.waiting()) != 1 {
		t.Errorf("it is %q, and %d messages wait", part.Status, len(f.waiting()))
	}
	rests("with a message that nobody could read", true)
	writes("It's free now.")
	rests("after another message", false)
	if err := f.settlePart(t.Context(), f.state, startedPart{result: partResult{part: next, err: limited}}, ""); err != nil {
		t.Fatal(err)
	}
	rests("after it stopped again", true)
	f.state.Completed["p-tests"] = partReceipt{ID: "p-tests"}
	rests("once any other task is finished", false)
	if err := f.settlePart(t.Context(), f.state, startedPart{result: partResult{part: f.state.Plan.part("p-main"), err: limited}}, ""); len(limitedProviders(err)) != 1 {
		t.Errorf("this milestone's own part: %v", err)
	}
}

// The Lead looks at early work that stops, twice at most without a word from the
// customer. It never pauses the project, also when the Lead can't be asked, and
// this milestone's failures count beside it.
func TestEarlyWorkThatStopsPausesNothing(t *testing.T) {
	t.Parallel()
	f := earlyFixture(t, partSpec{ID: "p-next"})
	ctx, next := t.Context(), f.state.Plan.part("p-next")
	for stop := range 4 {
		if err := f.partStopped(ctx, f.state, partResult{part: next, workerName: "Worker 3", err: errors.New("its check failed")}); err != nil {
			t.Fatal(err)
		}
		part, _ := storedPart(t, f, "p-next")
		if asked := len(f.waiting()); asked != min(stop+1, 2) || (part.WaitsFor != "") != (stop > 1) || f.state.Failures != 0 {
			t.Errorf("stop %d: the Lead was asked %d times, and it waits for %q", stop+1, asked, part.WaitsFor)
		}
	}
	heard := f.waiting()
	if err := f.partStopped(ctx, f.state, partResult{part: f.state.Plan.part("p-main"), workerName: "Worker 1", err: errors.New("its check failed")}); err != nil || f.state.Failures != 1 {
		t.Errorf("%d failures of this milestone: %v", f.state.Failures, err)
	}
	if err := errors.Join(f.unreadable(ctx, f.state, &seat{channelID: f.state.ChannelID, heard: heard}, errors.New("no answer")), f.applyHanded(ctx, f.state)); err != nil || f.state.paused() {
		t.Errorf("paused=%v: %v", f.state.paused(), err)
	}
}

// One that has asked the customer something waits for that, also once its
// milestone has begun. That ends every other wait.
func TestEarlyWorkWaitsForItsAnswer(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := earlyFixture(t, partSpec{ID: "p-next"}, partSpec{ID: "p-other"})
	if err := f.rest(ctx, f.state, "p-other", "p-main"); err != nil {
		t.Fatal(err)
	}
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
	next.Changes = planChanges{Keep: []string{"p-next", "p-other"}}
	applyRevision(f.state, next)
	if err := f.projectPlan(ctx, f.state); err != nil {
		t.Fatal(err)
	}
	if held, _ := f.heldParts(ctx, f.state); held["p-next"] != "waits for your answer" {
		t.Errorf("without the answer the part %q", held["p-next"])
	}
	if other, _ := storedPart(t, f, "p-other"); other.WaitsFor != "" || other.Note != "" {
		t.Errorf("the other part waits for %q: %q", other.WaitsFor, other.Note)
	}
	if _, err := f.cfg.Store.QueueAnswer(ctx, question.ID, "press", "", "1"); err != nil {
		t.Fatal(err)
	}
	if held, _ := f.heldParts(ctx, f.state); held["p-next"] != "" {
		t.Errorf("with the answer there the part %q", held["p-next"])
	}
}

// Only unfinished parts need a computer with their system.
func TestAFinishedPartNeedsNoComputer(t *testing.T) {
	t.Parallel()
	f := earlyFixture(t, partSpec{ID: "p-there", System: "another"})
	next := f.state.before(2)
	next.Changes = planChanges{Keep: []string{"p-there"}}
	applyRevision(f.state, next)
	if f.validateComputers(f.state, &next) == nil {
		t.Error("it needs no computer")
	}
	f.state.Completed["p-there"] = partReceipt{ID: "p-there"}
	if err := f.validateComputers(f.state, &next); err != nil {
		t.Errorf("a finished part needs a computer: %v", err)
	}
	next.Changes = planChanges{}
	if f.validateComputers(f.state, &next) == nil {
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

// Nothing of this milestone waits for a part that has time until the next, and
// early work waits for no other that is ready.
func TestNoWaitForEarlyWork(t *testing.T) {
	t.Parallel()
	f := earlyFixture(t, partSpec{ID: "p-next"}, partSpec{ID: "p-other"})
	waits := map[string]string{"p-next": "p-other"}
	if !f.state.canWait(waits, "p-next", nil) {
		t.Error("it can't wait for one that is at work")
	}
	if err := f.partStopped(t.Context(), f.state, partResult{part: f.state.Plan.part("p-other")}); err != nil {
		t.Fatal(err)
	}
	if waits["p-other"] = store.MilestoneID(f.state.ProjectID, 2); f.state.canWait(waits, "p-next", nil) {
		t.Error("it waits for one that is ready")
	}
	if f.state.canWait(map[string]string{"p-main": "p-next"}, "p-main", nil) || !f.state.canWait(map[string]string{"p-next": "p-main"}, "p-next", nil) {
		t.Fatal("the wrong one can wait")
	}
}

// What a part packed is in the folder of each part that builds on it, or what
// one between them made of it, also once the milestone they were for is
// delivered and the Lead has written the part anew.
func TestWhatAPartPackedIsThereForTheNext(t *testing.T) {
	t.Parallel()
	f := earlyFixture(t, partSpec{ID: "p-next", Dependencies: []string{"p-main", "p-tests"}, Check: checkSpec{Command: "grep two .received/Game.zip && grep notes .received/Notes.txt", Timeout: 60}})
	tests := &f.state.Plan.Parts[1]
	tests.Dependencies, tests.Check.Command = []string{"p-main"}, "grep one .received/Game.zip"
	if err := f.save(t.Context(), f.state); err != nil {
		t.Fatal(err)
	}
	next := f.state.Plan.part("p-next") // which the Lead writes anew
	next.Dependencies, next.Milestone = nil, 0
	f.answer = func(prompt string) leadTurn { return f.second(prompt, next) }
	f.uses = func(_ context.Context, id string, opts runner.SessionOptions) {
		gittest.Write(t, opts.CWD, id+".txt", id+"\n")
		switch id {
		case "p-main":
			gittest.Write(t, opts.CWD, "Finished/Game.zip", "one\n")
			gittest.Write(t, opts.CWD, "Finished/Notes.txt", "notes\n")
		case "p-tests":
			gittest.Write(t, opts.CWD, "Finished/Game.zip", "two\n")
		}
	}
	runEngine(t, f.Engine)
	for _, id := range []string{"p-main", "p-tests"} {
		f.waitFor(id, func() bool { return f.began(id) })
		f.finish[id] <- "Done."
	}
	waitFor(t, "the delivery", func() bool { return loadState(t, f.Engine, f.state.ChannelID).Plan.Milestone.Number == 2 })
	f.finish["p-next"] <- "Done."
	waitFor(t, "the project", func() bool { return loadState(t, f.Engine, f.state.ChannelID).Done })
}

// Of files with one name a part has the one that was made from the others.
func TestTheFileThatWasMadeLastCounts(t *testing.T) {
	t.Parallel()
	s := &projectState{Completed: map[string]partReceipt{"old": {Files: []string{"1/Game.zip", "1/Notes.txt"}}, "new": {Files: []string{"2/Game.zip"}}, "none": {}}}
	for name, parts := range map[string][]partSpec{
		"in one milestone":       {{ID: "old"}, {ID: "new", Dependencies: []string{"old"}}, {ID: "none", Dependencies: []string{"old"}}},
		"from the one before it": {{ID: "new", Received: s.Completed["old"].Files}, {ID: "none", Received: s.Completed["old"].Files}},
	} {
		s.Plan.Parts = parts
		for _, on := range [][]string{{"new", "none"}, {"none", "new"}} {
			if got := s.received(partSpec{Dependencies: on}); !slices.Equal(got, []string{"1/Notes.txt", "2/Game.zip"}) {
				t.Errorf("%s, a part on %v has %v", name, on, got)
			}
		}
	}
}
