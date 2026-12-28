package project

import (
	"context"
	"maps"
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

// sparePlace is a worker's place that is left beside so many workers of the
// project, also those still in line, or nil. Work on the next milestone takes
// only such a one, and never stands in line before the current one's.
func (e *Engine) sparePlace(ctx context.Context, project string, beside int) (leave func(), err error) {
	err = e.changePlaces(ctx, func(p *places) {
		taken := maps.Clone(p.taken)
		taken[project] = max(taken[project], beside)
		if p.limits.WorkerFree(project, taken) {
			p.taken[project]++
			leave = func() { _ = e.changePlaces(context.WithoutCancel(ctx), func(p *places) { p.taken[project]-- }) }
		}
	})
	return leave, err
}

// takePlace waits until one more worker of the project can start. The caller
// gives the place back with leave.
func (e *Engine) takePlace(ctx context.Context, project string) (leave func(), err error) {
	mine := &place{project, make(chan struct{})}
	leave = func() {
		_ = e.changePlaces(context.WithoutCancel(ctx), func(p *places) {
			if i := slices.Index(p.waiting, mine); i >= 0 {
				p.waiting = slices.Delete(p.waiting, i, i+1)
			} else {
				p.taken[project]--
			}
		})
	}
	if err = e.changePlaces(ctx, func(p *places) { p.waiting = append(p.waiting, mine) }); err == nil {
		select {
		case <-mine.ready:
			return leave, nil
		case <-pausing(ctx):
			err = errInputPending
		case <-ctx.Done():
			err = ctx.Err()
		}
	}
	leave()
	return nil, err
}
