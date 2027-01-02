package project

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TKrisee/slop-machine/internal/bench"
	"github.com/TKrisee/slop-machine/internal/checks"
	"github.com/TKrisee/slop-machine/internal/costprofile"
	"github.com/TKrisee/slop-machine/internal/gittest"
	"github.com/TKrisee/slop-machine/internal/mcpproxy"
	"github.com/TKrisee/slop-machine/internal/runner"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

// elsewhere is a made-up computer: a local bench with a copy of the project
// and folders of its own, which can get out of reach.
type elsewhere struct {
	*bench.Local
	id      string
	t       *testing.T
	e       *Engine
	project string
	there   workspace.Project // its own repository
	main    workspace.Project
	*computerList
	programs *fakePrograms

	mu    sync.Mutex
	off   chan struct{}                 // closes when it gets out of reach
	mine  map[string]workspace.Worktree // its folders, by path
	drops int
	asked []string // the questions of the trials
	// beforeFiles runs once before the files for the customer are sent, saving
	// before the work in a folder is, and try finds out whether the project can be
	// worked on in a folder there.
	beforeFiles func()
	saving      func()
	try         func(folder string) readyReport
}

// computerList is the list of computers of a test.
type computerList struct {
	mu      sync.Mutex
	list    []bench.Computer
	changed chan struct{}
}

func (l *computerList) List() []bench.Computer {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.list)
}

func (l *computerList) Listed() <-chan struct{} {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.changed
}

func (*computerList) Trying(string, string) func() { return func() {} }
func (*computerList) Clean([]string)               {}

func (pc *elsewhere) change(what func(pc *bench.Computer)) {
	l := pc.computerList
	l.mu.Lock()
	defer l.mu.Unlock()
	what(&l.list[slices.IndexFunc(l.list, func(c bench.Computer) bool { return c.ID == pc.id })])
	close(l.changed)
	l.changed = make(chan struct{})
}

// withPC adds a computer that can do everything and has the most room.
func withPC(t *testing.T, e *Engine, s *projectState) *elsewhere {
	t.Helper()
	list := &computerList{changed: make(chan struct{}), list: []bench.Computer{
		{ID: store.MainComputer, Name: "Mac", System: runtime.GOOS, Reachable: true, Providers: []string{"codex"}, Disk: true}}}
	e.cfg.Computers = list
	return list.add(t, e, s, "pc", "Studio PC")
}

func (l *computerList) add(t *testing.T, e *Engine, s *projectState, id, name string) *elsewhere {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(root, "project")
	gittest.Git(t, root, "clone", "--quiet", "--shared", s.Repository.Folder, folder)
	ws, err := workspace.New(filepath.Join(root, "worktrees"))
	if err != nil {
		t.Fatal(err)
	}
	cfg := e.cfg.Config
	programs := &fakePrograms{}
	cfg.Workspaces, cfg.KeepWarm, cfg.Programs = ws, true, programs
	pc := &elsewhere{Local: bench.New(&cfg), programs: programs, id: id, computerList: l, t: t, e: e, project: s.ProjectID, there: attachRepo(t, ws, folder), main: s.Repository,
		off: make(chan struct{}), mine: map[string]workspace.Worktree{}}
	l.mu.Lock()
	l.list = append(l.list, bench.Computer{ID: id, Name: name, System: runtime.GOOS, Bench: pc, Reachable: true, Seen: time.Now(), Access: store.AccessLow, Providers: []string{"codex"}, Room: 5, Disk: true})
	l.mu.Unlock()
	if err := e.cfg.Store.SaveComputer(t.Context(), store.Computer{ID: id, Name: name, System: runtime.GOOS}); err != nil {
		t.Fatal(err)
	}
	pc.found(true, "")
	return pc
}

// found is what an agent there found out about the project.
func (pc *elsewhere) found(ready bool, missing string) {
	pc.t.Helper()
	if err := pc.e.cfg.Store.SaveReadiness(pc.t.Context(), pc.project, pc.id, store.Readiness{Ready: ready, Missing: missing, At: time.Now()}); err != nil {
		pc.t.Fatal(err)
	}
}

// leave gets it out of reach, after it was last seen so long ago. What its
// agents have done arrived before.
func (pc *elsewhere) leave(ago time.Duration) {
	pc.t.Helper()
	pc.mu.Lock()
	for _, tree := range pc.mine {
		if err := pc.send(context.Background(), tree, ""); err != nil {
			pc.t.Error(err)
		}
	}
	close(pc.off)
	pc.mu.Unlock()
	if ago != 0 {
		pc.e.activeMu.Lock()
		pc.e.since = time.Now().Add(-ago)
		pc.e.activeMu.Unlock()
	}
	pc.change(func(c *bench.Computer) { c.Reachable, c.Seen = false, time.Now().Add(-ago) })
}

func (pc *elsewhere) comeBack() {
	pc.mu.Lock()
	pc.off = make(chan struct{})
	pc.mu.Unlock()
	pc.change(func(c *bench.Computer) { c.Reachable, c.Seen = true, time.Now() })
}

// send brings a folder's work to the main computer.
func (pc *elsewhere) send(ctx context.Context, tree workspace.Worktree, commit string) (err error) {
	if commit == "" {
		if commit, err = pc.ws().BeginCheck(ctx, tree, "unfinished"); err != nil {
			return err
		}
	}
	gittest.Git(pc.t, pc.there.Folder, "push", "--quiet", "--force", pc.main.Folder, commit+":"+workspace.ArchiveRef(pc.project, filepath.Base(filepath.Dir(tree.Path))))
	return nil
}

func (pc *elsewhere) ws() *workspace.Manager {
	m, err := workspace.New(filepath.Join(filepath.Dir(pc.there.Folder), "worktrees"))
	if err != nil {
		pc.t.Error(err)
	}
	return m
}

func (pc *elsewhere) away() (<-chan struct{}, error) {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	select {
	case <-pc.off:
		return pc.off, bench.ErrAway
	default:
		return pc.off, nil
	}
}

func (pc *elsewhere) own(tree workspace.Worktree) (workspace.Worktree, error) {
	if _, err := pc.away(); err != nil {
		return tree, err
	}
	if tree.On != pc.id || !tree.Project.Equal(pc.main) {
		pc.t.Errorf("a folder of another computer came here: %+v", tree)
	}
	pc.mu.Lock()
	defer pc.mu.Unlock()
	mine, ok := pc.mine[tree.Path]
	if !ok {
		return tree, bench.ErrGone
	}
	return mine, nil
}

func (pc *elsewhere) asSeen(tree workspace.Worktree) workspace.Worktree {
	tree.On, tree.Project, tree.GitDir = pc.id, pc.main, "/not/a/path/here/"+filepath.Base(filepath.Dir(tree.Path))
	return tree
}

func (pc *elsewhere) Folder(ctx context.Context, job bench.Job) (workspace.Worktree, error) {
	if _, err := pc.away(); err != nil {
		return workspace.Worktree{}, err
	}
	job.Folders = slices.Clone(job.Folders)
	job.Folders[0].Project = pc.there
	tree, err := pc.Local.Folder(ctx, job)
	if err != nil {
		return tree, err
	}
	pc.mu.Lock()
	defer pc.mu.Unlock()
	pc.mine[tree.Path] = tree
	return pc.asSeen(tree), nil
}

func (pc *elsewhere) Resume(ctx context.Context, tree workspace.Worktree) error {
	tree, err := pc.own(tree)
	if err != nil {
		return err
	}
	return pc.Local.Resume(ctx, tree)
}

func (pc *elsewhere) Install(ctx context.Context, tree workspace.Worktree, program string) error {
	tree, err := pc.own(tree)
	if err != nil {
		return err
	}
	err = pc.Local.Install(ctx, tree, program)
	if err != nil {
		pc.change(func(c *bench.Computer) { c.NoPrograms = append(slices.Clone(c.NoPrograms), program) })
	}
	return err
}

func (pc *elsewhere) Save(ctx context.Context, _ bench.Job, tree workspace.Worktree) (workspace.Worktree, error) {
	mine, err := pc.own(tree)
	if err == nil {
		if pc.saving != nil {
			pc.saving()
		}
		err = pc.send(ctx, mine, "")
	}
	return tree, err
}

func (pc *elsewhere) Sit(ctx context.Context, job bench.Job, tree workspace.Worktree) (bench.Place, error) {
	tree, err := pc.own(tree)
	if err != nil {
		return nil, err
	}
	job.Seeds = append(slices.Clone(job.Seeds), "cache") // the project's warm folder
	place, err := pc.Local.Sit(ctx, job, tree)
	return placeThere{place, pc}, err
}

func (pc *elsewhere) HandOver(ctx context.Context, tree workspace.Worktree, title string) (workspace.Handed, error) {
	pc.mu.Lock()
	first := pc.beforeFiles
	pc.beforeFiles = nil
	pc.mu.Unlock()
	if first != nil {
		first()
	}
	tree, err := pc.own(tree)
	if err != nil {
		return workspace.Handed{}, err
	}
	return pc.Local.HandOver(ctx, tree, title)
}

func (pc *elsewhere) Finish(ctx context.Context, tree workspace.Worktree) error {
	tree, err := pc.own(tree)
	if err != nil {
		return err
	}
	return pc.Local.Finish(ctx, tree)
}

func (pc *elsewhere) Drop(ctx context.Context, projectID string, tree workspace.Worktree) error {
	mine, err := pc.own(tree)
	if err != nil {
		return err
	}
	err = pc.Local.Drop(ctx, projectID, mine)
	pc.mu.Lock()
	defer pc.mu.Unlock()
	pc.drops++
	delete(pc.mine, tree.Path)
	return err
}

func (pc *elsewhere) folders() (kept, dropped int) {
	pc.mu.Lock()
	defer pc.mu.Unlock()
	return len(pc.mine), pc.drops
}

type placeThere struct {
	bench.Place
	pc *elsewhere
}

func (p placeThere) Tree() workspace.Worktree { return p.pc.asSeen(p.Place.Tree()) }

func (p placeThere) Checked(ctx context.Context) (checks.Result, error) {
	result, err := p.Place.Checked(ctx)
	if err == nil {
		err = p.pc.send(ctx, p.Place.Tree(), result.TreeID)
	}
	if _, away := p.pc.away(); away != nil {
		return checks.Result{}, away
	}
	return result, err
}

func (p placeThere) Open(ctx context.Context, seat bench.Seat) (runner.Channel, error) {
	if _, err := p.pc.away(); err != nil {
		return nil, err
	}
	channel, err := p.Place.Open(ctx, seat)
	return channelThere{channel, p.pc}, err
}

type channelThere struct {
	runner.Channel
	pc *elsewhere
}

func (c channelThere) Choice() (provider, model, effort string) {
	return bench.Choice(c.Channel, "")
}

// Start ends the turn when the computer gets out of reach.
func (c channelThere) Start(ctx context.Context, options runner.TurnOptions) (*runner.Turn, error) {
	off, err := c.pc.away()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	type started struct {
		turn *runner.Turn
		err  error
	}
	over := make(chan started, 1)
	go func() {
		turn, err := c.Channel.Start(ctx, options)
		over <- started{turn, err}
	}()
	select {
	case s := <-over:
		return s.turn, s.err
	case <-off:
		return nil, bench.ErrAway
	}
}

// at is a worker of a test at work on a part.
type at struct {
	id, folder, input string
	there             bool // on the other computer
	opts              runner.SessionOptions
}

// sharedParts is a milestone of parts that the main computer and a PC work on.
// Each writes its file, after work.
func sharedParts(t *testing.T, workers int, work func(ctx context.Context, w at) (*workerReport, error), ids ...string) (anyRemoteProject, *elsewhere) {
	t.Helper()
	p := pausableParts(t, workers, nil, ids...)
	var pc *elsewhere
	p.engine.cfg.Runner = &testRouter{Providers: map[string]runner.Runner{"codex": scriptedRunner(func(ctx context.Context, opts runner.SessionOptions) (runner.Channel, error) {
		if opts.Role != "worker" {
			return p.fake.Open(ctx, opts)
		}
		return scriptedChannel(func(ctx context.Context, turn runner.TurnOptions) (*runner.Turn, error) {
			if strings.Contains(turn.Input, "Find out whether agents can work on the project") { // also when it corrects its answer
				pc.mu.Lock()
				pc.asked = append(pc.asked, turn.Input)
				pc.mu.Unlock()
				return triedTurn(pc.try(opts.CWD))
			}
			_, rest, _ := strings.Cut(turn.Input, "Your part is ")
			id, _, _ := strings.Cut(rest, " ")
			report, err := work(ctx, at{id: id, folder: opts.CWD, input: turn.Input, opts: opts,
				there: strings.HasPrefix(opts.CWD, filepath.Dir(pc.there.Folder))})
			if report != nil || err != nil {
				return answered(report, err)
			}
			if err := errors.Join(os.WriteFile(filepath.Join(opts.CWD, id+".txt"), []byte("done\n"), 0o600), callRunCheck(ctx, opts)); err != nil {
				return nil, err
			}
			return jsonTurn(workerReport{Status: "done", Summary: "Wrote " + id})
		}), nil
	})}}
	pc = withPC(t, p.engine, p.state)
	return p, pc
}

func answered(report *workerReport, err error) (*runner.Turn, error) {
	if limit := (*runner.LimitError)(nil); errors.As(err, &limit) { // during the turn
		return scriptedTurn(runner.Event{Kind: runner.EventEnd, Outcome: runner.OutcomeLimited, Text: limit.Reason}), nil
	}
	if err != nil {
		return nil, err
	}
	return triedTurn(report)
}

