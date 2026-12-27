package store

import (
	"errors"
	"testing"
)

func TestProjectWorkerLimitsStayWithinTheLimitForAll(t *testing.T) {
	ctx, s := t.Context(), newStore(t)
	first, _ := newProject(t, s, "First")
	second, _ := newProject(t, s, "Second")
	third, _ := newProject(t, s, "Third")
	set := func(all int, own map[string]int) error {
		_, err := s.UpdateSettingsWithCatalog(ctx, SettingsPatch{WorkerLimit: &all, ProjectWorkers: own}, nil)
		return err
	}
	atOnce := func(want ...int) {
		t.Helper()
		settings, err := s.Settings(ctx)
		if err != nil {
			t.Fatal(err)
		}
		for i, id := range []string{first.ID, second.ID, third.ID} {
			if got := settings.WorkersAtOnce(id); got != want[i] {
				t.Fatalf("project %d has %d workers at once, not %d", i+1, got, want[i])
			}
		}
	}
	if err := set(10, map[string]int{first.ID: 6}); err != nil {
		t.Fatal(err)
	}
	atOnce(6, 4, 4)
	for _, tooMany := range []error{set(10, map[string]int{second.ID: 5}), set(5, nil)} {
		if !errors.Is(tooMany, ErrWorkerLimits) {
			t.Fatalf("more for the projects than for all: %v", tooMany)
		}
	}
	if set(10, map[string]int{second.ID: -1}) == nil || set(10, map[string]int{"nobody": 1}) == nil {
		t.Fatal("a limit that can't be")
	}
	if err := set(10, map[string]int{second.ID: 4}); err != nil {
		t.Fatal(err)
	}
	atOnce(6, 4, 1) // the third gets a place when one is free
	if err := set(10, map[string]int{second.ID: 0}); err != nil {
		t.Fatal(err)
	}
	atOnce(6, 4, 4)
	if err := s.DeleteProject(ctx, first.ID); err != nil {
		t.Fatal(err)
	}
	atOnce(10, 10, 10)
}
