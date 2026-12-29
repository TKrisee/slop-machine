package project

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/TKrisee/slop-machine/internal/bench"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

// fakePrograms can install everything but nosuch.
type fakePrograms struct {
	bench.Programs
	mu                 sync.Mutex
	allowed, installed []string
}

func (f *fakePrograms) Find(_ context.Context, name string) (string, error) {
	if name == "nosuch" {
		return "", errors.New("the app can't install nosuch")
	}
	return name + " isn't on this computer. The app can install it.", nil
}
func (f *fakePrograms) Missing(_ context.Context, name string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return !slices.Contains(f.allowed, name)
}
func (f *fakePrograms) Allow(names ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.allowed = append(f.allowed, names...)
}
func (f *fakePrograms) Exact(_ context.Context, name string) (string, error) { return name, nil }
func (f *fakePrograms) Install(_ context.Context, name string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.installed = append(f.installed, name)
	if name == "nosuch" {
		return errors.New("nosuch isn't made for this computer")
	}
	return nil
}
func (f *fakePrograms) has() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.installed)
}

func needing(part partSpec, name, what string) partSpec {
	part.AccessNeeds = []accessRequest{{Access: "program", Program: name, What: what}}
	return part
}

// The start card names what is missing, and Start is the yes to it.
func TestStartAllowsTheProgramsOnItsCard(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	turn := startTurn("A small game.")
	turn.Plan.Parts[0] = needing(turn.Plan.Parts[0], "godot", "Godot, a free game engine")
	unknown := startTurn("A small game.")
	unknown.Plan.Parts[0] = needing(unknown.Plan.Parts[0], "nosuch", "Something")
	e, agents, s := waitingProject(t, unknown, turn)
	programs := &fakePrograms{}
	e.cfg.Programs = programs
	handled(t, e.execute(ctx, s))
	if last := agents.inputs[len(agents.inputs)-1]; !strings.Contains(last, "the app can't install nosuch") {
		t.Fatalf("the Lead isn't told that its program can't be installed: %s", last)
	}
	card := openCard(t, e, s.ChannelID)
	if card.Card.Start.Installs != "Godot, a free game engine (godot)" || len(programs.allowed) != 0 {
		t.Fatalf("the card doesn't say what the app installs: %+v", card.Card.Start)
	}
	handled(t, e.answerCard(ctx, s, replyOnCard(t, e, card, "", startOption)))
	if s = loadState(t, e, s.ChannelID); !slices.Equal(programs.allowed, []string{"godot"}) || e.partAccess(ctx, s, s.Plan.Parts[0], "") != nil {
		t.Fatalf("Start didn't allow the program: %v", programs.allowed)
	}
}

// A program that a later milestone needs is asked for on one card with all
// the others, and installed when its part starts.
func TestALaterMilestoneAsksOnceForItsPrograms(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	e, s, _ := checkedDelivery(t)
	programs := &fakePrograms{}
	e.cfg.Programs, s.Delivery, s.Completed = programs, nil, map[string]partReceipt{}
	parts := s.Plan.Parts
	parts[0], parts[1] = needing(parts[0], "godot", "Godot, a free game engine"), needing(parts[1], "node@22", "Node.js")
	if asked, err := e.pauseForPermission(ctx, s, e.partAccess(ctx, s, parts[0], ""), parts[0].ID); err != nil || !asked {
		t.Fatalf("the part didn't ask: %v %v", asked, err)
	}
	card := openCard(t, e, s.ChannelID)
	if card.Card.Question != "This project needs Godot, a free game engine (godot), and Node.js (node@22). Allow it?" || card.Card.Permission.Programs != "godot node@22" {
		t.Fatalf("one card for both: %+v", card.Card.QuestionCard)
	}
	handled(t, e.answerCard(ctx, s, replyOnCard(t, e, card, "", "allow_permission")))
	for _, part := range parts[:2] {
		handled(t, e.partAccess(ctx, s, part, ""))
		handled(t, e.installPrograms(ctx, s, part, e.local, workspace.Worktree{}))
	}
	if !slices.Equal(programs.installed, []string{"godot", "node@22"}) {
		t.Fatalf("installed %v", programs.installed)
	}
	if on, err := e.cfg.Store.PermissionOn(ctx, store.PermissionRequest{ProjectID: s.ProjectID, Kind: "useHomeFolder"}); err != nil || on {
		t.Fatalf("a yes to programs changed the project's settings: %v %v", on, err)
	}
}

// Each program that a worker finds missing has its own answer. One that the app
// has installed already is the Lead's matter, whatever another card asks.
func TestAFoundProgramHasItsOwnAnswer(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	e, s, _ := checkedDelivery(t)
	programs := &fakePrograms{}
	e.cfg.Programs, s.Delivery, s.Completed = programs, nil, map[string]partReceipt{}
	handled(t, e.projectPlan(ctx, s))
	one, two := s.Plan.Parts[0].ID, s.Plan.Parts[1].ID
	settle := func(id string, err error, worker string) {
		t.Helper()
		handled(t, e.settlePart(ctx, s, startedPart{result: partResult{part: s.Plan.part(id), workerName: worker, err: err}}, ""))
	}
	found := func(id, program string) {
		t.Helper()
		settle(id, errors.Join(errBlocked, &accessNeed{access: "program", what: "A tool", program: program}), "Worker 1")
	}
	stopped := func() []string {
		t.Helper()
		pending, err := e.cfg.Store.PendingProjectInputs(ctx)
		handled(t, err)
		return s.stopped(pending)
	}
	found(one, "godot")
	found(two, "node")
	queued := s.Plan.part(one)
	handled(t, e.answerCard(ctx, s, replyOnCard(t, e, openCard(t, e, s.ChannelID), "", "decline_permission")))
	if e.partAccess(ctx, s, queued, "") == nil {
		t.Fatal("a part that began just then goes on with what they don't want")
	}
	if !slices.Equal(stopped(), []string{one}) {
		t.Fatalf("the Deny stopped %q", stopped())
	}
	before := e.partAccess(ctx, s, s.Plan.part(two), "")
	settle(two, before, "")
	card := openCard(t, e, s.ChannelID)
	if card.Card.Permission.Programs != "node" {
		t.Fatalf("the next card asks for %q", card.Card.Permission.Programs)
	}
	handled(t, e.answerCard(ctx, s, replyOnCard(t, e, card, "", "allow_permission")))
	settle(two, before, "") // the yes came while it began
	found(one, "php")
	if !slices.Equal(stopped(), []string{one}) {
		t.Fatalf("a program with a yes stopped %q", stopped())
	}
	found(two, "node") // it is there, and the worker still can't find it
	if !slices.Equal(stopped(), []string{one, two}) || !slices.Equal(s.Wait.Payload.Parts, []string{one}) || len(s.Wait.Payload.Later) != 0 {
		t.Fatalf("stopped are %q, and the card holds %+v", stopped(), s.Wait.Payload)
	}
}
