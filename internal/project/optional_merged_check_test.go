package project

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/TKrisee/slop-machine/internal/checks"
	"github.com/TKrisee/slop-machine/internal/gittest"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

// The one sink part's own run is the delivery's proof; several sinks leave
// the delivery without a combined check.
func TestDeliveryProofIsTheIntegrationPartsCheck(t *testing.T) {
	t.Parallel()
	engine, state, _ := checkedDelivery(t)
	receipt := func(id string) partReceipt {
		return partReceipt{ID: id, Check: checks.Result{Command: "check " + id, Passed: true}, CheckedOn: tips(t, engine, state)}
	}
	state.Completed = map[string]partReceipt{"p-main": receipt("p-main"), "p-tests": receipt("p-tests")}
	if err := engine.prepareDelivery(t.Context(), state); err != nil || state.Delivery.Check != nil {
		t.Fatalf("several sinks claimed a combined check: %+v %v", state.Delivery.Check, err)
	}
	state.Plan.Parts[1].Dependencies = []string{"p-main"}
	if err := engine.prepareDelivery(t.Context(), state); err != nil || state.Delivery.Check == nil || state.Delivery.Check.Command != "check p-tests" {
		t.Fatalf("the integration part's check is not the proof: %+v %v", state.Delivery.Check, err)
	}
}

// A check proves the milestone only when it ran on the files that are delivered.
// Otherwise it runs again, once for the same files, also after a restart.
func TestOnlyACheckOnWhatIsDeliveredProvesIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	e, s, _ := checkedDelivery(t)
	var ran []string
	e.cfg.Checks = multiDeliveryCheckFixture{run: func(request checks.Request) { ran = append(ran, request.TreeID) }}
	s.Delivery, s.Plan.Parts, s.Completed, s.Attempts = nil, s.Plan.Parts[:1], map[string]partReceipt{}, map[string]workspace.Worktree{}
	part, git := s.Plan.Parts[0], e.cfg.Workspaces
	if err := e.projectPlan(ctx, s); err != nil {
		t.Fatal(err)
	}
	finish := func(meanwhile gittest.Files) {
		t.Helper()
		tree, err := e.preparePartAttempt(ctx, s, part, e.computers()[0], earlier{})
		if err != nil {
			t.Fatal(err)
		}
		gittest.Write(t, tree.Path, "own.txt", fmt.Sprint(meanwhile, "\n"))
		commit, err := git.Commit(ctx, tree, part.Title)
		if err != nil {
			t.Fatal(err)
		}
		if meanwhile != nil {
			integrateFiles(t, git, s.Repository, meanwhile)
		}
		if err := e.combine(ctx, s, partResult{part: part, tree: tree, commit: commit, check: checks.Result{TreeID: commit, Passed: true}}, ""); err != nil {
			t.Fatal(err)
		}
	}
	prove := func(want int) {
		t.Helper()
		if err := errors.Join(e.prepareDelivery(ctx, s), e.save(ctx, s)); err != nil || s.Delivery.Check == nil || len(ran) != want {
			t.Fatalf("the check ran on %v, want %d runs, and proves %+v: %v", ran, want, s.Delivery.Check, err)
		}
	}
	finish(nil)
	prove(0)
	finish(gittest.Files{"other.txt": "came in meanwhile\n"})
	prove(1)
	if tip := tips(t, e, s)[s.Repository.CommonDir]; ran[0] != tip || s.Delivery.Check.TreeID != tip {
		t.Fatalf("it ran on %v and proves %s, delivered is %s", ran, s.Delivery.Check.TreeID, tip)
	}
	s = loadState(t, e, s.ChannelID)
	prove(1)
	s.Plan.Parts[0].System = "another"
	integrateFiles(t, git, s.Repository, gittest.Files{"more.txt": "after it\n"})
	if err := e.prepareDelivery(ctx, s); err != nil || s.Delivery.Check != nil || len(ran) != 1 {
		t.Fatalf("a check that can't run here proves %+v: %v", s.Delivery.Check, err)
	}
}

