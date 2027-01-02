package project

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TKrisee/slop-machine/internal/bench"
	"github.com/TKrisee/slop-machine/internal/gittest"
	"github.com/TKrisee/slop-machine/internal/mcpproxy"
	"github.com/TKrisee/slop-machine/internal/platform"
	"github.com/TKrisee/slop-machine/internal/runner"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

// runningWorker plans state and shows the worker of its first part as
// running. It returns the part's ID and the worker's name.
func runningWorker(t *testing.T, e *Engine, state *projectState, provider, model string) (string, string) {
	t.Helper()
	if err := e.projectPlan(t.Context(), state); err != nil {
		t.Fatal(err)
	}
	partID := store.ProjectPartID(state.ProjectID, state.Plan.Milestone.Number, state.Plan.Parts[0].ID)
	worker, err := e.cfg.Store.SetPartWorker(t.Context(), state.ProjectID, partID, true, provider, model, "", "")
	if err != nil {
		t.Fatal(err)
	}
	return partID, worker.Name
}

// answerChat runs one Lead turn on the messages that wait and applies what
// it decided to s, as the run loop does.
func answerChat(t *testing.T, e *Engine, s *projectState) error {
	t.Helper()
	if err := e.save(t.Context(), s); err != nil {
		t.Fatal(err)
	}
	at := e.takeLead(s)
	if at == nil {
		t.Fatal("the Lead is busy")
	}
	return errors.Join(e.talk(t.Context(), at), e.applyHanded(t.Context(), s))
}

// chatFixture is a project with two parts, p-main and p-tests, whose fake
// agents do what the test tells them. The test runs the app's own loop.
type chatFixture struct {
	*Engine
	t       *testing.T
	state   *projectState
	mu      sync.Mutex
	lead    []string               // Lead prompts, in order
	workers map[string]string      // a worker's first prompt, by part
	folders map[string]string      // where a part's worker works, and "conflict" for who resolves one
	writes  string                 // what every worker writes to notes.txt, after its part's ID; someone resolves the conflicts then
	seed    string                 // a folder that Git ignores and every worker begins with, also who resolves a conflict
	stopped map[string]bool        // workers whose turn was cancelled
	needs   string                 // the access that a worker that waits asks for, or ""
	awaits  string                 // whom a worker that waits names
	finish  map[string]chan string // ends a part's worker turn with a message; one with a question mark says that it waits for the answer
	answer  func(prompt string) leadTurn
	uses    func(ctx context.Context, id string, opts runner.SessionOptions) // what a part's worker does first, or nil
}

func newChatFixture(t *testing.T, parts ...string) *chatFixture {
	t.Helper()
	e, state, _ := checkedDelivery(t)
	f := &chatFixture{Engine: e, t: t, state: state, workers: map[string]string{}, folders: map[string]string{}, stopped: map[string]bool{}, finish: map[string]chan string{}}
	state.Delivery, state.Allowance = nil, 20
	state.Completed, state.Attempts = map[string]partReceipt{}, map[string]workspace.Worktree{}
	for i := range state.Plan.Parts {
		state.Plan.Parts[i].Check.Command = "true"
	}
	for _, id := range append(parts, "p-main", "p-tests") {
		f.finish[id] = make(chan string, 1)
	}
	f.answer = func(string) leadTurn { return leadTurn{Replies: []reply{{Text: "It goes well."}}} }
	limitWorkers(t, e, 4)
	e.cfg.Runner = f.agents()
	if err := e.projectPlan(t.Context(), state); err != nil {
		t.Fatal(err)
	}
	if err := e.save(t.Context(), state); err != nil {
		t.Fatal(err)
	}
	return f
}

// agents are the Lead and the workers that do what the fixture says.
func (f *chatFixture) agents() *testRouter {
	return &testRouter{Providers: map[string]runner.Runner{"codex": scriptedRunner(func(_ context.Context, opts runner.SessionOptions) (runner.Channel, error) {
		return scriptedChannel(func(ctx context.Context, turn runner.TurnOptions) (*runner.Turn, error) {
			if opts.Role == "lead" {
				f.mu.Lock()
				f.lead = append(f.lead, turn.Input)
				answer := f.answer
				f.mu.Unlock()
				if strings.Contains(turn.Input, "Answer once, ") {
					if !tellsTime(turn.Input) {
						return nil, errors.New("the Lead isn't told what time it is")
					}
					return jsonTurn(map[string]string{"answer": "It is made from your own pictures."})
				}
				return jsonTurn(answer(turn.Input))
			}
			if f.writes != "" && strings.Contains(turn.Input, "Resolve the merge conflicts in ") {
				f.mu.Lock()
				f.folders["conflict"] = opts.CWD
				f.mu.Unlock()
				// On Windows it has no shell but the app's tool.
				if opts.AllowOutsideWorkerCommands != (runtime.GOOS == "windows") {
					return nil, fmt.Errorf("commands with the app's tool: %t", opts.AllowOutsideWorkerCommands)
				}
				if _, err := os.Stat(filepath.Join(opts.CWD, f.seed)); err != nil {
					return nil, err
				}
				if err := os.WriteFile(filepath.Join(opts.CWD, "notes.txt"), []byte("both\n"), 0o600); err != nil {
					return nil, err
				}
				return jsonTurn(workerReport{Status: "done", Summary: "Both are in."})
			}
			for id, finish := range f.finish {
				if strings.Contains(turn.Input, "Your part is "+id+" ") {
					f.mu.Lock()
					f.workers[id], f.folders[id] = turn.Input, opts.CWD
					f.mu.Unlock()
					if f.writes != "" {
						if err := os.WriteFile(filepath.Join(opts.CWD, "notes.txt"), []byte(id+f.writes), 0o600); err != nil {
							return nil, err
						}
					}
					if f.uses != nil {
						f.uses(ctx, id, opts)
					}
					select {
					case message := <-finish:
						if strings.HasSuffix(message, "?") {
							return triedTurn(workerReport{Status: "blocked", Summary: message, Message: &message, Blocker: blocker{Access: f.needs, WaitsFor: f.awaits}})
						}
						if err := callRunCheck(ctx, opts); err != nil {
							return nil, err
						}
						return jsonTurn(workerReport{Status: "done", Summary: "Done.", Message: &message})
					case <-ctx.Done():
						f.mu.Lock()
						f.stopped[id] = true
						f.mu.Unlock()
						return nil, ctx.Err()
					}
				}
			}
			return nil, errors.New("unexpected worker turn")
		}), nil
	})}}
}

func (f *chatFixture) worker(part string) string {
	return workerID(store.ProjectPartID(f.state.ProjectID, 1, part))
}

// tagged are the agents that a message is for, without the "" of nobody.
func tagged(ids ...string) []string {
	return slices.DeleteFunc(ids, func(id string) bool { return id == "" })
}

// send is the customer writing, to the Lead or to tagged agents.
func (f *chatFixture) send(text string, to ...string) store.Message {
	f.t.Helper()
	message, err := f.cfg.Store.Send(f.t.Context(), store.SendInput{ClientID: text, ChannelID: f.state.ChannelID, Text: text, TargetMemberIDs: tagged(to...)})
	if err != nil {
		f.t.Fatal(err)
	}
	f.Wake()
	return message
}

// read is the project chat as "who → whom: text" lines.
func (f *chatFixture) read() string {
	log, err := f.chatLog(f.t.Context(), f.state.ProjectID, "", nil)
	if err != nil {
		f.t.Fatal(err)
	}
	return log
}

func (f *chatFixture) waitFor(what string, done func() bool) {
	f.t.Helper()
	waitFor(f.t, what, func() bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		return done()
	})
}

// look has the chat say who answers what waits, and gives it to them.
func (f *chatFixture) look(ctx context.Context, s *projectState) (talk bool) {
	f.t.Helper()
	inputs, err := f.cfg.Store.InputsFor(ctx, func(m store.Message) string { return f.whoAnswers(s, m) })
	if err != nil {
		f.t.Fatal(err)
	}
	return f.handOver(ctx, s, inputs)
}

func (f *chatFixture) waiting() []store.Message {
	f.t.Helper()
	pending, err := f.cfg.Store.PendingProjectInputs(f.t.Context())
	if err != nil {
		f.t.Fatal(err)
	}
	return pending
}

func TestLeadAnswersWhileTheWorkersRun(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	hold := make(chan struct{})
	f.answer = func(string) leadTurn {
		<-hold
		return leadTurn{Replies: []reply{{Text: "Both parts are being built."}}}
	}
	runEngine(t, f.Engine)
	f.waitFor("both workers", func() bool { return len(f.workers) == 2 })
	f.send("How far are you?", "")
	f.waitFor("the Lead's turn", func() bool { return len(f.lead) == 1 })
	// These two come while the Lead answers, and get one answer together.
	f.send("Will it be ready today?", "")
	f.send("And can I try it?", "")
	close(hold)
	f.waitFor("the second answer", func() bool { return strings.Count(f.read(), "Lead: Both parts are being built.") == 2 })
	waitFor(t, "the messages to be handled", func() bool { return len(f.waiting()) == 0 })
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.stopped) != 0 || len(f.lead) != 2 || !strings.Contains(f.lead[1], "Customer: Will it be ready today?\n") || !tellsTime(f.lead[1]) || !strings.Contains(f.lead[1], "Customer: And can I try it?\n\nIt is ") {
		t.Fatalf("stopped=%v, Lead turns:\n%s", f.stopped, strings.Join(f.lead, "\n---\n"))
	}
	if s := loadState(t, f.Engine, f.state.ChannelID); s.Plan.Revision != 1 || len(s.Completed) != 0 {
		t.Fatalf("answering changed the work: %+v", s.Plan)
	}
}

// tellsTime reports whether an agent can see how old the messages are that waited for it.
func tellsTime(prompt string) bool {
	now := time.Now()
	return strings.Contains(prompt, "It is "+now.Format(clock)+".") || strings.Contains(prompt, "It is "+now.Add(-time.Minute).Format(clock)+".")
}

func TestANewPlanStopsOnlyWhatNoLongerFits(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t, "p-version")
	next := f.state.Plan
	prior := next.Revision
	next.Revision, next.BasedOn = prior+1, &prior
	next.Parts = slices.Clone(next.Parts[:1]) // the app adds the one it keeps
	next.Parts[0].ID, next.Parts[0].Goal = "p-version", "Print the usage and a version line"
	next.Changes = planChanges{Keep: []string{"p-tests"}, Cancel: []string{"p-main"}}
	other := "Worker 2"
	f.answer = func(prompt string) leadTurn {
		if strings.HasPrefix(prompt, "New for you in the project chat:") {
			return leadTurn{Plan: &next, Replies: []reply{{Text: "I start the command again, with its version."}, {To: []string{other}, Text: "The command prints its version too."}}}
		}
		return leadTurn{Done: true, Review: &review{Milestone: 1, Revision: 2, Verdict: "accept", Summary: "Ready."}}
	}
	runEngine(t, f.Engine)
	f.waitFor("both workers", func() bool { return len(f.workers) == 2 })
	f.send("It must also print its version.", "")
	// The other worker runs on: its turn ends only when the test says so.
	f.waitFor("the new part's worker", func() bool { return f.workers["p-version"] != "" })
	f.mu.Lock()
	if !f.stopped["p-main"] || f.stopped["p-tests"] {
		t.Errorf("stopped %v", f.stopped)
	}
	f.mu.Unlock()
	if chat := f.read(); !strings.Contains(chat, "Lead: I start the command again") || !strings.Contains(chat, "Lead → Worker 2: The command prints its version too.") {
		t.Fatalf("the answer waited for the workers:\n%s", chat)
	}
	f.finish["p-tests"] <- "Wrong input is refused now."
	f.finish["p-version"] <- "The command prints its version."
	waitFor(t, "the milestone", func() bool {
		return loadState(t, f.Engine, f.state.ChannelID).Plan.Revision == 2 && f.workersDone("p-tests", "p-version")
	})
	if chat := f.read(); !strings.Contains(chat, "Worker 2: Wrong input is refused now.") || !strings.Contains(chat, "Worker 1: The command prints its version.") {
		t.Fatalf("the reports aren't in the chat:\n%s", chat)
	}
}

// A milestone that keeps taking in work never ends. What repairs it may still
// make it larger.
func TestAWishDoesNotMakeAMilestoneTooLarge(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	next := f.state.Plan
	prior := next.Revision
	next.Revision, next.BasedOn, next.Changes.Keep = prior+1, &prior, []string{"p-main", "p-tests"}
	next.Parts = nil
	for i := range mostParts - 1 {
		part := f.state.Plan.Parts[0]
		part.ID = fmt.Sprintf("p-more-%d", i)
		next.Parts = append(next.Parts, part)
	}
	f.answer = func(prompt string) leadTurn {
		if strings.Contains(prompt, "15 parts at most and the next one 15, and this plan has 16 and 0") {
			return leadTurn{Replies: []reply{{Text: "It comes with the next milestone."}}}
		}
		return leadTurn{Plan: &next}
	}
	runEngine(t, f.Engine)
	f.waitFor("both workers", func() bool { return len(f.workers) == 2 })
	f.send("Add all of this, too.", "")
	f.waitFor("the Lead's answer", func() bool { return strings.Contains(f.read(), "It comes with the next milestone.") })
	if s := loadState(t, f.Engine, f.state.ChannelID); s.Plan.Revision != prior {
		t.Fatalf("the milestone grew to %d parts", len(s.Plan.Parts))
	}
	if err := f.sayOnce(t.Context(), f.state, 1, leadID(f.state.ProjectID), "GitHub's checks failed. The Lead looks at it.", ""); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the repair", func() bool { return len(loadState(t, f.Engine, f.state.ChannelID).Plan.Parts) == mostParts+1 })
}

// A long milestone goes through many folders, and each can be large: one that
// nothing uses any more goes while the other parts still build.
func TestAFolderNothingUsesGoesDuringTheWork(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t, "p-first", "p-second", "p-after")
	f.writes = " was here\n"
	parts := f.state.Plan.Parts
	base := parts[0]
	f.seed = "built"
	base.Dependencies, base.SeedFolders = nil, []string{f.seed}
	if err := os.Mkdir(filepath.Join(f.state.Repository.Folder, f.seed), 0o700); err != nil {
		t.Fatal(err)
	}
	part := func(id string, on ...string) partSpec {
		p := base
		p.ID, p.Dependencies = id, on
		return p
	}
	f.state.Plan.Parts = []partSpec{part("p-first"), part("p-second"), part("p-main"), part("p-tests")}
	f.state.Plan.Revision++
	if err := f.projectPlan(t.Context(), f.state); err != nil {
		t.Fatal(err)
	}
	if err := f.save(t.Context(), f.state); err != nil {
		t.Fatal(err)
	}
	next := f.state.Plan
	prior := next.Revision
	next.Revision, next.BasedOn = prior+1, &prior
	next.Parts = []partSpec{part("p-after", "p-first")}
	next.Changes = planChanges{Keep: []string{"p-first", "p-second", "p-tests"}, Cancel: []string{"p-main"}}
	f.answer = func(prompt string) leadTurn {
		if strings.Contains(prompt, "Leave the main part out.") {
			return leadTurn{Plan: &next, Replies: []reply{{Text: "I change the plan."}}}
		}
		return leadTurn{}
	}
	runEngine(t, f.Engine)
	f.waitFor("the workers", func() bool { return len(f.workers) == 4 })
	there := func(who string) bool {
		_, err := os.Stat(f.folders[who])
		return err == nil
	}
	f.finish["p-first"] <- "The first is in."
	waitFor(t, "the first part", func() bool { return f.workersDone("p-first") })
	f.finish["p-second"] <- "The second is in."
	waitFor(t, "the second part", func() bool { return f.workersDone("p-second") })
	f.waitFor("the conflict's folder to go", func() bool { return f.folders["conflict"] != "" && !there("conflict") })
	f.mu.Lock()
	if !there("p-first") || !there("p-second") {
		t.Error("the folder of a part whose check may run again before the delivery is gone")
	}
	f.mu.Unlock()
	f.send("Leave the main part out.", "")
	f.waitFor("the folders the new plan has no use for", func() bool { return !there("p-main") && !there("p-first") })
	f.mu.Lock()
	defer f.mu.Unlock()
	if !there("p-second") || !there("p-tests") || f.stopped["p-tests"] {
		t.Error("the new plan took a folder it still uses")
	}
	saved := gittest.Git(t, f.state.Repository.Folder, "for-each-ref", "--format=%(refname)", "refs/agentchat/archives/"+f.state.ProjectID)
	if saved == "" || strings.Contains(saved, "\n") || gittest.Git(t, f.state.Repository.Folder, "show", saved+":notes.txt") != "p-main was here" {
		t.Errorf("the stopped worker's unsaved work is kept as %q", saved)
	}
}

