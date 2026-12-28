package project

import (
	"context"
	"slices"
	"sync"

	"github.com/TKrisee/slop-machine/internal/store"
)

// places holds the workers at work to the customer's limits.
type places struct {
	mu      sync.Mutex
	limits  store.Settings
	taken   map[string]int // by project; the Shop's picture has none
	waiting []*place       // the first in line first
}

type place struct {
	project string
	ready   chan struct{} // closed when the place is theirs
	leave   func()
}

// changePlaces applies a change with the limits as they are saved now, and lets
// in everybody in line there is a place for. Whoever is at work over a lower
// limit finishes.
func (e *Engine) changePlaces(ctx context.Context, apply func(*places)) error {
	p := &e.places
	p.mu.Lock()
	defer p.mu.Unlock()
	limits, err := e.cfg.Store.Settings(ctx)
	if err == nil {
		p.limits = limits
	}
	apply(p)
	p.waiting = slices.DeleteFunc(p.waiting, func(next *place) bool {
		free := p.limits.WorkerFree(next.project, p.taken)
		if free {
			p.taken[next.project]++
			close(next.ready)
		}
		return free
	})
	return err
}

// getInLine puts one more worker of the project in line for a place, which it
// gets at once when one is free. The caller calls leave at the end, also when it
// never got one.
func (e *Engine) getInLine(ctx context.Context, project string) (*place, error) {
	mine := &place{project: project, ready: make(chan struct{})}
	mine.leave = func() {
		_ = e.changePlaces(context.WithoutCancel(ctx), func(p *places) {
			if i := slices.Index(p.waiting, mine); i >= 0 {
				p.waiting = slices.Delete(p.waiting, i, i+1)
			} else {
				p.taken[project]--
			}
		})
	}
	return mine, e.changePlaces(ctx, func(p *places) { p.waiting = append(p.waiting, mine) })
}

// wait returns once the place is theirs, or on a pause or stop.
func (p *place) wait(ctx context.Context) error {
	select {
	case <-p.ready:
		return nil
	case <-pausing(ctx):
		return errInputPending
	case <-ctx.Done():
		return ctx.Err()
	}
}