func delivered(t *testing.T, p anyRemoteProject) *projectState {
	t.Helper()
	waitFor(t, "the delivery", func() bool { return loadState(t, p.engine, p.state.ChannelID).Done })
	s := loadState(t, p.engine, p.state.ChannelID)
	if s.Failures != 0 || s.Repairs != 0 {
		t.Fatalf("something counts as failed: %d failures, %d repairs", s.Failures, s.Repairs)
	}
	for _, part := range p.state.Plan.Parts {
		if body, err := os.ReadFile(filepath.Join(p.folder, part.ID+".txt")); err != nil || string(body) != "done\n" {
			t.Fatalf("the customer didn't get %s: %q, %v", part.ID, body, err)
		}
	}
	return s
}

func workerOf(t *testing.T, p anyRemoteProject, id string) (part store.Part, member store.Member) {
	t.Helper()
	view, err := p.db.Snapshot(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for _, one := range view.Parts {
		if one.ID == p.state.partID(partSpec{ID: id}) {
			part = one
		}
	}
	for _, one := range view.Members {
		if one.ID == workerID(p.state.partID(partSpec{ID: id})) {
			member = one
		}
	}
	return part, member
}

// Ten parts that start together don't all go to the computer that was free.
func TestPartsThatStartTogetherSpreadOut(t *testing.T) {
	t.Parallel()
	p := pausableParts(t, 1, nil, "p-one")
	pc := withPC(t, p.engine, p.state)
	pc.change(func(c *bench.Computer) { pc.list[0].Room = 3 })
	got := map[string]int{}
	var mu sync.Mutex
	var all sync.WaitGroup
	for range 10 {
		all.Go(func() {
			c, err := p.engine.partComputer(t.Context(), p.state, p.state.Plan.Parts[0], true)
			if err != nil {
				t.Error(err)
			}
			mu.Lock()
			got[c.ID]++
			mu.Unlock()
		})
	}
	if all.Wait(); got["pc"] != 6 || got["main"] != 4 {
		t.Fatalf("they went to %v", got)
	}
}

// A part waits for its computer without a worker's place, goes on there once
// it is back, and nothing of it is a failure.
func TestAPartWaitsForItsComputer(t *testing.T) {
	t.Parallel()
	began, goOn := make(chan string, 4), make(chan struct{})
	var long atomic.Value // the part that begins first
	p, pc := sharedParts(t, 1, func(ctx context.Context, w at) (*workerReport, error) {
		first := long.CompareAndSwap(nil, w.id)
		began <- w.id
		switch {
		case first:
			<-ctx.Done()
			return nil, ctx.Err()
		case w.id != long.Load():
			select {
			case <-goOn:
			case <-ctx.Done():
			}
		case !w.there || !strings.Contains(w.input, "worked on before"):
			return nil, errors.New("it didn't go on where it was")
		}
		return nil, nil
	}, "p-one", "p-two")
	runEngine(t, p.engine)
	id := next(t, began)
	if _, worker := workerOf(t, p, id); worker.Computer != "Studio PC" {
		t.Fatalf("At work doesn't say where it is: %+v", worker)
	}
	pc.leave(0)
	if other := next(t, began); other == id {
		t.Fatal("the other part didn't get the free place")
	}
	if part, _ := workerOf(t, p, id); part.Status != "queued" || part.Note != "Waits for Studio PC, which can’t be reached now" {
		t.Fatalf("At work says %q, %q", part.Status, part.Note)
	}
	close(goOn)
	waitFor(t, "the other part", func() bool { return len(loadState(t, p.engine, p.state.ChannelID).Completed) == 1 })
	pc.comeBack()
	if s := delivered(t, p); s.Turns != 3 { // of the two workers and the Lead, without the one that was lost
		t.Fatalf("%d turns count", s.Turns)
	}
	if part, _ := workerOf(t, p, id); part.Note != "" {
		t.Fatalf("it still says %q", part.Note)
	}
	waitFor(t, "the folders there to go", func() bool { kept, _ := pc.folders(); return kept == 0 })
}

// After ten minutes, or once the computer was removed, another one goes on
// from the last commit, and combining takes all of the work.
func TestAnotherComputerTakesOver(t *testing.T) {
	t.Parallel()
	for name, leave := range map[string]func(*elsewhere){
		"away for long": func(pc *elsewhere) { pc.leave(bench.AwayLimit + time.Minute) },
		"removed": func(pc *elsewhere) {
			pc.leave(0)
			pc.computerList.mu.Lock()
			pc.list = pc.list[:1]
			pc.computerList.mu.Unlock()
			if err := pc.e.cfg.Store.RemoveComputer(pc.t.Context(), "pc"); err != nil {
				pc.t.Error(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			began, inputs := make(chan struct{}), make(chan string, 1)
			p, pc := sharedParts(t, 2, func(ctx context.Context, w at) (*workerReport, error) {
				switch {
				case w.id != "p-long":
				case w.there:
					if err := os.WriteFile(filepath.Join(w.folder, "begun.txt"), []byte("half\n"), 0o600); err != nil {
						return nil, err
					}
					close(began)
					<-ctx.Done()
					return nil, ctx.Err()
				default:
					inputs <- w.input
				}
				return nil, nil
			}, "p-long", "p-after after p-long")
			runEngine(t, p.engine)
			next(t, began)
			leave(pc)
			if input := next(t, inputs); !strings.Contains(input, "worked on before") || !strings.Contains(input, "begun in another folder") {
				t.Fatalf("its worker doesn't know what is there: %s", input)
			}
			delivered(t, p)
			if body, err := os.ReadFile(filepath.Join(p.folder, "begun.txt")); err != nil || string(body) != "half\n" {
				t.Fatalf("what was done there is lost: %q, %v", body, err)
			}
			if _, worker := workerOf(t, p, "p-long"); worker.Computer != "" {
				t.Fatalf("it still shows %q", worker.Computer)
			}
		})
	}
}

// A worker that has only looked around so far leaves no files, but the next
// one still reads what it found out.
func TestAReportMovesAlongWithoutFiles(t *testing.T) {
	t.Parallel()
	reported, inputs := make(chan struct{}), make(chan string, 1)
	var p anyRemoteProject
	p, pc := sharedParts(t, 2, func(ctx context.Context, w at) (*workerReport, error) {
		switch {
		case w.id != "p-long":
		case w.there:
			id := p.state.partID(partSpec{ID: w.id})
			if err := p.engine.cfg.Store.SendPartMessage(ctx, store.PartMessageInput{ProjectID: p.state.ProjectID, PartID: id, ClientID: "found-out",
				Text: "The gate opens too early.", Author: store.Author{Kind: "worker", ID: workerID(id), Name: "Worker 1"}}); err != nil {
				return nil, err
			}
			close(reported)
			<-ctx.Done()
			return nil, ctx.Err()
		default:
			inputs <- w.input
		}
		return nil, nil
	}, "p-long", "p-after after p-long")
	runEngine(t, p.engine)
	next(t, reported)
	pc.leave(bench.AwayLimit + time.Minute)
	if input := next(t, inputs); !strings.Contains(input, "The gate opens too early.") || strings.Contains(input, "worked on before") {
		t.Fatalf("its worker doesn't know what was found out: %s", input)
	}
	delivered(t, p)
}

// What was done goes along each time, also when a computer that took over sent
// nothing itself, and when the Lead gives the part to another system.
func TestUnfinishedWorkMovesAlong(t *testing.T) {
	t.Parallel()
	p := pausableParts(t, 1, nil, "p-one")
	ctx, e, s, part := t.Context(), p.engine, p.state, &p.state.Plan.Parts[0]
	moves := func(to *elsewhere, files ...string) string {
		t.Helper()
		begins, err := e.prepareWavePart(ctx, s, *part)
		if err != nil {
			t.Fatal(err)
		}
		if on := begins.tree.On; to == nil && on != "" || to != nil && on != to.id {
			t.Fatalf("it went to %q", on)
		}
		for _, name := range files {
			if _, err := os.Stat(filepath.Join(begins.tree.Path, name)); err != nil || !s.known(part.ID).moved {
				t.Fatalf("what was done isn't there: %v", err)
			}
		}
		return begins.tree.Path
	}
	gittest.Write(t, moves(nil), "first.txt", "first\n")
	pc := withPC(t, e, s)
	pc.change(func(c *bench.Computer) { c.System = "plan9" })
	next := s.Plan
	next.Parts = slices.Clone(next.Parts)
	next.Parts[0].System, next.Changes = "plan9", planChanges{Cancel: []string{"p-one"}}
	applyRevision(s, next)
	part = &s.Plan.Parts[0]
	gittest.Write(t, moves(pc, "first.txt"), "second.txt", "second\n")
	pc.leave(bench.AwayLimit + time.Minute)
	box := pc.add(t, e, s, "box", "Box")
	box.change(func(c *bench.Computer) { c.System = "plan9" })
	moves(box, "first.txt", "second.txt")
	clear(box.mine) // so nothing is sent
	box.leave(bench.AwayLimit + time.Minute)
	part.System = ""
	moves(nil, "first.txt", "second.txt")
	// What a stopped turn hadn't sent comes too, as long as the computer is there.
	den := pc.add(t, e, s, "den", "Den")
	den.change(func(c *bench.Computer) { c.System = "plan9" })
	part.System = "plan9"
	gittest.Write(t, moves(den, "first.txt", "second.txt"), "third.txt", "third\n")
	part.System = runtime.GOOS
	secret := filepath.Join(den.mine[s.Attempts["p-one"].Path].Path, ".env")
	gittest.Write(t, filepath.Dir(secret), ".env", "KEY=1\n")
	if _, err := e.prepareWavePart(ctx, s, *part); !errors.Is(err, errBlocked) || !strings.Contains(err.Error(), ".env") {
		t.Fatalf("what can't come along is dropped: %v", err)
	}
	if err := os.Remove(secret); err != nil {
		t.Fatal(err)
	}
	moves(nil, "first.txt", "second.txt", "third.txt")
}

// A part that one plan cancels and a later one lists again goes on with its
// work, also what wasn't committed yet, until that is combined.
func TestACancelledPartGoesOnWhenALaterPlanListsIt(t *testing.T) {
	t.Parallel()
	p := pausableParts(t, 1, nil, "p-one", "p-two")
	ctx, e, s := t.Context(), p.engine, p.state
	one, two := s.Plan.Parts[0], s.Plan.Parts[1]
	one.CommitTitle = "feat: say who began it"
	begins := func(part partSpec) beginning {
		t.Helper()
		b, err := e.prepareWavePart(ctx, s, part)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	working := false
	plans := func(parts ...partSpec) { // and the folders that it has no use for go, after a restart or while others work
		t.Helper()
		next := s.Plan
		next.Parts, next.Changes = parts, planChanges{}
		_, err := e.lineUp(ctx, s, next, nil)
		applyRevision(s, next)
		for _, old := range s.left {
			if working {
				e.dropLeft(ctx, s, old)
			}
		}
		if s.left = nil; !working {
			err = errors.Join(err, e.flushCleanup(ctx, s))
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	combines := func(part partSpec, tree workspace.Worktree) {
		t.Helper()
		commit, err := e.cfg.Workspaces.Commit(ctx, tree, part.subject())
		if err == nil {
			err = e.combine(ctx, s, partResult{part: part, tree: tree, commit: commit}, "")
		}
		if err != nil {
			t.Fatal(err)
		}
		e.drops.Here(s.ProjectID)
	}
	other := begins(two)
	gittest.Write(t, other.tree.Path, "two.txt", "two\n")
	combines(two, other.tree)
	first := begins(one)
	goesOn := func(want string) {
		t.Helper()
		plans()
		plans(one)
		b := begins(one)
		if text, err := os.ReadFile(filepath.Join(b.tree.Path, "begun.txt")); err != nil || string(text) != want || !b.resumed || !s.known(one.ID).moved || sameFolder(b.tree, first.tree) {
			t.Fatalf("it doesn't go on with its work: %q, %v", text, err)
		}
		if b.tree.Base != first.tree.Base {
			t.Fatal("the other part's work, which the plan dropped, counts as its own")
		}
	}
	gittest.Write(t, first.tree.Path, "begun.txt", "begun\n")
	goesOn("begun\n")
	goesOn("begun\n") // nothing was done in the folder that it went on in
	plans(two)
	if begins(two).resumed {
		t.Fatal("it has the work of another part, or what was combined")
	}
	goesOn("begun\n")
	working = true
	gittest.Write(t, s.Attempts[one.ID].Path, "begun.txt", "more\n")
	goesOn("more\n")
	combines(one, s.Attempts[one.ID])
	plans(two)
	plans(one)
	again := begins(one)
	if again.resumed {
		t.Fatal("what was combined counts as work to go on with")
	}
	gittest.Write(t, again.tree.Path, ".env", "KEY=1\n")
	plans(two)
	plans(one)
	if _, err := e.prepareWavePart(ctx, s, one); !errors.Is(err, errBlocked) || !strings.Contains(err.Error(), ".env") {
		t.Fatalf("a file with a key goes along: %v", err)
	}
}

// What a cancelled part's worker did on another computer may still have to come
// from there. Only that part waits, and neither a pause nor a computer that is
// out of reach holds anything up.
func TestAPartListedAgainWaitsForItsWorkFromElsewhere(t *testing.T) {
	t.Parallel()
	p := pausableParts(t, 1, nil, "p-one", "p-two")
	ctx, e, s := t.Context(), p.engine, p.state
	one, all := s.Plan.Parts[0], s.Plan.Parts
	pc := withPC(t, e, s)
	reach, sends := make(chan bool, 4), make(chan bool)
	pc.saving = func() { reach <- true; <-sends }
	// again has the part begin after a plan that dropped it, in a folder with text.
	again := func(ctx context.Context) (string, error) {
		t.Helper()
		b, err := e.prepareWavePart(ctx, s, one)
		if err != nil {
			return "", err
		}
		text, _ := os.ReadFile(filepath.Join(b.tree.Path, "begun.txt"))
		return string(text), nil
	}
	dropped := func(text string) {
		t.Helper()
		if s.Attempts[one.ID].On != pc.id {
			t.Fatalf("this doesn't try another computer: %+v", s.Attempts)
		}
		gittest.Write(t, s.Attempts[one.ID].Path, "begun.txt", text)
		for _, parts := range [][]partSpec{all[1:], all} {
			next := s.Plan
			next.Parts, next.Changes = parts, planChanges{}
			applyRevision(s, next)
			if err := e.dropElsewhere(ctx, s, nil); err != nil {
				t.Fatal(err)
			}
			s.left = nil
		}
		<-reach
	}
	if _, err := again(ctx); err != nil {
		t.Fatal(err)
	}
	dropped("first")
	e.drops.Here(s.ProjectID) // what a milestone waits for before it ends
	paused, pause := withPause(ctx)
	pause.turn(true)
	if _, err := again(paused); !errors.Is(err, errInputPending) {
		t.Fatalf("it holds up a pause, or begins without its work: %v", err)
	}
	time.AfterFunc(50*time.Millisecond, func() { sends <- true })
	if text, err := again(ctx); err != nil || text != "first" {
		t.Fatalf("it doesn't go on with its work: %q, %v", text, err)
	}
	dropped("second")
	pc.change(func(c *bench.Computer) { c.System, c.Reachable, c.Seen = "plan9", false, time.Now() })
	one.System = "plan9" // which only that one has
	if text, err := again(ctx); !errors.Is(err, bench.ErrAway) {
		t.Fatalf("it doesn't wait for its computer: %q, %v", text, err)
	}
	pc.change(func(c *bench.Computer) { c.Reachable = true })
	time.AfterFunc(50*time.Millisecond, func() { sends <- true })
	if text, err := again(ctx); err != nil || text != "second" {
		t.Fatalf("its computer is back, but not its work: %q, %v", text, err)
	}
	dropped("third")
	one.System = ""
	pc.change(func(c *bench.Computer) { c.Reachable, c.Seen = false, time.Now().Add(-bench.AwayLimit-time.Minute) })
	if text, err := again(ctx); err != nil || text != "second" || s.Attempts[one.ID].On != "" {
		t.Fatalf("it waits for a computer that is away for long: %q, %v", text, err)
	}
	close(sends)
	waitFor(t, "the folder there is gone", func() bool { _, dropped := pc.folders(); return dropped == 3 })
}

// turns is a milestone whose parts are begun on the main computer, before there
// is another one.
type turns struct {
	anyRemoteProject
	t *testing.T
}

func newTurns(t *testing.T, ids ...string) turns {
	t.Helper()
	w := turns{pausableParts(t, len(ids), nil, ids...), t}
	for i := range ids {
		gittest.Write(t, w.starts(i, "").tree.Path, "begun.txt", "begun\n")
	}
	return w
}

// moves has a part's worker wait for its turn, and tells if the part goes on
// elsewhere.
func (w turns) moves(i int, why error) bool {
	w.t.Helper()
	pending := func() int {
		list, err := w.db.PendingProjectInputs(w.t.Context())
		if err != nil {
			w.t.Fatal(err)
		}
		return len(list)
	}
	part, before := w.state.Plan.Parts[i], pending()
	if err := w.engine.partStopped(w.t.Context(), w.state, partResult{part: part, tree: w.state.Attempts[part.ID], workerName: "Ada", turn: true, awaits: "Lead", err: why}); err != nil {
		w.t.Fatal(err)
	}
	leaves := w.state.known(part.ID).to != ""
	if leaves && pending() != before {
		w.t.Fatal("the Lead needn't do anything about it")
	}
	return leaves
}

func (w turns) starts(i int, on string) beginning {
	w.t.Helper()
	part := w.state.Plan.Parts[i]
	if c, until, err := w.engine.awaited(w.t.Context(), w.state, part); err != nil || !until.IsZero() {
		w.t.Fatalf("part %d waits for %q: %v", i+1, c.ID, err)
	}
	b, err := w.engine.prepareWavePart(w.t.Context(), w.state, part)
	if err != nil || b.on != on {
		w.t.Fatalf("part %d went to %q: %v", i+1, b.on, err)
	}
	return b
}

// Agents take turns at what only one of them can use on a computer, such as its
// screen. One that only waits for that goes on where fewer are, with its work.
func TestAPartThatWaitsForItsTurnGoesToAFreerComputer(t *testing.T) {
	t.Parallel()
	w := newTurns(t, "p-one", "p-two", "p-three", "p-four")
	parts := w.state.Plan.Parts
	if w.moves(0, errBlocked) {
		t.Fatal("there is no other computer")
	}
	pc := withPC(t, w.engine, w.state)
	parts[3].AccessNeeds = []accessRequest{{Access: "full_access", What: "a game engine"}}
	if w.moves(3, errBlocked) {
		t.Fatal("the other computer doesn't allow what it needs")
	}
	if w.moves(1, errors.New("its servers may still run")) {
		t.Fatal("a failure is lost")
	}
	if !w.moves(1, errBlocked) || !w.moves(2, errBlocked) {
		t.Fatal("the other computer is free")
	}
	for _, i := range []int{1, 2} {
		b := w.starts(i, "pc")
		if _, err := os.Stat(filepath.Join(b.tree.Path, "begun.txt")); err != nil || !b.resumed {
			t.Fatalf("its work isn't there: %v", err)
		}
	}
	if w.moves(0, errBlocked) || w.moves(1, errBlocked) {
		t.Fatal("as many are on each, so it would only wait there")
	}
	w.starts(1, "pc")
	// Only the other computer can do this one, so it waits there.
	pc.change(func(c *bench.Computer) { c.Servers = []string{"docs"} })
	parts[1].Needs = []connectorNeed{{Server: "docs", Role: "worker"}}
	delete(w.state.Attempts, "p-one")
	delete(w.state.Attempts, "p-four")
	if w.moves(1, errBlocked) {
		t.Fatal("it went to a computer that can't do it")
	}
	two := w.state.Attempts["p-two"]
	delete(w.state.Attempts, "p-two")
	if w.moves(2, errBlocked) {
		t.Fatal("it has waited on the main computer before")
	}
	w.state.Attempts["p-two"] = two
	if !w.moves(2, errBlocked) {
		t.Fatal("two are on the other computer, and none on the main one")
	}
	w.starts(2, "")
	waitFor(t, "the folder it left there to go", func() bool { kept, _ := pc.folders(); return kept == 1 })
	w.engine.drops.Here(w.state.ProjectID)
}

// It leaves its folder only once there is one on the other computer. Until
// then it goes on where it was, as if it had never been about to go.
func TestAPartThatCantLeaveGoesOn(t *testing.T) {
	t.Parallel()
	w := newTurns(t, "p-one", "p-two", "p-three")
	withPC(t, w.engine, w.state)
	box := w.engine.cfg.Computers.(*computerList).add(t, w.engine, w.state, "box", "Box")
	box.change(func(c *bench.Computer) { c.Room = 2.5 })
	if !w.moves(0, errBlocked) || !w.moves(1, errBlocked) {
		t.Fatal("two computers are free")
	}
	w.starts(0, "pc")
	old := w.state.Attempts["p-two"].Path
	goesOn := func(why string) {
		t.Helper()
		if b := w.starts(1, ""); b.tree.Path != old || !b.resumed {
			t.Fatalf("%s, and it isn't in its folder", why)
		}
	}
	box.leave(0)
	goesOn("the box is out of reach")
	box.comeBack()
	goesOn("it didn't ask again")
	if !w.moves(1, errBlocked) {
		t.Fatal("the box is free, though the PC has more room")
	}
	close(box.off) // the app hasn't noticed yet
	if b, err := w.engine.prepareWavePart(t.Context(), w.state, w.state.Plan.Parts[1]); !errors.Is(err, bench.ErrAway) || b.on != "box" {
		t.Fatalf("%q, %v", b.on, err)
	}
	goesOn("the box couldn't take it")
	// Others than this project's agents may be using its computer.
	delete(w.state.Attempts, "p-one")
	delete(w.state.Attempts, "p-two")
	if !w.moves(2, errBlocked) {
		t.Fatal("nobody is at work on the PC")
	}
	w.starts(2, "pc")
}

// A part whose folder is gone, and that only a computer out of reach can take,
// waits for that one and doesn't start again and again.
func TestAPartWithoutAFolderWaitsForAnotherComputer(t *testing.T) {
	t.Parallel()
	p := pausableParts(t, 1, nil, "p-one")
	ctx, e, s := t.Context(), p.engine, p.state
	s.Plan.Parts[0].System = "plan9"
	part := s.Plan.Parts[0]
	pc := withPC(t, e, s)
	box := pc.add(t, e, s, "box", "Box")
	pc.change(func(c *bench.Computer) { c.System = "plan9" })
	if _, err := e.prepareWavePart(ctx, s, part); err != nil {
		t.Fatal(err)
	}
	pc.change(func(c *bench.Computer) { c.Disk = false })
	box.leave(0)
	box.change(func(c *bench.Computer) { c.System = "plan9" })
	if c, until, err := e.awaited(ctx, s, part); err != nil || !until.IsZero() {
		t.Fatalf("it has a folder, and waits for %q until %v, %v", c.ID, until, err)
	}
	other := part // it can't go on in its folder
	other.Submodules = []string{"art"}
	if c, until, err := e.awaited(ctx, s, other); err != nil || until.IsZero() || c.ID != "box" {
		t.Fatalf("with another submodule it starts again and again: %q, %v, %v", c.ID, until, err)
	}
	clear(pc.mine)
	if b, err := e.prepareWavePart(ctx, s, part); !errors.Is(err, bench.ErrAway) || b.on != "box" {
		t.Fatalf("it doesn't wait for the other one: %q, %v", b.on, err)
	}
	if c, until, err := e.awaited(ctx, s, part); err != nil || until.IsZero() || c.ID != "box" {
		t.Fatalf("it starts again at once: %q, %v, %v", c.ID, until, err)
	}
}

// When the chosen computer can't do a part, the operator can choose another
// one. As long as they don't, it is tried there again.
func TestAnotherChoiceTakesABlockedPartAlong(t *testing.T) {
	t.Parallel()
	p := pausableParts(t, 1, nil, "p-one")
	ctx, e, s, part := t.Context(), p.engine, p.state, p.state.Plan.Parts[0]
	pc := withPC(t, e, s)
	runsOn := func(id string) {
		t.Helper()
		if _, err := p.db.UpdateSettingsWithCatalog(ctx, store.SettingsPatch{ProjectComputers: map[string]string{s.ProjectID: id}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	start := func(on string) beginning {
		t.Helper()
		b, err := e.prepareWavePart(ctx, s, part)
		if err != nil || b.on != on {
			t.Fatalf("it went to %q: %v", b.on, err)
		}
		return b
	}
	runsOn("pc")
	b := start("pc")
	item := startedPart{result: partResult{part: part, tree: b.tree, err: e.installPrograms(ctx, s, needing(part, "nosuch", "a game engine"), pc, b.tree)}, on: "pc"}
	if moved, err := e.notThere(ctx, s, &item); err != nil || moved || !errors.Is(item.result.err, errBlocked) {
		t.Fatalf("the Lead doesn't hear of it: %v, %v, %v", moved, err, item.result.err)
	}
	start("pc")
	clear(pc.mine)
	start("pc")
	runsOn("main")
	start("")
	waitFor(t, "the folder there to go", func() bool { _, dropped := pc.folders(); return dropped == 1 })
}

// A part goes to the computer that the customer asked for in the chat, also when
// it was begun on another one and the project's work is done elsewhere. While that
// one is away for long, the part stays where it is.
func TestAPartGoesToTheComputerTheCustomerAskedFor(t *testing.T) {
	t.Parallel()
	p := pausableParts(t, 1, nil, "p-one")
	ctx, e, s := t.Context(), p.engine, p.state
	pc := withPC(t, e, s)
	if _, err := p.db.UpdateSettingsWithCatalog(ctx, store.SettingsPatch{ProjectComputers: map[string]string{s.ProjectID: store.MainComputer}}, nil); err != nil {
		t.Fatal(err)
	}
	start := func(on string) beginning {
		t.Helper()
		b, err := e.prepareWavePart(ctx, s, s.Plan.Parts[0])
		if err != nil || b.on != on {
			t.Fatalf("it went to %q: %v", b.on, err)
		}
		return b
	}
	begun := start("")
	next := s.Plan
	next.Parts = slices.Clone(next.Parts)
	for name, there := range map[string]bool{"Laptop": false, "studio pc": true} {
		if next.Parts[0].Computer = name; (e.validateComputers(s, &next) == nil) != there {
			t.Errorf("a part for %q", name)
		}
	}
	s.Plan.Parts[0].Computer = "studio pc"
	pc.leave(time.Hour)
	if b := start(""); !sameFolder(b.tree, begun.tree) {
		t.Fatal("it left its folder for a computer that is away")
	}
	pc.comeBack()
	b := start("pc")
	item := startedPart{result: partResult{part: s.Plan.Parts[0], tree: b.tree, err: &accessNeed{access: "outside_sandbox", what: "a game engine"}}, on: "pc"}
	if moved, err := e.notThere(ctx, s, &item); err != nil || moved || !errors.Is(item.result.err, errBlocked) {
		t.Fatalf("the Lead doesn't hear that it can't be done there: %v, %v, %v", moved, err, item.result.err)
	}
	if settings, err := p.db.Settings(ctx); err != nil || !settings.ProjectReadiness[s.ProjectID]["pc"].Ready {
		t.Fatalf("one part's tool counts against that computer for all of the project: %+v, %v", settings.ProjectReadiness, err)
	}
	start("pc")
}

// What a part said it lacks on the chosen computer was there after all when it
// is finished there. The settings don't go on saying that it isn't.
func TestAPartFinishedThereLackedNothing(t *testing.T) {
	t.Parallel()
	p := pausableParts(t, 1, nil, "p-one")
	ctx, e, s, part := t.Context(), p.engine, p.state, p.state.Plan.Parts[0]
	withPC(t, e, s)
	if _, err := p.db.UpdateSettingsWithCatalog(ctx, store.SettingsPatch{ProjectComputers: map[string]string{s.ProjectID: "pc"}}, nil); err != nil {
		t.Fatal(err)
	}
	b, err := e.prepareWavePart(ctx, s, part)
	if err != nil {
		t.Fatal(err)
	}
	item := startedPart{result: partResult{part: part, tree: b.tree, workerName: "Ada", err: &accessNeed{access: "home_folder", what: "a game engine"}}, on: "pc"}
	if _, err := e.notThere(ctx, s, &item); err != nil {
		t.Fatal(err)
	}
	if needs := loadState(t, e, s.ChannelID).Plan.Parts[0].AccessNeeds; len(needs) != 1 || needs[0].Access != "home_folder" {
		t.Fatalf("after a restart it needs %+v", needs)
	}
	says := func(want store.Readiness) {
		t.Helper()
		found, err := p.db.ProjectReadiness(ctx, s.ProjectID)
		if got := found["pc"]; err != nil || got.Ready != want.Ready || got.Missing != want.Missing {
			t.Fatalf("the project's settings say %+v, %v", got, err)
		}
	}
	says(store.Readiness{Missing: "The work there needs a game engine."})
	if err := e.finishPart(ctx, s, partReceipt{ID: part.ID, Attempt: b.tree}); err != nil {
		t.Fatal(err)
	}
	says(store.Readiness{Ready: true})
}

// All computers work with the same accounts. So a part that runs into the limit
// elsewhere goes on there with another provider, or the project waits. Only when
// this computer has a provider that the other one doesn't and the part can use it,
// it goes on here.
func TestALimitElsewhereCountsLikeOneHere(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		switches, other bool     // to another provider, which has an allowance
		image           bool     // only Codex can do it
		access          bool     // it needs more than the lowest level, which the project has
		here            []string // the providers that the main computer is signed in to
		turns           []bool   // of the workers, whether there
	}{
		"another provider takes over": {switches: true, other: true, here: []string{"codex"}, turns: []bool{true, true}},
		"nobody of another provider":  {switches: true, here: []string{"codex"}, turns: []bool{true}},
		"without switching":           {other: true, here: []string{"codex"}, turns: []bool{true}},
		"an account only there":       {here: []string{"claude"}, turns: []bool{true, false}},
		"an account only here":        {switches: true, here: []string{"claude", "codex"}, turns: []bool{true, false}},
		"one here that may do it":     {access: true, here: []string{"claude"}, turns: []bool{true, false}},
		"one here that can't do it":   {image: true, here: []string{"claude"}, turns: []bool{true}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			turns := make(chan bool, 8)
			limit := &runner.LimitError{Provider: "codex", Reason: "reached its usage limit"}
			p, pc := sharedParts(t, 1, func(_ context.Context, w at) (*workerReport, error) {
				if turns <- w.there; len(turns) == 1 {
					return nil, limit
				}
				return nil, nil
			}, "p-one")
			pc.list[0].Providers = c.here
			p.state.Plan.Parts[0].Image = c.image
			if c.access {
				p.state.Plan.Parts[0].AccessNeeds, pc.list[1].Access = []accessRequest{{Access: "outside_sandbox"}}, store.AccessMedium
				if _, err := p.db.UpdateProjectSettings(t.Context(), p.state.ProjectID, nil, nil, new(store.AccessMedium), nil); err != nil {
					t.Fatal(err)
				}
			}
			if err := p.engine.save(t.Context(), p.state); err != nil {
				t.Fatal(err)
			}
			router := p.engine.cfg.Runner.(*testRouter)
			router.Providers["claude"] = router.Providers["codex"]
			router.Resolve = func(_ context.Context, opts runner.SessionOptions) (runner.SessionOptions, error) {
				if opts.Provider = "codex"; opts.AvoidProvider == "codex" {
					if !c.other {
						return opts, limit
					}
					opts.Provider = "claude"
				}
				return opts, nil
			}
			if _, err := p.db.UpdateSettingsWithCatalog(t.Context(), store.SettingsPatch{SwitchWorkersOnLimit: new(c.switches)}, nil); err != nil {
				t.Fatal(err)
			}
			runEngine(t, p.engine)
			if len(c.turns) == 2 {
				delivered(t, p)
			} else {
				waitFor(t, "the pause", func() bool { return loadState(t, p.engine, p.state.ChannelID).Wait != nil })
				if s := loadState(t, p.engine, p.state.ChannelID); s.Wait.Kind != waitPaused || !slices.Equal(s.Wait.Payload.Providers, []string{"codex"}) || s.Failures != 0 {
					t.Fatalf("it waits for %+v after %d failures", s.Wait, s.Failures)
				}
			}
			var got []bool
			for len(turns) != 0 {
				got = append(got, <-turns)
			}
			if !slices.Equal(got, c.turns) {
				t.Errorf("its workers were there: %v", got)
			}
		})
	}
}

// The work itself may be what brings a computer down. So after the third time
// in a row without a finished turn another one gets the part.
func TestAComputerThatKeepsGoingAwayLosesThePart(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"away", "its folder gone"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			turns := make(chan bool, 8)
			p, pc := sharedParts(t, 1, func(ctx context.Context, w at) (*workerReport, error) {
				turns <- w.there
				if w.there && name == "away" {
					<-ctx.Done()
					return nil, ctx.Err()
				} else if w.there {
					return nil, bench.ErrGone
				}
				return nil, nil
			}, "p-one")
			runEngine(t, p.engine)
			for range 3 {
				if !next(t, turns) {
					t.Fatal("another computer has it too early")
				}
				if name == "away" {
					pc.leave(0)
					pc.comeBack()
				}
			}
			if next(t, turns) {
				t.Fatal("it starts there again")
			}
			delivered(t, p)
		})
	}
}

// Only what is lost in a row counts, and not what happened before a turn that
// finished.
func TestAFinishedTurnShowsThatAComputerCanDoIt(t *testing.T) {
	t.Parallel()
	turns, left := make(chan bool, 8), make(chan struct{})
	began := 0
	p, pc := sharedParts(t, 1, func(ctx context.Context, w at) (*workerReport, error) {
		turns <- w.there
		if began++; began < 3 {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return nil, nil
	}, "p-one")
	pc.beforeFiles = func() { pc.leave(0); close(left) }
	runEngine(t, p.engine)
	for range 2 {
		next(t, turns)
		pc.leave(0)
		pc.comeBack()
	}
	<-left
	pc.comeBack()
	delivered(t, p)
	if !next(t, turns) || len(turns) != 0 {
		t.Fatal("another computer did it again")
	}
}

// With the computer that the customer chose, the Lead hears that it doesn't
// work there. Otherwise it would start there without an end.
func TestTheLeadHearsOfAChosenComputerThatKeepsGoingAway(t *testing.T) {
	t.Parallel()
	p := pausableParts(t, 1, nil, "p-one")
	withPC(t, p.engine, p.state)
	if _, err := p.db.UpdateSettingsWithCatalog(t.Context(), store.SettingsPatch{ProjectComputers: map[string]string{p.state.ProjectID: "pc"}}, nil); err != nil {
		t.Fatal(err)
	}
	for i := range 6 {
		item := startedPart{result: partResult{part: p.state.Plan.Parts[0], workerName: "Ada", err: bench.ErrAway}, on: "pc"}
		again, err := p.engine.notThere(t.Context(), p.state, &item)
		if third := i%3 == 2; err != nil || again == third || errors.Is(item.result.err, errBlocked) != third {
			t.Fatalf("time %d: it starts again: %v, %v, %v", i+1, again, item.result.err, err)
		}
	}
}

// Conflicts are resolved on the main computer, where maybe nobody is signed in
// with the provider that did the part.
func TestAConflictTakesAModelOfTheMainComputer(t *testing.T) {
	t.Parallel()
	repaired := make(chan string, 1)
	offered := []store.ProviderStatus{{Provider: "codex", Models: []store.ProviderModel{{ID: "gpt-main", IsDefault: true, Efforts: []string{"low", "medium", "high"}}}}}
	p, pc := sharedParts(t, 2, func(_ context.Context, w at) (*workerReport, error) {
		body := w.id + "\n"
		if w.opts.As == "conflict" {
			repaired <- w.opts.Provider + ":" + w.opts.Model + " at " + w.opts.Effort
			body = "both\n"
		}
		if err := os.WriteFile(filepath.Join(w.folder, "shared.txt"), []byte(body), 0o600); err != nil || w.id != "" {
			return nil, err
		}
		return &workerReport{Status: "done", Summary: "Kept both"}, nil
	}, "p-one", "p-two")
	policy := costprofile.New("balanced", "", store.CostProfile{}, offered)
	p.engine.cfg.CostPolicy = func(context.Context, string) (costprofile.Policy, error) { return policy, nil }
	router := p.engine.cfg.Runner.(*testRouter)
	router.Providers["claude"] = router.Providers["codex"]
	router.Resolve = func(_ context.Context, opts runner.SessionOptions) (runner.SessionOptions, error) {
		switch {
		case strings.HasPrefix(opts.CWD, filepath.Dir(pc.there.Folder)):
			opts.Provider, opts.Model = "claude", "opus"
		case opts.Role != "worker":
			opts.Provider = "codex"
		default:
			return opts, policy.Check(opts.Provider+":"+opts.Model, opts.Effort)
		}
		return opts, nil
	}
	for i := range p.state.Plan.Parts {
		part := &p.state.Plan.Parts[i]
		part.Narrow, part.Model, part.Effort = false, new("claude:opus"), new("medium")
	}
	pc.change(func(c *bench.Computer) { c.Providers = []string{"claude"} })
	if err := p.engine.save(t.Context(), p.state); err != nil {
		t.Fatal(err)
	}
	runEngine(t, p.engine)
	if who := next(t, repaired); who != "codex:gpt-main at medium" {
		t.Fatalf("it was %s", who)
	}
	delivered(t, p)
}

// Where a part couldn't be done says nothing about the part the Lead makes of
// it. One that is kept also keeps what it turned out to need meanwhile.
func TestARevisedPartForgetsWhereItFailed(t *testing.T) {
	t.Parallel()
	p := pausableParts(t, 1, nil, "p-one", "p-two")
	s := p.state
	for _, id := range []string{"p-one", "p-two"} {
		s.known(id, func(f *partFacts) { f.not = map[string]string{"pc": "no engine"} })
	}
	next := s.Plan
	next.Parts = slices.Clone(next.Parts)
	next.Changes = planChanges{Keep: []string{"p-two"}, Cancel: []string{"p-one"}}
	s.alsoNeeds("p-two", &accessNeed{access: "program", program: "godot"})
	s.alsoNeeds("p-two", &accessNeed{access: "mcp", server: "board", role: "worker"})
	applyRevision(s, next)
	if needs := s.Plan.part("p-two").Needs; !slices.Equal(needs, []connectorNeed{{Server: "board", Role: "worker"}}) {
		t.Fatalf("it needs %+v", needs)
	}
	if needs := s.Plan.part("p-two").AccessNeeds; len(needs) != 1 || needs[0].Program != "godot" {
		t.Fatalf("it needs %+v", needs)
	}
	if one, two := s.known("p-one"), s.known("p-two"); len(one.not) != 0 || len(two.not) != 1 {
		t.Fatalf("it knows %+v and %+v", one, two)
	}
}

// What a worker found missing counts more than what an agent finds out about
// the project at the same time.
func TestAWorkersAnswerStays(t *testing.T) {
	t.Parallel()
	p, pc := sharedParts(t, 1, nil, "p-one")
	if err := p.db.AskAllAgain(t.Context(), "pc"); err != nil {
		t.Fatal(err)
	}
	pc.try = func(string) readyReport {
		pc.found(false, "PHP isn't there.")
		return readyReport{Ready: true}
	}
	trials := p.engine.newTrials(t.Context(), p.state, nil, nil)
	if len(trials) != 1 {
		t.Fatalf("%d trials", len(trials))
	}
	if err := p.engine.tryThere(t.Context(), trials[0]); err != nil {
		t.Fatal(err)
	}
	if found, err := p.db.ProjectReadiness(t.Context(), p.state.ProjectID); err != nil || found["pc"].Ready {
		t.Fatalf("the worker's answer is gone: %+v, %v", found, err)
	}
}

// A connection of the Lead's is asked for on the main computer, wherever the
// part goes.
// The Lead's connection and the yes to a program are asked for on the main
// computer, also for a part that is elsewhere.
func TestAPartElsewhereAsksForWhatTheMainComputerAllows(t *testing.T) {
	t.Parallel()
	for access, change := range map[string]func(*partSpec){
		"mcp":     func(part *partSpec) { part.Needs = []connectorNeed{{Server: "docs", Role: "lead"}} },
		"program": func(part *partSpec) { *part = needing(*part, "godot", "Godot, a free game engine") },
	} {
		t.Run(access, func(t *testing.T) {
			t.Parallel()
			p, pc := sharedParts(t, 1, func(context.Context, at) (*workerReport, error) {
				return nil, errors.New("it began without the yes")
			}, "p-one")
			if _, err := p.db.SaveMCPServers(t.Context(), "", map[string]store.MCPEdit{"docs": {Command: "never-launch-this-command"}}); err != nil {
				t.Fatal(err)
			}
			p.engine.cfg.Programs = &fakePrograms{}
			part := p.state.Plan.Parts[0]
			change(&part)
			p.state.Plan.Parts[0] = part
			item := began(t, p, part)
			var need *accessNeed
			if !errors.As(item.result.err, &need) || need.access != access || item.result.tree.On != "pc" || len(pc.programs.has()) != 0 {
				t.Fatalf("no card: on %q, %v, %v, installed %q", item.result.tree.On, item.result.err, item.setup, pc.programs.has())
			}
		})
	}
}

func began(t *testing.T, p anyRemoteProject, part partSpec) startedPart {
	t.Helper()
	at, err := p.engine.getInLine(t.Context(), p.state.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	defer at.leave()
	return p.engine.startPart(t.Context(), p.state, part, "", at)
}

// The app installs a program on the computer that gets the part, and by the
// delivery on the main one too. A part whose program can't be installed there
// goes to another computer, once, and the project stays there.
func TestAProgramIsInstalledWhereThePartRuns(t *testing.T) {
	t.Parallel()
	for name, there := range map[string]bool{"godot": true, "nosuch": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var pc *elsewhere
			var p anyRemoteProject
			main := &fakePrograms{allowed: []string{name}}
			p, pc = sharedParts(t, 1, func(_ context.Context, w at) (*workerReport, error) {
				if w.there != there || len(pc.programs.has()) != 1 {
					return nil, fmt.Errorf("it is there: %v, with %q", w.there, pc.programs.has())
				}
				return nil, nil
			}, "p-one")
			p.engine.cfg.Programs = main
			p.state.Plan.Parts[0] = needing(p.state.Plan.Parts[0], name, "An engine")
			if !there { // here it is made for this computer
				p.engine.cfg.Programs = installsAll{main}
			}
			if err := p.engine.save(t.Context(), p.state); err != nil {
				t.Fatal(err)
			}
			ctx := runEngine(t, p.engine)
			delivered(t, p)
			if found, err := p.db.ProjectReadiness(ctx, p.state.ProjectID); err != nil || !found["pc"].Ready || !slices.Equal(pc.programs.has(), []string{name}) || !slices.Contains(main.has(), name) {
				t.Fatalf("installed there %q and here %q, and the settings say %+v, %v", pc.programs.has(), main.has(), found, err)
			}
		})
	}
}

type installsAll struct{ *fakePrograms }

func (installsAll) Find(context.Context, string) (string, error) { return "", nil }

func (f installsAll) Install(ctx context.Context, name string) error {
	_ = f.fakePrograms.Install(ctx, name)
	return nil
}

// A worker finds out during its work that a program isn't there. The app
// installs it on that computer, once there is a yes to it, and the worker goes on
// there in its folder. Another computer takes over only when that doesn't work.
func TestAWorkerFindsAProgramMissing(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		program     string
		on          string // the computer that the operator chose for the project
		allowed     bool   // for something else, before
		there, then bool   // where it is before and after
		again       bool   // it isn't found there once it is installed either
		known       bool   // that it can't be installed there
	}{
		"allowed before":             {program: "godot", allowed: true, there: true, then: true},
		"asked for":                  {program: "godot", there: true, then: true},
		"not for that computer":      {program: "nosuch", allowed: true, there: true},
		"known not to be for it":     {program: "nosuch", allowed: true, there: true, known: true},
		"installed and not found":    {program: "godot", allowed: true, there: true, again: true},
		"on the main computer":       {program: "godot", on: store.MainComputer},
		"on the only one for it all": {program: "godot", on: "pc", allowed: true, there: true, then: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			turns, main := make(chan at, 4), &fakePrograms{}
			p, pc := sharedParts(t, 1, func(_ context.Context, w at) (*workerReport, error) {
				turns <- w
				if w.id != "p-film" || strings.Contains(w.input, "has installed "+c.program) && !(c.again && w.there) {
					return nil, nil
				}
				gittest.Write(t, w.folder, "half.txt", "half")
				return &workerReport{Status: "blocked", Summary: "Half of it.", Blocker: blocker{Access: "program", What: "A tool", Program: c.program}}, nil
			}, "p-film", "p-end after p-film")
			if c.known {
				pc.change(func(on *bench.Computer) { on.NoPrograms = []string{c.program} })
			}
			if c.allowed {
				main.Allow(c.program)
			}
			p.engine.cfg.Programs = installsAll{main}
			if _, err := p.db.UpdateSettingsWithCatalog(t.Context(), store.SettingsPatch{ProjectComputers: map[string]string{p.state.ProjectID: c.on}}, nil); err != nil {
				t.Fatal(err)
			}
			runEngine(t, p.engine)
			before := next(t, turns)
			if !c.allowed {
				waitFor(t, "the card", func() bool {
					wait := loadState(t, p.engine, p.state.ChannelID).Wait
					return wait.asks() && wait.CardID != "" && wait.Payload.Question == "This project needs A tool (godot). Allow it?"
				})
				replyOnCard(t, p.engine, openCard(t, p.engine, p.state.ChannelID), "", "allow_permission")
				p.engine.Wake()
			}
			if c.again {
				if w := next(t, turns); w.folder != before.folder {
					t.Fatalf("it didn't go on in %s but in %s", before.folder, w.folder)
				}
			}
			after, end := next(t, turns), next(t, turns)
			if before.there != c.there || after.there != c.then || (after.folder == before.folder) != (c.there == c.then) {
				t.Fatalf("it began in %s and went on in %s", before.folder, after.folder)
			}
			if has := pc.programs.has(); c.there && slices.Contains(has, c.program) == c.known || !c.then && !slices.Contains(main.has(), c.program) {
				t.Fatalf("installed there %q and here %q", has, main.has())
			}
			delivered(t, p)
			if body, err := os.ReadFile(filepath.Join(p.folder, "half.txt")); err != nil || string(body) != "half" || end.id != "p-end" || len(turns) != 0 {
				t.Fatalf("what it had done before: %q, %v, and %d more turns after %s", body, err, len(turns), end.id)
			}
		})
	}
}

// A worker can find out that it needs a connection of the customer's that it
// doesn't have. One that is off is asked for, and one that only another computer
// has takes the part there. The worker goes on with what it had.
func TestAWorkerFindsAConnectionMissing(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		broken      bool   // it doesn't start on the other computer
		planned     bool   // the Lead named it
		on          bool   // for the project's workers already
		chosen      string // the computer that the operator chose for the project
		there, then bool   // where it is before and after
	}{
		"off":                                 {chosen: store.MainComputer},
		"off, only starts on the main one":    {broken: true, there: true},
		"off, on another computer":            {there: true, then: true},
		"off, planned for it":                 {planned: true, chosen: "pc", there: true, then: true},
		"it only starts on the main computer": {broken: true, on: true, there: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			turns, asked := make(chan at, 4), false
			p, pc := sharedParts(t, 1, func(_ context.Context, w at) (*workerReport, error) {
				turns <- w
				if w.id != "p-film" || asked {
					return nil, nil
				}
				asked = true
				gittest.Write(t, w.folder, "half.txt", "half")
				if c.planned {
					return nil, nil
				}
				if !strings.Contains(w.input, `(blocked, with access mcp): ["board"]`) {
					t.Errorf("the worker doesn't read what isn't there for it: %s", w.input)
				}
				return &workerReport{Status: "blocked", Summary: "Half of it.", Blocker: blocker{Access: "mcp", Server: "board"}}, nil
			}, "p-film", "p-end after p-film")
			if _, err := p.db.SaveMCPServers(t.Context(), "", map[string]store.MCPEdit{"board": {URL: "https://board.example.com"}}); err != nil {
				t.Fatal(err)
			}
			servers, err := p.db.MCPPermissionServers(t.Context(), p.state.ProjectID)
			if err != nil || len(servers) != 1 {
				t.Fatalf("%d servers, %v", len(servers), err)
			}
			if c.broken {
				pc.change(func(c *bench.Computer) { c.Broken = []string{servers[0].Revision} })
			}
			if c.on {
				if _, err := p.db.UpdateProjectSettings(t.Context(), p.state.ProjectID, nil, map[string]store.MCPRoles{servers[0].ID: {Worker: store.MCPAll}}, nil, nil); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := p.db.UpdateSettingsWithCatalog(t.Context(), store.SettingsPatch{ProjectComputers: map[string]string{p.state.ProjectID: c.chosen}}, nil); err != nil {
				t.Fatal(err)
			}
			var before at
			if c.planned {
				p.state.Plan.Parts[0].Needs = []connectorNeed{{Server: "board", Role: "worker"}}
				if err := p.engine.save(t.Context(), p.state); err != nil {
					t.Fatal(err)
				}
			}
			runEngine(t, p.engine)
			if !c.planned {
				before = next(t, turns)
			}
			if !c.on {
				waitFor(t, "the card", func() bool {
					wait := loadState(t, p.engine, p.state.ChannelID).Wait
					return wait.asks() && wait.CardID != "" && wait.Payload.Question == "This project needs your connection to board. Allow it?"
				})
				replyOnCard(t, p.engine, openCard(t, p.engine, p.state.ChannelID), "", "allow_permission")
				p.engine.Wake()
			}
			after, end := next(t, turns), next(t, turns)
			if c.planned {
				before = after
			}
			if before.there != c.there || after.there != c.then || (after.folder == before.folder) != (c.there == c.then) {
				t.Fatalf("it began in %s and went on in %s", before.folder, after.folder)
			}
			news := map[bool]string{false: "Allow it?”. It is: Allow", true: "missing there may be here"}[c.on]
			if strings.Contains(after.input, `["board"]`) || !strings.Contains(after.input, news) {
				t.Fatalf("the worker doesn't read that it is there now: %s", after.input)
			}
			delivered(t, p)
			if body, err := os.ReadFile(filepath.Join(p.folder, "half.txt")); err != nil || string(body) != "half" || end.id != "p-end" || len(turns) != 0 {
				t.Fatalf("what it had done before: %q, %v, and %d more turns after %s", body, err, len(turns), end.id)
			}
		})
	}
}

