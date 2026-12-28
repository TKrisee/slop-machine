package runner

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"
)

var (
	ErrProviderUnavailable  = errors.New("provider unavailable")
	ErrChannelPolicyChanged = errors.New("cost policy changed; reopen the channel before dispatch")
)

// LimitError is a provider that takes no new turn before its usage resets.
type LimitError struct {
	Provider, Reason string
	Also             []string // others that could have taken the turn, out of usage as well
}

func (e *LimitError) Error() string { return e.Provider + " " + e.Reason }

type routedChannel struct {
	Channel
	options  SessionOptions
	validate func(context.Context, SessionOptions) error
}

// Routed is a session that says what it was opened with, and that asks
// validate before each turn whether that still holds.
func Routed(channel Channel, options SessionOptions, validate func(context.Context, SessionOptions) error) Channel {
	return &routedChannel{channel, options, validate}
}

func (c *routedChannel) Start(ctx context.Context, opts TurnOptions) (*Turn, error) {
	started := time.Now()
	if err := c.validate(ctx, c.options); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrTurnNotDispatched, err)
	}
	turn, err := c.Channel.Start(ctx, opts)
	if err == nil {
		about := []any{"role", cmp.Or(c.options.As, c.options.Role), "model", c.options.Provider + ":" + c.options.Model, "effort", c.options.Effort, "folder", c.options.CWD}
		slog.Debug("turn started", about...)
		go func() {
			<-turn.done
			slog.Debug("turn ended", append(about, "took", time.Since(started).Round(time.Second), "outcome", turn.outcome, "why", turn.why)...)
		}()
	}
	return turn, err
}

// Choice is the provider, model and effort the session runs on.
func (c *routedChannel) Choice() (provider, model, effort string) {
	return c.options.Provider, c.options.Model, c.options.Effort
}
