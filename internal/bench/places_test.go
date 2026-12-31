package bench

import (
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"

	"github.com/TKrisee/slop-machine/internal/store"
)

const gigabyte = 1 << 30

// Commands that may take long take turns, and others don't wait for them.
func TestLongCommandsWaitForRoomOnTheComputer(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		places := NewPlaces()
		l := &Local{cfg: &Config{Places: places}}
		places.Set(store.Limits{}, 2, 64*gigabyte)
		leave := l.room(t.Context(), time.Hour)
		l.room(t.Context(), longCommand)()
		began, started := time.Now(), make(chan func(), 3)
		next := func() { started <- l.room(t.Context(), time.Hour) }
		go next()
		synctest.Wait()
		if len(started) != 0 {
			t.Fatal("a second long command didn't wait")
		}
		leave()
		leave = <-started
		go next()
		(<-started)()
		if waited := time.Since(began); waited != longestWait {
			t.Fatalf("a command waited %v", waited)
		}
		// Within the operator's limits none starts without a place.
		places.Set(store.Limits{Cores: 2}, 8, 64*gigabyte)
		go next()
		go next()
		time.Sleep(5 * longestWait)
		synctest.Wait()
		if len(started) != 0 {
			t.Fatal("a long command went over the limit")
		}
		places.Set(store.Limits{Cores: 4}, 8, 64*gigabyte) // one more place
		second := <-started
		synctest.Wait()
		if len(started) != 0 {
			t.Fatal("both began")
		}
		places.Set(store.Limits{Cores: 2}, 8, 64*gigabyte) // who runs goes on
		second()
		synctest.Wait()
		if len(started) != 0 {
			t.Fatal("a long command began over the lower limit")
		}
		leave()
		(<-started)()
	})
}

func TestPlacesGoByTheProcessorTheMemoryAndTheLimits(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		limits      store.Limits
		cores       int
		memory      uint64
		turns, long int // 0 turns are without a limit
	}{
		{store.Limits{}, 10, 64 * gigabyte, 0, 5},
		{store.Limits{}, 28, 32 * gigabyte, 0, 6}, // many cores, but not the memory for as many
		{store.Limits{}, 1, 2 * gigabyte, 0, 1},
		{store.Limits{Cores: 6}, 10, 64 * gigabyte, 3, 3},
		{store.Limits{MemoryGB: 16}, 10, 64 * gigabyte, 5, 3},
		{store.Limits{Cores: 1, MemoryGB: 4}, 10, 64 * gigabyte, 1, 1},
		{store.Limits{Cores: 12, MemoryGB: 99}, 10, 64 * gigabyte, 0, 5}, // it had more before
	} {
		p := NewPlaces()
		p.Set(c.limits, c.cores, c.memory)
		turns := p.turns.all
		if !p.limited {
			turns = 0
		}
		if turns != c.turns || p.long.all != c.long {
			t.Errorf("%+v: %d turns and %d long commands", c, turns, p.long.all)
		}
	}
}

// A worker's turn waits for its place, and gives up when the project is paused.
func TestAWorkersTurnWaitsWithinTheLimits(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		p := NewPlaces()
		for range 20 {
			if _, err := p.turn(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		p = NewPlaces()
		p.Set(store.Limits{MemoryGB: 4}, 8, 64*gigabyte)
		if room := p.Room(); room != 1 {
			t.Fatalf("room for %v", room)
		}
		leave, err := p.turn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		var shown []string
		paused := make(chan struct{})
		ended := make(chan error, 1)
		go func() {
			ctx := WithSteps(WithPause(t.Context(), paused), func(doing string) func() { shown = append(shown, doing); return func() {} })
			_, err := p.turn(ctx)
			ended <- err
		}()
		synctest.Wait()
		if len(ended) != 0 || len(shown) != 1 || p.Room() >= 0 {
			t.Fatalf("it doesn't wait: %q, room %v", shown, p.Room())
		}
		close(paused)
		if err := <-ended; !errors.Is(err, ErrPaused) {
			t.Fatal(err)
		}
		stopped, stop := context.WithCancel(t.Context())
		stop()
		if _, err := p.turn(stopped); !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
		leave()
		if room := p.Room(); room != 1 {
			t.Fatalf("room for %v after everyone left", room)
		}
	})
}

// Only workers wait: a Reviewer's time would run out meanwhile. And one who has
// only waited hasn't tried anything yet.
func TestOnlyWorkersWaitWithinTheLimits(t *testing.T) {
	t.Parallel()
	b := newTestBench(t)
	b.allow(store.AccessMedium)
	b.cfg.Places = NewPlaces()
	b.cfg.Places.Set(store.Limits{Cores: 2}, 8, 64*gigabyte)
	at := b.sit("true")
	leave, err := b.cfg.Places.turn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer leave()
	paused := make(chan struct{})
	close(paused)
	ctx, untried := Untried(WithPause(t.Context(), paused))
	for role, want := range map[string]error{"worker": ErrPaused, "reviewer": nil, "tester": nil, "ready": nil} {
		channel, err := at.Open(t.Context(), Seat{Role: role})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := channel.(*session).places.turn(ctx); !errors.Is(err, want) {
			t.Errorf("%s: %v", role, err)
		}
	}
	if untried() == nil {
		t.Error("waiting counts as trying")
	}
}
