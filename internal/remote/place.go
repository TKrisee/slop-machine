package remote

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/TKrisee/slop-machine/internal/bench"
	"github.com/TKrisee/slop-machine/internal/checks"
	"github.com/TKrisee/slop-machine/internal/mcpproxy"
	"github.com/TKrisee/slop-machine/internal/runner"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

// place is an attempt's folder with its agents, seen from the main computer.
type place struct {
	*attempt
	work     context.Context // which the place is for
	programs bool
}

func (p *place) Tree() workspace.Worktree {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.tree
}

func (p *place) Programs() bool { return p.programs }

func (p *place) Open(ctx context.Context, seat bench.Seat) (runner.Channel, error) {
	// Skills are this computer's, so they go over like the other files.
	library := p.c.cfg.Bench.Skills
	picks, _ := library.Pick(seat.Skills)
	chat, given, err := p.mirror.give(seat.Chat, picks)
	if err != nil {
		return nil, err
	}
	at := &desk{on: p.on, tools: seat.Tools}
	var servers []string
	if at.web, servers, at.commands, err = p.c.cfg.Bench.ServersElsewhere(ctx, p.project, seat.Member, &at.waits); err != nil {
		return nil, err
	}
	asked := open{attemptID: attemptID{p.name}, Session: int(p.numbers.Add(1)), Role: seat.Role, Model: seat.Model, Effort: seat.Effort,
		Avoid: seat.Avoid, Tries: seat.Tries, Image: seat.Image, Chat: chat, Skills: given, Tools: seat.Tools, Servers: servers,
		Commands: p.c.commands(at, seat.Needs), Needs: seat.Needs}
	p.mu.Lock()
	at.open, at.close = context.WithCancel(p.c.ctx)
	if at.web != nil {
		context.AfterFunc(at.open, func() { _ = at.web.Close() })
	}
	p.sessions[asked.Session] = at
	p.mu.Unlock()
	on, err := ask[opened](ctx, p.talk(), "open", asked, nil)
	if err != nil {
		p.forget(asked.Session)
		if start := (*mcpproxy.StartError)(nil); errors.As(err, &start) { // also one that took too long
			_, _ = p.c.broke(ctx, at, server{Name: start.Server})
		}
		if ctx.Err() != nil { // it may have opened all the same
			go func() {
				_, _ = must[none](ctx, p.talk(), "close", turnOf{attemptID: attemptID{p.name}, Session: asked.Session})
			}()
		}
		return nil, err
	}
	library.Used(picks)
	p.programs = on.Programs
	return &channel{p.attempt, asked.Session, at, opened{Provider: plain(on.Provider, 40), Model: plain(on.Model, 100), Effort: plain(on.Effort, 40)}}, nil
}

func (a *attempt) forget(session int) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if at := a.sessions[session]; at != nil {
		at.close()
	}
	delete(a.sessions, session)
}

// Checked counts only when the commit that was checked is the one that has come
// here.
func (p *place) Checked(ctx context.Context) (checks.Result, error) {
	result, err := ask[checks.Result](ctx, p.talk(), "checked", attemptID{p.name}, nil)
	if err == nil {
		err = p.take(ctx, result.TreeID)
	}
	if err != nil {
		return checks.Result{}, err
	}
	result.Command, result.Signal = plain(result.Command, 128<<10), plain(result.Signal, 40)
	result.Stdout, result.Stderr = plain(result.Stdout, 1600), plain(result.Stderr, 1600)
	return result, nil
}

func (p *place) TakeUp(ctx context.Context, last checks.Result) (bool, error) {
	same, err := ask[bool](ctx, p.talk(), "takeup", takeUp{attemptID{p.name}, last}, nil)
	if err == nil && same {
		err = p.take(ctx, last.TreeID)
	}
	return same && err == nil, err
}