// When no other computer can take the part, the Lead hears why this one can't.
func TestTheLeadHearsWhyAProgramIsMissing(t *testing.T) {
	t.Parallel()
	p, pc := sharedParts(t, 1, nil, "p-one")
	pc.change(func(c *bench.Computer) { c.System = "plan9" })
	p.engine.cfg.Programs = &fakePrograms{allowed: []string{"nosuch"}}
	part := needing(p.state.Plan.Parts[0], "nosuch", "An engine")
	part.System = "plan9"
	item := began(t, p, part)
	if settled, err := p.engine.notThere(t.Context(), p.state, &item); err != nil || !settled {
		t.Fatalf("it isn't settled: %v, %v", item.result.err, err)
	}
	if again := began(t, p, part); !errors.Is(again.setup, errBlocked) && !errors.Is(again.result.err, errBlocked) || !strings.Contains(fmt.Sprint(again.setup, again.result.err), "nosuch isn't made for this computer") {
		t.Fatalf("the Lead reads %v, %v", again.setup, again.result.err)
	}
}

// A part whose check passed there isn't finished before its files for the
// customer are here. Who takes over makes them again.
func TestFilesThatDidNotArriveAreMadeAgain(t *testing.T) {
	t.Parallel()
	for name, lose := range map[string]func(*elsewhere){
		"away":            func(pc *elsewhere) { pc.leave(bench.AwayLimit + time.Minute) },
		"its folder gone": func(pc *elsewhere) { pc.mu.Lock(); clear(pc.mine); pc.mu.Unlock() },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			turns := make(chan bool, 4)
			p, pc := sharedParts(t, 1, func(_ context.Context, w at) (*workerReport, error) {
				turns <- w.there
				gittest.Write(t, w.folder, "Finished/game.txt", "the game")
				return nil, nil
			}, "p-game")
			pc.beforeFiles = func() { lose(pc) }
			runEngine(t, p.engine)
			s := delivered(t, p)
			if first, second := next(t, turns), next(t, turns); !first || second != (name != "away") || len(turns) != 0 {
				t.Fatalf("there %v, then %v, and %d more", first, second, len(turns))
			}
			if files := s.Completed["p-game"].Files; len(files) != 1 || filepath.Base(files[0]) != "game.txt" {
				t.Fatalf("the customer got %v", files)
			}
		})
	}
}

