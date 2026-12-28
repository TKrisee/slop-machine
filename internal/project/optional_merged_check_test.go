package project

import (
	"errors"
	"fmt"
	"slices"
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
