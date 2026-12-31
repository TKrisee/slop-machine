package project

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/TKrisee/slop-machine/contract/schemas"
	"github.com/TKrisee/slop-machine/internal/bench"
	"github.com/TKrisee/slop-machine/internal/platform"
	"github.com/TKrisee/slop-machine/internal/runner"
)

// What a turn's failure is, as the bench says it.
type modelOutcomeError = bench.OutcomeError

var errInvalidResult = bench.ErrInvalid

var errInputPending = bench.ErrPaused
var errAllowance = errors.New("the milestone turn allowance is exhausted")

// tryLimit is how long the Reviewer and the Tester may try something out. The
// app asks for their answer lastCall earlier, so that what they found counts.
const tryLimit, lastCall = 30 * time.Minute, 10 * time.Minute

type tryKey struct{}

// tryFor limits the turns of someone who tries something out.
func tryFor(ctx context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithValue(ctx, tryKey{}, time.Now().Add(limit)), limit)
}

const timeUp = "Your time is up. Start nothing new and answer now, with what you have seen so far. Don't wait for a command that still runs: it ends when you answer. Say also what you didn't get to."

// endings is what a turn is told that has to end soon, by its answer's schema.
// Any other one, such as the Lead's plan, is no use half done.
var endings = map[string]string{"Reviewer": timeUp, "Tester": timeUp,
	"WorkerReport": "The work has to pause, and you are stopped in 3 minutes. Start nothing new, and don't wait for a command that still runs: it ends when you answer. Your files stay as they are. " +
		"Answer now: `done` only if your check has already passed on them, and otherwise `blocked`, with a `summary` for whoever goes on with the part from here: what is done, what you were at, what you found out and what comes next. Write nothing in the chat."}

// callTime tells a turn to answer when its time is up or it has to end soon,
// until the returned function is called. That one says whether it was told to
// end soon.
func callTime(ctx context.Context, turn steerer, schema string, soon <-chan struct{}) func() bool {
	var up <-chan time.Time
	if end, limited := ctx.Value(tryKey{}).(time.Time); limited {
		up = time.After(time.Until(end) - lastCall)
	}
	over, told := make(chan struct{}), make(chan bool, 1)
	go func() {
		words, early := endings[schema], false
		if words == "" {
			soon = nil
		}
		select {
		case <-up:
			words = timeUp
		case <-soon:
			early = true
		case <-over:
			told <- false
			return
		}
		told <- turn.Steer(ctx, words) == nil && early
	}()
	return func() bool { close(over); return <-told }
}

func (e *Engine) ask(ctx context.Context, channel runner.Channel, state *projectState, schema, input string, out any) error {
	leave, err := e.cfg.Gate.Enter(ctx)
	if err != nil {
		return err
	}
	defer leave()
	form, err := schemas.Files.ReadFile(schema + ".json")
	if err != nil {
		return err
	}
	runID, ends, charged := "run-"+rand.Text(), false, false
	on, soon := pauses(ctx)
	at, seated := ctx.Value(seatKey{}).(*seat)
	if state != nil && !state.copied {
		select {
		case <-on:
			return errInputPending
		default:
		}
		ctx = bench.WithPause(ctx, on) // it may have to wait before it begins
		state.mu.Lock()
		// The last turn is kept for the Lead, and work on the next milestone takes none.
		limit := state.Allowance
		if schema != "LeadTurn" && schema != "OperatorChanges" {
			limit--
		}
		charged = !state.Done && !(seated && at.early)
		if charged && state.Turns >= limit {
			state.mu.Unlock()
			return errAllowance
		}
		if charged {
			state.Turns++
		}
		err := e.saveLocked(ctx, state)
		state.mu.Unlock()
		if err != nil {
			return err
		}
	}
	err = bench.Turn(ctx, channel, runner.TurnOptions{Input: input, Schema: form}, out, func(turn *runner.Turn) func() {
		stop, leave := callTime(ctx, turn, schema, soon), func() {}
		if seated {
			leave = e.listen(at, turn)
		}
		return func() { leave(); ends = stop() }
	})
	paused := false
	if report, ok := out.(*workerReport); ok && err == nil {
		paused = ends && report.Status == "blocked"
		report.runID, report.paused = runID, paused
	}
	if charged && (paused || errors.Is(err, errInputPending) || errors.Is(err, bench.ErrAway) || errors.Is(err, runner.ErrTurnNotDispatched)) { // it has to be done again
		err = errors.Join(err, e.change(ctx, state, func() { state.Turns = max(0, state.Turns-1) }))
	}
	return err
}

func (e *Engine) askValid(ctx context.Context, channel runner.Channel, state *projectState, schema, prompt string, out any, validate func() error) error {
	return bench.Valid(schema, prompt, func(prompt string) error { return e.ask(ctx, channel, state, schema, prompt, out) }, validate)
}

// contextDir holds what the app writes down for a project's agents.
func (e *Engine) contextDir(projectID string) (string, error) {
	dir := e.cfg.Store.ProjectDir(projectID)
	return dir, os.MkdirAll(dir, 0o700)
}

func (e *Engine) contextPacket(ctx context.Context, state *projectState) (string, error) {
	tip, tipErr := e.cfg.Workspaces.InternalTip(ctx, state.Repository)
	dir, dirErr := e.contextDir(state.ProjectID)
	answers, answersErr := e.answers(ctx, state)
	times, timesErr := e.cfg.Store.WorkTimes(ctx, state.ProjectID)
	settings, settingsErr := e.cfg.Store.Settings(ctx)
	computers, computersErr := e.computerViews(ctx, state, settings)
	if err := errors.Join(tipErr, dirErr, answersErr, timesErr, settingsErr, computersErr); err != nil {
		return "", err
	}
	type note struct{ ID, Text string }
	notes := make([]note, len(state.Assumptions))
	for i, text := range state.Assumptions {
		notes[i] = note{noteID(text), text}
	}
	data, err := json.MarshalIndent(struct {
		Request, Brief, Tip  string
		Requirements         []requirement
		Roadmap              []milestone
		Assumptions          []note // oldest first
		Plan                 plan
		Answers              []string
		Completed            map[string]partReceipt
		WorkersAtOnce        int            `json:"workers_at_once"`
		WarmFolderCandidates []string       `json:"warm_folder_candidates,omitempty"`
		Members              []memberView   `json:"members,omitempty"`
		Computers            []computerView `json:"computers,omitempty"` // that share the work; none is only this one
	}{state.Request, state.Brief, tip, state.Requirements, state.Roadmap, notes, state.Plan, answers, state.Completed, settings.WorkersAtOnce(state.ProjectID), e.cfg.Workspaces.WarmDirectoryCandidates(ctx, state.Repository), state.memberViews(), computers}, "", "  ")
	if err != nil {
		return "", err
	}
	past, err := json.Marshal(times) // for the Lead's estimates only
	file := filepath.Join(dir, "context.json")
	return file, errors.Join(err, platform.Replace(filepath.Join(dir, "times.json"), past), platform.Replace(file, data))
}