// A Pause that comes while the last part is combined holds before the
// milestone's own check, which can take long. What a clash changed after a check
// isn't proven by it.
func TestAPauseAtTheEndOfTheBuildHolds(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	f.writes = " was here\n"
	f.cfg.Workspaces.Dropped = func(folder string) error {
		f.mu.Lock()
		last := folder == f.folders["conflict"]
		f.mu.Unlock()
		if !last {
			return nil
		}
		_, err := f.cfg.Store.QueueControl(t.Context(), f.state.ProjectID, "late", "pause")
		f.Wake()
		time.Sleep(300 * time.Millisecond)
		return err
	}
	runEngine(t, f.Engine)
	f.waitFor("both workers", func() bool { return len(f.workers) == 2 })
	f.finish["p-main"] <- "The command is in."
	f.finish["p-tests"] <- "The tests are in."
	waitFor(t, "the pause", func() bool { return loadState(t, f.Engine, f.state.ChannelID).Control == "pause" })
	s := loadState(t, f.Engine, f.state.ChannelID)
	if len(s.Completed) != 2 || s.Delivery != nil {
		t.Fatalf("%d parts are done, and the delivery began after the Pause: %+v", len(s.Completed), s.Delivery)
	}
	for id := range s.Completed {
		if commits := tips(t, f.Engine, s); f.proven(t.Context(), s, s.Plan.part(id), commits) {
			t.Errorf("the check of %s proves files that a clash changed after it", id)
		}
	}
}

// A folder that is still being deleted holds space that the next part needs.
func TestAPartWaitsForTheSpaceBeingFreed(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	f.writes = " was here\n"
	f.state.Plan.Parts[1].Dependencies = []string{"p-main"}
	var deleting atomic.Bool
	f.cfg.AdmitWork = func(string) error {
		if deleting.Load() {
			return &platform.LowDiskError{Free: 1, Floor: 2}
		}
		return nil
	}
	f.cfg.Workspaces.Dropped = func(string) error {
		deleting.Store(true)
		time.Sleep(time.Second)
		deleting.Store(false)
		return nil
	}
	f.state.Plan.Revision++
	if err := errors.Join(f.projectPlan(t.Context(), f.state), f.save(t.Context(), f.state)); err != nil {
		t.Fatal(err)
	}
	runEngine(t, f.Engine)
	f.waitFor("the first worker", func() bool { return len(f.workers) == 1 })
	f.finish["p-main"] <- "The command is in."
	f.waitFor("the second worker", func() bool { return len(f.workers) == 2 })
	if s := loadState(t, f.Engine, f.state.ChannelID); s.Wait != nil {
		t.Errorf("the project waits for space that is being freed: %+v", s.Wait)
	}
}

func TestAPartDoneAgainGoesOnInItsFolder(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	next := f.state.Plan
	prior := next.Revision
	next.Revision, next.BasedOn = prior+1, &prior
	next.Parts = slices.Clone(next.Parts)
	next.Parts[0].Goal = "Print the usage and a version line"
	next.Changes = planChanges{Keep: []string{"p-tests"}, Cancel: []string{"p-main"}}
	f.answer = func(string) leadTurn { return leadTurn{Plan: &next} }
	runEngine(t, f.Engine)
	f.waitFor("both workers", func() bool { return len(f.workers) == 2 })
	folder := loadState(t, f.Engine, f.state.ChannelID).Attempts["p-main"].Path
	f.send("It must also print its version.", "")
	f.waitFor("the part's next worker", func() bool { return strings.Contains(f.workers["p-main"], "version line") })
	f.mu.Lock()
	defer f.mu.Unlock()
	if input := f.workers["p-main"]; !strings.Contains(input, folder) || !strings.Contains(input, "This part was worked on before") {
		t.Fatalf("the next worker doesn't go on in %s:\n%s", folder, input)
	}
}

// The Lead has a part that has begun build on another one: it goes on with its
// own work, and what it builds on now comes in.
func TestAPartListedAgainGetsWhatItBuildsOn(t *testing.T) {
	t.Parallel()
	for name, want := range map[string]struct{ on, file, text string }{
		"finished":                       {"p-tests", "p-tests.txt", "Your folder has it now, with your own changes on top."},
		"finished in the same places":    {"p-tests", "notes.txt", "the others changed the same places as you in notes.txt"},
		"finished behind one that looks": {"p-look", "p-tests.txt", "Your folder has it now, with your own changes on top."},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newChatFixture(t, "p-look")
			look := f.state.Plan.Parts[1]
			look.ID, look.Dependencies = "p-look", []string{"p-tests"}
			f.state.Plan.Parts = append(f.state.Plan.Parts, look)
			if err := errors.Join(f.projectPlan(t.Context(), f.state), f.save(t.Context(), f.state)); err != nil {
				t.Fatal(err)
			}
			mine := "p-main.txt"
			if want.file == "notes.txt" {
				mine = want.file
			}
			var begun sync.Map
			f.uses = func(_ context.Context, id string, opts runner.SessionOptions) {
				if _, again := begun.LoadOrStore(id, true); again || id == "p-look" {
					return
				}
				file := want.file
				if id == "p-main" {
					file = mine
				}
				gittest.Write(t, opts.CWD, file, id+"\n")
			}
			next := f.state.Plan
			prior := next.Revision
			next.Revision, next.BasedOn = prior+1, &prior
			next.Parts = slices.Clone(next.Parts)
			next.Parts[0].Goal, next.Parts[0].Dependencies = "Print the usage and a version line", []string{want.on}
			next.Changes = planChanges{Keep: []string{"p-tests", "p-look"}, Cancel: []string{"p-main"}}
			f.answer = func(prompt string) leadTurn {
				if strings.Contains(prompt, "It must also print its version.") {
					return leadTurn{Plan: &next}
				}
				return leadTurn{}
			}
			runEngine(t, f.Engine)
			f.waitFor("both workers", func() bool { return len(f.workers) == 2 })
			folder := f.folders["p-main"]
			f.send("It must also print its version.", "")
			f.waitFor("the new plan", func() bool { return f.stopped["p-main"] })
			f.finish["p-tests"] <- "The tests are in."
			f.finish["p-look"] <- "They look right."
			f.waitFor("the part's next worker", func() bool { return strings.Contains(f.workers["p-main"], "version line") })
			f.mu.Lock()
			defer f.mu.Unlock()
			if input := f.workers["p-main"]; !strings.Contains(input, folder) || !strings.Contains(input, "This part was worked on before") || !strings.Contains(input, want.text) {
				t.Fatalf("its next worker doesn't know what it has in %s:\n%s", folder, input)
			}
			has := map[string]string{want.file: "p-tests\n"}
			has[mine] = "p-main\n"
			for file, text := range has {
				if got, err := os.ReadFile(filepath.Join(folder, file)); err != nil || string(got) != text {
					t.Errorf("%s is %q, %v", file, got, err)
				}
			}
		})
	}
}

// The other way round: what it was begun on is no longer wanted.
func TestAPartListedAgainLosesWhatThePlanDropped(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	var begun sync.Map
	f.uses = func(_ context.Context, id string, opts runner.SessionOptions) {
		if _, again := begun.LoadOrStore(id, true); !again {
			gittest.Write(t, opts.CWD, id+".txt", id+"\n")
		}
	}
	f.state.Plan.Parts[0].Dependencies = []string{"p-tests"}
	if err := errors.Join(f.projectPlan(t.Context(), f.state), f.save(t.Context(), f.state)); err != nil {
		t.Fatal(err)
	}
	next := f.state.Plan
	prior := next.Revision
	next.Revision, next.BasedOn = prior+1, &prior
	next.Parts = slices.Clone(next.Parts[:1])
	next.Parts[0].Goal, next.Parts[0].Dependencies = "Print a version line", nil
	next.Changes = planChanges{Cancel: []string{"p-tests", "p-main"}}
	f.answer = func(prompt string) leadTurn {
		if strings.Contains(prompt, "Leave the tests out.") {
			return leadTurn{Plan: &next}
		}
		return leadTurn{}
	}
	runEngine(t, f.Engine)
	f.finish["p-tests"] <- "The tests are in."
	f.waitFor("the part's first worker", func() bool { return f.workers["p-main"] != "" })
	f.mu.Lock()
	folder := f.folders["p-main"]
	f.mu.Unlock()
	there := func(file string) bool {
		_, err := os.Stat(filepath.Join(folder, file))
		return err == nil
	}
	waitFor(t, "its work", func() bool { return there("p-main.txt") })
	if !there("p-tests.txt") {
		t.Fatal("it was begun without what it builds on")
	}
	f.send("Leave the tests out.", "")
	f.waitFor("the part's next worker", func() bool { return strings.Contains(f.workers["p-main"], "version line") })
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.folders["p-main"] != folder || !there("p-main.txt") || there("p-tests.txt") || !strings.Contains(f.workers["p-main"], "Your folder has it now, with your own changes on top.") {
		t.Fatalf("in %s its next worker reads:\n%s", f.folders["p-main"], f.workers["p-main"])
	}
}

// The Lead takes a part out of the plan that is being worked on, and puts it
// back as soon as its worker has stopped.
func TestAPartThatIsPutBackGoesOnWithItsWork(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	f.uses = func(_ context.Context, id string, opts runner.SessionOptions) {
		if _, err := os.Stat(filepath.Join(opts.CWD, id+".txt")); err != nil {
			gittest.Write(t, opts.CWD, id+".txt", id+"\n")
		}
	}
	plan := f.state.Plan
	revised := func(after int, parts []partSpec, changes planChanges) leadTurn {
		next, prior := plan, plan.Revision+after
		next.Revision, next.BasedOn, next.Parts, next.Changes = prior+1, &prior, parts, changes
		return leadTurn{Plan: &next}
	}
	f.answer = func(prompt string) leadTurn {
		switch {
		case strings.Contains(prompt, "Now the main part."):
			return revised(1, []partSpec{plan.part("p-main")}, planChanges{Keep: []string{"p-tests"}})
		case strings.Contains(prompt, "Not the main part for now."):
			return revised(0, nil, planChanges{Keep: []string{"p-tests"}, Cancel: []string{"p-main"}})
		}
		return leadTurn{}
	}
	runEngine(t, f.Engine)
	worker := func(name string) (input, folder string) {
		t.Helper()
		f.waitFor(name, func() bool { return f.workers["p-main"] != "" })
		f.mu.Lock()
		defer f.mu.Unlock()
		input, folder = f.workers["p-main"], f.folders["p-main"]
		delete(f.workers, "p-main")
		return input, folder
	}
	_, first := worker("the part's first worker")
	waitFor(t, "its work", func() bool { _, err := os.Stat(filepath.Join(first, "p-main.txt")); return err == nil })
	f.send("Not the main part for now.", "")
	f.waitFor("its worker to stop", func() bool { return f.stopped["p-main"] })
	f.send("Now the main part.", "")
	input, folder := worker("the part's next worker")
	if text, err := os.ReadFile(filepath.Join(folder, "p-main.txt")); err != nil || string(text) != "p-main\n" || !strings.Contains(input, "This part was worked on before") {
		t.Fatalf("it begins from nothing in %s, not with what was done in %s: %v\n%s", folder, first, err, input)
	}
}

// The customer can change what the project should become while it is built:
// what is being built goes on, and the milestones after it change.
func TestTheCustomerChangesTheGoalDuringTheWork(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	online := milestone{Number: 2, Title: "Online for your customers", Requirements: []string{"r-online"}, TryIt: "Open it on your phone"}
	f.state.Requirements = append(f.state.Requirements, requirement{ID: "r-online", Text: "It is on the internet."})
	f.state.Roadmap = append(f.state.Roadmap, online, milestone{Number: 3, Title: "Payments", TryIt: "Pay"})
	if err := f.save(t.Context(), f.state); err != nil {
		t.Fatal(err)
	}
	next := f.state.Plan
	prior := next.Revision
	next.Revision, next.BasedOn = prior+1, &prior
	next.Parts, next.Changes = nil, planChanges{Keep: []string{"p-main", "p-tests"}}
	next.Milestone.Name = "The command"
	reminders := milestone{Number: 2, Name: "Mails", Title: "Reminders", Requirements: []string{"r-reminders"}, TryIt: "Wait a day"}
	f.answer = func(string) leadTurn {
		return leadTurn{Plan: &next, Roadmap: &roadmapChange{
			Requirements: []requirement{{ID: "r-reminders", Text: "Customers get a reminder."}},
			Milestones:   []milestone{f.state.Roadmap[0], reminders},
		}}
	}
	runEngine(t, f.Engine)
	f.waitFor("both workers", func() bool { return len(f.workers) == 2 })
	f.send("Don't put it online, remind people the day before instead.", "")
	waitFor(t, "the new roadmap", func() bool { return loadState(t, f.Engine, f.state.ChannelID).Plan.Revision == next.Revision })
	s := loadState(t, f.Engine, f.state.ChannelID)
	if len(s.Roadmap) != 2 || s.Roadmap[1].Title != "Reminders" || !slices.ContainsFunc(s.Requirements, func(r requirement) bool { return r.ID == "r-reminders" }) {
		t.Fatalf("the roadmap didn't change: %+v %+v", s.Roadmap, s.Requirements)
	}
	waitFor(t, "the roadmap on the screen", func() bool {
		snapshot, err := f.cfg.Store.Snapshot(t.Context())
		return err == nil && len(snapshot.Milestones) == 2 && snapshot.Milestones[1].Title == "Reminders" && snapshot.Milestones[1].Name == "Mails" && snapshot.Milestones[0].Name == "The command"
	})
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.stopped) != 0 {
		t.Fatalf("the change stopped work it kept: %v", f.stopped)
	}
}

// After Stop, a message that says to go on starts the work again. Others
// leave it stopped, also one with a new plan.
func TestAMessageStartsStoppedWorkAgain(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	next := f.state.Plan
	prior := next.Revision
	next.Revision, next.BasedOn = prior+1, &prior
	next.Changes = planChanges{Keep: []string{"p-main", "p-tests"}}
	f.answer = func(prompt string) leadTurn {
		if strings.Contains(prompt, "Worker 1: Go on") {
			return leadTurn{GoOn: strings.Contains(prompt, "Return go_on true"), Replies: []reply{{Text: "I go on."}}}
		}
		return leadTurn{Plan: &next, Replies: []reply{{Text: "It is stopped."}}}
	}
	early := f.send("Make it blue", "") // the Lead reads it only after the Stop
	f.state.Control, f.state.ControlSeq = "stop", early.Seq+1
	if err := f.save(t.Context(), f.state); err != nil {
		t.Fatal(err)
	}
	runEngine(t, f.Engine)
	waitFor(t, "the new plan", func() bool { return len(f.waiting()) == 0 })
	if s := loadState(t, f.Engine, f.state.ChannelID); s.Control != "stop" || s.Plan.Revision != next.Revision {
		t.Fatalf("control %q, revision %d", s.Control, s.Plan.Revision)
	}
	f.send("Go on", f.worker("p-main")) // nobody else answers for a worker now
	f.waitFor("both workers", func() bool { return len(f.workers) == 2 })
}

// When the customer asks the Lead for it, all work pauses as with the button.
// Another agent can't have that.
func TestTheLeadPausesTheWorkWhenAsked(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	f.answer = func(string) leadTurn {
		return leadTurn{Pause: "pause-now", Replies: []reply{{Text: "Everyone stops now."}}}
	}
	heard := []store.Message{{ID: "m", Author: store.Author{Kind: "worker"}}}
	if err := f.speak(t.Context(), f.state, &leadTurn{Pause: "pause"}, "turn", heard); err != nil || len(f.waiting()) != 0 {
		t.Fatalf("a worker had the work paused: %v", err)
	}
	asked := []store.Message{{ID: "m", Seq: 5, Author: store.Author{Kind: "operator"}}}
	for _, one := range []struct {
		starting, done bool
		pressed        int64 // where the customer last stopped or had it go on
		pauses         int
	}{{false, false, 6, 0}, {false, true, 0, 0}, {true, true, 0, 1}} {
		f.state.Starting, f.state.Done, f.state.ControlSeq = one.starting, one.done, one.pressed
		if err := f.save(t.Context(), f.state); err != nil {
			t.Fatal(err)
		}
		before := len(f.waiting())
		if err := f.speak(t.Context(), f.state, &leadTurn{Pause: "pause"}, fmt.Sprint(one), asked); err != nil || len(f.waiting())-before != one.pauses {
			t.Fatalf("%+v: %d pauses, %v", one, len(f.waiting())-before, err)
		}
	}
	f.state.Starting, f.state.Done, f.state.ControlSeq = false, false, 0
	if err := f.save(t.Context(), f.state); err != nil {
		t.Fatal(err)
	}
	f.send("Stop all work", "")
	runEngine(t, f.Engine)
	waitFor(t, "the pause", func() bool { return loadState(t, f.Engine, f.state.ChannelID).Control == "pause" })
}

// A message from before the Stop can't undo it, also when the Lead was still
// reading it.
func TestAnOlderMessageCannotUndoAStop(t *testing.T) {
	t.Parallel()
	s := &projectState{Control: "stop", ControlSeq: 7}
	if s.goOn(store.Message{Seq: 6}); s.Control != "stop" {
		t.Fatal("the older message started the work")
	}
	if s.goOn(store.Message{Seq: 8}); s.Control != "" {
		t.Fatal("the newer message didn't start the work")
	}
}

