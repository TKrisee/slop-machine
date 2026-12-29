package project

import (
	"io/fs"
	"slices"
	"strings"
	"testing"

	"github.com/TKrisee/slop-machine/contract/schemas"
	"github.com/TKrisee/slop-machine/internal/bench"
	"github.com/TKrisee/slop-machine/internal/costprofile"
	"github.com/TKrisee/slop-machine/internal/store"
)

func initialPlan() (plan, milestone) {
	target := milestone{Number: 1, Title: "Runnable tool", Requirements: []string{"r1", "r2"}, TryIt: "go test ./..."}
	check := checkSpec{Command: "go test ./...", Timeout: 15}
	return plan{
		Revision: 1, Milestone: target,
		Parts: []partSpec{
			{ID: "p-main", Title: "Build command", Goal: "Give the command testable input", Requirements: []string{"r1"}, Check: check},
			{ID: "p-tests", Title: "Test errors", Goal: "Exercise invalid input", Requirements: []string{"r2"}, Check: check},
		},
	}, target
}

func TestPlanValidationAndParallelReadiness(t *testing.T) {
	t.Parallel()
	p, target := initialPlan()
	if err := validatePlan(p, nil, target); err != nil {
		t.Fatal(err)
	}
	ready := readyParts(p, map[string]partReceipt{})
	if len(ready) != 2 {
		t.Fatalf("independent parts should dispatch together: %+v", ready)
	}
	p.Parts[1].Dependencies = []string{"p-main"}
	if err := validatePlan(p, nil, target); err != nil {
		t.Fatal(err)
	}
	ready = readyParts(p, map[string]partReceipt{})
	if len(ready) != 1 || ready[0].ID != "p-main" {
		t.Fatalf("dependent work dispatched early: %+v", ready)
	}
	ready = readyParts(p, map[string]partReceipt{"p-main": {ID: "p-main"}})
	if len(ready) != 1 || ready[0].ID != "p-tests" {
		t.Fatalf("dependent work was not released: %+v", ready)
	}

	p.Parts[0].Dependencies = []string{"p-tests"}
	if err := validatePlan(p, nil, target); err == nil || !strings.Contains(err.Error(), "cycle") {
		t.Fatalf("cycle accepted: %v", err)
	}
}

// A provider that writes its answer by the schema can't write more than a limit
// in it says: of 10800 seconds it was 1080 that came. So the app says no.
func TestTheLeadHearsThatACheckIsTooLong(t *testing.T) {
	t.Parallel()
	p, target := initialPlan()
	p.Parts[0].Check.Timeout = 3 * 3600
	if err := validatePlan(p, nil, target); err == nil || !strings.Contains(err.Error(), "part p-main: its check can have 10 to 3600 seconds, not 10800") {
		t.Fatalf("the Lead hears %v", err)
	}
	files, err := fs.ReadDir(schemas.Files, ".")
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range files {
		data, err := fs.ReadFile(schemas.Files, file.Name())
		if err != nil {
			t.Fatal(err)
		}
		for _, limit := range []string{"maximum", "maxLength", "maxItems"} {
			if strings.Contains(string(data), `"`+limit+`"`) {
				t.Errorf("%s cuts an answer off with %s", file.Name(), limit)
			}
		}
	}
}

// A card can only ask for a connection that there is, and that the worker
// doesn't have already.
func TestAWorkerAsksForAConnectionByItsName(t *testing.T) {
	t.Parallel()
	for server, fits := range map[string]bool{"board": true, "Board": false, "": false} {
		report := workerReport{Status: "blocked", Blocker: blocker{Access: "mcp", Server: server}}
		if err := (&Engine{}).validateReport(t.Context(), report, []string{"board"}, func() error { return nil }); (err == nil) != fits {
			t.Errorf("%q: %v", server, err)
		}
	}
}

