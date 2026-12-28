package mcpproxy

import (
	"context"
	"errors"
	"sync"
	"time"
)

// Background runs an agent's long calls, only during its turn: commands one at a
// time, and beside them what waits for the operator to allow a call. An agent
// reads a message only between two calls. So when one comes, the running call
// returns early and its work goes on; a later call gets the result.
type Background struct {
	mu       sync.Mutex
	turn     context.Context
	works    map[string]*work // running, or ended with a result nobody has taken yet: the command by "", what waits by its call
	coming   int              // messages on their way to the agent
	unread   bool             // one came since a call last returned
	returned chan struct{}    // closed while calls have to return early
}

type work struct {
	tool   string
	done   chan struct{}
	cancel context.CancelFunc
	text   string
	err    error
}

// Open takes calls for a turn, until the returned function ends the turn and
// the work that still runs.
func (b *Background) Open(ctx context.Context) func() {
	turn, cancel := context.WithCancel(ctx)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.turn, b.works, b.unread = turn, map[string]*work{}, false
	return func() {
		cancel()
		b.mu.Lock()
		last := b.works
		b.turn, b.works = nil, nil
		b.mu.Unlock()
		for _, work := range last {
			<-work.done
		}
	}
}

// Message has calls return early until the agent can have read the message.
// The returned function says that the message was handed over.
func (b *Background) Message() func() {
	if b == nil {
		return func() {}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.coming, b.unread = b.coming+1, true
	b.signal()
	return func() {
		b.mu.Lock()
		defer b.mu.Unlock()
		b.coming--
		b.signal()
	}
}

// signal opens or closes the channel to match what waits.
func (b *Background) signal() {
	if b.returned == nil {
		b.returned = make(chan struct{})
	}
	open := true
	select {
	case <-b.returned:
		open = false
	default:
	}
	switch waits := b.coming > 0 || b.unread; {
	case waits && open:
		close(b.returned)
	case !waits && !open:
		b.returned = make(chan struct{})
	}
}

// Run starts a tool's work and waits for it. With join it waits for that
// tool's work that still runs instead, and a nil start only does that. early is
// what the agent reads when a message ends the call first. The work ends with
// the turn, or with a call that is given up while it waits.
func (b *Background) Run(ctx context.Context, tool string, join bool, early string, start func(context.Context) (string, error)) (string, error) {
	b.mu.Lock()
	current, running := b.works[""], false
	if current != nil {
		select {
		case <-current.done:
		default:
			running = true
		}
	}
	switch {
	case b.turn == nil || b.turn.Err() != nil:
		b.mu.Unlock()
		return "", errNoTurn
	case running && (!join || current.tool != tool):
		b.mu.Unlock()
		return "", errors.New("wait for the current worker command to finish")
	case start == nil && (current == nil || current.tool != tool):
		b.mu.Unlock()
		return "", errors.New("no command is running")
	case !running && start != nil:
		current = b.begin(ctx, "", start)
		current.tool = tool
	}
	b.mu.Unlock()
	if ended, _ := b.await(ctx, "", current, nil); !ended {
		return early, nil
	}
	return current.text, current.err
}

// Ask starts what waits for the operator's answer to a call and waits for it, at
// most for the time given; "" is none yet. The same call made again waits for that
// answer too, which counts for one of them.
func (b *Background) Ask(ctx context.Context, call string, limit time.Duration, start func(context.Context) (string, error)) (string, error) {
	late := time.After(limit)
	for {
		b.mu.Lock()
		if b.turn == nil || b.turn.Err() != nil {
			b.mu.Unlock()
			return "", errNoTurn
		}
		current := b.works[call]
		if current == nil {
			current = b.begin(ctx, call, start)
		}
		b.mu.Unlock()
		switch ended, own := b.await(ctx, call, current, late); {
		case !ended:
			return "", nil
		case own:
			return current.text, current.err
		}
	}
}

// Forget drops the answer to a call that was decided without it.
func (b *Background) Forget(call string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.works, call)
}

var errNoTurn = errors.New("this tool is available only in the active worker turn")

// begin starts work, which ends with the turn. The caller holds mu.
func (b *Background) begin(ctx context.Context, name string, start func(context.Context) (string, error)) *work {
	ctx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	begun := &work{done: make(chan struct{}), cancel: cancel}
	b.works[name] = begun
	stop := context.AfterFunc(b.turn, cancel)
	go func() {
		defer close(begun.done)
		defer cancel()
		defer stop()
		begun.text, begun.err = start(ctx)
	}()
	return begun
}

// await waits for work to end, and tells whether this call is the one that takes
// its result. A call that is given up ends the work.
func (b *Background) await(ctx context.Context, name string, current *work, late <-chan time.Time) (ended, own bool) {
	b.mu.Lock()
	b.signal()
	returned := b.returned
	b.mu.Unlock()
	select {
	case <-current.done:
	case <-ctx.Done():
		current.cancel()
		<-current.done
	case <-late:
		return false, false
	case <-returned:
		b.mu.Lock()
		defer b.mu.Unlock()
		b.unread = false
		b.signal()
		return false, false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if own = b.works[name] == current; own {
		delete(b.works, name)
	}
	return true, own
}