// Work that a problem paused goes on when the customer says so, with its
// turns and repairs back as after Resume.
func TestAMessageStartsPausedWorkAgain(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	f.answer = func(prompt string) leadTurn {
		return leadTurn{GoOn: strings.Contains(prompt, "The work is paused: the page stays empty"), Replies: []reply{{Text: "I try it again."}}}
	}
	f.state.Turns, f.state.Allowance, f.state.Repairs = 12, 12, 2
	f.state.pause(time.Time{}, "the page stays empty")
	if err := f.save(t.Context(), f.state); err != nil {
		t.Fatal(err)
	}
	runEngine(t, f.Engine)
	f.send("Please try again.", "")
	f.waitFor("both workers", func() bool { return len(f.workers) == 2 })
}

// While a Pause waits for the running turns, the Lead still answers, Resume
// undoes it, and Stop still stops.
func TestTheChatGoesOnWhileAPauseWaits(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	runEngine(t, f.Engine)
	press := func(id, action string) {
		if _, err := f.cfg.Store.QueueControl(t.Context(), f.state.ProjectID, id, action); err != nil {
			t.Fatal(err)
		}
		f.Wake()
	}
	f.waitFor("both workers", func() bool { return len(f.workers) == 2 })
	control := func(want string) {
		waitFor(t, "the button "+want, func() bool { return loadState(t, f.Engine, f.state.ChannelID).Control == want })
	}
	press("1", "pause")
	control("pause")
	press("2", "resume")
	control("")
	press("3", "pause")
	control("pause")
	f.send("How far are you?", "")
	f.waitFor("the answer", func() bool { return strings.Contains(f.read(), "Lead: It goes well.") && len(f.stopped) == 0 })
	press("4", "stop")
	f.waitFor("the stop", func() bool { return len(f.stopped) == 2 })
	control("stop")
}

// A worker that waited for an answer finds it in the project's context.
func TestAWaitingWorkerGetsTheAnswer(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	if err := f.saveQuestions(t.Context(), f.state, []question{{Text: "Which colour?", Blocking: true, Parts: []string{"p-main"}}}, leadSource{key: "test"}); err != nil {
		t.Fatal(err)
	}
	f.answer = func(string) leadTurn {
		return leadTurn{Answered: []int64{openCard(t, f.Engine, f.state.ChannelID).Seq}, Assumptions: []string{"The buttons are teal."}}
	}
	runEngine(t, f.Engine)
	f.waitFor("the other worker", func() bool { return len(f.workers) == 1 && f.workers["p-tests"] != "" })
	f.send("Teal, like my logo.", "")
	f.waitFor("the worker that waited", func() bool { return len(f.workers) == 2 })
	context, err := os.ReadFile(filepath.Join(f.cfg.Store.ProjectDir(f.state.ProjectID), "context.json"))
	if err != nil || !strings.Contains(string(context), "Teal, like my logo.") || !strings.Contains(string(context), "The buttons are teal.") {
		t.Fatalf("the answer isn't there: %v\n%s", err, context)
	}
}

// A question has one name for the Lead, its number in the chat. One that was
// settled while the Lead was thinking is no reason to ask it again.
func TestTheLeadNamesAQuestionByItsNumber(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newChatFixture(t)
	handled(t, f.saveQuestions(ctx, f.state, []question{{Text: "Which colour?", Blocking: true}}, leadSource{key: "test"}))
	card, said := openCard(t, f.Engine, f.state.ChannelID), f.send("Teal.", "")
	if chat, err := f.leadChat(ctx, f.state, nil); err != nil || strings.Count(chat, fmt.Sprintf("#%d", card.Seq)) != 2 || strings.Contains(chat, card.ID) {
		t.Errorf("the open question and the chat name it differently: %v\n%s", err, chat)
	}
	out := leadTurn{Answered: []int64{card.Seq}, Waiting: []partWait{{Part: "p-main", On: fmt.Sprintf("#%d", card.Seq)}, {Part: "p-main", On: "p-tests"}}}
	if err := f.validateReplies(ctx, f.state, &out); err != nil || out.Waiting[0].On != card.ID || out.Waiting[1].On != "p-tests" {
		t.Errorf("%v, it waits for %+v", err, out.Waiting)
	}
	handled(t, f.cfg.Store.CloseQuestion(ctx, card.ID, "No longer needed."))
	if err := f.validateReplies(ctx, f.state, &out); err != nil {
		t.Errorf("it was settled meanwhile: %v", err)
	}
	asked, _, err := f.say(ctx, store.ChatPost{ProjectID: f.state.ProjectID, From: f.worker("p-main"), Text: "Is teal fine?"})
	handled(t, err)
	if err := f.validateReplies(ctx, f.state, &leadTurn{Answered: []int64{asked.Seq}}); err != nil {
		t.Errorf("a question that a worker asked without a card: %v", err)
	}
	news, err := f.cfg.Store.SendAppMessage(ctx, store.AppMessageInput{ChannelID: f.state.ChannelID, ClientID: "news", Text: "It is delivered."})
	handled(t, err)
	for _, message := range []store.Message{said, news} {
		if err := f.validateReplies(ctx, f.state, &leadTurn{Answered: []int64{message.Seq}}); err == nil || !strings.Contains(err.Error(), "not a question") {
			t.Errorf("%q counts as a question: %v", message.Text, err)
		}
	}
}

// The Lead takes back a rule that a newer one replaces, by the ID the project's
// context shows, and no agent reads the old one any more.
func TestANewRuleReplacesTheOldOne(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	f.state.Assumptions = []string{"The page is wide.", "The buttons are blue.", "The text is large."}
	handled(t, f.save(t.Context(), f.state))
	context := func() string {
		file, err := f.contextPacket(t.Context(), loadState(t, f.Engine, f.state.ChannelID))
		handled(t, err)
		data, err := os.ReadFile(file)
		handled(t, err)
		return string(data)
	}
	id := noteID("The buttons are blue.")
	if seen := context(); !strings.Contains(seen, id) {
		t.Fatalf("the context has no ID for it: %s", seen)
	}
	f.answer = func(prompt string) leadTurn {
		if !strings.Contains(prompt, "have no blue, wide") { // all that are wrong at once: there is one more try
			return leadTurn{Assumptions: []string{"The buttons are teal."}, Dropped: []string{"blue", id, "wide"}}
		}
		return leadTurn{Assumptions: []string{"The buttons are teal.", "The page is wide."}, Dropped: []string{id}}
	}
	runEngine(t, f.Engine)
	f.send("Teal buttons, not blue.", "")
	waitFor(t, "the new rule", func() bool {
		return slices.Equal(loadState(t, f.Engine, f.state.ChannelID).Assumptions, []string{"The text is large.", "The buttons are teal.", "The page is wide."})
	})
	f.mu.Lock()
	f.answer = func(string) leadTurn { return leadTurn{Dropped: []string{noteID("The page is wide.")}} }
	f.mu.Unlock()
	f.send("The page can be any width.", "")
	waitFor(t, "a rule to go without a new one", func() bool { return len(loadState(t, f.Engine, f.state.ChannelID).Assumptions) == 2 })
	if seen := context(); strings.Contains(seen, "blue") || strings.Contains(seen, "wide") {
		t.Fatalf("the agents still read the old rule: %s", seen)
	}
}

// threeParts are the fixture's two parts and "p-more", which needs these.
func threeParts(t *testing.T, needs ...string) *chatFixture {
	t.Helper()
	f := newChatFixture(t, "p-more")
	more := f.state.Plan.Parts[0]
	more.ID, more.Title, more.Dependencies = "p-more", "More", needs
	f.state.Plan.Parts, f.state.Plan.Revision = append(f.state.Plan.Parts, more), f.state.Plan.Revision+1
	if err := errors.Join(f.projectPlan(t.Context(), f.state), f.save(t.Context(), f.state)); err != nil {
		t.Fatal(err)
	}
	return f
}

// A worker that can't go on holds up nobody else: the Lead hears it at once and
// has to say how the part goes on, and its answer or the customer's starts the
// part again while the others still run.
func TestAStoppedPartGoesOnWhileTheOthersRun(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	name := ""
	f.answer = func(prompt string) leadTurn {
		switch {
		case strings.Contains(prompt, "Validation errors"):
			return leadTurn{Replies: []reply{{To: []string{name}, Text: "Take teal."}}}
		case strings.Contains(prompt, "Round, please."):
			return leadTurn{Answered: []int64{openCard(t, f.Engine, f.state.ChannelID).Seq}}
		case strings.Contains(prompt, "Round or square?"):
			return leadTurn{Questions: []question{{Text: "Which shape do you like?", Blocking: true, Parts: []string{"p-main"}}}}
		}
		return leadTurn{} // leaves the part without a word
	}
	runEngine(t, f.Engine)
	again := func(what, brief string) {
		t.Helper()
		f.waitFor(what, func() bool { return strings.Contains(f.workers["p-main"], brief) })
	}
	f.waitFor("both workers", func() bool { return len(f.workers) == 2 })
	worker, err := f.cfg.Store.Member(t.Context(), f.state.ProjectID, f.worker("p-main"))
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	name = worker.Name
	f.mu.Unlock()
	f.finish["p-main"] <- "Which colour?"
	again("the Lead's answer to the worker", "Take teal.")
	f.finish["p-main"] <- "Round or square?"
	f.waitFor("the question to the customer", func() bool { return strings.Contains(f.read(), "Which shape do you like?") })
	f.send("Round, please.", "")
	again("the worker with the customer's answer", "Round or square?")
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.stopped) != 0 || len(f.lead) != 4 {
		t.Fatalf("stopped %v after %d turns of the Lead", f.stopped, len(f.lead))
	}
}

// Neither does one whose folder can't be made ready.
func TestAPartThatCannotBeginHoldsUpOnlyItself(t *testing.T) {
	t.Parallel()
	f := threeParts(t, "p-main")
	var refuses atomic.Bool
	f.cfg.AdmitWork = func(string) error {
		if refuses.Load() {
			return errors.New("its folder can't be read")
		}
		return nil
	}
	name := ""
	f.answer = func(string) leadTurn {
		refuses.Store(false)
		return leadTurn{Replies: []reply{{To: []string{name}, Text: "Go on."}}}
	}
	runEngine(t, f.Engine)
	f.waitFor("both workers", func() bool { return len(f.workers) == 2 })
	worker, err := f.cfg.Store.Member(t.Context(), f.state.ProjectID, workerID(f.state.partID(f.state.Plan.part("p-more"))))
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	name = worker.Name
	f.mu.Unlock()
	refuses.Store(true)
	f.finish["p-main"] <- "Done."
	f.waitFor("the third worker", func() bool { return f.workers["p-more"] != "" })
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.stopped) != 0 || len(f.lead) != 1 || !strings.Contains(f.lead[0], "Part p-more: its folder can't be read") {
		t.Fatalf("stopped %v, the Lead heard: %v", f.stopped, f.lead)
	}
}

// The customer reads at once that there is no space for the next part, and not
// only when everyone else has finished.
func TestAFullDiskIsSaidWhileAnotherPartRuns(t *testing.T) {
	t.Parallel()
	f := threeParts(t, "p-main")
	var full atomic.Bool
	f.cfg.AdmitWork = func(string) error {
		if full.Load() {
			return &platform.LowDiskError{Free: 1, Floor: 2}
		}
		return nil
	}
	runEngine(t, f.Engine)
	f.waitFor("both workers", func() bool { return len(f.workers) == 2 })
	full.Store(true)
	f.finish["p-main"] <- "Done."
	waitFor(t, "the project to wait", func() bool { return loadState(t, f.Engine, f.state.ChannelID).paused() })
}

// Neither does a finished part that can't be combined with the others.
func TestAPartThatCannotBeCombinedHoldsUpOnlyItself(t *testing.T) {
	t.Parallel()
	f := threeParts(t)
	name := ""
	f.answer = func(string) leadTurn {
		return leadTurn{Replies: []reply{{To: []string{name}, Text: "Try it once more."}}}
	}
	runEngine(t, f.Engine)
	f.waitFor("all workers", func() bool { return len(f.workers) == 3 })
	worker, err := f.cfg.Store.Member(t.Context(), f.state.ProjectID, f.worker("p-more"))
	if err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	name = worker.Name
	f.mu.Unlock()
	for id, tree := range loadState(t, f.Engine, f.state.ChannelID).Attempts {
		gittest.Write(t, tree.Path, "same.txt", id+"\n")
	}
	f.finish["p-main"] <- "Done."
	waitFor(t, "the first part", func() bool { _, done := loadState(t, f.Engine, f.state.ChannelID).Completed["p-main"]; return done })
	f.finish["p-more"] <- "Done." // the fixture has no agent for the conflict
	f.waitFor("the worker with the Lead's answer", func() bool { return strings.Contains(f.workers["p-more"], "Try it once more.") })
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.stopped) != 0 || len(f.lead) != 1 || !strings.Contains(f.lead[0], "couldn't be combined") {
		t.Fatalf("stopped %v, the Lead heard: %v", f.stopped, f.lead)
	}
}

// What fails before the Lead has looked is one failure. The Lead owes a word on
// every part that waits, except when its plan has dropped it or an open question
// holds the whole project. The third failure in a row pauses the project.
func TestWhatTheLeadOwesPartsThatStopped(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	ctx, parts := t.Context(), f.state.Plan.Parts
	fail := func(part partSpec) {
		t.Helper()
		if err := f.partStopped(ctx, f.state, partResult{part: part, err: errors.New("the check failed")}); err != nil {
			t.Fatal(err)
		}
	}
	fail(parts[0])
	fail(parts[1])
	notes := f.waiting()
	owed := f.settled(ctx, f.state, leadTurn{}, notes)
	if f.state.Failures != 1 || owed == nil || !strings.Contains(owed.Error(), parts[0].ID) || !strings.Contains(owed.Error(), parts[1].ID) {
		t.Fatalf("%d failures, and the Lead owes: %v", f.state.Failures, owed)
	}
	// A message starts its worker's part again, but not one that the Lead answers.
	asked := f.send("Use blue.", f.worker(parts[1].ID))
	for told := range 3 {
		if owed := f.settled(ctx, f.state, leadTurn{}, notes); strings.Contains(owed.Error(), parts[1].ID) != (told == 2) {
			t.Errorf("with a message that its worker was told %d times, the Lead owes: %v", told, owed)
		}
		handled(t, f.cfg.Store.TakenByWorker(ctx, asked.ID))
		f.finishPartWorker(ctx, f.state, f.state.partID(parts[1]))
	}
	handled(t, f.cfg.Store.MarkProjectInput(ctx, asked.ID))
	f.state.Plan.Parts = parts[1:]
	if held := f.state.stopped(notes); !slices.Equal(held, []string{parts[1].ID}) {
		t.Fatalf("held after the plan dropped one: %v", held)
	}
	f.state.Failures = 2
	if err := f.cfg.Store.MarkProjectInput(ctx, messageIDs(notes)...); err != nil {
		t.Fatal(err)
	}
	fail(parts[0])
	if fail(parts[1]); !f.state.paused() || len(f.waiting()) != 0 {
		t.Fatal("the third failure doesn't pause the project")
	}
	f.state.resume()
	if err := f.saveQuestions(ctx, f.state, []question{{Text: "Which colour?", Blocking: true}}, leadSource{key: "test"}); err != nil {
		t.Fatal(err)
	}
	if err := f.settled(ctx, f.state, leadTurn{}, notes); err != nil {
		t.Fatalf("the open question isn't enough: %v", err)
	}
}

// When the Lead can't be reached, a part that waits for it pauses the project,
// and the customer hears that their message has to come again.
func TestAnUnreachableLeadPausesAPartThatWaits(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	ctx := t.Context()
	f.send("How far are you?", "")
	if err := f.partStopped(ctx, f.state, partResult{part: f.state.Plan.Parts[0], err: errBlocked}); err != nil {
		t.Fatal(err)
	}
	if err := f.unreadable(ctx, f.state, &seat{channelID: f.state.ChannelID, heard: f.waiting()}, errors.New("no answer")); err != nil {
		t.Fatal(err)
	}
	err := f.applyHanded(ctx, f.state)
	messages, readErr := f.cfg.Store.FilterMessages(ctx, f.state.ChannelID, "", false, 0, 50)
	told := slices.ContainsFunc(messages, func(m store.Message) bool { return strings.Contains(m.Text, "Please send your message again.") })
	if err = errors.Join(err, readErr); err != nil || !f.state.paused() || len(f.waiting()) != 0 || !told {
		t.Fatalf("paused %v, %d wait, told %v: %v", f.state.paused(), len(f.waiting()), told, err)
	}
}