func TestAPartStartsAgainWithTheOneItBuildsOn(t *testing.T) {
	t.Parallel()
	previous, target := initialPlan()
	previous.Parts[1].Dependencies = []string{"p-main"}
	next := previous
	next.Parts = slices.Clone(previous.Parts)
	next.Parts[0].Goal = "Correct command input handling"
	next.Revision = 2
	next.BasedOn = &previous.Revision
	next.Changes = planChanges{Keep: []string{"p-tests"}, Cancel: []string{"p-main"}}
	if err := validatePlan(next, &previous, target); err != nil {
		t.Fatal(err)
	}
	next.settleChanges()
	if len(next.Changes.Keep) != 0 || !slices.Contains(next.Changes.Cancel, "p-tests") {
		t.Fatalf("a part was kept on work that changes: %+v", next.Changes)
	}
}

func TestReviewBindsToCheckedMilestoneAndRevision(t *testing.T) {
	t.Parallel()
	p, target := initialPlan()
	state := &projectState{Plan: p, Roadmap: []milestone{target}}
	output := leadTurn{Review: &review{Milestone: 1, Revision: 0, Verdict: "accept", Summary: "correct"}, Done: true}
	if err := validateReview(state, output); err == nil {
		t.Fatal("old review authorized current delivery")
	}
	output.Review.Revision = 1
	output.Done = false
	if err := validateReview(state, output); err == nil {
		t.Fatal("final review without final acceptance passed")
	}
	output.Done = true
	if err := validateReview(state, output); err != nil {
		t.Fatal(err)
	}
}

// Without anything new, the same review would come again and again.
func TestAReworkChangesSomething(t *testing.T) {
	t.Parallel()
	p, target := initialPlan()
	state := &projectState{Plan: p, Roadmap: []milestone{target}}
	next := p
	next.Revision, next.BasedOn = 2, &p.Revision
	for _, part := range p.Parts {
		next.Changes.Keep = append(next.Changes.Keep, part.ID)
	}
	output := leadTurn{Plan: &next, Review: &review{Milestone: 1, Revision: 1, Verdict: "rework", Summary: "Something is missing."}}
	if err := validateReview(state, output); err == nil {
		t.Error("a rework that keeps everything passed")
	}
	output.Questions = []question{{Text: "Is that all right?", Blocking: true}}
	if err := validateReview(state, output); err != nil {
		t.Errorf("a rework can't wait for the customer: %v", err)
	}
	more := p.Parts[0]
	more.ID = "p-more"
	next.Parts, output.Questions = append(slices.Clone(p.Parts), more), nil
	if err := validateReview(state, output); err != nil {
		t.Errorf("a rework with a new part: %v", err)
	}
}

