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

var errAllowance = errors.New("the milestone turn allowance is exhausted")

// tryLimit is how long the Reviewer and the Tester may try something out. The
// app asks for their answer lastCall earlier, so that what they found counts.
const tryLimit, lastCall = 30 * time.Minute, 10 * time.Minute

type tryKey struct{}

// tryFor limits the turns of someone who tries something out.
func tryFor(ctx context.Context, limit time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithValue(ctx, tryKey{}, time.Now().Add(limit)), limit)
}

// callTime does so for such a turn, until the returned function is called.
func callTime(ctx context.Context, turn steerer) func() bool {
	end, limited := ctx.Value(tryKey{}).(time.Time)
	return time.AfterFunc(time.Until(end)-lastCall, func() {
		if limited {
			_ = turn.Steer(ctx, "Your time is up. Start nothing new and answer now, with what you have seen so far. Don't wait for a command that still runs: it ends when you answer. Say also what you didn't get to.")
		}
	}).Stop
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
	runID := "run-" + rand.Text()
	if state != nil && !state.copied {
		select {
		case <-pausing(ctx):
			return errInputPending
		default:
		}
		state.mu.Lock()
		// The last turn of the allowance is kept for the Lead.
		limit := state.Allowance
		if schema != "LeadTurn" && schema != "OperatorChanges" {
			limit--
		}
		if !state.Done && state.Turns >= limit {
			state.mu.Unlock()
			return errAllowance
		}
		if !state.Done {
			state.Turns++
		}
		err := e.saveLocked(ctx, state)
		state.mu.Unlock()
		if err != nil {
			return err
		}
	}
	at, seated := ctx.Value(seatKey{}).(*seat)
	charged := state != nil && !state.copied && !state.Done
	err = bench.Turn(ctx, channel, runner.TurnOptions{Input: input, Schema: form}, out, func(turn *runner.Turn) func() {
		stop := callTime(ctx, turn)
		if !seated {
			return func() { stop() }
		}
		leave := e.listen(at, turn)
		return func() { leave(); stop() }
	})
	if charged && (errors.Is(err, bench.ErrAway) || errors.Is(err, runner.ErrTurnNotDispatched)) { // it has to be done again
		state.mu.Lock()
		state.Turns = max(0, state.Turns-1)
		err = errors.Join(err, e.saveLocked(ctx, state))
		state.mu.Unlock()
	}
	if report, ok := out.(*workerReport); ok && err == nil {
		report.runID = runID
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
