package bench

import (
	"context"
	"errors"
	"math"
	"runtime"
	"slices"
	"sync"
	"time"

	"github.com/TKrisee/slop-machine/internal/store"
)

// A command that may take longer than longCommand is a build, a full test or
// a game engine, which keeps several cores busy. Too many at once slow each
// other down until they run out of time, so they take turns.
const longCommand, longestWait = 2 * time.Minute, 10 * time.Minute

// What one of them takes of a computer: a game engine with its helpers has
// needed nearly 5 GB. A worker without one takes the same cores, and taskMemory.
const longCores, longMemory = 2, 5 << 30

// Places is what may run at once on this computer: long commands, and the turns
// of workers once the operator has limited what the agents may use here. The
// others wait in line.
type Places struct {
	mu          sync.Mutex
	limited     bool
	turns, long line
}

type line struct {
	all, taken int
	waiting    []chan struct{} // the first in line first; closed when its place is free
}

// NewPlaces goes by the processor, until Set knows more.
func NewPlaces() *Places {
	return &Places{turns: line{all: math.MaxInt}, long: line{all: max(1, runtime.NumCPU()/longCores)}}
}

// Set makes as many places as a computer with these cores and this memory has
// within the limits, but at least one. What runs when there are fewer than
// before goes on.
func (p *Places) Set(limits store.Limits, cores int, memory uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	mayCores, mayMemory := limits.Of(cores, memory)
	p.turns.all, p.limited = math.MaxInt, false
	if mayCores < cores {
		p.turns.all, p.limited = mayCores/longCores, true
	}
	if mayMemory < memory {
		p.turns.all, p.limited = min(p.turns.all, int(mayMemory/taskMemory)), true
	}
	p.turns.all, p.long.all = max(1, p.turns.all), max(1, min(mayCores/longCores, int(mayMemory/longMemory)))
	p.turns.fill()
	p.long.fill()
}

// Room is how many more workers' turns may begin here.
func (p *Places) Room() float64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return float64(p.turns.all - p.turns.taken - len(p.turns.waiting))
}

// fill lets in who there is a place for. The caller holds mu.
func (l *line) fill() {
	for len(l.waiting) != 0 && l.taken < l.all {
		close(l.waiting[0])
		l.waiting = l.waiting[1:]
		l.taken++
	}
}

// join stands in line for a place. leave gives it back, or leaves the line.
func (p *Places) join(l *line) (ready <-chan struct{}, leave func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	mine := make(chan struct{})
	l.waiting = append(l.waiting, mine)
	l.fill()
	return mine, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if i := slices.Index(l.waiting, mine); i >= 0 {
			l.waiting = slices.Delete(l.waiting, i, i+1)
		} else {
			l.taken--
		}
		l.fill()
	}
}

// ErrPaused is a turn that a pause kept from beginning.
var ErrPaused = errors.New("work deferred until queued project input is handled")

type pausedKey struct{}

// WithPause has a turn that still waits to begin give up when paused closes.
func WithPause(ctx context.Context, paused <-chan struct{}) context.Context {
	return context.WithValue(ctx, pausedKey{}, paused)
}

// Paused closes when a turn that hasn't begun has to give up.
func Paused(ctx context.Context) <-chan struct{} {
	paused, _ := ctx.Value(pausedKey{}).(<-chan struct{})
	return paused
}

// waits is the step of a worker that hasn't begun.
const waits = " waits, as the agents may not use more of this computer"

// turn waits until one more worker's turn may run here. leave gives the place back.
func (p *Places) turn(ctx context.Context) (leave func(), err error) {
	if p == nil {
		return func() {}, nil
	}
	ready, leave := p.join(&p.turns)
	select {
	case <-ready:
		return leave, nil
	default:
	}
	defer Step(ctx, waits)()
	select {
	case <-ready:
		return leave, nil
	case <-Paused(ctx):
		err = ErrPaused
	case <-ctx.Done():
		err = ctx.Err()
	}
	leave()
	return nil, err
}

// room waits until the computer has room for a command with this time limit.
// The returned function gives the place back. After longestWait the command
// starts without one, unless the operator has limited what may be used here.
func (l *Local) room(ctx context.Context, limit time.Duration) func() {
	p := l.cfg.Places
	if limit <= longCommand || p == nil {
		return func() {}
	}
	ready, leave := p.join(&p.long)
	select {
	case <-ready:
		return leave
	default:
	}
	defer Step(ctx, " waits until the computer has room for the next step")()
	for late := time.After(longestWait); ; {
		select {
		case <-ready:
			return leave
		case <-late:
			if p.strict() {
				late = nil
				continue
			}
		case <-ctx.Done():
		}
		leave()
		return func() {}
	}
}

func (p *Places) strict() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.limited
}