func (p *place) Update(ctx context.Context) (files, conflicts []string, err error) {
	tree := p.Tree()
	folders := append([]workspace.Worktree{tree}, tree.Siblings...)
	var tips []string
	moved := false
	for _, folder := range folders {
		tip, err := p.c.files.Workspaces.InternalTip(ctx, folder.Project)
		if err != nil {
			return nil, nil, err
		}
		tips, moved = append(tips, tip), moved || tip != folder.Base
	}
	if !moved {
		return nil, nil, nil
	}
	p.taking.Lock()
	err = p.files.Update(ctx, tips)
	asked := folderAt{attemptID: attemptID{p.name}, Assignment: p.files.Assignment}
	asked.Assignment.Folders = slices.Clone(asked.Assignment.Folders)
	p.taking.Unlock()
	if err != nil {
		return nil, nil, err
	}
	// Nothing is locked meanwhile: a check there may send its work first.
	done, err := ask[updated](ctx, p.talk(), "update", asked, nil)
	if err != nil {
		return nil, nil, err
	}
	files, conflicts = few(done.Files, 5000, 1000), few(done.Conflicts, 5000, 1000)
	if len(conflicts) != 0 || len(files) == 0 {
		return nil, conflicts, nil
	}
	if err := p.take(ctx, done.Commit); err != nil {
		return nil, nil, err
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.tree.Siblings = slices.Clone(p.tree.Siblings)
	for i := range p.tree.Siblings {
		p.tree.Siblings[i].Base = tips[i+1]
	}
	return files, nil, nil
}

func (p *place) Look(ctx context.Context) error {
	_, err := ask[none](ctx, p.talk(), "look", attemptID{p.name}, nil)
	return err
}

func (p *place) Changes(ctx context.Context) (string, error) {
	file, err := ask[made](ctx, p.talk(), "changes", attemptID{p.name}, nil)
	return plain(file.Path, 1000), err
}

func (p *place) PutBack(ctx context.Context) error {
	_, err := must[none](ctx, p.talk(), "putback", attemptID{p.name})
	return err
}

func (p *place) Finished() ([]string, error) {
	files, err := must[[]string](p.work, p.talk(), "finished", attemptID{p.name})
	return few(files, 5000, 1000), err
}

func (p *place) Files(ctx context.Context, paths []string) ([]store.WorkerAttachment, error) {
	return bench.Files(bench.WithFiles(ctx, p.reader(ctx, 0)), paths)
}

// channel is an agent's session on the other computer.
type channel struct {
	*attempt
	session int
	at      *desk
	on      opened
}

// Choice is the provider, model and effort that the other computer chose.
func (s *channel) Choice() (provider, model, effort string) {
	return s.on.Provider, s.on.Model, s.on.Effort
}

// Close has more time than ctx. A session of a computer that is away ends
// there by itself.
func (s *channel) Close(ctx context.Context) error {
	s.forget(s.session)
	_, err := must[none](ctx, s.talk(), "close", turnOf{attemptID: attemptID{s.name}, Session: s.session})
	if errors.Is(err, bench.ErrAway) {
		return nil
	}
	return err
}

func (s *channel) Start(ctx context.Context, options runner.TurnOptions) (*runner.Turn, error) {
	input, err := s.mirror.tell(options.Input)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", runner.ErrTurnNotDispatched, err)
	}
	peer, this := s.talk(), turnOf{attemptID: attemptID{s.name}, Session: s.session, Turn: int(s.numbers.Add(1))}
	// The end of ctx interrupts the turn. It isn't the end of the call, which
	// brings how the turn ended.
	calling, giveUp := context.WithCancel(context.WithoutCancel(ctx))
	run := &running{ctx: ctx, began: make(chan error, 1), over: make(chan struct{}), steps: map[int]func(){}, active: map[string]bool{}, waits: s.at.waits.Open(ctx)}
	var turn *runner.Turn
	turn, run.send = runner.NewTurn(func(ctx context.Context, input string) error {
		more, err := s.mirror.tell(input)
		if err != nil {
			return err
		}
		asked := this
		asked.Input = more
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		defer s.at.waits.Message()()
		go func() {
			select {
			case <-run.over: // so that an answer that never comes holds up nobody
				cancel()
			case <-ctx.Done():
			}
		}()
		_, err = ask[none](ctx, peer, "steer", asked, nil)
		if errors.Is(err, bench.ErrAway) || errors.Is(err, context.Canceled) {
			err = errors.Join(runner.ErrTurnEnded, err) // the next turn gets it
		}
		return err
	}, func(ctx context.Context) error {
		go func() { _, _ = ask[none](ctx, peer, "interrupt", this, nil) }()
		select {
		case <-run.over:
			return nil
		case <-ctx.Done():
			run.end(runner.Event{Outcome: runner.OutcomeFailed, Text: bench.Unconfirmed})
			giveUp()
			return ctx.Err()
		}
	})
	asked := this
	asked.Input, asked.Schema = input, options.Schema
	go func() {
		defer giveUp()
		_, err := ask[none](calling, peer, "turn", asked, run.hear)
		run.begin(err)
		err = cmp.Or(err, errors.New("the other computer didn't say how the turn ended"))
		run.end(runner.Event{Outcome: runner.OutcomeDisconnected, Text: err.Error(), Cause: err})
	}()
	select {
	case err := <-run.began:
		if err != nil {
			return nil, err
		}
		return turn, nil
	case <-bench.Paused(ctx):
		giveUp()
		return nil, bench.ErrPaused
	case <-ctx.Done():
		giveUp()
		return nil, ctx.Err()
	}
}

