package project

import (
	"context"

	"github.com/TKrisee/slop-machine/internal/bench"
	"github.com/TKrisee/slop-machine/internal/store"
)

type activityKey struct{}

// activityScope is the line that shows an agent, or the app, at work.
type activityScope struct {
	*store.ActivityHandle
	actor string
}

func (e *Engine) activity(ctx context.Context, actor, base string, channels ...string) (context.Context, func()) {
	scope := &activityScope{e.cfg.Store.BeginActivity(base, channels...), actor}
	ctx = bench.WithSteps(ctx, func(doing string) func() { return scope.Step(scope.actor + doing) })
	return context.WithValue(ctx, activityKey{}, scope), scope.Clear
}

// setActor says who is on the activity line and what they do.
func setActor(ctx context.Context, actor, doing string) {
	if scope, ok := ctx.Value(activityKey{}).(*activityScope); ok {
		scope.actor = actor
		scope.Update(actor + " " + doing)
	}
}