// A Deny stops only the part that asked. When the Lead leaves the need in the
// plan, the same Deny counts again, so that ends in a pause, not in a loop.
func TestADenyHoldsOnlyThePartThatAsked(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	ctx, part := t.Context(), f.state.Plan.Parts[0].ID
	ask := func() {
		t.Helper()
		if err := f.cfg.Store.MarkProjectInput(ctx, messageIDs(f.waiting())...); err != nil {
			t.Fatal(err)
		}
		if asked, err := f.pauseForPermission(ctx, f.state, &accessNeed{access: "home_folder", role: "worker"}, part); err != nil || !asked {
			t.Fatalf("no card: %v", err)
		}
	}
	ask()
	// Another part that needs something else waits too, and asks for it afterwards.
	other := f.state.Plan.Parts[1].ID
	if asked, err := f.pauseForPermission(ctx, f.state, &accessNeed{access: "outside_sandbox", role: "worker"}, other); err != nil || !asked {
		t.Fatalf("the other part doesn't wait: %v", err)
	}
	if held, _ := f.heldParts(ctx, f.state); len(held) != 2 || held[part] == "" || held[other] == "" {
		t.Fatalf("held %v while the card is open", held)
	}
	answer, err := f.cfg.Store.QueueAnswer(ctx, f.state.Wait.CardID, "deny", "", "decline_permission")
	if err != nil {
		t.Fatal(err)
	}
	if err := f.answerCard(ctx, f.state, answer); err != nil {
		t.Fatal(err)
	}
	for failures := 1; failures <= 2; failures++ {
		if held := f.state.stopped(f.waiting()); !slices.Equal(held, []string{part}) || f.parked(ctx, f.state) || f.state.Failures != failures {
			t.Fatalf("held %v, parked %v, %d failures", held, f.parked(ctx, f.state), f.state.Failures)
		}
		ask()
	}
	if !f.state.paused() {
		t.Fatal("the same Deny goes round for ever")
	}
}

// The Lead's talk and the work write down the project for their agents at once.
func TestTheContextIsWrittenFromSeveralSidesAtOnce(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "context.json")
	var writers sync.WaitGroup
	for range 50 {
		writers.Go(func() {
			if err := platform.Replace(path, []byte("{}")); err != nil {
				t.Error(err)
			}
		})
	}
	writers.Wait()
}

// After a restart a milestone's parts go on at once, also while the Lead still
// has to answer what the customer wrote.
func TestTheWorkGoesOnAfterARestartBesideAnUnansweredMessage(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	f.state.BranchMode = &onlineMode{Number: 1}
	if err := f.save(t.Context(), f.state); err != nil {
		t.Fatal(err)
	}
	hold := make(chan struct{})
	f.answer = func(string) leadTurn {
		<-hold
		return leadTurn{Replies: []reply{{Text: "It goes well."}}}
	}
	f.send("How far are you?", "")
	runEngine(t, f.Engine)
	f.waitFor("both workers", func() bool { return len(f.workers) == 2 })
	if len(f.waiting()) != 1 {
		t.Fatal("the work waited for the answer")
	}
	close(hold)
	f.waitFor("the answer", func() bool { return len(f.waiting()) == 0 })
}

// A card that asks to connect a tool closes with the app's news that it can be
// used, without a word from the operator, and nothing waits for it any more.
func TestTheNewsOfAConnectionSettlesTheCardThatAskedForIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newChatFixture(t)
	server := "levels"
	steps := []store.SetupStep{{Text: "Add the levels server in Settings.", Server: &server}, {Text: "Switch it on for this project.", Server: &server}}
	if err := f.saveQuestions(ctx, f.state, []question{{Text: "Can you connect the level editor?", Setup: steps, Blocking: true, Parts: []string{"p-main"}}}, leadSource{key: "test"}); err != nil {
		t.Fatal(err)
	}
	card := openCard(t, f.Engine, f.state.ChannelID)
	if len(card.Card.Setup) != 2 || card.Card.Setup[1].Text != steps[1].Text {
		t.Fatalf("the card says to do %+v", card.Card.Setup)
	}
	f.answer = func(input string) leadTurn {
		if !strings.Contains(input, steps[0].Text+"\n- "+steps[1].Text+"\n") {
			t.Errorf("the Lead doesn't see what the card says to do:\n%s", input)
		}
		return leadTurn{Answered: []int64{card.Seq}}
	}
	servers, err := f.cfg.Store.SaveMCPServers(ctx, "", map[string]store.MCPEdit{"levels": {Command: "fixture"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.cfg.Store.UpdateProjectSettings(ctx, f.state.ProjectID, nil, map[string]store.MCPRoles{servers[0].ID: {Worker: store.MCPAll}}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := answerChat(t, f.Engine, f.state); err != nil {
		t.Fatal(err)
	}
	if held, all := f.heldParts(ctx, f.state); all || len(held) != 0 {
		t.Fatalf("still waiting: %v %v", held, all)
	}
	if card, err = f.cfg.Store.Message(ctx, card.ID); err != nil || card.Card.Answered != "The workers can use levels now." {
		t.Fatalf("the card shows %q, %v", card.Card.Answered, err)
	}
}

// Once the last question is settled, a finished project shows that again.
func TestASettledQuestionLeavesNoWaitBehind(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newChatFixture(t)
	f.state.Done = true
	if err := f.saveQuestions(ctx, f.state, []question{{Text: "Which colour next?", Blocking: true}}, leadSource{key: "test"}); err != nil {
		t.Fatal(err)
	}
	f.answer = func(string) leadTurn {
		return leadTurn{Answered: []int64{openCard(t, f.Engine, f.state.ChannelID).Seq}}
	}
	f.send("Never mind.", "")
	if err := errors.Join(answerChat(t, f.Engine, f.state), f.restStatus(ctx, f.state)); err != nil {
		t.Fatal(err)
	}
	snapshot, err := f.cfg.Store.Snapshot(ctx)
	if err != nil || snapshot.Projects[0].Status != "done" {
		t.Fatalf("the project shows %+v, %v", snapshot.Projects, err)
	}
}

func (f *chatFixture) workersDone(parts ...string) bool {
	s := loadState(f.t, f.Engine, f.state.ChannelID)
	return !slices.ContainsFunc(parts, func(id string) bool { _, done := s.Completed[id]; return !done })
}

// A reply goes to the worker who wrote the message, like a tag, unless the
// customer takes the @ off it.
func TestAReplyGoesToWhoWroteTheMessage(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	worker := f.worker("p-main")
	shown, _, err := f.say(t.Context(), store.ChatPost{ProjectID: f.state.ProjectID, From: worker, Text: "This is the door."})
	handled(t, err)
	for ping, want := range map[bool]string{true: worker, false: leadID(f.state.ProjectID)} {
		reply, err := f.cfg.Store.Send(t.Context(), store.SendInput{ClientID: fmt.Sprint(ping), ChannelID: f.state.ChannelID, Text: "Make it wider.", ReplyTo: shown.ID, Ping: ping})
		if err != nil || f.state.addressee(reply) != want {
			t.Errorf("with the @ %t it goes to %s: %v", ping, f.state.addressee(reply), err)
		}
	}
	skill, err := f.cfg.Store.Send(t.Context(), store.SendInput{ClientID: "skill", ChannelID: f.state.ChannelID, Skill: "correct", ReplyTo: shown.ID, Ping: true})
	if err != nil || f.state.addressee(skill) != leadID(f.state.ProjectID) {
		t.Errorf("a skill goes to %s: %v", f.state.addressee(skill), err)
	}
}

// When the Lead answers in place of the agent a message is for, the message says
// why, for good. One that the agent gets says nothing, whatever comes later.
func TestAMessageSaysWhyTheLeadAnswersIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newChatFixture(t)
	worker, other := f.worker("p-main"), f.worker("p-tests")
	looks := func() { // as the engine does whenever something has changed
		t.Helper()
		handled(t, f.save(ctx, f.state))
		f.look(ctx, loadState(t, f.Engine, f.state.ChannelID))
	}
	says := func(message store.Message, want string) {
		t.Helper()
		if now, err := f.cfg.Store.Message(ctx, message.ID); err != nil || now.Instead != want {
			t.Errorf("%q says %q instead of %q: %v", message.Text, now.Instead, want, err)
		}
	}
	early := f.send("Make the door wider.", worker)
	looks()
	says(early, "")
	f.state.Control = "pause"
	looks()
	says(early, "is paused")
	f.state.Control = "" // before the Lead has read it, so the worker gets it after all
	looks()
	says(early, "")
	f.state.Control = "pause"
	looks()
	f.state.Control = "" // and here it even starts before the next look
	handled(t, f.save(ctx, f.state))
	chat, err := f.workerChat(ctx, f.state.ProjectID, worker)
	if err != nil || !strings.Contains(chat, "Make the door wider.") {
		t.Fatalf("the worker starts with %s, %v", chat, err)
	}
	says(early, "")

	handled(t, f.saveQuestions(ctx, f.state, []question{{Text: "Which colour?", Blocking: true, Parts: []string{"p-tests"}}}, leadSource{key: "test"}))
	asked := f.send("What are you doing?", other)
	looks()
	says(asked, "waits for your answer")
	f.state.Completed["p-main"] = partReceipt{ID: "p-main"}
	late := f.send("Make it red.", worker)
	how := f.send("How does it open?", "")
	looks()

	// The Lead reads them, and then it stays.
	at := f.takeLead(f.state)
	handled(t, f.forLead(ctx, loadState(t, f.Engine, f.state.ChannelID), at))
	says(late, "has finished")
	says(how, "")
	f.state.Control = "stop"
	looks()
	says(asked, "waits for your answer")
	says(late, "has finished")
	handled(t, f.cfg.Store.MarkProjectInput(ctx, messageIDs(at.heard)...))
	f.leave(at)
	f.state.Control, f.state.Done = "", true
	looks()
	says(asked, "waits for your answer")
	says(early, "")
}

// What the customer writes to several agents reaches each that can go on. For all
// the others the Lead reads it once, also when it is tagged itself.
func TestTheLeadReadsAMessageToSeveralOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newChatFixture(t)
	first, second := f.worker("p-main"), f.worker("p-tests")
	look := func() {
		t.Helper()
		handled(t, f.save(ctx, f.state))
		f.look(ctx, loadState(t, f.Engine, f.state.ChannelID))
	}
	says := func(want ...string) {
		t.Helper()
		log, err := f.cfg.Store.ChatLog(ctx, f.state.ProjectID, "", 40)
		handled(t, err)
		log = slices.DeleteFunc(log, func(m store.Message) bool { return m.Author.Kind != "operator" })
		for i, message := range log[len(log)-len(want):] {
			if message.Instead != want[i] || message.Waiting {
				t.Errorf("row %d says %q instead of %q and waits: %t", i+1, message.Instead, want[i], message.Waiting)
			}
		}
	}

	// One is at work, the other has finished, and the Lead is in a turn.
	f.state.Completed["p-tests"] = partReceipt{ID: "p-tests"}
	at, busy, works := f.takeLead(f.state), &recordedSteer{}, &recordedSteer{}
	leave, stops := f.listen(at, busy), f.listen(&seat{member: first, channelID: f.state.ChannelID}, works)
	f.send("Stop using red.", first, second, leadID(f.state.ProjectID)) // its own row is the last one
	look()
	look()
	stops()
	leave()
	if len(busy.inputs) != 1 || len(works.inputs) != 1 {
		t.Fatalf("the Lead heard %q and the worker %q", busy.inputs, works.inputs)
	}
	_, _, err := f.say(ctx, store.ChatPost{ProjectID: f.state.ProjectID, From: first, Text: "Blue it is.", On: at.heard[0].Seq})
	handled(t, err)
	handled(t, f.cfg.Store.MarkProjectInput(ctx, messageIDs(at.heard)...))
	says("", "has finished", "")
	f.leave(at)

	// Neither can go on, and a turn of the Lead begins with it.
	f.state.Control = "pause"
	f.send("Use blue.", first, second)
	look()
	at = f.takeLead(f.state)
	handled(t, f.forLead(ctx, loadState(t, f.Engine, f.state.ChannelID), at))
	leave = f.listen(at, busy)
	look()
	leave()
	if len(at.heard) != 1 || len(busy.inputs) != 1 {
		t.Fatalf("the Lead reads %d of them, and then hears %q", len(at.heard), busy.inputs[1:])
	}
	if chat, err := f.leadChat(ctx, f.state, at); err != nil || strings.Contains(chat, "Use blue.") {
		t.Fatalf("its turn has the message twice, %v:\n%s", err, chat)
	}
	handled(t, f.cfg.Store.MarkProjectInput(ctx, messageIDs(at.heard)...))
	says("is paused", "has finished")
	f.leave(at)

	// The project goes on before the Lead has read it.
	f.send("Use green.", first, second)
	look()
	f.state.Control = ""
	look()
	if chat, err := f.workerChat(ctx, f.state.ProjectID, first); err != nil || !strings.Contains(chat, "Use green.") || len(f.waiting()) != 1 {
		t.Fatalf("the worker starts with %s, and %d wait: %v", chat, len(f.waiting()), err)
	}

	handled(t, f.cfg.Store.MarkProjectInput(ctx, messageIDs(f.waiting())...))

	// The Lead has read it as its own, and then the other one finishes after all.
	for _, live := range []bool{true, false} {
		delete(f.state.Completed, "p-tests")
		message := f.send(fmt.Sprint("Use yellow: ", live), leadID(f.state.ProjectID), second)
		look()
		handled(t, f.cfg.Store.MarkProjectInput(ctx, message.ID))
		at, busy = f.takeLead(f.state), &recordedSteer{}
		f.state.Completed["p-tests"] = partReceipt{ID: "p-tests"}
		if live {
			leave = f.listen(at, busy)
			look()
			leave()
		} else {
			handled(t, f.forLead(ctx, f.state, at))
			look()
		}
		if slices.ContainsFunc(at.heard, func(m store.Message) bool { return m.Text == message.Text }) || len(busy.inputs) != 0 {
			t.Errorf("the Lead gets it again: %q", busy.inputs)
		}
		says("", "has finished")
		f.leave(at)
	}
}

// The operator presses Resume while the Lead is answering for two workers. It
// goes on answering for both, also when one of them starts meanwhile. A Lead
// that ends without an answer leaves each its own row.
func TestAWorkerThatGoesOnWhileTheLeadAnswersForIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newChatFixture(t)
	first, second, lead := f.worker("p-main"), f.worker("p-tests"), leadID(f.state.ProjectID)
	look := func() {
		t.Helper()
		handled(t, f.save(ctx, f.state))
		f.look(ctx, loadState(t, f.Engine, f.state.ChannelID))
	}
	for _, answers := range []bool{true, false} {
		f.state.Control = "pause"
		f.send(fmt.Sprint("Stop using red: ", answers), first, second)
		look()
		at := f.takeLead(f.state)
		handled(t, f.forLead(ctx, loadState(t, f.Engine, f.state.ChannelID), at))
		f.state.Control = ""
		look()
		if chat, err := f.workerChat(ctx, f.state.ProjectID, first); err != nil || strings.Contains(chat, "These waited for you") || len(at.heard) != 1 {
			t.Fatalf("the Lead reads %d, and the worker starts with %s, %v", len(at.heard), chat, err)
		}
		if answers {
			handled(t, f.cfg.Store.MarkProjectInput(ctx, messageIDs(at.heard)...))
		}
		f.leave(at)
		look()
		var left []string
		for _, message := range f.waiting() {
			left = append(left, message.TargetMemberID+message.Instead)
		}
		if want := []string{first, second}; answers && len(left) != 0 || !answers && !slices.Equal(left, want) {
			t.Errorf("with an answer %t these are left: %q", answers, left)
		}
	}
	// One of them is told what the Lead has said, and not that it said it.
	handled(t, f.cfg.Store.MarkProjectInput(ctx, messageIDs(f.waiting())...))
	own := f.send("Use blue.", lead, first)
	if _, _, err := f.say(ctx, store.ChatPost{ProjectID: f.state.ProjectID, From: lead, Text: "Blue it is.", On: own.Seq}); err != nil {
		t.Fatal(err)
	}
	works := &recordedSteer{}
	leave := f.listen(&seat{member: first, channelID: f.state.ChannelID}, works)
	look()
	leave()
	if len(works.inputs) != 1 || strings.Contains(works.inputs[0], "already answered") {
		t.Errorf("the worker hears %q", works.inputs)
	}
	handled(t, f.cfg.Store.MarkProjectInput(ctx, messageIDs(f.waiting())...))

	// Resume comes just before the Lead hears it, for one that has finished too.
	f.state.Completed["p-tests"], f.state.Control = partReceipt{ID: "p-tests"}, "pause"
	f.send("Use green.", second, first)
	look()
	f.state.Control = ""
	at := f.takeLead(f.state)
	leave = f.listen(at, &recordedSteer{})
	look()
	leave()
	handled(t, f.cfg.Store.MarkProjectInput(ctx, messageIDs(at.heard)...))
	f.leave(at)
	if left := f.waiting(); len(at.heard) != 1 || len(left) != 1 || left[0].TargetMemberID != first || left[0].Instead != "" {
		t.Errorf("the Lead heard %d, and these are left: %+v", len(at.heard), left)
	}
	handled(t, f.cfg.Store.MarkProjectInput(ctx, messageIDs(f.waiting())...))

	// A look while the Lead answers a /status for a worker without a turn.
	asked, err := f.cfg.Store.Send(ctx, store.SendInput{ClientID: "status", ChannelID: f.state.ChannelID, Skill: "status", TargetMemberIDs: []string{first, lead}})
	handled(t, err)
	f.given[asked.HeardAs()] = true
	_, err = f.cfg.Store.InputsFor(ctx, func(m store.Message) string {
		if m.ID == asked.ID {
			return "isn't at work right now"
		}
		return m.Instead
	})
	handled(t, err)
	look()
	handled(t, f.cfg.Store.MarkProjectInput(ctx, asked.ID))
	if left := f.waiting(); len(left) != 0 {
		t.Errorf("the Lead has answered both, and these are left: %+v", left)
	}
}