// What one part turns out to lack elsewhere says nothing about the project, and
// the main computer asks with its card. When three in a row can't go on there,
// the project isn't for that computer.
func TestAPartThatLacksSomethingThereGoesToTheMainComputer(t *testing.T) {
	t.Parallel()
	for name, c := range map[string]struct {
		access string
		parts  []string
		ready  bool
	}{
		"a card":                {"home_folder", []string{"p-game"}, true},
		"a program":             {"program", []string{"p-game"}, true},
		"three":                 {"program", []string{"p-game", "p-sound after p-game", "p-end after p-sound"}, false},
		"one between them went": {"program", []string{"p-game", "p-sound after p-game", "p-fine after p-sound", "p-end after p-fine"}, true},
	} {
		access := c.access
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p, _ := sharedParts(t, 1, func(_ context.Context, w at) (*workerReport, error) {
				if w.there && w.id != "p-fine" {
					return &workerReport{Status: "blocked", Summary: "No engine", Blocker: blocker{Access: access, What: "a game engine"}}, nil
				}
				return nil, nil
			}, c.parts...)
			ctx := runEngine(t, p.engine)
			if access == "home_folder" {
				waitFor(t, "the card", func() bool {
					wait := loadState(t, p.engine, p.state.ChannelID).Wait
					return wait.asks() && wait.CardID != "" && wait.Payload.Question == "This project needs a game engine. Allow it?"
				})
				if _, err := p.db.UpdateProjectSettings(ctx, p.state.ProjectID, nil, nil, new(store.AccessHigh), nil); err != nil {
					t.Fatal(err)
				}
			}
			delivered(t, p)
			if found, err := p.db.ProjectReadiness(ctx, p.state.ProjectID); err != nil || found["pc"].Ready != c.ready || !c.ready && found["pc"].Missing != "The work there needs a game engine." {
				t.Fatalf("the project's settings say %+v, %v", found, err)
			}
		})
	}
}

