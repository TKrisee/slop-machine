package project

import (
	"context"

	"github.com/TKrisee/slop-machine/internal/bench"
	"github.com/TKrisee/slop-machine/internal/store"
)

type activityKey struct{}

// activity begins the line that shows an agent, or the app, at work.
func (e *Engine) activity(ctx context.Context, actor, base string, channels ...string) (context.Context, func()) {
	line := e.cfg.Store.BeginActivity(base, channels...)
	line.By(actor)
	return context.WithValue(bench.WithSteps(ctx, line.Step), activityKey{}, line), line.Clear
}

// setActor says who is on the activity line and what they do.
func setActor(ctx context.Context, actor, doing string) {
	if line, ok := ctx.Value(activityKey{}).(*store.ActivityHandle); ok {
		line.By(actor)
		line.Update(actor + " " + doing)
	}
}

// setComputer says where they do it, for the list of computers.
func setComputer(ctx context.Context, id string) {
	if line, ok := ctx.Value(activityKey{}).(*store.ActivityHandle); ok {
		line.On(id)
	}
}