// Of a command, or while the Lead is busy, several agents who can't answer get
// one answer of the Lead too.
func TestTheLeadAnswersOnceForSeveral(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		skill string
		lead  bool
	}{{"how", false}, {"status", false}, {"", false}, {"how", true}, {"status", true}, {"", true}} {
		f, skill := newChatFixture(t), test.skill
		to := []string{f.worker("p-main"), f.worker("p-tests")}
		if test.lead { // is tagged too
			to[1] = leadID(f.state.ProjectID)
		}
		f.cfg.Skills, f.patience = seedSkills(t), 20*time.Millisecond
		f.state.Control = "pause"
		handled(t, f.save(t.Context(), f.state))
		turn := &deafSteer{awake: make(chan struct{}), heard: make(chan string, 9)}
		defer f.listen(f.takeLead(f.state), turn)()
		_, err := f.cfg.Store.Send(t.Context(), store.SendInput{ClientID: "several", ChannelID: f.state.ChannelID, Text: "Which doors?", Skill: skill, TargetMemberIDs: to})
		handled(t, err)
		runEngine(t, f.Engine)
		if skill == "" {
			waitFor(t, "the answer beside the busy turn", func() bool { return strings.Contains(f.read(), "from your own pictures") })
			close(turn.awake)
			if heard := <-turn.heard; !strings.Contains(heard, "You have already answered this") {
				t.Errorf("the busy Lead hears %q", heard)
			}
			time.Sleep(3 * f.patience) // it hears nothing more
		} else {
			_, err := f.cfg.Store.Send(t.Context(), store.SendInput{ClientID: "next", ChannelID: f.state.ChannelID, Skill: skill}) // is answered after it
			handled(t, err)
			waitFor(t, "the next answer", func() bool {
				return strings.Contains(f.read(), "“/"+skill+"”): It is made") && len(f.waiting()) == 0
			})
		}
		if n := strings.Count(f.read(), "“Which doors?”): It is made"); n != 1 || len(turn.heard) != 0 {
			t.Errorf("/%s to %q gets %d answers, and the busy Lead hears it %d times more:\n%s", skill, to, n, len(turn.heard), f.read())
		}
	}
}

// The Lead's one answer covers all the agents that can't, and the chat says so
// before the Lead begins.
func TestTheLeadKnowsForWhomItAnswers(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	f.cfg.Skills = seedSkills(t)
	f.state.Control = "pause"
	handled(t, f.save(t.Context(), f.state))
	message, err := f.cfg.Store.Send(t.Context(), store.SendInput{ClientID: "status", ChannelID: f.state.ChannelID, Skill: "status", TargetMemberIDs: []string{f.worker("p-main"), f.worker("p-tests")}})
	handled(t, err)
	var said []string
	f.answer = func(string) leadTurn { return leadTurn{} }
	agents := f.cfg.Runner
	f.cfg.Runner = &testRouter{Providers: map[string]runner.Runner{"codex": scriptedRunner(func(ctx context.Context, opts runner.SessionOptions) (runner.Channel, error) {
		for _, row := range f.waiting() {
			said = append(said, row.Instead)
		}
		return agents.Open(ctx, opts)
	})}}
	runEngine(t, f.Engine)
	waitFor(t, "the answer", func() bool { return len(f.waiting()) == 0 })
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.lead) != 1 || !strings.Contains(f.lead[0], fmt.Sprintf("#%d ", message.Seq)) || !strings.Contains(f.lead[0], "Customer → Worker 1, Worker 2: ") {
		t.Errorf("the Lead reads %q", f.lead)
	}
	if !slices.Equal(said, []string{"is paused", "is paused"}) {
		t.Errorf("while it answers, the chat says %q", said)
	}
}

// What the customer writes to a worker waits until that worker has answered it, with
// its number, or put an emoji on it. One that ends its turn without is told once more. When that
// doesn't help either, the Lead answers.
func TestAWorkerOwesTheCustomerAnAnswer(t *testing.T) {
	t.Parallel()
	for _, answers := range []string{"at once", "in its report", "when told again", "with an emoji", "never", "not, as that turn fails"} {
		t.Run(answers, func(t *testing.T) {
			t.Parallel()
			f := newChatFixture(t)
			worker := f.worker("p-main")
			var asked store.Message
			var inputs []string
			post := func(text string, on int64) {
				_, _, err := f.say(t.Context(), store.ChatPost{ProjectID: f.state.ProjectID, From: worker, Text: text, On: on})
				handled(t, err)
			}
			waits := func() bool {
				message, err := f.cfg.Store.Message(t.Context(), asked.ID)
				handled(t, err)
				return message.Waiting
			}
			agents := f.cfg.Runner
			f.cfg.Runner = &testRouter{Providers: map[string]runner.Runner{"codex": scriptedRunner(func(ctx context.Context, opts runner.SessionOptions) (runner.Channel, error) {
				if opts.Role == "lead" {
					return agents.Open(ctx, opts)
				}
				return scriptedChannel(func(ctx context.Context, turn runner.TurnOptions) (*runner.Turn, error) {
					if strings.Contains(turn.Input, "Your part is p-tests ") {
						if err := callRunCheck(ctx, opts); err != nil {
							return nil, err
						}
						return jsonTurn(workerReport{Status: "done", Summary: "Done."})
					}
					inputs = append(inputs, turn.Input)
					if len(inputs) == 2 {
						if !waits() {
							t.Error("it is told again of a message that doesn't wait")
						}
						switch answers {
						case "when told again":
							post("Blue it is.", asked.Seq)
						case "with an emoji", "in its report": // which can be about anything
							post("👍", asked.Seq)
						case "not, as that turn fails":
							return nil, errors.New("the model is out of order")
						}
						return jsonTurn(workerReport{Status: "blocked", Summary: "Something else."})
					}
					if !strings.Contains(turn.Input, "Use blue.") || !waits() {
						t.Errorf("the message waits: %t, and the worker starts with %s", waits(), turn.Input)
					}
					report := workerReport{Status: "done", Summary: "Done."}
					switch text := "The door is blue now."; answers {
					case "at once":
						post(text, asked.Seq)
					case "in its report":
						report.Message = &text
					}
					if err := callRunCheck(ctx, opts); err != nil {
						return nil, err
					}
					return jsonTurn(report)
				}), nil
			})}}
			asked = f.send("Use blue.", worker)
			runEngine(t, f.Engine)
			waitFor(t, "the part, and an answer", func() bool { return f.workersDone("p-main") && !waits() })
			turns, instead := map[string]int{"at once": 1}[answers], map[string]string{"never": "hasn't answered", "not, as that turn fails": "hasn't answered"}[answers]
			if message, err := f.cfg.Store.Message(t.Context(), asked.ID); err != nil || message.Instead != instead {
				t.Errorf("the chat says %q, %v", message.Instead, err)
			}
			if turns = cmp.Or(turns, 2); len(inputs) != turns || turns == 2 && (!strings.Contains(inputs[1], fmt.Sprintf("answer to #%d.", asked.Seq)) || strings.Contains(inputs[1], "Your part is")) {
				t.Errorf("it has %d turns: %q", len(inputs), inputs[1:])
			}
			waitFor(t, "the Lead's answer", func() bool { return strings.Contains(f.read(), "Lead: It goes well.") == (instead != "") })
		})
	}
}

// What a worker was told of twice is the Lead's, also when that worker starts again
// before the Lead has it. And what a look finds waiting goes to nobody when
// something has changed since.
func TestAnUnansweredMessageIsTheLeads(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newChatFixture(t)
	worker, lead := f.worker("p-main"), leadID(f.state.ProjectID)
	asked := f.send("Use blue.", worker)
	heard, leads := &recordedSteer{}, &recordedSteer{}
	leaveLead := f.listen(&seat{member: lead, name: "Lead", channelID: f.state.ChannelID}, leads)
	inputs := f.waiting()
	f.state.Control = "pause"
	f.handOver(ctx, f.state, inputs)
	leaveLead()
	if len(leads.inputs) != 0 {
		t.Errorf("before the chat says so, the Lead hears %q", leads.inputs)
	}
	f.state.Control = ""

	for _, want := range []bool{true, true, false} {
		chat, err := f.workerChat(ctx, f.state.ProjectID, worker)
		if err != nil || strings.Contains(chat, "These waited for you") != want || !tellsTime(chat) {
			t.Errorf("the worker is told of it: %t, %v", !want, err)
		}
		if want {
			f.finishPartWorker(ctx, f.state, strings.TrimPrefix(worker, "worker:"))
		}
	}
	leave := f.listen(&seat{member: worker, channelID: f.state.ChannelID}, heard)
	if talk := f.look(ctx, f.state); !talk {
		t.Error("the Lead isn't asked")
	}
	leave()
	if row, err := f.cfg.Store.Message(ctx, asked.ID); err != nil || row.Instead != "hasn't answered" || !row.Waiting || len(heard.inputs) != 0 {
		t.Errorf("the chat says %q, and the worker hears %q, %v", row.Instead, heard.inputs, err)
	}
}

// A part that rests for another one goes on with a message to its worker, whatever
// held it when the build began, but not with one that the Lead answers.
func TestAMessageEndsTheWaitOfItsPart(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newChatFixture(t)
	part := f.state.partID(f.state.Plan.part("p-main"))
	handled(t, f.cfg.Store.UpdatePart(ctx, store.Part{ID: part, ProjectID: f.state.ProjectID, Status: "blocked", WaitsFor: "p-tests"}))
	f.state.held = map[string]string{"p-main": "waits for the Lead"}
	asked := f.send("Use blue.", workerID(part))
	for told := range 3 {
		waits, err := f.waits(ctx, f.state)
		if err != nil || (waits["p-main"] != "") != (told == 2) {
			t.Errorf("told %d times, it waits for %q, %v", told, waits["p-main"], err)
		}
		handled(t, f.cfg.Store.TakenByWorker(ctx, asked.ID))
		f.Wake() // so that there is one to take
		<-f.wake
		f.finishPartWorker(ctx, f.state, part)
		select {
		case <-f.wake:
		default:
			t.Error("nobody looks at the message that waits again")
		}
	}
}

// A message whose worker's run fails before it answers is the Lead's to answer, and
// doesn't start that part again and again.
func TestAMessageOutlivesAFailedRun(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	f.answer = func(string) leadTurn { // it may read of the part and of the message at once
		return leadTurn{Replies: []reply{{Text: "It goes well."}}, Questions: []question{{Text: "What now?", Blocking: true, Parts: []string{"p-main"}}}}
	}
	agents, runs := f.cfg.Runner, 0
	f.cfg.Runner = &testRouter{Providers: map[string]runner.Runner{"codex": scriptedRunner(func(ctx context.Context, opts runner.SessionOptions) (runner.Channel, error) {
		if opts.Role == "lead" {
			return agents.Open(ctx, opts)
		}
		return scriptedChannel(func(ctx context.Context, turn runner.TurnOptions) (*runner.Turn, error) {
			if strings.Contains(turn.Input, "Your part is p-main ") {
				f.mu.Lock()
				runs++
				f.mu.Unlock()
				return nil, errors.New("the model is out of order")
			}
			if err := callRunCheck(ctx, opts); err != nil {
				return nil, err
			}
			return jsonTurn(workerReport{Status: "done", Summary: "Done."})
		}), nil
	})}}
	asked := f.send("Use blue.", f.worker("p-main"))
	runEngine(t, f.Engine)
	waitFor(t, "the message to be handled", func() bool {
		message, err := f.cfg.Store.Message(t.Context(), asked.ID)
		handled(t, err)
		return !message.Waiting
	})
	f.mu.Lock()
	defer f.mu.Unlock()
	if message, err := f.cfg.Store.Message(t.Context(), asked.ID); err != nil || message.Instead != "hasn't answered" || runs != 1 || !strings.Contains(f.read(), "Lead: It goes well.") {
		t.Errorf("the chat says %q after %d runs, %v:\n%s", message.Instead, runs, err, f.read())
	}
}

// A skill command is a turn of the Lead's by itself, whatever else waits.
func TestASkillCommandIsReadAlone(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	_, err := f.cfg.Store.Send(t.Context(), store.SendInput{ClientID: "skill", ChannelID: f.state.ChannelID, Skill: "correct"})
	handled(t, err)
	f.send("Make it red.", "")
	f.send("And wider.", "")
	for _, want := range []int{1, 2} {
		at := f.takeLead(f.state)
		if err := f.forLead(t.Context(), f.state, at); err != nil || len(at.heard) != want {
			t.Errorf("a turn reads %d messages instead of %d, %v", len(at.heard), want, err)
		}
		handled(t, f.cfg.Store.MarkProjectInput(t.Context(), messageIDs(at.heard)...))
		f.leave(at)
	}
}

// A message waits for its worker however much is written after it, also one that
// is only a file.
func TestNothingCrowdsOutAMessageThatWaits(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newChatFixture(t)
	worker := f.worker("p-main")
	f.send("Make the door wider.", worker)
	picture, err := f.cfg.Store.SaveAttachment(ctx, f.state.ChannelID, "door.png", "image/png", "image", imageFixturePNG(t))
	handled(t, err)
	_, err = f.cfg.Store.Send(ctx, store.SendInput{ClientID: "file", ChannelID: f.state.ChannelID, AttachmentIDs: []string{picture.ID}, TargetMemberIDs: tagged(worker)})
	handled(t, err)
	for i := range 45 {
		_, _, err := f.say(ctx, store.ChatPost{ProjectID: f.state.ProjectID, From: worker, Text: fmt.Sprintf("Step %d is done.", i)})
		handled(t, err)
	}
	late := f.send("And red.", worker)
	chat, err := f.workerChat(ctx, f.state.ProjectID, worker)
	handled(t, err)
	at := 0
	for _, want := range []string{"Make the door wider.", f.cfg.Store.AttachmentPath(f.state.ProjectID, picture), "Step 44 is done.", "And red."} {
		found := strings.Index(chat, want)
		if found < at || strings.Count(chat, want) != 1 {
			t.Errorf("%q is at %d, after %d", want, found, at)
		}
		at = max(at, found)
	}
	if want := fmt.Sprintf("#%d", late.Seq); strings.Count(chat, want) != 2 {
		t.Errorf("it doesn't say that %s waited", want)
	}
	if left := f.waiting(); len(left) != 0 || t.Failed() {
		t.Fatalf("%d messages still wait; the worker starts with %s", len(left), chat)
	}
}

// The Reviewer can't get a message, and a command that explains is the Lead's.
func TestTheLeadAnswersForWhoCannot(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newChatFixture(t)
	f.cfg.Skills = seedSkills(t)
	handled(t, f.cfg.Store.UpdateMember(ctx, store.Member{ID: reviewerID(f.state.ProjectID), ProjectID: f.state.ProjectID, Name: "Reviewer", Kind: "reviewer", State: "offline"}))
	found, _, err := f.say(ctx, store.ChatPost{ProjectID: f.state.ProjectID, From: reviewerID(f.state.ProjectID), To: f.worker("p-main"), Text: "The door sticks."})
	handled(t, err)
	reply, err := f.cfg.Store.Send(ctx, store.SendInput{ClientID: "reply", ChannelID: f.state.ChannelID, Text: "Show me.", ReplyTo: found.ID, Ping: true})
	handled(t, err)
	f.look(ctx, loadState(t, f.Engine, f.state.ChannelID))
	if reply, err = f.cfg.Store.Message(ctx, reply.ID); err != nil || reply.Instead != "doesn't read messages" {
		t.Errorf("a reply to the Reviewer says %q, %v", reply.Instead, err)
	}
	for skill, want := range map[string]string{"why": "doesn't answer /why", "status": "isn't at work right now"} {
		for to, want := range map[string]string{f.worker("p-main"): want, leadID(f.state.ProjectID): "", "": ""} {
			message, err := f.cfg.Store.Send(ctx, store.SendInput{ClientID: skill + to, ChannelID: f.state.ChannelID, Skill: skill, TargetMemberIDs: tagged(to)})
			handled(t, err)
			s := loadState(t, f.Engine, f.state.ChannelID)
			f.look(ctx, s)
			if message, err = f.cfg.Store.Message(ctx, message.ID); err != nil || !f.aside(s, message) {
				t.Fatalf("/%s isn't answered at once, %v", skill, err)
			}
			handled(t, f.answerOnce(ctx, s, message))
			if message, err = f.cfg.Store.Message(ctx, message.ID); err != nil || message.Instead != want {
				t.Errorf("/%s to %q says %q instead of %q: %v", skill, to, message.Instead, want, err)
			}
		}
	}
}