// An agent there tries the project once. The main computer works until the
// answer is there.
func TestAProjectIsTriedOnAnotherComputer(t *testing.T) {
	t.Parallel()
	for _, answer := range []string{"", "PHP isn't there."} {
		t.Run(answer, func(t *testing.T) {
			t.Parallel()
			asked, tell, first := make(chan string, 4), make(chan struct{}), make(chan struct{})
			where := make(chan bool, 4)
			p, pc := sharedParts(t, 1, func(ctx context.Context, w at) (*workerReport, error) {
				where <- w.there
				if w.id == "p-one" {
					select {
					case <-first:
					case <-ctx.Done():
					}
				}
				return nil, nil
			}, "p-one", "p-two after p-one")
			p.engine.cfg.Programs = installsAll{&fakePrograms{allowed: []string{"godot", "nosuch"}}}
			p.state.Plan.Parts[0].AccessNeeds = []accessRequest{{Access: "program", Program: "godot", What: "An engine"}, {Access: "program", Program: "nosuch", What: "A tool"}}
			if err := p.engine.save(t.Context(), p.state); err != nil {
				t.Fatal(err)
			}
			pc.try = func(folder string) readyReport {
				if has := pc.programs.has(); !slices.Equal(has, []string{"godot", "nosuch"}) {
					t.Errorf("it is tried with %q", has)
				}
				asked <- folder
				<-tell
				if answer == "" {
					return readyReport{Ready: true}
				}
				return readyReport{Missing: &answer}
			}
			if err := p.db.AskAllAgain(t.Context(), "pc"); err != nil {
				t.Fatal(err)
			}
			ctx := runEngine(t, p.engine)
			if there := next(t, where); there {
				t.Fatal("the first part didn't stay on the main computer")
			}
			if folder := next(t, asked); !strings.HasPrefix(folder, filepath.Dir(pc.there.Folder)) {
				t.Fatalf("the project was tried in %s", folder)
			}
			close(tell)
			waitFor(t, "the answer", func() bool {
				found, err := p.db.ProjectReadiness(ctx, p.state.ProjectID)
				one, there := found["pc"]
				return err == nil && there && one.Ready == (answer == "") && one.Missing == answer
			})
			close(first)
			if there := next(t, where); there != (answer == "") {
				t.Fatalf("the second part was there: %v", there)
			}
			delivered(t, p)
			if len(asked) != 0 {
				t.Fatal("it was tried again")
			}
		})
	}
}

