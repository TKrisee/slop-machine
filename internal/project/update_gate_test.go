package project

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TKrisee/slop-machine/internal/bench"
	"github.com/TKrisee/slop-machine/internal/runner"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/update"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

func TestAnUpdateLetsWhoIsAtWorkFinishAndNobodyElseBegin(t *testing.T) {
	t.Parallel()
	m := newReviewedMilestone(t, func(int, string) (finding, error) { return finding{}, nil })
	gate := &update.Gate{Step: bench.Step}
	m.engine.cfg.Gate = gate
	var before []string
	began := make(chan struct{})
	m.atWork = func() {
		gate.Close()
		before = m.engine.cfg.Store.Working(update.Held)
		close(began)
	}
	done := make(chan struct{})
	go func() { defer close(done); m.run(t) }()
	<-began
	nobodyWorks(t, m.engine)
	report, _, err := m.engine.cfg.Store.PartReport(t.Context(), m.state.ProjectID, m.state.partID(m.state.Plan.Parts[0].ID))
	if err != nil || report == "" || len(m.looks) != 0 {
		t.Fatalf("the worker's report is %q, and the Reviewer has looked %d times: %v", report, len(m.looks), err)
	}
	gate.Open() // the operator has cancelled
	<-done
	if len(m.looks) != 1 || len(before) != 1 || slices.Contains(before, "Reviewer") {
		t.Fatalf("the Reviewer looked %d times, and at work was %q", len(m.looks), before)
	}
}

// nobodyWorks waits until the update can go on.
func nobodyWorks(t *testing.T, e *Engine) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for calm := 0; calm < 10; time.Sleep(20 * time.Millisecond) {
		if calm++; len(e.cfg.Store.Working(update.Held)) != 0 {
			calm = 0
		}
		if time.Now().After(deadline) {
			t.Fatalf("still at work: %q", e.cfg.Store.Working(update.Held))
		}
	}
}

func TestAPictureForTheShopDoesNotHoldTheUpdateUp(t *testing.T) {
	t.Parallel()
	e, _, _ := checkedDelivery(t)
	r := setImageTestRunner(t, e, false, false)
	gate := &update.Gate{Step: bench.Step}
	e.cfg.Gate, r.planning = gate, gate.Close
	msg := say(t, e, store.ShopID, "Draw this in red and show it here.")
	done := make(chan error, 1)
	go func() { done <- e.intake(t.Context(), msg, nil) }()
	for r.roles == nil {
		time.Sleep(time.Millisecond)
	}
	nobodyWorks(t, e)
	gate.Open()
	if err := <-done; err != nil || len(r.roles) != 2 {
		t.Fatalf("%v had a turn: %v", r.roles, err)
	}
}

// What a worker reads at its start counts as handled then, so it reads it only
// once its turn can begin.
func TestAWorkerThatWaitsForTheUpdateHasReadNothingYet(t *testing.T) {
	t.Parallel()
	m := newReviewedMilestone(t, func(int, string) (finding, error) { return finding{}, nil })
	gate, db := &update.Gate{Step: bench.Step}, m.engine.cfg.Store
	m.engine.cfg.Gate = gate
	gate.Close()
	done := make(chan struct{})
	go func() { defer close(done); m.run(t) }()
	for {
		work, err := db.AtWork(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if at := work[store.MainComputer]; len(at) != 0 && strings.HasSuffix(update.Held, at[0].Doing) {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	member := workerID(m.state.partID(m.state.Plan.Parts[0].ID))
	if _, err := db.Send(t.Context(), store.SendInput{ChannelID: m.state.ChannelID, ClientID: "left", TargetMemberID: member, Text: "It's the left one."}); err != nil {
		t.Fatal(err)
	}
	gate.Open()
	<-done
	if len(m.turns) == 0 || !strings.Contains(m.turns[0], "It's the left one.") {
		t.Fatalf("the worker began without its message: %q", m.turns)
	}
}

// The folder in which a worker resolved a conflict goes when the app ends, so
// the update waits until that is saved, which comes after its turn.
func TestAnUpdateWaitsUntilAResolvedConflictIsSaved(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	gate, held := &update.Gate{Step: bench.Step}, false
	f.cfg.Gate = gate
	channel := closingChannel{scriptedChannel(func(context.Context, runner.TurnOptions) (*runner.Turn, error) { return nil, errors.New("enough") }), func() { held = gate.Busy() }}
	_, _ = f.resolveConflicts(t.Context(), f.state, channel, workspace.Integration{Conflicts: []string{"prices.txt"}}, "Preserve both parts.", "Prices")
	if !held || gate.Busy() {
		t.Fatalf("after the turn the update waits: %t, and at the end: %t", held, gate.Busy())
	}
}