// A /status that the Lead is answering doesn't go to the worker too when that
// one starts meanwhile.
func TestAStatusIsAnsweredOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newChatFixture(t)
	worker := f.worker("p-main")
	message, err := f.cfg.Store.Send(ctx, store.SendInput{ClientID: "status", ChannelID: f.state.ChannelID, Skill: "status", TargetMemberIDs: tagged(worker)})
	handled(t, err)
	f.cfg.Skills = seedSkills(t)
	turn, answers := &recordedSteer{}, 0
	f.cfg.Runner = &testRouter{Providers: map[string]runner.Runner{"codex": scriptedRunner(func(context.Context, runner.SessionOptions) (runner.Channel, error) {
		return scriptedChannel(func(ctx context.Context, _ runner.TurnOptions) (*runner.Turn, error) {
			answers++
			leave := f.listen(&seat{member: worker, name: "Worker 1", channelID: f.state.ChannelID}, turn)
			f.look(ctx, loadState(t, f.Engine, f.state.ChannelID))
			leave()
			return jsonTurn(map[string]string{"answer": "It begins with the door."})
		}), nil
	})}}
	f.look(ctx, loadState(t, f.Engine, f.state.ChannelID))
	handled(t, f.answerOnce(ctx, loadState(t, f.Engine, f.state.ChannelID), message))
	if message, err = f.cfg.Store.Message(ctx, message.ID); err != nil || answers != 1 || len(turn.inputs) != 0 || message.Instead != "isn't at work right now" || message.Waiting {
		t.Fatalf("the worker heard %q, and the message says %q, %v", turn.inputs, message.Instead, err)
	}
}

func TestATagGoesToThatAgentAlone(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	limitWorkers(t, f.Engine, 1) // the second worker waits for the first
	runEngine(t, f.Engine)
	f.waitFor("the first worker", func() bool { return len(f.workers) == 1 })
	f.mu.Lock()
	first, second := "p-main", "p-tests"
	if f.workers[first] == "" {
		first, second = second, first
	}
	f.mu.Unlock()
	// A real turn takes the message at its next step.
	turn := &recordedSteer{}
	leave := f.listen(&seat{member: f.worker(first), channelID: f.state.ChannelID}, turn)
	blue := f.send("Make it blue.", f.worker(first))
	early := f.send("Add my logo.", f.worker(second))
	answer := func(worker string, message store.Message) {
		_, _, err := f.say(t.Context(), store.ChatPost{ProjectID: f.state.ProjectID, From: f.worker(worker), Text: "👍", On: message.Seq})
		handled(t, err)
	}
	waitFor(t, "the running worker to get its message", func() bool {
		return !slices.ContainsFunc(f.waiting(), func(m store.Message) bool { return m.ID != early.ID })
	})
	if len(turn.inputs) != 1 || !tellsTime(turn.inputs[0]) || !strings.Contains(turn.inputs[0], "Make it blue.") || len(f.waiting()) != 1 {
		t.Fatalf("running worker heard %q, waiting: %+v", turn.inputs, f.waiting())
	}
	answer(first, blue)
	leave()
	f.finish[first] <- "The command works."
	f.waitFor("the second worker", func() bool { return f.workers[second] != "" })
	f.mu.Lock()
	if prompt := f.workers[second]; !strings.Contains(prompt, "Add my logo.") || strings.Contains(prompt, "Make it blue.") || len(f.lead) != 0 {
		t.Errorf("the second worker's assignment misses its message, or the Lead was woken %d times:\n%s", len(f.lead), prompt)
	}
	f.mu.Unlock()
	waitFor(t, "its message to be handled", func() bool { return len(f.waiting()) == 0 })
	answer(second, early)

	// The first worker has finished, so the Lead answers for it.
	f.send("Can it be darker?", f.worker(first))
	f.waitFor("the Lead's answer", func() bool { return strings.Contains(f.read(), "Lead: It goes well.") })
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.lead) != 1 || !strings.Contains(f.lead[0], "(finished): Can it be darker?") || !strings.Contains(f.lead[0], "Add my logo.") {
		t.Fatalf("the Lead didn't see what the customer told the workers:\n%s", strings.Join(f.lead, "\n---\n"))
	}
}

// The customer's emoji reaches the one who wrote the message, at its next step.
func TestTheCustomersReactionReachesItsAuthorAtWork(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	author, other, lead := &recordedSteer{}, &recordedSteer{}, &recordedSteer{}
	var leave []func()
	for name, turn := range map[string]*recordedSteer{"p-main": author, "p-tests": other} {
		leave = append(leave, f.listen(&seat{member: f.worker(name), channelID: f.state.ChannelID}, turn))
	}
	leave = append(leave, f.listen(f.takeLead(f.state), lead))
	shown, _, err := f.say(t.Context(), store.ChatPost{ProjectID: f.state.ProjectID, From: f.worker("p-main"), Text: "Here is your logo."})
	if err != nil {
		t.Fatal(err)
	}
	f.Reacted(t.Context(), shown, "👍")
	// Their words about it went to the Lead. The author hears them with the next emoji, so it needn't ask.
	if _, err := f.cfg.Store.Send(t.Context(), store.SendInput{ChannelID: f.state.ChannelID, ClientID: "why", ReplyTo: shown.ID, Text: "The green is ugly."}); err != nil {
		t.Fatal(err)
	}
	f.Reacted(t.Context(), shown, "👎")
	// Its report is only in the task's own thread.
	if err := f.cfg.Store.SendPartMessage(t.Context(), store.PartMessageInput{ProjectID: f.state.ProjectID, PartID: store.ProjectPartID(f.state.ProjectID, 1, "p-main"), ClientID: "report", Text: "The logo is done.", Author: shown.Author}); err != nil {
		t.Fatal(err)
	}
	snapshot, err := f.cfg.Store.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	thread := snapshot.Messages["thread:"+store.ProjectPartID(f.state.ProjectID, 1, "p-main")]
	f.Reacted(t.Context(), thread[len(thread)-1], "🎉")
	for _, done := range leave {
		done()
	}
	for _, turn := range []*recordedSteer{author, lead} {
		heard := strings.Join(turn.inputs, "\n")
		if len(turn.inputs) != 3 || !strings.Contains(heard, "👍") || !strings.Contains(heard, "The logo is done.") || strings.Count(heard, "Here is your logo.") != 2 || strings.Count(heard, "The green is ugly.") != 1 {
			t.Errorf("heard %q", turn.inputs)
		}
	}
	if len(other.inputs) != 0 {
		t.Errorf("the other worker was interrupted: %q", other.inputs)
	}
}

// deafSteer is a turn that thinks and hears nothing until it is woken.
type deafSteer struct {
	awake chan struct{}
	heard chan string
}