// A project's MCP servers are there for agents anywhere, so a part that needs one
// can go to any computer where it starts. A card asks for one that is off.
func TestAProjectsServersCountOnEveryComputer(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, pc := sharedParts(t, 1, nil, "p-docs")
	pc.change(func(c *bench.Computer) { c.Servers = []string{"Design"} }) // the agents there get the project's
	servers, err := p.db.SaveMCPServers(ctx, "", map[string]store.MCPEdit{
		"docs": {URL: "https://docs.example.test/mcp"}, "design": {URL: "https://design.example.test/mcp"}, "plans": {URL: "https://plans.example.test/mcp"}, "editor": {Command: "editor"}, "modeler": {Command: "/only/here"}})
	if err != nil {
		t.Fatal(err)
	}
	known, err := p.db.MCPPermissionServers(ctx, p.state.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	modeler := known[slices.IndexFunc(known, func(server store.MCPPermissionServer) bool { return server.Name == "modeler" })]
	pc.change(func(c *bench.Computer) { c.Broken = []string{modeler.Revision} })
	roles := map[string]store.MCPRoles{}
	for _, server := range servers {
		role := store.MCPRoles{Lead: store.MCPAll, Worker: store.MCPAsk}
		if server.Name == "plans" {
			role.Worker = store.MCPOff
		}
		roles[server.ID] = role
	}
	if _, err := p.db.UpdateProjectSettings(ctx, p.state.ProjectID, nil, roles, nil, nil); err != nil {
		t.Fatal(err)
	}
	for server, there := range map[string]bool{"docs": true, "design": true, "Design": false, "plans": true, "editor": true, "modeler": false} {
		c, err := p.engine.chooseFor(ctx, p.state.ProjectID, bench.Demand{Servers: []string{server}, Not: map[string]string{store.MainComputer: "no server"}}, nil, false)
		if err != nil || (c.ID == "pc") != there {
			t.Errorf("a part that needs %s went to %q: %v %q", server, c.ID, err, c.Why)
		}
	}
	settings, err := p.db.Settings(ctx)
	views, viewsErr := p.engine.computerViews(ctx, p.state, settings)
	if err := errors.Join(err, viewsErr); err != nil || len(views) != 2 || !slices.Equal(views[1].Connections, []string{"design", "docs", "editor", "plans"}) {
		t.Errorf("the Lead reads %+v %v", views, err)
	}
	// Only what is set up there says something about that computer.
	if own := p.engine.computers()[1].Servers; !slices.Equal(own, []string{"Design"}) {
		t.Errorf("the other computer has %q", own)
	}
	// The Scout hears of a part that can go there now.
	p.state.Plan.Parts[0].Needs = []connectorNeed{{Server: "docs", Role: "worker"}}
	if err := p.db.AskAllAgain(ctx, "pc"); err != nil {
		t.Fatal(err)
	}
	if trials := p.engine.newTrials(ctx, p.state, nil, func(time.Time) {}); len(trials) != 1 || !strings.Contains(trials[0].about, "What is being built now:") || !slices.Equal(trials[0].on.Servers, []string{"Design"}) {
		t.Errorf("%+v", trials)
	}
}

// An agent names a server that isn't there yet, and the yes on its card adds it
// for all of the project's parts. The part can be on any computer meanwhile.
func TestTheYesAddsAServerThatAnAgentNamed(t *testing.T) {
	t.Parallel()
	p, _ := sharedParts(t, 1, nil, "p-look", "p-more")
	named := connectorNeed{Server: "browser", Role: "worker", NewServer: store.NewServer{Command: "npm:@example/browser@1.2.3 --headless", Key: "BROWSER_KEY https://example.com/keys"}, What: "a browser for the agents"}
	for i := range p.state.Plan.Parts {
		p.state.Plan.Parts[i].Needs = []connectorNeed{named}
	}
	if err := p.engine.validatePrograms(t.Context(), &p.state.Plan); err != nil {
		t.Fatal(err)
	}
	p.state.Plan.Parts[1].Needs = []connectorNeed{{Server: named.Server, Role: named.Role, NewServer: store.NewServer{Command: named.Command}, What: named.What}}
	if err := p.engine.validatePrograms(t.Context(), &p.state.Plan); err == nil {
		t.Error("only one of two parts says that the server needs a key")
	}
	p.state.Plan.Parts[1].Needs = []connectorNeed{named}
	for _, wrong := range []string{"npx -y @example/browser@1.2.3", "npm:@example/browser", "npm:--call=sh@1.2.3", "npm:@example/browser@latest", "npm:@example/browser@1.2.x", "npm:@example/browser@1.2.3_beta", "npm:@example/browser@1", "github:example/browser", "github:example/browser@latest", "github:example/browser@v1", "github:github.com/example/browser@v1.2.0", "gitlab:example/browser", "gitlab:git.example.com:example/browser@v1.2.0", "bitbucket:example/browser@v1.2.0"} {
		if err := p.engine.cfg.Addable(t.Context(), "browser", store.NewServer{Command: wrong}); err == nil {
			t.Errorf("the app would add %q", wrong)
		}
	}
	for _, right := range []string{"github:example/browser@v1.2.0 --headless", "gitlab:example/tools/browser@v1.2.0", "forgejo:git.example.com:8443/example/browser@1.2.0"} {
		if err := p.engine.cfg.Addable(t.Context(), "browser", store.NewServer{Command: right}); err != nil {
			t.Error(err)
		}
	}
	for _, wrong := range []string{"BROWSER_KEY", "https://example.com/keys", "BROWSER_KEY=secret https://example.com/keys", "BROWSER_KEY http://example.com/keys"} {
		if err := p.engine.cfg.Addable(t.Context(), "browser", store.NewServer{Command: named.Command, Key: wrong}); err == nil {
			t.Errorf("the app would ask for the key %q", wrong)
		}
	}
	part := p.state.Plan.Parts[0]
	if d := p.state.demand(part); len(d.Servers) != 0 {
		t.Errorf("before the yes it needs a computer with %q", d.Servers)
	}
	if asked, err := p.engine.pauseForPermission(t.Context(), p.state, p.engine.partAccess(t.Context(), p.state, part, "pc"), part.ID); err != nil || !asked {
		t.Fatalf("%t %v", asked, err)
	}
	card, err := p.db.Message(t.Context(), p.state.Wait.CardID)
	if err != nil || card.Text != "This project needs a browser for the agents. Allow the app to add the MCP server browser?" || !strings.Contains(card.Card.Assumption, "`npm:@example/browser@1.2.3 --headless`") || card.Card.Permission.Key != named.Key {
		t.Fatalf("%q %q %v", card.Text, card.Card.Assumption, err)
	}
	if known, err := p.db.MCPServers(t.Context()); err != nil || len(known) != 0 {
		t.Fatalf("it is there without a yes: %+v %v", known, err)
	}
	if _, err := p.db.QueueAnswer(t.Context(), card.ID, "yes", " ", "allow_permission"); err == nil {
		t.Error("the yes counts without the key")
	}
	answer, err := p.db.QueueAnswer(t.Context(), card.ID, "yes", " synthetic-key\n", "allow_permission")
	if err == nil {
		err = p.engine.answerCard(t.Context(), p.state, answer)
	}
	if err != nil {
		t.Fatal(err)
	}
	if answer.Text != "Allow" {
		t.Errorf("the chat has %q", answer.Text)
	}
	known, err := p.db.MCPServers(t.Context())
	servers, serversErr := p.db.MCPPermissionServers(t.Context(), p.state.ProjectID)
	if err := errors.Join(err, serversErr); err != nil || len(known) != 1 || known[0].Name != "browser" || known[0].Command != "npm:@example/browser@1.2.3" ||
		!slices.Equal(known[0].Args, []string{"--headless"}) || servers[0].Roles != (store.MCPRoles{Worker: store.MCPAsk}) {
		t.Fatalf("%+v %+v %v", known, servers, err)
	}
	for _, part := range p.state.Plan.Parts {
		if err := p.engine.partAccess(t.Context(), p.state, part, "pc"); err != nil || !slices.Equal(p.state.demand(part).Servers, []string{"browser"}) {
			t.Errorf("%s: %v, it needs %q", part.ID, err, p.state.demand(part).Servers)
		}
	}
	p.state.Plan.Parts[1].Needs = []connectorNeed{{Server: "browser", Role: "worker"}} // as the Lead names it from now on
	if err := p.engine.validatePrograms(t.Context(), &p.state.Plan); err != nil {
		t.Error(err)
	}
	if server, err := p.db.ResolveMCPRuntime(t.Context(), p.state.ProjectID, "worker", servers[0].ID, servers[0].Revision); err != nil || server.Env["BROWSER_KEY"] != "synthetic-key" {
		t.Errorf("it starts with %q, %v", server.Env, err)
	}
	if err := p.engine.cfg.Addable(t.Context(), "Browser", store.NewServer{Command: named.Command}); err == nil {
		t.Error("a second one of that name could be added")
	}
}

// Parts that need a server which another computer doesn't have go elsewhere, one
// after the other. That computer stays good for the rest of the project, also
// when it is the only one that the operator chose.
func TestAServerThatIsntThereDoesntCountAgainstTheComputer(t *testing.T) {
	t.Parallel()
	p, _ := sharedParts(t, 1, nil, "p-one", "p-two", "p-three", "p-four")
	servers, err := p.db.SaveMCPServers(t.Context(), "", map[string]store.MCPEdit{"modeler": {Command: "/only/here"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.db.UpdateProjectSettings(t.Context(), p.state.ProjectID, nil, map[string]store.MCPRoles{servers[0].ID: {Worker: store.MCPAll}}, nil, nil); err != nil {
		t.Fatal(err)
	}
	stopped := func(part partSpec) *startedPart {
		return &startedPart{on: "pc", result: partResult{part: part, err: &accessNeed{access: "mcp", what: "the connection to modeler", server: "modeler", role: "worker"}}}
	}
	still := func(when string) {
		t.Helper()
		if found, err := p.db.ProjectReadiness(t.Context(), p.state.ProjectID); err != nil || !found["pc"].Ready {
			t.Errorf("%s the computer isn't good for the project any more: %+v %v", when, found["pc"], err)
		}
	}
	for _, part := range p.state.Plan.Parts {
		if again, err := p.engine.notThere(t.Context(), p.state, stopped(part)); err != nil || !again {
			t.Fatalf("%s: %t %v", part.ID, again, err)
		}
		if c, err := p.engine.partComputer(t.Context(), p.state, part, false); err != nil || c.ID != store.MainComputer {
			t.Errorf("%s goes on on %q: %v", part.ID, c.ID, err)
		}
	}
	still("after four such parts")
	item := stopped(p.state.Plan.Parts[0]) // the first part in a row that lacks something of the computer's own
	item.result.err = &accessNeed{access: "outside_sandbox", what: "a game engine"}
	if _, err := p.engine.notThere(t.Context(), p.state, item); err != nil {
		t.Fatal(err)
	}
	still("after a first other need")
	if _, err := p.db.UpdateSettingsWithCatalog(t.Context(), store.SettingsPatch{ProjectComputers: map[string]string{p.state.ProjectID: "pc"}}, nil); err != nil {
		t.Fatal(err)
	}
	item = stopped(p.state.Plan.Parts[1])
	if again, err := p.engine.notThere(t.Context(), p.state, item); err != nil || again || !errors.Is(item.result.err, errBlocked) {
		t.Errorf("the Lead doesn't hear of it: %t %v %v", again, err, item.result.err)
	}
	still("as the chosen one")
}

// A part whose server doesn't start on the main computer goes to one where it may.
// When there is none, the Lead hears why.
func TestAServerThatDoesntStartOnTheMainComputer(t *testing.T) {
	t.Parallel()
	p, pc := sharedParts(t, 1, nil, "p-model")
	servers, err := p.db.SaveMCPServers(t.Context(), "", map[string]store.MCPEdit{"modeler": {Command: "/only/there"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.db.UpdateProjectSettings(t.Context(), p.state.ProjectID, nil, map[string]store.MCPRoles{servers[0].ID: {Worker: store.MCPAll}}, nil, nil); err != nil {
		t.Fatal(err)
	}
	p.state.Plan.Parts[0].Needs = []connectorNeed{{Server: "modeler", Role: "worker"}}
	part := p.state.Plan.Parts[0]
	stopped := func() (bool, error) {
		item := startedPart{result: partResult{part: part, err: &mcpproxy.StartError{Server: "modeler", Err: errors.New("no such file")}}}
		return p.engine.notThere(t.Context(), p.state, &item)
	}
	if again, err := stopped(); err != nil || !again {
		t.Fatalf("%t %v", again, err)
	}
	if c, err := p.engine.partComputer(t.Context(), p.state, part, false); err != nil || c.ID != "pc" {
		t.Errorf("it goes on on %q: %v", c.ID, err)
	}
	known, err := p.db.MCPPermissionServers(t.Context(), p.state.ProjectID)
	if err != nil {
		t.Fatal(err)
	}
	pc.change(func(c *bench.Computer) { c.Broken = []string{known[0].Revision} })
	if again, err := stopped(); err != nil || again {
		t.Errorf("it starts again without an end: %t %v", again, err)
	}
}

// A part that only the other computer can do doesn't begin on the main one
// while an agent still finds out whether the project can be worked on there.
func TestAPartWaitsForTheTrialOfTheOnlyComputerThatCanDoIt(t *testing.T) {
	t.Parallel()
	where, tell := make(chan bool, 4), make(chan struct{})
	p, pc := sharedParts(t, 1, func(_ context.Context, w at) (*workerReport, error) {
		where <- w.there
		return nil, nil
	}, "p-docs")
	p.state.Plan.Parts[0].Needs = []connectorNeed{{Server: "docs", Role: "worker"}}
	pc.change(func(c *bench.Computer) { c.Servers = []string{"docs"} })
	pc.try = func(string) readyReport {
		select {
		case <-tell:
		case <-t.Context().Done():
		}
		return readyReport{Ready: true}
	}
	if err := errors.Join(p.engine.save(t.Context(), p.state), p.db.AskAllAgain(t.Context(), "pc")); err != nil {
		t.Fatal(err)
	}
	runEngine(t, p.engine)
	waitFor(t, "At work to say what it waits for", func() bool {
		part, _ := workerOf(t, p, "p-docs")
		return part.Note == "Waits for Studio PC, where an agent finds out if it can work on this project"
	})
	close(tell)
	if there := next(t, where); !there {
		t.Fatal("it began on the main computer")
	}
	delivered(t, p)
}

// When a trial fails by itself no part waits for the answer, but there is
// another one later.
func TestATrialThatFailsIsMadeAgain(t *testing.T) {
	t.Parallel()
	p, pc := sharedParts(t, 1, nil, "p-one")
	if err := p.db.AskAllAgain(t.Context(), "pc"); err != nil {
		t.Fatal(err)
	}
	answer := func() store.Readiness {
		found, err := p.db.ProjectReadiness(t.Context(), p.state.ProjectID)
		if err != nil {
			t.Fatal(err)
		}
		return found["pc"]
	}
	var again time.Time
	due := func() []trial {
		return p.engine.newTrials(t.Context(), p.state, nil, func(at time.Time) { again = at })
	}
	signedIn := func(there ...string) { pc.change(func(c *bench.Computer) { c.Providers = there }) }
	signedIn()
	if early := due(); len(early) != 0 {
		t.Errorf("nobody is signed in there, and it is tried: %+v", early)
	}
	signedIn("codex")
	trials := due()
	if len(trials) != 1 {
		t.Fatalf("%+v", trials)
	}
	trials[0].members = []memberState{{Repository: workspace.Project{Folder: t.TempDir()}}}
	if err := p.engine.tryThere(t.Context(), trials[0]); err != nil || answer().Ready || answer().Missing != untriedThere {
		t.Fatalf("%+v %v", answer(), err)
	}
	if later := due(); len(later) != 0 || time.Until(again) > untriedAgain || time.Until(again) < untriedAgain-time.Minute {
		t.Errorf("%+v, again at %v", later, again)
	}
	if err := p.db.SaveReadiness(t.Context(), p.state.ProjectID, "pc", store.Readiness{Missing: untriedThere, At: time.Now().Add(-untriedAgain)}); err != nil {
		t.Fatal(err)
	}
	if trials = due(); len(trials) != 1 {
		t.Fatalf("%+v", trials)
	}
	pc.try = func(string) readyReport { return readyReport{Ready: true} }
	if err := p.engine.tryThere(t.Context(), trials[0]); err != nil || !answer().Ready {
		t.Errorf("%+v %v", answer(), err)
	}
}

// A task that can't go to a computer says nothing about the project there.
func TestATrialIsAboutWorkThatCanGoThere(t *testing.T) {
	t.Parallel()
	p := pausableParts(t, 1, nil, "p-any", "p-docs", "p-files", "p-program")
	withPC(t, p.engine, p.state)
	if err := p.db.AskAllAgain(t.Context(), "pc"); err != nil {
		t.Fatal(err)
	}
	parts := p.state.Plan.Parts
	for i := range parts {
		parts[i].Title = "Make " + parts[i].ID
	}
	parts[1].Needs = []connectorNeed{{Server: "docs", Role: "worker"}}
	parts[2].AccessNeeds = []accessRequest{{Access: "home_folder"}}
	parts[3].AccessNeeds = []accessRequest{{Access: "program", Program: "blender"}}
	programs := &fakePrograms{}
	p.engine.cfg.Programs = programs
	about := func() string {
		t.Helper()
		trials := p.engine.newTrials(t.Context(), p.state, nil, nil)
		if len(trials) != 1 {
			t.Fatalf("%d trials", len(trials))
		}
		if !slices.Equal(trials[0].programs, programs.allowed) {
			t.Errorf("the app installs %q first", trials[0].programs)
		}
		return trials[0].about
	}
	if text := about(); !strings.Contains(text, "Make p-any") || strings.Contains(text, "p-docs") || strings.Contains(text, "p-files") || strings.Contains(text, "p-program") {
		t.Errorf("it is asked about %s", text)
	}
	programs.Allow("blender")
	if text := about(); !strings.Contains(text, "p-program") || !strings.Contains(text, "It needs blender.") {
		t.Errorf("it isn't asked about work whose program the app installs: %s", text)
	}
	programs.allowed, p.state.Plan.Parts = nil, parts[1:]
	if text := about(); strings.Contains(text, "being built now") {
		t.Errorf("nothing of it can go there, and it is asked about %s", text)
	}
}

// A small model often says at once that something isn't there, or that it can't
// work, without a look. Nobody can know that.
func TestAnAnswerWithoutALookIsRefusedOnce(t *testing.T) {
	t.Parallel()
	missing := "The project isn't there."
	blocked := func(why string) workerReport {
		return workerReport{Status: "blocked", Summary: why}
	}
	for _, c := range []struct {
		role          string
		first, second any
	}{
		{"ready", readyReport{Missing: &missing}, readyReport{Ready: true}},
		{"worker", blocked("The tools aren't there."), blocked("The key isn't there.")},
	} {
		t.Run(c.role, func(t *testing.T) {
			t.Parallel()
			p := pausableParts(t, 1, nil, "p-one")
			answers := 0
			p.engine.cfg.Runner = &testRouter{Providers: map[string]runner.Runner{"codex": scriptedRunner(func(ctx context.Context, opts runner.SessionOptions) (runner.Channel, error) {
				if opts.Role == "lead" {
					return p.fake.Open(ctx, opts)
				}
				return scriptedChannel(func(context.Context, runner.TurnOptions) (*runner.Turn, error) {
					if answers++; answers == 1 {
						return jsonTurn(c.first)
					}
					return triedTurn(c.second)
				}), nil
			})}}
			withPC(t, p.engine, p.state)
			if c.role == "ready" {
				if err := p.db.AskAllAgain(t.Context(), "pc"); err != nil {
					t.Fatal(err)
				}
				if err := p.engine.tryThere(t.Context(), p.engine.newTrials(t.Context(), p.state, nil, nil)[0]); err != nil {
					t.Fatal(err)
				}
				if found, err := p.db.ProjectReadiness(t.Context(), p.state.ProjectID); err != nil || !found["pc"].Ready {
					t.Errorf("%+v %v", found, err)
				}
			} else if err := p.engine.execute(t.Context(), p.state); err != nil {
				t.Fatal(err)
			}
			if answers != 2 {
				t.Errorf("%d answers", answers)
			}
		})
	}
}

// A program that the app installs once a worker there needs it is no reason
// against a computer. One that it can't install is.
func TestWhatTheAppInstallsIsNotMissing(t *testing.T) {
	t.Parallel()
	missing := "The tools aren't there."
	for name, c := range map[string]struct {
		programs []string
		answers  int
		found    store.Readiness
	}{
		"all of it can be installed": {[]string{"godot", "node@22"}, 1, store.Readiness{Ready: true}},
		"one can't be":               {[]string{"godot", "nosuch"}, 2, store.Readiness{Missing: missing}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p, pc := sharedParts(t, 1, nil, "p-one")
			p.engine.cfg.Programs = &fakePrograms{}
			answers := 0
			pc.try = func(string) readyReport {
				if answers++; answers > 1 {
					return readyReport{Missing: &missing}
				}
				return readyReport{Programs: c.programs}
			}
			if err := p.db.AskAllAgain(t.Context(), "pc"); err != nil {
				t.Fatal(err)
			}
			if err := p.engine.tryThere(t.Context(), p.engine.newTrials(t.Context(), p.state, nil, nil)[0]); err != nil {
				t.Fatal(err)
			}
			all, err := p.db.ProjectReadiness(t.Context(), p.state.ProjectID)
			if found := all["pc"]; err != nil || found.Ready != c.found.Ready || found.Missing != c.found.Missing || answers != c.answers {
				t.Fatalf("after %d answers it is %+v, %v", answers, found, err)
			}
		})
	}
}

// Some programs aren't made for every computer. That is no reason against one
// while there is other work: the Scout goes by the rest, and what needs the
// program goes elsewhere at once.
func TestWhatCantBeInstalledThereIsDoneElsewhere(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	p, pc := sharedParts(t, 1, nil, "p-one", "p-two", "p-three")
	p.engine.cfg.Programs = installsAll{&fakePrograms{allowed: []string{"godot", "nosuch"}}}
	parts := p.state.Plan.Parts
	parts[0], parts[1] = needing(parts[0], "nosuch", "A tool"), needing(parts[1], "godot", "An engine")
	missing := "The tool isn't there."
	answers := []readyReport{{Missing: &missing, Programs: []string{"nosuch"}}, {Ready: true}}
	pc.try = func(string) readyReport {
		answer := answers[0]
		answers = answers[1:]
		return answer
	}
	goesTo := func(want ...string) {
		t.Helper()
		for i, part := range parts {
			if c, err := p.engine.partComputer(ctx, p.state, part, false); err != nil || c.ID != want[i] {
				t.Errorf("%s goes to %q, %v", part.ID, c.ID, err)
			}
		}
	}
	goesTo("pc", "pc", "pc")
	handled(t, p.db.AskAllAgain(ctx, "pc"))
	handled(t, p.engine.tryThere(ctx, p.engine.newTrials(ctx, p.state, nil, nil)[0]))
	all, err := p.db.ProjectReadiness(ctx, p.state.ProjectID)
	if found := all["pc"]; err != nil || !found.Ready || len(answers) != 0 {
		t.Fatalf("it is %+v with %d answers left, %v", found, len(answers), err)
	}
	if text := pc.asked[0]; !strings.Contains(text, "couldn't install these on this computer: nosuch.") || !strings.Contains(text, "go by the rest: godot") {
		t.Errorf("the Scout is asked %s", text)
	}
	goesTo(store.MainComputer, "pc", "pc")
	// The next trial finds out whether that is still so.
	handled(t, p.db.AskAllAgain(ctx, "pc"))
	if again := p.engine.newTrials(ctx, p.state, nil, nil); len(again) != 1 || !slices.Contains(again[0].programs, "nosuch") {
		t.Errorf("%+v", again)
	}
}

// The first import of a large project takes long. So the first part begins with
// what the trial built, and each one with what the part before left.
func TestWorkElsewhereBeginsWithWhatTheTrialBuilt(t *testing.T) {
	t.Parallel()
	missing := "Node.js isn't there."
	for name, answer := range map[string]readyReport{"ready": {Ready: true}, "ready once the app installs the rest": {Missing: &missing, Programs: []string{"node@22"}}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			cache := func(folder string) string { return filepath.Join(folder, "cache", "built") }
			began, atWork, tried := make(chan string, 4), make(chan struct{}), make(chan struct{})
			p, pc := sharedParts(t, 1, func(ctx context.Context, w at) (*workerReport, error) {
				if !w.there {
					close(atWork)
					select {
					case <-tried:
					case <-ctx.Done():
					}
					return nil, nil
				}
				body, _ := os.ReadFile(cache(w.folder))
				began <- string(body)
				return nil, os.WriteFile(cache(w.folder), []byte(w.id), 0o600)
			}, "p-one", "p-two after p-one", "p-three after p-two")
			pc.try = func(folder string) readyReport {
				<-atWork
				gittest.Write(t, folder, "cache/.gitignore", "*\n")
				gittest.Write(t, folder, "cache/built", "the trial")
				return answer
			}
			p.engine.cfg.Programs = &fakePrograms{}
			if err := p.db.AskAllAgain(t.Context(), "pc"); err != nil {
				t.Fatal(err)
			}
			ctx := runEngine(t, p.engine)
			waitFor(t, "the answer", func() bool {
				found, err := p.db.ProjectReadiness(ctx, p.state.ProjectID)
				return err == nil && found["pc"].Ready
			})
			close(tried)
			delivered(t, p)
			if two, three := next(t, began), next(t, began); two != "the trial" || three != "p-two" {
				t.Fatalf("they began with %q and %q", two, three)
			}
		})
	}
}

// With the operator's choice nothing is asked, and the work waits for that
// computer or, after a while, is done on the main one.
func TestAProjectThatRunsOnOneComputer(t *testing.T) {
	t.Parallel()
	where, first := make(chan bool, 4), make(chan struct{})
	p, pc := sharedParts(t, 1, func(ctx context.Context, w at) (*workerReport, error) {
		where <- w.there
		if w.id == "p-one" {
			select {
			case <-first:
			case <-ctx.Done():
			}
		}
		return nil, nil
	}, "p-one", "p-two after p-one")
	pc.found(false, "PHP isn't there.")
	if _, err := p.db.UpdateSettingsWithCatalog(t.Context(), store.SettingsPatch{ProjectComputers: map[string]string{p.state.ProjectID: "pc"}}, nil); err != nil {
		t.Fatal(err)
	}
	ctx := runEngine(t, p.engine)
	if !next(t, where) {
		t.Fatal("it didn't go to the chosen computer")
	}
	close(first)
	if !next(t, where) {
		t.Fatal("the next part didn't either")
	}
	delivered(t, p)
	pc.leave(0)
	if c, err := p.engine.partComputer(ctx, p.state, p.state.Plan.Parts[0], false); err != nil || c.Awaited.ID != "pc" {
		t.Fatalf("nothing waits for it: %+v, %v", c, err)
	}
}

// The merged check runs on the main computer, in a folder of its own, also
// when the part was built elsewhere. A part for another system has none.
func TestTheMergedCheckRunsOnTheMainComputer(t *testing.T) {
	t.Parallel()
	for _, system := range []string{"", "plan9"} {
		t.Run(system, func(t *testing.T) {
			t.Parallel()
			var p anyRemoteProject
			var pc *elsewhere
			p, pc = sharedParts(t, 1, func(_ context.Context, w at) (*workerReport, error) {
				if !w.there {
					return nil, errors.New("it runs on the main computer")
				}
				operatorCommit(t, p.folder, "meanwhile.txt")
				return nil, nil
			}, "p-one")
			pc.change(func(c *bench.Computer) {
				if system != "" {
					c.System = system
				}
			})
			p.state.Plan.Parts[0].System = system
			ran := make(chan string, 4)
			p.engine.cfg.Checks = seenChecks{shellChecks{}, ran}
			if err := p.engine.save(t.Context(), p.state); err != nil {
				t.Fatal(err)
			}
			ctx := runEngine(t, p.engine)
			delivered(t, p)
			messages, err := p.db.FilterMessages(ctx, p.state.ChannelID, "", false, 0, 50)
			card := slices.IndexFunc(messages, func(m store.Message) bool { return m.Card != nil && m.Card.DeliveryCard != nil })
			if err != nil || card < 0 || messages[card].Card.DeliveryCard.MergedCheckSkipped != (system != "") {
				t.Fatalf("the delivery says %+v, %v", messages, err)
			}
			if (len(ran) == 0) != (system != "") {
				t.Fatalf("%d checks ran here", len(ran))
			}
			if system == "" {
				if folder := <-ran; strings.HasPrefix(folder, filepath.Dir(pc.there.Folder)) || folder == p.folder {
					t.Fatalf("it ran in %s", folder)
				}
			}
		})
	}
}

// seenChecks notes where the checks of the main computer run.
type seenChecks struct {
	shellChecks
	folders chan string
}

func (c seenChecks) Run(ctx context.Context, request checks.Request) (checks.Result, error) {
	c.folders <- request.Worktree
	return c.shellChecks.Run(ctx, request)
}

func press(t *testing.T, e *Engine, projectID, action string) {
	t.Helper()
	if _, err := e.cfg.Store.QueueControl(t.Context(), projectID, action, action); err != nil {
		t.Fatal(err)
	}
	e.Wake()
}

// Stop ends the agent there too. Resume, and the next start of the app, go on
// in the same folder.
func TestAPartElsewhereGoesOnAfterAStopAndARestart(t *testing.T) {
	t.Parallel()
	began := make(chan string, 4)
	turns := 0
	p, pc := sharedParts(t, 1, func(ctx context.Context, w at) (*workerReport, error) {
		turns++
		if !w.there || strings.Contains(w.input, "worked on before") != (turns > 1) {
			return nil, errors.New("it didn't go on where it was")
		}
		began <- w.folder
		if turns < 3 {
			<-ctx.Done()
			return nil, ctx.Err()
		}
		return nil, nil
	}, "p-long")
	ctx, quit := context.WithCancel(t.Context())
	stopped := make(chan error, 1)
	go func() { stopped <- p.engine.Run(ctx) }()
	folder := next(t, began)
	press(t, p.engine, p.state.ProjectID, "stop")
	waitFor(t, "the stop", func() bool { return loadState(t, p.engine, p.state.ChannelID).Control == "stop" })
	press(t, p.engine, p.state.ProjectID, "resume")
	if again := next(t, began); again != folder {
		t.Fatalf("after Stop it went on in %s, not %s", again, folder)
	}
	quit()
	<-stopped
	p.engine = New(p.engine.cfg)
	pc.e = p.engine
	t.Cleanup(p.engine.closeLeads)
	runEngine(t, p.engine)
	if again := next(t, began); again != folder {
		t.Fatalf("after a restart it went on in %s, not %s", again, folder)
	}
	delivered(t, p)
}

// What the plan has no use for any more, or a removed project, leaves nothing
// there. A computer that is away removes it later by itself.
func TestFoldersElsewhereGoWithThePartAndTheProject(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"plan", "plan after a stop", "remove", "remove while it is away"} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			began := make(chan struct{}, 2)
			p, pc := sharedParts(t, 1, func(ctx context.Context, w at) (*workerReport, error) {
				if w.id == "p-new" {
					return nil, nil
				}
				began <- struct{}{}
				<-ctx.Done()
				return nil, ctx.Err()
			}, "p-old")
			runEngine(t, p.engine)
			next(t, began)
			want := 1
			if strings.HasPrefix(how, "plan") {
				if how != "plan" { // nobody is at work then
					press(t, p.engine, p.state.ProjectID, "stop")
					waitFor(t, "the stop", func() bool { return loadState(t, p.engine, p.state.ChannelID).Control == "stop" })
				}
				p.engine.hand(p.state.ChannelID, func(ctx context.Context, s *projectState) error {
					next := s.Plan
					part := next.Parts[0]
					part.ID, part.Check.Command = "p-new", "test -s p-new.txt"
					next.Revision, next.Parts, next.Changes = 2, []partSpec{part}, planChanges{Cancel: []string{"p-old"}}
					applyRevision(s, next)
					return p.engine.projectPlan(ctx, s)
				})
				if how == "plan" {
					waitFor(t, "the new part", func() bool { return loadState(t, p.engine, p.state.ChannelID).Completed["p-new"].ID != "" })
					want = 2
				}
			} else {
				if how != "remove" {
					pc.leave(0)
					want = 0
				}
				if err := p.engine.RemoveProject(t.Context(), p.state.ProjectID); err != nil {
					t.Fatal(err)
				}
				waitFor(t, "the removal", func() bool { return !projectKept(t, p.db, p.state.ProjectID) })
			}
			waitFor(t, "the folders there to go", func() bool { _, dropped := pc.folders(); return dropped == want })
			if _, err := os.Stat(filepath.Join(p.folder, "p-old.txt")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("the customer got a part nobody wanted: %v", err)
			}
		})
	}
}