// running is a turn on the other computer, as far as it has come here.
type running struct {
	ctx    context.Context // of the turn, which shows its steps
	send   func(runner.Event)
	began  chan error
	over   chan struct{}
	mu     sync.Mutex
	known  bool            // whether it began
	ended  bool            // nothing counts any more
	steps  map[int]func()  // the app's that run, and what ends each
	active map[string]bool // the provider's
	waits  func()          // ends the calls that wait for the operator
}

// most is how many steps of a turn can be shown at once.
const most = 50

// begin says once whether the turn began.
func (r *running) begin(err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.known {
		r.known = true
		r.began <- err
	}
}

// hear takes what the other computer sends while the turn runs, and leaves out
// what can't come from a turn.
func (r *running) hear(data json.RawMessage) {
	var got said
	if json.Unmarshal(data, &got) != nil {
		return
	}
	if got.Step == 0 { // it may have to wait there first
		r.begin(nil)
	}
	if got.Event != nil && got.Event.Kind == runner.EventEnd {
		r.end(*got.Event)
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case r.ended:
	case got.Event != nil:
		event := runner.Event{Kind: got.Event.Kind, ItemID: got.Event.ItemID, Data: got.Event.Data, Activity: got.Event.Activity}
		if event.Kind == runner.EventActivity && bench.Shown(event) && len(event.ItemID) <= 200 {
			id := cmp.Or(event.ItemID, event.Activity.Kind)
			if !event.Activity.Active {
				delete(r.active, id)
			} else if len(r.active) < most {
				r.active[id] = true
			} else {
				return
			}
			r.send(event)
		} else if event.Kind == runner.EventFinal {
			r.send(event)
		}
	case got.Step != 0:
		if done := r.steps[got.Step]; done != nil {
			done()
			delete(r.steps, got.Step)
		}
		if doing := strings.ReplaceAll(plain(got.Doing, 300), "\n", " "); doing != "" && len(r.steps) < most {
			r.steps[got.Step] = bench.Step(r.ctx, doing)
		}
	}
}

// end passes on the turn's one end, the first that comes.
func (r *running) end(event runner.Event) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.ended {
		return
	}
	r.ended = true
	for _, done := range r.steps {
		done()
	}
	r.waits()
	outcomes := []string{runner.OutcomeCompleted, runner.OutcomeInterrupted, runner.OutcomeStalled, runner.OutcomeLimited, runner.OutcomeFailed, runner.OutcomeDisconnected}
	if !slices.Contains(outcomes, event.Outcome) {
		event.Outcome = runner.OutcomeFailed
	}
	r.send(runner.Event{Kind: runner.EventEnd, Outcome: event.Outcome, Text: plain(event.Text, 4000), Cause: event.Cause})
	close(r.over)
}
