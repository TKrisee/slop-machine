package project

import (
	"context"
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/TKrisee/slop-machine/internal/store"
)

var errInputPending = errors.New("work deferred until queued project input is handled")

// messageControl names the control a message carries. The text never does:
// slash commands and buttons send an action.
func messageControl(message store.Message) string {
	if message.Action != nil {
		switch message.Action.Kind {
		case "pause", "pause-now", "stop", "resume", "remove":
			return message.Action.Kind
		}
	}
	return ""
}

// pauseSwitch is on while a job is paused: its running turns finish and no
// new one starts. Stop and Remove cancel.
type pauseSwitch struct {
	mu   sync.Mutex
	isOn bool
	last bool          // this job starts nothing any more, so it stays on
	on   chan struct{} // closed while it is on
	soon chan struct{} // closes when the turns that run are told to end soon
	stop *time.Timer   // stops the job after that
}

type pausingKey struct{}

func withPause(ctx context.Context) (context.Context, *pauseSwitch) {
	pause := &pauseSwitch{on: make(chan struct{}), soon: make(chan struct{})}
	return context.WithValue(ctx, pausingKey{}, pause), pause
}

func (p *pauseSwitch) turn(on bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if on != p.isOn && !p.last {
		if p.isOn = on; on {
			close(p.on)
		} else {
			p.on = make(chan struct{})
			if p.stop != nil {
				p.stop.Stop()
				p.stop = nil
			}
		}
	}
}

// hurry tells the turns that run now to end soon.
func (p *pauseSwitch) hurry() {
	p.mu.Lock()
	defer p.mu.Unlock()
	close(p.soon)
	p.soon = make(chan struct{})
}

// now pauses, tells the turns to end soon, and stops the job if they haven't by
// then. Resume calls that off, unless it is the last thing this job does.
func (p *pauseSwitch) now(grace time.Duration, stop func(), last bool) {
	p.turn(true)
	p.hurry()
	p.mu.Lock()
	defer p.mu.Unlock()
	p.last = p.last || last
	if p.stop == nil {
		p.stop = time.AfterFunc(grace, stop)
	}
}

// setPause turns the job's pause on or off, as the project's state says.
func (s *projectState) setPause(ctx context.Context) {
	if pause, ok := ctx.Value(pausingKey{}).(*pauseSwitch); ok {
		pause.turn(s.onHold())
	}
}

// pausing is closed while the job is paused.
func pausing(ctx context.Context) <-chan struct{} {
	on, _ := pauses(ctx)
	return on
}

func pauses(ctx context.Context) (on, soon <-chan struct{}) {
	p, _ := ctx.Value(pausingKey{}).(*pauseSwitch)
	if p == nil {
		return nil, nil
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.on, p.soon
}

// Hurry has everyone at work end soon: the app wants to start again.
func (e *Engine) Hurry() {
	e.activeMu.Lock()
	defer e.activeMu.Unlock()
	for _, halt := range e.active {
		halt("hurry")
	}
}

func (e *Engine) preempt(channel, command string) {
	e.activeMu.Lock()
	halt := e.active[channel]
	e.activeMu.Unlock()
	if halt != nil {
		halt(command)
	}
}

func (e *Engine) handleControl(ctx context.Context, s *projectState, message store.Message, command string) error {
	if command == "remove" {
		return e.handleRemoval(ctx, s, message)
	}
	if message.Seq < s.ControlSeq { // a build left it, and what was pressed since counts
		return e.save(ctx, s, message.ID)
	}
	switch command {
	case "stop", "pause", "pause-now":
		s.mu.Lock()
		s.Control, s.ControlSeq = strings.TrimSuffix(command, "-now"), message.Seq
		s.mu.Unlock()
		if err := e.save(ctx, s, message.ID); err != nil {
			return err
		}
		e.releaseLead(s.ProjectID)
		if command == "stop" {
			if err := e.progress(ctx, s, "paused", "Stopped"); err != nil {
				return err
			}
			return e.post(ctx, s, "Project stopped. The files made so far are kept, and Resume goes on from them.")
		}
		if err := e.progress(ctx, s, "paused", "Paused"); err != nil {
			return err
		}
		if command == "pause-now" {
			return e.post(ctx, s, "Project force paused. Whoever is still at work writes down where they are and stops, after 3 minutes at the latest. Resume goes on from there.")
		}
		return e.post(ctx, s, "Project paused. Whoever is at work finishes that first, unless you press Pause now. Nothing new starts until you press Resume.")
	case "resume":
		s.goOn(message)
		if err := e.save(ctx, s, message.ID); err != nil {
			return err
		}
		if e.hasOpenQuestion(ctx, s) {
			return errors.Join(e.showQuestion(ctx, s), e.post(ctx, s, "Project resumed. The open question still waits for your answer."))
		}
		if s.Done {
			text := "This project's roadmap is already delivered."
			if s.Starting {
				text = "The project is ready. Write here when you want something."
			}
			return errors.Join(e.restStatus(ctx, s), e.post(ctx, s, text))
		}
		if err := e.progress(ctx, s, "running", "Resuming"); err != nil {
			return err
		}
		return e.post(ctx, s, "Project resumed.")
	default:
		return errors.New("unknown project control")
	}
}
