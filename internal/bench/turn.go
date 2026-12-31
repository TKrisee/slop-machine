package bench

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sync/atomic"
	"time"

	"github.com/TKrisee/slop-machine/internal/runner"
)

// ErrInvalid is an answer that isn't what was asked for.
var ErrInvalid = errors.New("invalid structured model result")

// Close closes a session.
func Close(channel runner.Channel) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	return channel.Close(ctx)
}

// OutcomeError is a turn that ended without an answer.
type OutcomeError struct {
	Outcome  string
	Detail   string
	Provider string
	Cause    error
}

func (e *OutcomeError) Error() string {
	if e.Detail == "" {
		return "model turn ended with " + e.Outcome
	}
	return "model turn ended with " + e.Outcome + ": " + e.Detail
}

func (e *OutcomeError) Unwrap() error { return e.Cause }

// noEnd stands for the end of a turn whose channel closed without one.
var noEnd = runner.Event{Kind: runner.EventEnd, Outcome: runner.OutcomeFailed, Text: "model channel closed without a terminal event"}

// Turn runs a turn of a session and puts its answer into out. began, unless
// nil, gets the running turn and returns what to do once it is over.
func Turn(ctx context.Context, channel runner.Channel, options runner.TurnOptions, out any, began func(*runner.Turn) func()) error {
	turn, err := channel.Start(ctx, options)
	if folder := (FolderError{}); errors.As(err, &folder) {
		return folder.Err
	}
	if errors.Is(err, ErrPaused) {
		return ErrPaused
	}
	if err != nil {
		return &OutcomeError{Outcome: runner.OutcomeFailed, Detail: err.Error(), Cause: err}
	}
	if began != nil {
		defer began(turn)()
	}
	steps := map[string]func(){}
	defer func() {
		for _, done := range steps {
			done()
		}
	}()
	var final []byte
	cancelSignal := ctx.Done()
	for {
		select {
		case <-cancelSignal:
			cancelSignal = nil
			drain, cancel := context.WithTimeout(context.Background(), 7*time.Second)
			defer cancel()
			go func() { _ = turn.Interrupt(drain) }()
		case event, ok := <-turn.Events:
			if !ok {
				event = noEnd
			}
			switch event.Kind {
			case runner.EventActivity:
				showStep(ctx, steps, event)
			case runner.EventFinal:
				final = event.Data
			case runner.EventEnd:
				if generated, ok := ctx.Value(generatedImageKey{}).(*[]string); ok {
					*generated = append(*generated, event.GeneratedImages...)
				}
				provider, _, _ := Choice(channel, "")
				outcome := &OutcomeError{Outcome: event.Outcome, Detail: event.Text, Provider: provider, Cause: cmp.Or(ctx.Err(), event.Cause)}
				if event.Outcome != runner.OutcomeCompleted {
					if ctx.Err() != nil && event.Text != Unconfirmed {
						return ctx.Err()
					}
					if event.Outcome == runner.OutcomeFailed && event.Text == runner.ErrFinalSchema.Error() {
						return fmt.Errorf("%w: %s", ErrInvalid, event.Text)
					}
					return outcome
				}
				if len(final) == 0 {
					return ErrInvalid
				}
				// A retried turn decodes into the same value; a null must not
				// keep the rejected answer's field.
				reflect.ValueOf(out).Elem().SetZero()
				if err := json.Unmarshal(final, out); err != nil {
					return fmt.Errorf("%w: %v", ErrInvalid, err)
				}
				return nil
			}
		}
	}
}

// Valid asks for an answer, and once more, with what was wrong with it, when it isn't valid.
func Valid(schema, prompt string, ask func(prompt string) error, validate func() error) error {
	err := ask(prompt)
	if err != nil && !errors.Is(err, ErrInvalid) {
		return err
	}
	if err == nil {
		err = validate()
	}
	if err != nil {
		if err := ask(correctionPrompt(schema, prompt, err)); err != nil {
			return err
		}
		return validate()
	}
	return nil
}

func correctionPrompt(schema, original string, cause error) string {
	return "Return one complete corrected " + schema + " result using the same output schema. Keep valid decisions and fix every rejected field below.\n\n" +
		"Validation errors:\n" + cause.Error() + "\n\nOriginal request and constraints:\n" + original
}

type stepsKey struct{}

// WithSteps has what a bench does for a call or a turn shown: show begins a
// step, said in a few words that follow a name, and returns what ends it.
func WithSteps(ctx context.Context, show func(doing string) (done func())) context.Context {
	return context.WithValue(ctx, stepsKey{}, show)
}

// Untried returns ctx for the turns of an agent, and what refuses an answer that
// the agent gave without having done anything. It does so once. A small model
// often says at once that it can't work, or that something isn't there.
func Untried(ctx context.Context) (context.Context, func() error) {
	var tried atomic.Bool
	return WithSteps(ctx, func(doing string) func() {
			if doing != waits {
				tried.Store(true)
			}
			return Step(ctx, doing)
		}), func() error {
			if tried.Swap(true) {
				return nil
			}
			return errors.New("you haven't tried anything yet, so you can't know this. Your shell and your tools do work: look at the folder with a command, do what you were asked, and answer with what you saw")
		}
}

// Step shows a step until the returned function is called.
func Step(ctx context.Context, doing string) func() {
	if show, _ := ctx.Value(stepsKey{}).(func(string) func()); show != nil && doing != "" {
		return show(doing)
	}
	return func() {}
}

// Shown reports whether an event is one of the steps a turn can show.
func Shown(event runner.Event) bool {
	return event.Activity != nil && stepWords[event.Activity.Kind] != ""
}

var stepWords = map[string]string{
	"command": " is running a command",
	"editing": " is editing files",
	"reading": " is reading files",
	"web":     " is looking something up on the web",
}

// showStep shows a step that the provider reports. steps are those that run.
func showStep(ctx context.Context, steps map[string]func(), event runner.Event) {
	id := cmp.Or(event.ItemID, event.Activity.Kind)
	if done := steps[id]; done != nil {
		done()
	}
	delete(steps, id)
	if event.Activity.Active {
		steps[id] = Step(ctx, stepWords[event.Activity.Kind])
	}
}