func TestAMilestoneIsPlannedSmall(t *testing.T) {
	t.Parallel()
	sized := func(number, parts int) plan {
		return plan{Milestone: milestone{Number: number}, Parts: make([]partSpec, parts)}
	}
	early := func(parts int) plan {
		p := sized(1, 1)
		p.Parts = append(p.Parts, slices.Repeat([]partSpec{{Milestone: 2}}, parts)...)
		return p
	}
	for name, tc := range map[string]struct {
		next, before plan
		fits         bool
	}{
		"the first":                {sized(1, mostParts), plan{}, true},
		"too large a first":        {sized(1, mostParts+1), plan{}, false},
		"a large one that goes on": {sized(1, 144), sized(1, 144), true},
		"a large one that grows":   {sized(1, 145), sized(1, 144), false},
		"as much of the next":      {early(mostParts), sized(1, 1), true},
		"too much of the next":     {early(mostParts + 1), sized(1, 1), false},
	} {
		if err := tc.next.tooLarge(tc.before, mostParts); (err == nil) != tc.fits {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestPlanRepairNamesTheRejectedPartAndRetainsRequest(t *testing.T) {
	t.Parallel()
	plan, target := initialPlan()
	// Wording and coverage are the Lead's call; a duplicate id is not.
	plan.Parts[0].Title, plan.Parts[0].Goal, plan.Parts[0].Requirements = " ", "", nil
	if err := validatePlan(plan, nil, target); err != nil {
		t.Fatalf("a plan the engine can run was rejected: %v", err)
	}
	plan.Parts[1].ID = plan.Parts[0].ID
	err := validatePlan(plan, nil, target)
	if err == nil {
		t.Fatal("duplicate part id passed validation")
	}
	request, repair := "Build two milestones for the operator's console formatter.", ""
	_ = bench.Valid("Intake", request, func(prompt string) error { repair = prompt; return nil }, func() error { return err })
	for _, want := range []string{plan.Parts[0].ID, "unique", request, "same output schema"} {
		if !strings.Contains(repair, want) {
			t.Fatalf("missing %q in repair input: %q", want, repair)
		}
	}
}

func TestAPlanUsesTheCostProfile(t *testing.T) {
	t.Parallel()
	efforts := []string{"low", "medium", "high"}
	providers := []store.ProviderStatus{
		{Provider: "codex", Models: []store.ProviderModel{{ID: "terra", Efforts: efforts}, {ID: "unlisted", Efforts: efforts}}},
		{Provider: "claude", Models: []store.ProviderModel{{ID: "sonnet", Efforts: efforts}}},
	}
	policy := costprofile.New("budget", "", store.CostProfile{}, providers)
	part := func(model, effort string) partSpec {
		return partSpec{ID: "p-one", Model: &model, Effort: &effort}
	}
	kept := part("codex:unlisted", "high")
	kept.ID = "p-kept"
	for name, tc := range map[string]struct {
		part partSpec
		fits bool
	}{
		"allowed":           {part("claude:sonnet", "medium"), true},
		"too much effort":   {part("claude:sonnet", "high"), false},
		"not in profile":    {part("codex:unlisted", "low"), false},
		"no model":          {partSpec{ID: "p-one"}, false},
		"small edit":        {partSpec{ID: "p-one", Narrow: true}, true},
		"image":             {partSpec{ID: "p-one", Image: true}, true},
		"kept from earlier": {kept, true},
	} {
		next := &plan{Parts: []partSpec{tc.part}, Changes: planChanges{Keep: []string{"p-kept"}}}
		if err := validatePlanCost(next, &policy); (err == nil) != tc.fits {
			t.Errorf("%s: %v", name, err)
		}
	}
	policy = costprofile.New("budget", "", store.CostProfile{Models: []string{"claude:sonnet"}}, providers)
	if err := validatePlanCost(&plan{Parts: []partSpec{{ID: "p-one", Narrow: true}}}, &policy); err == nil {
		t.Error("a small edit without a small-edit model was accepted")
	}
}

// The Lead writes out only the parts that are new or start again.
func TestTheAppAddsThePartsTheLeadKeeps(t *testing.T) {
	before := plan{Milestone: milestone{Number: 1}, Parts: []partSpec{{ID: "p-one", Goal: "a"}, {ID: "p-two", Goal: "b"}, {ID: "p-three"}}}
	next := plan{Milestone: milestone{Number: 1}, Parts: []partSpec{{ID: "p-new"}, {ID: "p-one", Goal: "again"}},
		Changes: planChanges{Keep: []string{"p-two"}, Cancel: []string{"p-one", "p-three"}}}
	next.fillKept(before, false)
	var got []string
	for _, part := range next.Parts {
		got = append(got, part.ID+" "+part.Goal)
	}
	if want := []string{"p-one again", "p-two b", "p-new "}; !slices.Equal(got, want) {
		t.Fatalf("got %q", got)
	}
	next = plan{Milestone: milestone{Number: 2}, Parts: []partSpec{{ID: "p-new"}, {ID: "p-one"}}, Changes: planChanges{Cancel: []string{"p-three"}}}
	if next.fillKept(before, true); len(next.Parts) != 3 || !slices.Equal(next.Changes.Keep, []string{"p-two"}) || !slices.Equal(next.Changes.Cancel, []string{"p-one", "p-three"}) {
		t.Fatalf("what was planned early goes on as %+v", next)
	}
}
