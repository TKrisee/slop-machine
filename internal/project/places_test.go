package project

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"testing"

	"github.com/TKrisee/slop-machine/internal/store"
)

// A project with its own limit has that many places, and the others share what
// is left. All together never have more than the limit for all.
func TestEachProjectKeepsToItsWorkerLimit(t *testing.T) {
	t.Parallel()
	e, s, _ := checkedDelivery(t)
	ctx, own := t.Context(), s.ProjectID
	other, _, err := e.cfg.Store.CreateProject(ctx, "", store.ProjectInput{Name: "Other", Folder: filepath.Join(t.TempDir(), "other")})
	if err != nil {
		t.Fatal(err)
	}
	limit := func(all, one int) {
		t.Helper()
		if _, err := e.cfg.Store.UpdateSettingsWithCatalog(ctx, store.SettingsPatch{WorkerLimit: &all, ProjectWorkers: map[string]int{own: one}}, nil); err != nil {
			t.Fatal(err)
		}
		if err := e.changePlaces(ctx, func(*places) {}); err != nil {
			t.Fatal(err)
		}
	}
	take := func(ctx context.Context, project string) <-chan func() {
		in := make(chan func(), 1)
		go func() {
			at, err := e.getInLine(ctx, project)
			if err = errors.Join(err, at.wait(ctx)); errors.Is(err, context.Canceled) {
				at.leave()
				in <- nil
				return
			} else if err != nil {
				t.Error(err)
			}
			in <- at.leave
		}()
		return in
	}
	line := func(want int) {
		t.Helper()
		waitFor(t, "the line", func() bool {
			e.places.mu.Lock()
			defer e.places.mu.Unlock()
			return len(e.places.waiting) == want
		})
	}
	limit(3, 1)
	<-take(ctx, own)
	leave := <-take(ctx, other.ID)
	<-take(ctx, other.ID)
	second := take(ctx, own)
	line(1)
	third := take(ctx, other.ID)
	line(2)
	given, giveUp := context.WithCancel(ctx)
	up := take(given, own)
	line(3)
	giveUp()
	if <-up != nil {
		t.Fatal("a place for work that is over")
	}
	line(2)
	limit(4, 2) // the others still share two
	<-second
	line(1)
	leave()
	<-third
	limit(2, 1)
	take(ctx, own)
	take(ctx, other.ID)
	line(2)
}

// A higher limit lets the next worker start beside those that are at it.
func TestAHigherLimitReachesARunningBuild(t *testing.T) {
	t.Parallel()
	long, both := make(chan struct{}), make(chan struct{})
	finish := sync.OnceFunc(func() { close(long) })
	defer finish()
	var working sync.WaitGroup
	working.Add(2)
	p := pausableParts(t, 2, func(string) error {
		working.Done()
		<-long
		return nil
	}, "p-one", "p-two")
	limit := func(workers int) {
		t.Helper()
		if _, err := p.db.UpdateSettingsWithCatalog(t.Context(), store.SettingsPatch{ProjectWorkers: map[string]int{p.state.ProjectID: workers}}, nil); err != nil {
			t.Fatal(err)
		}
	}
	limit(1)
	ctx := runEngine(t, p.engine)
	waitFor(t, "the part in line", func() bool {
		p.engine.places.mu.Lock()
		defer p.engine.places.mu.Unlock()
		return len(p.engine.places.waiting) == 1 && p.engine.places.taken[p.state.ProjectID] == 1
	})
	limit(2)
	go func() { working.Wait(); close(both) }()
	select {
	case <-both:
	case <-ctx.Done():
		t.Fatal("the part waited for the long one")
	}
	finish()
	waitFor(t, "the delivery", func() bool { return loadState(t, p.engine, p.state.ChannelID).Done })
}

// A place that comes free in the moment the work it goes to ends stays free.
func TestAPlaceGivenToWorkThatEndsIsFreeAgain(t *testing.T) {
	t.Parallel()
	e, s, _ := checkedDelivery(t)
	limitWorkers(t, e, 1)
	for range 30 {
		first, err := e.getInLine(t.Context(), "")
		if err != nil {
			t.Fatal(err)
		}
		at, err := e.getInLine(t.Context(), s.ProjectID)
		if err != nil {
			t.Fatal(err)
		}
		ctx, end := context.WithCancel(t.Context())
		over := make(chan startedPart, 1)
		go func() { over <- e.startPart(ctx, s, s.Plan.Parts[0], "", at) }()
		first.leave()
		end()
		<-over
		at.leave()
		if n := e.places.taken[s.ProjectID]; n != 0 {
			t.Fatalf("%d places are still taken", n)
		}
	}
}