// The Tester goes where there is room. When that computer gets out of reach,
// another one starts over, and what was noted there is forgotten.
func TestTheTesterWorksOnAnotherComputer(t *testing.T) {
	t.Parallel()
	where := make(chan string, 2)
	left := make(chan struct{})
	first := true
	e, s := importedProject(t, func(ctx context.Context, opts runner.SessionOptions) (testerReport, error) {
		where <- opts.CWD
		if first {
			first = false
			if err := noteFinding(ctx, opts, "Only seen there."); err != nil {
				return testerReport{}, err
			}
			close(left)
			<-ctx.Done()
			return testerReport{}, ctx.Err()
		}
		return testerReport{Summary: "I tried the shop."}, noteFinding(ctx, opts, "The menu can't be opened on a phone.")
	}, shopCard)
	pc := withPC(t, e, s)
	runEngine(t, e)
	if folder := next(t, where); !strings.HasPrefix(folder, filepath.Dir(pc.there.Folder)) {
		t.Fatalf("the Tester works in %s", folder)
	}
	<-left
	if tester, err := e.cfg.Store.Member(t.Context(), s.ProjectID, testerID(s.ProjectID)); err != nil || tester.Computer != "Studio PC" {
		t.Fatalf("At work doesn't say where it is: %+v, %v", tester, err)
	}
	pc.leave(0)
	if folder := next(t, where); strings.HasPrefix(folder, filepath.Dir(pc.there.Folder)) {
		t.Fatal("the Tester stayed on a computer that is away")
	}
	waitFor(t, "its message", func() bool { return len(testerMessages(t, e, s)) == 1 })
	if said := testerMessages(t, e, s)[0].Text; !strings.Contains(said, "on a phone") || strings.Contains(said, "Only seen there") {
		t.Fatalf("the Tester said %q", said)
	}
}