// Only an accepted milestone is delivered, also when the app couldn't act on the
// review and the project paused. Then it is reviewed again.
func TestARefusedMilestoneIsNeverDelivered(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	folder, reviews := f.state.Repository.Folder, 0
	f.answer = func(prompt string) leadTurn {
		if !strings.HasPrefix(prompt, "Review milestone") {
			return leadTurn{}
		}
		if reviews++; reviews == 2 {
			return leadTurn{Done: true, Review: &review{Milestone: 1, Revision: f.state.Plan.Revision, Verdict: "accept", Summary: "It is fast enough."}}
		}
		if err := os.Rename(folder, folder+"-away"); err != nil {
			t.Error(err)
		}
		more, revision := f.state.Plan.Parts[0], f.state.Plan.Revision
		more.ID = "p-more"
		return leadTurn{Review: &review{Milestone: 1, Revision: revision, Verdict: "rework", Summary: "It is too slow."},
			Plan: &plan{Milestone: f.state.Plan.Milestone, Revision: revision + 1, BasedOn: &revision, Parts: []partSpec{more}, Changes: planChanges{Keep: []string{"p-main"}, Cancel: []string{"p-tests"}}}}
	}
	ctx := runEngine(t, f.Engine)
	f.waitFor("both workers", func() bool { return len(f.workers) == 2 })
	f.finish["p-main"] <- "Done."
	f.finish["p-tests"] <- "Done."
	waitFor(t, "the pause", func() bool { return loadState(t, f.Engine, f.state.ChannelID).paused() })
	if err := os.Rename(folder+"-away", folder); err != nil {
		t.Fatal(err)
	}
	if _, err := f.cfg.Store.QueueControl(ctx, f.state.ProjectID, "on", "resume"); err != nil {
		t.Fatal(err)
	}
	f.Wake()
	waitFor(t, "the project", func() bool { return loadState(t, f.Engine, f.state.ChannelID).Done })
	if reviews != 2 {
		t.Fatalf("it was delivered after %d reviews", reviews)
	}
}

// An acceptance counts once everything that came with it is saved.
func TestAnAcceptanceIsSavedLast(t *testing.T) {
	t.Parallel()
	e, s, _ := checkedDelivery(t)
	accepted := s.Delivery.Review
	accepted.Answered, s.Delivery.Review = []string{"gone"}, leadTurn{}
	if err := e.cfg.Workspaces.Deliver(t.Context(), s.Repository, s.Delivery.Members[0].Candidate); err != nil {
		t.Fatal(err)
	}
	said := []store.Message{{ID: "said", Author: store.Author{Kind: "operator"}}}
	if err := e.applyLead(t.Context(), s, accepted, leadSource{key: "review", messages: said}); err == nil || s.Delivery.Review.Review != nil || e.deliveryStarted(t.Context(), s) {
		t.Fatalf("it counts as accepted: %v", err)
	}
	accepted.Answered = nil
	if err := e.applyLead(t.Context(), s, accepted, leadSource{key: "review"}); err != nil || !e.deliveryStarted(t.Context(), s) {
		t.Fatalf("it doesn't count as accepted: %v", err)
	}
}

func TestDeliveryWithoutIntegrationPartSaysMergedCheckSkipped(t *testing.T) {
	t.Parallel()
	engine, state, _ := checkedDelivery(t)
	state.Delivery.Check = nil
	state.Delivery.Review.Review.Launch = &store.LaunchSpec{Kind: "open", Path: "index.html"}
	if err := engine.deliver(t.Context(), state); err != nil {
		t.Fatal(err)
	}
	target, err := engine.cfg.Store.ProjectLaunchTarget(t.Context(), state.ProjectID)
	if err != nil || !target.MergedCheckSkipped || target.Spec == nil {
		t.Fatalf("manual launch projection: %+v %v", target, err)
	}
	messages, err := engine.cfg.Store.FilterMessages(t.Context(), state.ChannelID, "", false, 0, 10)
	if err != nil || !slices.ContainsFunc(messages, func(m store.Message) bool {
		return m.Card != nil && m.Card.DeliveryCard != nil && m.Card.DeliveryCard.Check == nil
	}) {
		t.Fatalf("the delivery claimed a check: %v", err)
	}
}