func (d *deafSteer) Steer(ctx context.Context, input string) error {
	select {
	case <-d.awake:
		d.heard <- input
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// A Lead that thinks for long can't hear the customer. A short turn beside it
// answers them, and the busy turn gets the message later, with that answer.
func TestTheCustomerGetsAnAnswerWhileTheLeadThinks(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	f.patience = 20 * time.Millisecond
	at, turn := f.takeLead(f.state), &deafSteer{awake: make(chan struct{}), heard: make(chan string, 9)}
	defer f.listen(at, turn)()
	runEngine(t, f.Engine)
	asked := f.send("Where are these from?", "")
	answer := fmt.Sprintf("Lead (about #%d from Customer “Where are these from?”): It is made from your own pictures.", asked.Seq)
	waitFor(t, "the answer", func() bool { return strings.Contains(f.read(), answer) })
	if len(f.waiting()) != 1 {
		t.Fatal("the busy Lead no longer gets the message")
	}
	close(turn.awake)
	if heard := <-turn.heard; !strings.Contains(heard, "Customer: Where are these from?") || !strings.Contains(heard, "You have already answered this: “It is made from your own pictures.”") {
		t.Fatalf("heard %q", heard)
	}
	if chat := f.read(); strings.Count(chat, answer) != 1 || len(turn.heard) != 0 {
		t.Fatalf("answered more than once:\n%s", chat)
	}
}

// The work waits for a message that the busy Lead hasn't heard, also while a
// turn beside it answers: it may say not to deliver.
func TestNothingGoesOnOverAnUnheardMessage(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	wish := f.send("Don't deliver it yet.", "")
	f.given[wish.HeardAs()] = true
	if err := f.inputQueued(t.Context(), f.state); err != nil {
		t.Fatal("a message that an agent has holds up the work")
	}
	f.unheard[wish.HeardAs()] = true
	if f.inputQueued(t.Context(), f.state) == nil {
		t.Fatal("the work goes on over a message nobody heard")
	}
	// A turn that begins while it is answered doesn't answer it for another agent.
	f.state.Control = "pause"
	red := f.send("Stop using red.", f.worker("p-main"), f.worker("p-tests"))
	f.look(t.Context(), f.state)
	f.given[red.HeardAs()], f.unheard[red.HeardAs()] = true, true
	at := f.takeLead(f.state)
	if err := f.forLead(t.Context(), f.state, at); err != nil || len(at.heard) != 0 {
		t.Fatalf("it reads %d messages, %v", len(at.heard), err)
	}
}

func TestAnAnswerNamesTheMessageItIsTo(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	var wish store.Message
	f.answer = func(string) leadTurn { return leadTurn{Replies: []reply{{Text: "Blue it is.", On: wish.Seq}}} }
	wish = f.send("Make it blue.", "")
	runEngine(t, f.Engine)
	waitFor(t, "the Lead's answer", func() bool {
		return strings.Contains(f.read(), fmt.Sprintf("Lead (about #%d from Customer “Make it blue.”): Blue it is.", wish.Seq))
	})
}

// A reply can be to a message from long ago, which its reader no longer has: it
// gets all of it, and where its picture is, also when it only starts. The plan's
// message has only its card.
func TestAReplyBringsTheWholeMessageItIsTo(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	picture, err := store.NewWorkerAttachment("doors.png", imageFixturePNG(t))
	if err != nil {
		t.Fatal(err)
	}
	words := strings.Repeat("A long word about the doors. ", 20) + "The third one is oak."
	old, _, err := f.say(t.Context(), store.ChatPost{ProjectID: f.state.ProjectID, From: leadID(f.state.ProjectID), Text: words, Files: []store.WorkerAttachment{picture}})
	if err != nil {
		t.Fatal(err)
	}
	reply := func(on store.Message, text, to string) {
		if _, err := f.cfg.Store.Send(t.Context(), store.SendInput{ChannelID: f.state.ChannelID, ClientID: text, ReplyTo: on.ID, Text: text, TargetMemberIDs: tagged(to)}); err != nil {
			t.Fatal(err)
		}
	}
	path := f.cfg.Store.AttachmentPath(f.state.ProjectID, old.Attachments[0])
	want := fmt.Sprintf("Customer%%s (about #%d from Lead “%s [attached: %s]”): Take the third.", old.Seq, words, path)
	reply(old, "Take the third.", f.worker("p-main"))
	if _, _, err := f.say(t.Context(), store.ChatPost{ProjectID: f.state.ProjectID, From: f.worker("p-main"), Text: "The later one."}); err != nil {
		t.Fatal(err)
	}
	if chat, err := f.workerChat(t.Context(), f.state.ProjectID, f.worker("p-main")); err != nil || !strings.Contains(chat, fmt.Sprintf(want, " → Worker 1")) || strings.Index(chat, "The later one.") < strings.LastIndex(chat, "Take the third.") {
		t.Fatalf("the worker that starts sees: %s %v", chat, err)
	}
	reply(old, "Take the third. ", "")
	messages, err := f.cfg.Store.FilterMessages(t.Context(), f.state.ChannelID, "", false, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	plan := messages[slices.IndexFunc(messages, func(m store.Message) bool { return m.Card != nil && m.Card.PlanCard != nil })]
	reply(plan, "The first one isn't needed.", "")
	runEngine(t, f.Engine)
	for _, want := range []string{fmt.Sprintf(want, ""), plan.Card.PlanCard.Parts[0].Title + `","status":`} {
		f.waitFor("the Lead's turn", func() bool {
			return slices.ContainsFunc(f.lead, func(prompt string) bool { return strings.Contains(prompt, want) })
		})
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
}

// The Lead and a worker react to messages of anyone, and read the reactions.
func TestAgentsReactToMessages(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	var wish store.Message
	f.answer = func(string) leadTurn { return leadTurn{Replies: []reply{{Text: "👍", On: wish.Seq}}} }
	wish = f.send("Make it blue.", "")
	runEngine(t, f.Engine)
	waitFor(t, "the Lead's reaction", func() bool { return strings.Contains(f.read(), "Make it blue. [👍 from Lead]") })
	args, _ := json.Marshal(map[string]any{"text": "😄", "on": wish.Seq})
	if _, err := f.chatTools(f.state.ProjectID, f.worker("p-main"))[0].Handle(t.Context(), args); err != nil {
		t.Fatal(err)
	}
	log, err := f.chatLog(t.Context(), f.state.ProjectID, "", nil)
	if want := fmt.Sprintf("#%d %s Customer: Make it blue. [👍 from Lead] [😄 from Worker 1]", wish.Seq, wish.At.Local().Format(clock)); err != nil || !strings.HasPrefix(log, want) || strings.Contains(log, "Lead: ") {
		t.Fatalf("chat: %s %v", log, err)
	}
}

// Who starts after a pause learns that it is over, from a line that nobody can
// answer because it has no number.
func TestEveryAgentLearnsThatThePauseIsOver(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	for _, action := range []string{"pause", "resume"} {
		if _, err := f.cfg.Store.QueueControl(t.Context(), f.state.ProjectID, action, action); err != nil {
			t.Fatal(err)
		}
	}
	lead, err := f.leadChat(t.Context(), f.state, nil)
	handled(t, err)
	worker, err := f.workerChat(t.Context(), f.state.ProjectID, f.worker("p-main"))
	handled(t, err)
	for name, seen := range map[string]string{"Lead": lead, "worker": worker} {
		paused, resumed := strings.Index(seen, " The customer pressed Pause: "), strings.Index(seen, " The customer pressed Resume: ")
		if paused < 0 || resumed < paused || strings.Contains(seen, "/resume") || strings.Contains(seen, "#") {
			t.Fatalf("the %s sees: %s", name, seen)
		}
	}
	// "Go on" in the chat ends a pause too, and only the Lead reads that.
	if !strings.Contains(worker, "any stop or pause before this is over") {
		t.Fatalf("the worker sees: %s", worker)
	}
}

// Several agents may answer the customer's message, but not with the same: the
// second reads the answer that is there before it posts its own.
func TestASecondAnswerSaysOnlyWhatIsNew(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	post := func(member string, args map[string]any) error {
		data, _ := json.Marshal(args)
		_, err := f.chatTools(f.state.ProjectID, member)[0].Handle(t.Context(), data)
		return err
	}
	wish := f.send("The arms look broken.", "")
	tools := f.chatTools(f.state.ProjectID, f.worker("p-main"))
	again := func(text string) error {
		data, _ := json.Marshal(map[string]any{"text": text, "on": wish.Seq})
		_, err := tools[0].Handle(t.Context(), data)
		return err
	}
	handled(t, post(leadID(f.state.ProjectID), map[string]any{"text": "You're right, they get fixed.", "on": wish.Seq}))
	if err := again("You're right, I'm fixing them."); err == nil || !strings.Contains(err.Error(), "Lead has already answered this") || !strings.Contains(err.Error(), "they get fixed.") || strings.Contains(f.read(), "I'm fixing them") {
		t.Fatalf("the worker says it again: %v", err)
	}
	handled(t, again("👍"))
	handled(t, again("They are ready at 19:00."))
	handled(t, again("Here they are."))
	handled(t, post(leadID(f.state.ProjectID), map[string]any{"text": "The legs too.", "on": wish.Seq}))
	passed, _, err := f.say(t.Context(), store.ChatPost{ProjectID: f.state.ProjectID, From: leadID(f.state.ProjectID), To: "Worker 2", Text: "Fix the arms.", On: wish.Seq})
	handled(t, err)
	if err := post(f.worker("p-tests"), map[string]any{"text": "I'm fixing them.", "on": passed.Seq}); err == nil {
		t.Fatal("the worker says it again on the Lead's message")
	}
	handled(t, post(f.worker("p-tests"), map[string]any{"text": "Bent or straight?", "ask": []string{"Bent"}, "on": wish.Seq}))
}

// A worker asks the customer, and gets their press at its next step, once.
func TestAWorkerGetsTheAnswerToItsQuestion(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	turn := &recordedSteer{}
	leave := f.listen(&seat{member: f.worker("p-main"), channelID: f.state.ChannelID}, turn)
	args, _ := json.Marshal(map[string]any{"text": "Is this door right?", "ask": []string{"Looks good"}})
	if _, err := f.chatTools(f.state.ProjectID, f.worker("p-main"))[0].Handle(t.Context(), args); err != nil {
		t.Fatal(err)
	}
	question := openCard(t, f.Engine, f.state.ChannelID)
	if f.hasOpenQuestion(t.Context(), f.state) {
		t.Fatal("the question holds up the project")
	}
	seen, err := f.leadChat(t.Context(), f.state, nil)
	if err != nil || !strings.Contains(seen, "Worker 1 asks the customer: Is this door right?") || !strings.Contains(seen, "Open question of Worker 1") {
		t.Fatalf("the Lead sees %s %v", seen, err)
	}
	shown, err := f.cfg.Store.ReactMessage(t.Context(), question.ID, store.Reaction{Emoji: "👍"}, true)
	if err != nil {
		t.Fatal(err)
	}
	for len(f.wake) != 0 {
		<-f.wake
	}
	f.Reacted(t.Context(), shown, "👍")
	if len(f.wake) == 0 {
		t.Fatal("the answer waits until something else happens")
	}
	f.look(t.Context(), f.state)
	leave()
	if len(turn.inputs) != 1 || !strings.Contains(turn.inputs[0], " “Is this door right?”): 👍") {
		t.Fatalf("heard %q", turn.inputs)
	}
}

// A worker that waits for the customer's word needs nothing from the Lead: the
// answer starts its part again, also while others still build and when the
// Lead is the one who reads it.
func TestAPartWaitsForTheAnswerToItsWorker(t *testing.T) {
	t.Parallel()
	for _, typed := range []bool{false, true} {
		f := newChatFixture(t)
		f.answer = func(string) leadTurn { return leadTurn{} }
		runEngine(t, f.Engine)
		f.waitFor("both workers", func() bool { return len(f.workers) == 2 })
		question, _, err := f.say(t.Context(), store.ChatPost{ProjectID: f.state.ProjectID, From: f.worker("p-main"), Text: "Is this door right?", Ask: []string{"Looks good"}})
		if err != nil {
			t.Fatal(err)
		}
		f.finish["p-main"] <- "I'm waiting for your OK?"
		waitFor(t, "the part to wait", func() bool {
			question, err = f.cfg.Store.Message(t.Context(), question.ID)
			return err == nil && question.Card.Blocking && len(f.waiting()) == 0
		})
		f.mu.Lock()
		if len(f.lead) != 1 {
			t.Errorf("the Lead heard of it %d times", len(f.lead))
		}
		delete(f.workers, "p-main")
		f.answer = func(string) leadTurn { return leadTurn{Answered: []int64{question.Seq}} }
		f.mu.Unlock()
		if typed {
			f.send("The door is fine.", "")
		} else if _, err := f.cfg.Store.QueueAnswer(t.Context(), question.ID, "press", "", "1"); err != nil {
			t.Fatal(err)
		}
		f.Wake()
		answer := map[bool]string{false: "Looks good", true: "The door is fine."}[typed]
		f.waitFor("the worker to go on with the answer", func() bool { return strings.Contains(f.workers["p-main"], "It is: "+answer) })
		context, err := os.ReadFile(filepath.Join(f.cfg.Store.ProjectDir(f.state.ProjectID), "context.json"))
		if err != nil || !strings.Contains(string(context), answer) {
			t.Fatalf("the answer isn't there: %v", err)
		}
	}
}

// A part that waits for another worker rests without a further word, until that
// part is finished, the question is answered or someone writes to its worker.
func TestAStoppedPartWaitsForAnotherOne(t *testing.T) {
	t.Parallel()
	asks := leadTurn{Questions: []question{{Text: "Shall it run again?", Blocking: true, Parts: []string{"p-main"}, Options: []choice{{Label: "Run it again"}}}}}
	for _, ends := range []string{"finished", "message", "answer", "last", "card", "access"} {
		t.Run(ends, func(t *testing.T) {
			t.Parallel()
			f := newChatFixture(t)
			f.answer = func(string) leadTurn { return leadTurn{Waiting: []partWait{{Part: "p-main", On: "p-tests"}}} }
			turns := 1
			if ends == "access" { // the app asks the customer by itself, on Windows too
				f.needs, turns = "home_folder", 0
			}
			runEngine(t, f.Engine)
			f.waitFor("both workers", func() bool { return len(f.workers) == 2 })
			// The other worker's turn runs on when its question is answered.
			defer f.listen(&seat{member: f.worker("p-tests"), channelID: f.state.ChannelID}, &recordedSteer{})()
			question, _, err := f.say(t.Context(), store.ChatPost{ProjectID: f.state.ProjectID, From: f.worker("p-tests"), Text: "Is this door right?", Ask: []string{"Looks good"}})
			if err != nil {
				t.Fatal(err)
			}
			if ends == "last" { // only the customer can end the wait
				f.finish["p-tests"] <- "Done."
				waitFor(t, "the other part", func() bool { return f.workersDone("p-tests") })
			}
			if ends == "answer" || ends == "last" {
				f.mu.Lock()
				f.answer = func(string) leadTurn {
					return leadTurn{Waiting: []partWait{{Part: "p-main", On: fmt.Sprint(question.Seq)}}}
				}
				f.mu.Unlock()
			}
			if ends == "card" { // the Lead asks the customer itself
				f.mu.Lock()
				f.answer = func(string) leadTurn { return asks }
				f.mu.Unlock()
			}
			f.mu.Lock()
			delete(f.workers, "p-main")
			f.mu.Unlock()
			f.finish["p-main"] <- "I need the other worker's word?"
			waitFor(t, "the part to wait", func() bool {
				waits, err := f.waits(t.Context(), f.state)
				return err == nil && len(waits) == 1 && len(f.waiting()) == 0
			})
			for range 5 { // a look of the engine starts nothing
				f.Wake()
				time.Sleep(20 * time.Millisecond)
			}
			f.mu.Lock()
			if len(f.lead) != turns || f.workers["p-main"] != "" {
				t.Errorf("it goes round: %d turns of the Lead, the worker got %q", len(f.lead), f.workers["p-main"])
			}
			f.mu.Unlock()
			brief := map[string]string{"finished": "which is finished now", "message": "Take the second door.", "answer": "It is: Looks good", "last": "It is: Looks good", "card": "the answer to “Shall it run again?”. It is: Run it again", "access": "Allow it?”. It is: Allow"}[ends]
			if ends == "last" {
				waitFor(t, "the project to say so", func() bool {
					status, err := f.cfg.Store.ProjectStatus(t.Context(), f.state.ProjectID)
					return err == nil && strings.HasPrefix(status, "Waiting for your answer")
				})
			}
			switch ends {
			case "finished":
				f.finish["p-tests"] <- "Done."
			case "message":
				worker, memberErr := f.cfg.Store.Member(t.Context(), f.state.ProjectID, f.worker("p-main"))
				_, _, err = f.say(t.Context(), store.ChatPost{ProjectID: f.state.ProjectID, From: f.worker("p-tests"), To: worker.Name, Text: "Take the second door."})
				err = errors.Join(memberErr, err)
			case "answer", "last":
				_, err = f.cfg.Store.QueueAnswer(t.Context(), question.ID, "press", "", "1")
			case "card", "access":
				f.mu.Lock()
				f.answer = func(string) leadTurn { return leadTurn{} }
				f.mu.Unlock()
				cards, openErr := f.cfg.Store.OpenQuestions(t.Context(), f.state.ChannelID)
				card := cards[len(cards)-1]
				_, err = f.cfg.Store.QueueAnswer(t.Context(), card.ID, "press", "", card.Card.Options[0].ID)
				err = errors.Join(openErr, err)
			}
			if err != nil {
				t.Fatal(err)
			}
			f.Wake()
			f.waitFor("the worker to go on", func() bool { return strings.Contains(f.workers["p-main"], brief) })
			if waits, err := f.waits(t.Context(), f.state); err != nil || len(waits) != 0 {
				t.Errorf("it still waits: %v, %v", waits, err)
			}
		})
	}
}

// The Lead and a worker that can't solve something alone don't go in circles.
// While others work, a part that waits rests from the third stop on. When nothing
// else goes on, that is the customer's to know, and their word starts anew.
func TestAPartThatStopsAgainAndAgainReachesTheCustomer(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	ctx, s := t.Context(), f.state
	rests := func() bool { held, _ := f.heldParts(ctx, s); return held[s.Plan.Parts[0].ID] != "" }
	for stop := range 5 {
		if stop == 4 { // the other part waited for this one, until it got the answer
			if err := f.rest(ctx, s, s.Plan.Parts[1].ID, s.Plan.Parts[0].ID); err != nil {
				t.Fatal(err)
			}
			if _, err := f.cfg.Store.SendAppMessage(ctx, store.AppMessageInput{ChannelID: s.ChannelID, ClientID: "answer", TargetMemberID: workerID(s.partID(s.Plan.Parts[1])), Text: "It's the left one."}); err != nil {
				t.Fatal(err)
			}
		}
		if err := f.partStopped(ctx, s, partResult{part: s.Plan.Parts[0], workerName: "Worker 1", awaits: "Lead", err: errBlocked}); err != nil {
			t.Fatal(err)
		}
		if s.paused() || rests() != (stop >= 2) || len(f.waiting()) != min(stop+1, 2)+stop/4 {
			t.Fatalf("stop %d: paused %v, it rests %v, the Lead has %d notes", stop+1, s.paused(), rests(), len(f.waiting()))
		}
	}
	// One that couldn't even begin would try again without a pause.
	if err := f.partStopped(ctx, s, partResult{part: s.Plan.Parts[0], err: errBlocked}); err != nil || !s.paused() {
		t.Fatalf("it goes on without its worker: %v", err)
	}
	s.Completed[s.Plan.Parts[1].ID] = partReceipt{ID: s.Plan.Parts[1].ID}
	if rests() {
		t.Fatal("it doesn't try again after the other part")
	}
	s.goOn(store.Message{Seq: 1 << 40})
	say(t, f.Engine, s.ChannelID, "Go on.")
	for round := range 2 {
		for stop := range 3 {
			if err := f.partStopped(ctx, s, partResult{part: s.Plan.Parts[0], err: errBlocked}); err != nil {
				t.Fatal(err)
			}
			if s.paused() != (stop == 2) {
				t.Fatalf("round %d: paused after stop %d: %v", round, stop+1, s.paused())
			}
		}
		if !strings.Contains(s.Wait.Payload.Why, s.Plan.Parts[0].Title) {
			t.Fatalf("the customer doesn't read which task it is: %+v", s.Wait.Payload)
		}
		if round == 0 {
			say(t, f.Engine, s.ChannelID, "Try the other library.")
		} else {
			s.Plan.Milestone.Number++ // whose part has the same ID
		}
		s.goOn(store.Message{Seq: 1 << 40})
	}
	if err := f.projectPlan(ctx, s); err != nil {
		t.Fatal(err)
	}
	if err := f.partStopped(ctx, s, partResult{part: s.Plan.Parts[0], err: errBlocked}); err != nil || s.paused() {
		t.Fatalf("the stops of the last milestone count in this one: %v", err)
	}
}

// A worker that waits for another one isn't stuck, however often: its part
// rests until that one writes to it or is finished. Only a circle is the Lead's.
func TestAPartRestsUntilAnotherWorkerIsReady(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	ctx, s := t.Context(), f.state
	main, tests := s.Plan.Parts[0], s.Plan.Parts[1]
	stops := func(part, on partSpec) {
		t.Helper()
		worker, err := f.cfg.Store.Member(ctx, s.ProjectID, workerID(s.partID(on)))
		if err == nil {
			err = f.partStopped(ctx, s, partResult{part: part, awaits: strings.ToLower(worker.Name), err: errBlocked})
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	rests := func(part partSpec) bool {
		held, _ := f.heldParts(ctx, s)
		return held[part.ID] != ""
	}
	for range 4 {
		stops(main, tests)
		if s.paused() || len(f.waiting()) != 0 || !rests(main) {
			t.Fatalf("paused %v, the Lead has %d notes, it rests %v", s.paused(), len(f.waiting()), rests(main))
		}
	}
	stops(tests, main)
	if len(f.waiting()) != 1 {
		t.Error("the Lead doesn't hear of two that wait for each other")
	}
	if _, err := f.cfg.Store.SendAppMessage(ctx, store.AppMessageInput{ChannelID: s.ChannelID, ClientID: "ready", TargetMemberID: workerID(s.partID(main)), Text: "I'm done here."}); err != nil {
		t.Fatal(err)
	}
	if rests(main) {
		t.Error("the other one's word doesn't end the wait")
	}
	stops(tests, main) // which hasn't started yet, such as in a paused project
	if len(f.waiting()) != 2 || !rests(tests) {
		t.Error("a wait that is over still makes a circle")
	}
	if err := f.partStopped(ctx, s, partResult{part: main, awaits: "Worker 2", err: errors.New("the session didn't end")}); err != nil || len(f.waiting()) != 3 {
		t.Errorf("a failure hides behind the wait: %v", err)
	}
	s.Completed[tests.ID] = partReceipt{ID: tests.ID}
	if rests(main) {
		t.Error("it waits for a part that is finished")
	}
}

// Parts never wait for each other in a circle, and a message to the worker
// would end the wait at once.
func TestWhatAStoppedPartCanWaitFor(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	ctx, s := t.Context(), f.state
	main, tests := s.Plan.Parts[0].ID, s.Plan.Parts[1].ID
	if err := f.partStopped(ctx, s, partResult{part: s.Plan.Parts[0], err: errBlocked}); err != nil {
		t.Fatal(err)
	}
	member, err := f.cfg.Store.SetPartWorker(ctx, s.ProjectID, s.partID(s.Plan.Parts[0]), false, "codex", "gpt-main", "low", "")
	if err != nil {
		t.Fatal(err)
	}
	try := func(out leadTurn) error { return f.settled(ctx, s, out, f.waiting()) }
	on := func(id string) leadTurn { return leadTurn{Waiting: []partWait{{Part: main, On: id}}} }
	if err := try(on(tests)); err != nil {
		t.Fatalf("it can't wait for an unfinished part: %v", err)
	}
	told := on(tests)
	told.Replies = []reply{{To: []string{strings.ToLower(member.Name)}, Text: "Wait for the tests."}}
	for what, out := range map[string]leadTurn{"itself": on(main), "nothing": on("p-none"), "a part and a message": told,
		"a part that runs": {Waiting: []partWait{{Part: tests, On: main}, {Part: main, On: tests}}}} {
		if try(out) == nil {
			t.Errorf("it waits for %s", what)
		}
	}
	other, err := f.cfg.Store.Member(ctx, s.ProjectID, workerID(s.partID(s.Plan.Parts[1])))
	if err := errors.Join(err, f.rest(ctx, s, tests, main)); err != nil {
		t.Fatal(err)
	}
	if err := try(on(tests)); err == nil || !strings.Contains(err.Error(), "write to the worker who goes first") {
		t.Errorf("two wait for each other, and the Lead hears: %v", err)
	}
	first := on(tests)
	first.Replies = []reply{{To: []string{other.Name}, Text: "You go first."}}
	if err := try(first); err != nil {
		t.Errorf("the Lead can't say who goes first: %v", err)
	}
	s.Plan.Parts[1].Dependencies = []string{main}
	if try(on(tests)) == nil {
		t.Error("it waits for a part that builds on it")
	}
	s.Plan.Parts[1].Dependencies = nil
	s.Completed[tests] = partReceipt{ID: tests}
	// When only the customer can end it, the project says so.
	question, _, err := f.say(ctx, store.ChatPost{ProjectID: s.ProjectID, From: f.worker("p-tests"), Text: "Is this door right?", Ask: []string{"Looks good"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(try(on(question.ID)), f.applyLead(ctx, s, on(question.ID), leadSource{key: "test", messages: f.waiting()})); err != nil {
		t.Fatal(err)
	}
	if _, err := f.cfg.Store.Send(ctx, store.SendInput{ClientID: "status", ChannelID: s.ChannelID, Text: "/status", Skill: "status", TargetMemberIDs: tagged(member.ID)}); err != nil {
		t.Fatal(err)
	}
	if !f.hasOpenQuestion(ctx, s) {
		t.Error("the project doesn't wait for the answer")
	}
	// The customer was quicker than the Lead.
	if _, err := f.cfg.Store.QueueAnswer(ctx, question.ID, "press", "", "1"); err != nil {
		t.Fatal(err)
	}
	if f.hasOpenQuestion(ctx, s) {
		t.Error("it waits for an answer that is there")
	}
	if err := f.partStopped(ctx, s, partResult{part: s.Plan.Parts[0], err: errBlocked}); err != nil {
		t.Fatal(err)
	}
	if err := try(on(question.ID)); err != nil {
		t.Errorf("the answer came while the Lead decided: %v", err)
	}
	// So was a Pause, and a question can go without an answer.
	closed, _, err := f.say(ctx, store.ChatPost{ProjectID: s.ProjectID, From: member.ID, Text: "Is this roof right?", Ask: []string{"Looks good"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := try(leadTurn{}); err != nil {
		t.Errorf("a /status for the worker counts as the Lead's word: %v", err)
	}
	if !f.hasOpenQuestion(ctx, s) {
		t.Error("the part doesn't wait for its own question")
	}
	before, err := f.cfg.Store.ProjectStatus(ctx, s.ProjectID)
	s.Control = "pause"
	err = errors.Join(err, f.restStatus(ctx, s))
	if after, statusErr := f.cfg.Store.ProjectStatus(ctx, s.ProjectID); err != nil || statusErr != nil || after != before {
		t.Errorf("a paused project shows %q instead of %q: %v, %v", after, before, err, statusErr)
	}
	if err := f.cfg.Store.CloseQuestion(ctx, closed.ID, "No longer needed."); err != nil {
		t.Fatal(err)
	}
	if told := f.came(ctx, s, "p-main", closed.ID); !strings.Contains(told, "closed without one") {
		t.Errorf("the worker takes the app's note for an answer: %q", told)
	}
}

// The Lead can ask again about a part that waits, and an answer can be a file:
// the worker hears all that came of it, with what it can open.
func TestAWorkerHearsAllOfTheAnswer(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newChatFixture(t)
	s := f.state
	file := func(name string) (message store.Message, path string) {
		upload, err := f.cfg.Store.SaveAttachment(ctx, s.ChannelID, name, "text/plain", "text", []byte("oak"))
		handled(t, err)
		message, err = f.cfg.Store.Send(ctx, store.SendInput{ClientID: name, ChannelID: s.ChannelID, AttachmentIDs: []string{upload.ID}})
		handled(t, err)
		return message, f.cfg.Store.AttachmentPath(s.ProjectID, upload)
	}
	first := ""
	asks := func(text, part string) store.Message {
		t.Helper()
		handled(t, f.saveQuestions(ctx, s, []question{{Text: text, Blocking: true, Parts: []string{part}}}, leadSource{key: text}))
		cards := openCards(t, f.Engine, s)
		return cards[len(cards)-1]
	}
	ask := func(text, part string, answers ...store.Message) {
		t.Helper()
		card := asks(text, part)
		first = cmp.Or(first, card.ID)
		handled(t, f.cfg.Store.AnswerQuestion(ctx, card.ID, answers))
	}
	door, doorPath := file("door.txt")
	ask("Which door?", "p-main", door)
	handled(t, f.rest(ctx, s, "p-main", first))
	ask("Which roof?", "p-tests", say(t, f.Engine, s.ChannelID, "The flat one."))
	late := asks("Which floor?", "p-main")
	wall, wallPath := file("wall.txt")
	ask("Which wall?", "p-main", wall, say(t, f.Engine, s.ChannelID, "Like this."))
	handled(t, f.cfg.Store.AnswerQuestion(ctx, late.ID, []store.Message{say(t, f.Engine, s.ChannelID, "Stone.")}))
	told := f.came(ctx, s, "p-main", first)
	left := told
	for _, part := range []string{"“Which door?”. It is: (door.txt) [attached: " + doorPath + "]\n", "“Which wall?”. It is: (wall.txt)\nLike this. [attached: " + wallPath + "]\n", "“Which floor?”. It is: Stone.\n"} {
		_, after, found := strings.Cut(left, part)
		if left = after; !found || strings.Contains(told, "roof") {
			t.Fatalf("the worker isn't told %q in its place: %q", part, told)
		}
	}
	for _, path := range []string{doorPath, wallPath} {
		if data, err := os.ReadFile(path); err != nil || string(data) != "oak" {
			t.Errorf("the worker can't open %s: %v", path, err)
		}
	}
}

// An agent attaches files from its folder and its TMPDIR. They are in the chat
// for good, and other agents open them by the path they read.
func TestAgentsAttachFilesToTheirMessages(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	runningWorker(t, f.Engine, f.state, "codex", "gpt-main")
	folder := map[string]string{"after.png": string(imageFixturePNG(t)), "times.csv": "9:00,free"}
	read := func(path string, _ int) ([]byte, error) {
		if data := folder[path]; data != "" {
			return []byte(data), nil
		}
		return nil, errors.New("it isn't there")
	}
	post := func(files ...string) error {
		args, err := json.Marshal(map[string]any{"text": "Free days are green now.", "files": files})
		if err != nil {
			t.Fatal(err)
		}
		_, err = f.chatTools(f.state.ProjectID, f.worker("p-main"))[0].Handle(bench.WithFiles(t.Context(), read), args)
		return err
	}
	if err := post("after.png", "missing.png"); err == nil {
		t.Error("a missing file was attached")
	}
	if chat := f.read(); chat != "" {
		t.Fatalf("a message without its file was posted: %s", chat)
	}
	if err := post("after.png", "times.csv"); err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{string(imageFixturePNG(t)), "9:00,free"} {
		path, _, _ := strings.Cut(strings.Split(f.read(), "[attached: ")[i+1], "]")
		if data, err := os.ReadFile(path); err != nil || string(data) != want {
			t.Fatalf("another agent can't open %q: %v", path, err)
		}
	}
}

func TestAnAgentsQuestionWakesTheIdleLead(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	f.answer = func(string) leadTurn {
		return leadTurn{Replies: []reply{{To: []string{"Worker 1", "Worker 2"}, Text: "Half hours, from nine.", Detail: "slot=30"}}}
	}
	ctx := runEngine(t, f.Engine)
	f.waitFor("both workers", func() bool { return len(f.workers) == 2 })
	tools := f.chatTools(f.state.ProjectID, f.worker("p-main"))
	call := func(tool int, args string) (string, error) { return tools[tool].Handle(ctx, json.RawMessage(args)) }
	if _, err := call(0, `{"text":"I start with the calendar."}`); err != nil {
		t.Fatal(err)
	}
	if pending := f.waiting(); len(pending) != 0 {
		t.Fatalf("an update waits for an agent: %+v", pending)
	}
	if _, err := call(0, `{"to":["Worker 9"],"text":"Hello"}`); err == nil || !strings.Contains(err.Error(), "Worker 2") {
		t.Fatalf("an unknown name wasn't answered with the members: %v", err)
	}
	if told, err := call(0, `{"to":["Lead","Worker 9"],"text":"Which times can be booked?"}`); err != nil || !strings.Contains(told, "Worker 9 didn't get it") {
		t.Fatalf("one wrong name among several: %q %v", told, err)
	}
	f.waitFor("the Lead's answer", func() bool {
		log := f.read()
		return strings.Contains(log, "Lead → Worker 1: Half hours, from nine. [detail: slot=30]") && strings.Contains(log, "Lead → Worker 2: Half hours, from nine. [detail: slot=30]")
	})
	log, err := call(1, `{"find":"half hours"}`)
	if err != nil || !strings.Contains(log, "Half hours, from nine.") || strings.Contains(log, "calendar") || !strings.Contains(log, "Worker 2 (Test errors)") {
		t.Fatalf("looking something up in the chat: %v\n%s", err, log)
	}
}

// A running turn has the servers it was opened with, so the news that the
// project can use another one waits for a turn that has it.
func TestANewConnectionGetsALeadTurnThatHasIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newChatFixture(t)
	turn := &recordedSteer{}
	defer f.listen(f.takeLead(f.state), turn)()
	servers, err := f.cfg.Store.SaveMCPServers(ctx, "", map[string]store.MCPEdit{"levels": {Command: "fixture"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.cfg.Store.UpdateProjectSettings(ctx, f.state.ProjectID, nil, map[string]store.MCPRoles{servers[0].ID: {Lead: store.MCPAll}}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if talk := f.look(ctx, f.state); !talk || len(turn.inputs) != 0 {
		t.Fatalf("talk=%v; the running turn heard %q", talk, turn.inputs)
	}
}

func TestAMessageDuringALeadTurnGoesIntoIt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newChatFixture(t)
	at := f.takeLead(f.state)
	turn := &recordedSteer{}
	leave := f.listen(at, turn)
	message := f.send("One more thing", "")
	if f.look(ctx, f.state) {
		t.Fatal("the message asks for another turn")
	}
	leave()
	if len(turn.inputs) != 1 || !strings.Contains(turn.inputs[0], "Customer: One more thing") {
		t.Fatalf("the turn heard %q", turn.inputs)
	}
	// It is handled only with the turn's result. A turn that fails leaves it.
	if pending := f.waiting(); len(pending) != 1 || pending[0].ID != message.ID {
		t.Fatalf("handled before the turn's result: %+v", pending)
	}
	f.leave(at)
	if !f.look(ctx, f.state) {
		t.Fatal("the message was lost with the turn")
	}
}

func TestAMessageWaitsForAnAnswerOverAFailedTurnAndARestart(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	f.send("Are you there?", "")
	stopped, stop := context.WithCancel(t.Context())
	stop()
	if err := f.talk(stopped, f.takeLead(f.state)); err == nil {
		t.Fatal("a stopped turn reported an answer")
	}
	if len(f.waiting()) != 1 {
		t.Fatal("the message was lost when the app stopped")
	}
	runEngine(t, f.Engine)
	waitFor(t, "the answer after a start", func() bool { return len(f.waiting()) == 0 })
	if chat := f.read(); strings.Count(chat, "It goes well.") != 1 {
		t.Fatalf("not answered once:\n%s", chat)
	}
}

func TestTheLeadIsOutOfAllowanceUntilAKnownTime(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	reset := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	f.cfg.Runner = limitedLead{reset: reset}
	f.send("How far are you?", "")
	var rest *leadRests
	for range 2 {
		if err := answerChat(t, f.Engine, f.state); !errors.As(err, &rest) || !rest.until.Equal(reset) {
			t.Fatalf("the limit isn't a wait until the reset: %v", err)
		}
	}
	messages, err := f.cfg.Store.FilterMessages(t.Context(), f.state.ChannelID, "", false, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	told := 0
	for _, message := range messages {
		if strings.Contains(message.Text, "used up its allowance") {
			told++
		}
	}
	if told != 1 || len(f.waiting()) != 1 {
		t.Fatalf("told the customer %d times, %d messages wait", told, len(f.waiting()))
	}
}

func TestOnlyPasswordsAndKeysAreHidden(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	long := strings.Repeat("Open /Users/me/site or run npm start, see https://example.com/a?b=1. ", 30)
	for text, want := range map[string]string{
		strings.TrimSpace(long):                                        strings.TrimSpace(long),
		"The password is hunter22, use it once.":                       "The password is [hidden], use it once.",
		"I got ghp_abcdefghijklmnopqrstuvwx from you.":                 "I got [hidden] from you.",
		"Try http://127.0.0.1:3000/owner now.":                         "Try http://127.0.0.1:3000/owner now.",
		"It is at https://me:s3cretpass@example.com/shop today.":       "It is at https://me:[hidden]@example.com/shop today.",
		"Saved API_KEY=abc123def456 for the map.":                      "Saved API_KEY=[hidden] for the map.",
		"The password field takes 12 characters. The key is on page 2": "The password field takes 12 characters. The key is on page 2",
	} {
		if _, _, err := f.say(t.Context(), store.ChatPost{ProjectID: f.state.ProjectID, From: f.worker("p-main"), ClientID: want, Text: text}); err != nil {
			t.Fatal(err)
		}
		if chat := f.read(); !strings.Contains(chat, "Worker 1: "+want) {
			t.Fatalf("want %q in:\n%s", want, chat)
		}
	}
}

func TestShortUpdatesAreOneLineOfGuidance(t *testing.T) {
	t.Parallel()
	e, _, _ := checkedDelivery(t)
	brief := "brief"
	s := &projectState{Request: "Mach bitte einen Umrechner"}
	before := e.chatGuidance(t.Context(), s)
	if _, err := e.cfg.Store.UpdateSettingsWithCatalog(t.Context(), store.SettingsPatch{Chatter: &brief}, nil); err != nil {
		t.Fatal(err)
	}
	if after := e.chatGuidance(t.Context(), s); !strings.Contains(before, s.Request) || strings.Contains(before, "short updates") || !strings.Contains(after, "short updates") {
		t.Fatalf("the setting doesn't reach the agents:\n%s", after)
	}
}

// The Lead looks through the chat's files with what the customer said to
// them, and sends a selection as one message with one download.
func TestTheLeadCollectsWhatTheCustomerApproved(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newChatFixture(t)
	db, project := f.cfg.Store, f.state.ProjectID
	runningWorker(t, f.Engine, f.state, "codex", "gpt-main")
	picture := func(name string, ask ...string) store.Message {
		file, err := store.NewWorkerAttachment(name, imageFixturePNG(t))
		if err != nil {
			t.Fatal(err)
		}
		message, _, err := f.say(ctx, store.ChatPost{ProjectID: project, From: f.worker("p-main"), Text: "Here is " + name, Files: []store.WorkerAttachment{file}, Ask: ask})
		if err != nil {
			t.Fatal(err)
		}
		return message
	}
	old, asked := picture("door-1.png"), picture("door-2.png", "Looks good", "Change it")
	f.send("I like the first one more.", "") // without Reply
	if _, _, err := f.say(ctx, store.ChatPost{ProjectID: project, From: f.worker("p-main"), Text: "Something else."}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.QueueAnswer(ctx, asked.ID, "yes", "", "1"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.ReactMessage(ctx, old.ID, store.Reaction{Emoji: "👎"}, true); err != nil {
		t.Fatal(err)
	}
	call := func(name string, args map[string]any) (string, error) {
		tools := f.leadTools(ctx, f.state)
		data, err := json.Marshal(args)
		if err != nil {
			t.Fatal(err)
		}
		return tools[slices.IndexFunc(tools, func(tool mcpproxy.Internal) bool { return tool.Name == name })].Handle(ctx, data)
	}
	log, err := call("read_chat", map[string]any{"files": true})
	if err != nil || strings.Contains(log, "Something else") || !strings.Contains(log, "[👎 from the customer]") || !strings.Contains(log, "I like the first one more.") ||
		!strings.Contains(log, fmt.Sprintf("(about #%d from %s “Here is door-2.png”): Looks good", asked.Seq, asked.Author.Name)) {
		t.Fatalf("the chat's files: %s %v", log, err)
	}
	if log, err = call("read_chat", map[string]any{"files": true, "before": asked.Seq}); err != nil || strings.Contains(log, "door-2.png") || !strings.Contains(log, "door-1.png") {
		t.Fatalf("further back: %s %v", log, err)
	}
	send := func(path string) error {
		_, err := call("send_collection", map[string]any{"text": "What you approved.", "files": []any{map[string]any{"path": path, "name": "The front door"}}})
		return err
	}
	if err := send("/elsewhere/door.png"); err == nil {
		t.Fatal("a file that isn't in the chat was collected")
	}
	if err := send(f.cfg.Store.AttachmentPath(project, asked.Attachments[0])); err != nil {
		t.Fatal(err)
	}
	messages, err := db.FilterMessages(ctx, f.state.ChannelID, "", false, 0, 1)
	if err != nil || len(messages) != 1 || len(messages[0].Collection) != 1 || len(messages[0].Attachments) != 0 {
		t.Fatalf("the collection: %+v %v", messages, err)
	}
	want := asked.Attachments[0]
	want.Name = "The front door.png"
	if messages[0].Collection[0] != want || messages[0].Author.Kind != "lead" {
		t.Fatalf("collected %+v by %+v, want %+v", messages[0].Collection[0], messages[0].Author, want)
	}
}

// What a worker reported is in no message, and may be from long ago. The Reviewer
// looks without it, because it is what the worker says about its own work.
func TestASearchInTheChatShowsReportsButNotToTheReviewer(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	part := store.ProjectPartID(f.state.ProjectID, 1, "p-main")
	err := f.cfg.Store.SendPartMessage(t.Context(), store.PartMessageInput{ProjectID: f.state.ProjectID, PartID: part, ClientID: "report:1",
		Text: "The slots overlap in summer time.", Author: store.Author{ID: f.worker("p-main"), Kind: "worker", Name: "Worker 1"}})
	handled(t, err)
	for i := range 41 {
		f.send(fmt.Sprintf("Mind the summer, %d.", i))
	}
	find := func(member, text string) string {
		t.Helper()
		log, err := f.chatTools(f.state.ProjectID, member)[1].Handle(t.Context(), json.RawMessage(`{"find":"`+text+`"}`))
		handled(t, err)
		return log
	}
	log := find(f.worker("p-tests"), "summer")
	if !strings.Contains(log, "41 messages match, and these are the best 40:") || strings.Count(log, "Mind the summer") != 40 || !strings.Contains(strings.Split(strings.SplitAfter(log, "the best 40:\n")[1], "\n")[0], "summer, 40.") || strings.Contains(log, "summer, 0.") {
		t.Errorf("the search doesn't say that there is more, or doesn't begin with the newest:\n%s", log)
	}
	if !strings.Contains(log, " Worker 1 on “") || !strings.Contains(log, "”, milestone 1: The slots overlap in summer time.") {
		t.Errorf("the report isn't shown with its part:\n%s", log)
	}
	if log = find(reviewerID(f.state.ProjectID), "overlap"); strings.Contains(log, "summer time") || !strings.Contains(log, "Nothing") {
		t.Errorf("the Reviewer finds:\n%s", log)
	}
}