// The Lead learns which computers there are, and plans only for those.
func TestTheLeadKnowsTheComputers(t *testing.T) {
	t.Parallel()
	p := pausableParts(t, 1, nil, "p-one")
	packet := func() string {
		t.Helper()
		file, err := p.engine.contextPacket(t.Context(), p.state)
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	if strings.Contains(packet(), `"computers"`) {
		t.Fatal("one computer is no list")
	}
	pc := withPC(t, p.engine, p.state)
	pc.change(func(c *bench.Computer) { c.System, c.Servers = "plan9", []string{"docs"} })
	p.state.Attempts = map[string]workspace.Worktree{"p-one": {On: "pc"}}
	if text := packet(); !strings.Contains(text, `"Studio PC"`) || !strings.Contains(text, `"docs"`) || !strings.Contains(text, `"Mac"`) || !regexp.MustCompile(`"parts": \[\s*"p-one"`).MatchString(text) {
		t.Fatalf("the Lead reads %s", text)
	}
	if _, err := p.db.UpdateSettingsWithCatalog(t.Context(), store.SettingsPatch{ProjectComputers: map[string]string{p.state.ProjectID: "pc"}}, nil); err != nil {
		t.Fatal(err)
	}
	if text := packet(); !regexp.MustCompile(`"Mac"[^}]*"only_when_asked": true`).MatchString(text) || strings.Count(text, "only_when_asked") != 1 {
		t.Fatalf("the Lead doesn't see which computer the customer keeps out: %s", text)
	}
	next := p.state.Plan
	next.Parts = slices.Clone(next.Parts)
	for system, fits := range map[string]bool{"": true, "plan9": true, "beos": false} {
		if next.Parts[0].System = system; (p.engine.validateComputers(p.state, &next) == nil) != fits {
			t.Errorf("a part for %q", system)
		}
	}
}
