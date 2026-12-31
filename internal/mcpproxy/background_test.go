package mcpproxy

import (
	"context"
	"testing"
	"time"
)

// longCall is a tool whose work ends when the test says so.
type longCall struct {
	Background
	t    *testing.T
	end  chan string
	gone chan struct{} // closed when the work was cancelled
	late <-chan time.Time
}

func newLongCall(t *testing.T) *longCall {
	return &longCall{t: t, end: make(chan string), gone: make(chan struct{})}
}

func (l *longCall) start(ctx context.Context) (string, error) {
	select {
	case text := <-l.end:
		return text, nil
	case <-ctx.Done():
		close(l.gone)
		return "", ctx.Err()
	}
}

// call runs one call beside the test.
func (l *longCall) call(ctx context.Context, wait bool) <-chan string {
	start := l.start
	if wait {
		start = nil
	}
	return l.tool(ctx, "slow", wait, start)
}

func (l *longCall) tool(ctx context.Context, name string, join bool, start func(context.Context) (string, error)) <-chan string {
	said := make(chan string, 1)
	go func() {
		text, err := l.Run(ctx, name, join, "early", l.late, start)
		if err != nil {
			text = "error: " + err.Error()
		}
		said <- text
	}()
	return said
}

func (l *longCall) says(said <-chan string, want string) {
	l.t.Helper()
	select {
	case got := <-said:
		if got != want {
			l.t.Fatalf("the call returned %q, want %q", got, want)
		}
	case <-time.After(5 * time.Second):
		l.t.Fatalf("the call didn't return %q", want)
	}
}

func (l *longCall) waits(said <-chan string) {
	l.t.Helper()
	select {
	case got := <-said:
		l.t.Fatalf("the call returned %q instead of waiting", got)
	case <-time.After(50 * time.Millisecond):
	}
}

func TestAMessageDoesNotEndTheWork(t *testing.T) {
	l := newLongCall(t)
	defer l.Open(t.Context())()
	first := l.call(t.Context(), false)
	l.waits(first)
	handed := l.Message()
	l.says(first, "early")
	l.says(l.call(t.Context(), true), "early") // until the message is handed over
	handed()
	rest := l.call(t.Context(), true)
	l.waits(rest)
	l.says(l.call(t.Context(), false), "error: wait for the current worker command to finish")
	l.says(l.tool(t.Context(), "other", true, l.start), "error: wait for the current worker command to finish") // not this one's result
	l.end <- "result"
	l.says(rest, "result")
	l.says(l.call(t.Context(), true), "error: no command is running")
}

// A call that would last too long returns, and the work goes on.
func TestACallThatLastsTooLongReturnsEarly(t *testing.T) {
	l := newLongCall(t)
	defer l.Open(t.Context())()
	late := make(chan time.Time, 1)
	l.late = late
	first := l.call(t.Context(), false)
	l.waits(first)
	late <- time.Now()
	l.says(first, "early")
	rest := l.call(t.Context(), true)
	l.waits(rest)
	l.end <- "result"
	l.says(rest, "result")
}

// A message handed over with one of several calls that the agent made at once
// is read only when all of them have returned.
func TestAMessageEndsTheCallAfterIt(t *testing.T) {
	l := newLongCall(t)
	defer l.Open(t.Context())()
	l.Message()()
	l.says(l.call(t.Context(), false), "early")
	rest := l.call(t.Context(), true)
	l.waits(rest)
	l.end <- "result"
	l.says(rest, "result")
}

func TestWorkEndsWithItsTurnOrAGivenUpCall(t *testing.T) {
	l := newLongCall(t)
	l.says(l.call(t.Context(), false), "error: this tool is available only in the active worker turn")
	closeTurn := l.Open(t.Context())
	first := l.call(t.Context(), false)
	l.waits(first)
	l.Message()()
	l.says(first, "early")
	closeTurn()
	<-l.gone

	l = newLongCall(t)
	defer l.Open(t.Context())()
	ctx, giveUp := context.WithCancel(t.Context())
	first = l.call(ctx, false)
	l.waits(first)
	giveUp()
	<-l.gone
	l.says(first, "error: context canceled")
}

// Several calls wait for the operator at once, beside a command. A message, or
// the end of a call's time, sets one aside, and the same call gets its answer later.
func TestCallsWaitForTheOperator(t *testing.T) {
	l := newLongCall(t)
	defer l.Open(t.Context())()
	answers := map[string]chan string{"add": make(chan string), "remove": make(chan string)}
	ask := func(call string, limit time.Duration) <-chan string {
		said := make(chan string, 1)
		go func() {
			text, err := l.Ask(t.Context(), call, limit, func(ctx context.Context) (string, error) {
				select {
				case text := <-answers[call]:
					return text, nil
				case <-ctx.Done():
					return "", ctx.Err()
				}
			})
			if said <- text; err != nil {
				t.Errorf("%s: %q %v", call, text, err)
			}
		}()
		return said
	}
	command := l.call(t.Context(), false)
	add, remove := ask("add", time.Hour), ask("remove", time.Hour)
	l.waits(command)
	l.waits(add)
	answers["remove"] <- "allowed"
	l.says(remove, "allowed")
	handed := l.Message()
	l.says(command, "early")
	l.says(add, "")
	handed()
	l.says(ask("add", time.Millisecond), "")
	answers["add"] <- "denied" // while the agent is at something else
	l.says(ask("add", time.Hour), "denied")

	// An answer is for one call, however many the agent makes at once.
	first, second := ask("add", time.Hour), ask("add", time.Hour)
	l.waits(first)
	answers["add"] <- "allowed"
	answers["add"] <- "denied"
	if one, other := <-first, <-second; one == other {
		t.Fatalf("one answer counted twice: %q", one)
	}
}
