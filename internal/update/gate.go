package update

import (
	"context"
	"sync"
	"time"
)

// Held is what an agent does whose turn can't begin, after its name.
const Held = " waits for the app’s update"

// Grace is how long whoever is at work has when the operator doesn't want to
// wait for them.
const Grace = 3 * time.Minute

// Gate is where agents' turns begin. While the app wants to start again as a
// new version it is closed: the turns that run come to their end, and no new
// one begins. Nil is always open.
type Gate struct {
	// Step shows what an agent does until done is called.
	Step func(ctx context.Context, doing string) (done func())

	mu    sync.Mutex
	turns int
	holds int           // of them, what is lost when it is cut off
	opens chan struct{} // closes when the gate opens again; nil while it is open
}

type admitted struct{}

// Admit waits until the gate is open. Turns in the context it returns don't wait
// any more: for one with a time limit, which begins after this.
func (g *Gate) Admit(ctx context.Context) context.Context {
	if g != nil && ctx.Value(admitted{}) == nil {
		g.mu.Lock()
		opens := g.opens
		g.mu.Unlock()
		if opens != nil {
			defer g.Step(ctx, Held)()
			select {
			case <-opens:
			case <-ctx.Done():
			}
		}
	}
	return context.WithValue(ctx, admitted{}, true)
}

// Enter begins a turn once the gate is open. leave ends it.
func (g *Gate) Enter(ctx context.Context) (leave func(), err error) {
	if g == nil {
		return func() {}, ctx.Err()
	}
	if ctx = g.Admit(ctx); ctx.Err() != nil {
		return nil, ctx.Err()
	}
	g.count(1)
	return func() { g.count(-1) }, nil
}

// Hold begins work that has a turn in it and is only saved at its end, which
// leave says. In the context it returns turns don't wait.
func (g *Gate) Hold(ctx context.Context) (held context.Context, leave func()) {
	held = g.Admit(ctx)
	end, err := g.Enter(held)
	if err != nil { // the app ends, which its next step finds out
		return held, func() {}
	}
	g.hold(1)
	return held, func() { g.hold(-1); end() }
}

func (g *Gate) hold(change int) {
	if g != nil {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.holds += change
	}
}

// Holds reports whether work is under way that is only saved at its end.
func (g *Gate) Holds() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.holds != 0
}

func (g *Gate) count(change int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.turns += change
}

// Busy reports whether a turn runs.
func (g *Gate) Busy() bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.turns != 0
}

func (g *Gate) Close() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.opens == nil {
		g.opens = make(chan struct{})
	}
}

func (g *Gate) Open() {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.opens != nil {
		close(g.opens)
		g.opens = nil
	}
}
