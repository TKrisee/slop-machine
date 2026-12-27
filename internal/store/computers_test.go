package store

import (
	"errors"
	"testing"
	"time"
)

func TestProjectOnAComputerGoesWithEither(t *testing.T) {
	ctx, s := t.Context(), newStore(t)
	a, _ := newProject(t, s, "First")
	b, _ := newProject(t, s, "Second")
	first, second := a.ID, b.ID
	pc := Computer{ID: "pc", Name: "Studio PC", System: "windows"}
	if err := s.SaveComputer(ctx, pc); err != nil {
		t.Fatal(err)
	}
	pc.Name = "Big PC"
	if err := s.SaveComputer(ctx, pc); err != nil {
		t.Fatal(err)
	}
	on := func(change map[string]string) error {
		_, err := s.UpdateSettingsWithCatalog(ctx, SettingsPatch{ProjectComputers: change}, nil)
		return err
	}
	if err := on(map[string]string{first: "pc", second: MainComputer}); err != nil {
		t.Fatal(err)
	}
	if err := on(map[string]string{first: "nobody"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an unknown computer gave %v", err)
	}
	if err := on(map[string]string{"nothing": "pc"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an unknown project gave %v", err)
	}
	settings, err := s.Settings(ctx)
	if err != nil || settings.ProjectComputers[first] != "pc" || settings.ProjectComputers[second] != MainComputer {
		t.Fatalf("the projects run on %v, %v", settings.ProjectComputers, err)
	}
	for _, project := range []string{first, second} {
		if err := s.SaveReadiness(ctx, project, "pc", Readiness{Missing: "PHP isn't there.", At: time.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.AskAgain(ctx, "", "pc"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("asking again about no project gave %v", err)
	}
	if err := s.AskAgain(ctx, first, "pc"); err != nil {
		t.Fatal(err)
	}
	if found, err := s.ProjectReadiness(ctx, first); err != nil || len(found) != 0 {
		t.Fatalf("asking again left %v, %v", found, err)
	}
	if found, err := s.ProjectReadiness(ctx, second); err != nil || found["pc"].Missing != "PHP isn't there." {
		t.Fatalf("asking about one project changed the other: %v, %v", found, err)
	}

	if err := s.DeleteProject(ctx, second); err != nil {
		t.Fatal(err)
	}
	settings, err = s.Settings(ctx)
	if err != nil || len(settings.Computers) != 1 || settings.Computers[0].Name != "Big PC" ||
		len(settings.ProjectComputers) != 1 || settings.ProjectComputers[first] != "pc" || settings.ProjectReadiness[second] != nil {
		t.Fatalf("after removing a project: %+v, %v", settings, err)
	}
	if err := s.SaveReadiness(ctx, first, "pc", Readiness{Ready: true, At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := s.RemoveComputer(ctx, "pc"); err != nil {
		t.Fatal(err)
	}
	settings, err = s.Settings(ctx)
	if err != nil || len(settings.Computers)+len(settings.ProjectComputers)+len(settings.ProjectReadiness[first]) != 0 {
		t.Fatalf("after removing the computer: %+v, %v", settings, err)
	}
}

func TestWorkerKeepsItsComputer(t *testing.T) {
	ctx, s := t.Context(), newStore(t)
	project, _ := newProject(t, s, "First")
	part := Part{ID: "door", ProjectID: project.ID, Title: "The door", Status: "running", Milestone: 1}
	if err := s.SaveProjectPlan(ctx, project.ID, ProjectPlan{Revision: 1, Milestone: 1, Parts: []Part{part}}); err != nil {
		t.Fatal(err)
	}
	work := func() (Member, error) { return s.SetPartWorker(ctx, project.ID, part.ID, true, "", "", "") }
	worker, err := work()
	if err != nil {
		t.Fatal(err)
	}
	worker.Computer = "Studio PC"
	if err := s.UpdateMember(ctx, worker); err != nil {
		t.Fatal(err)
	}
	if worker, err = work(); err != nil || worker.Computer != "Studio PC" {
		t.Fatalf("in its next turn: %+v, %v", worker, err)
	}
}

func TestRoleOfAComputer(t *testing.T) {
	ctx, s := t.Context(), newStore(t)
	become := func(role string) error {
		_, err := s.UpdateSettingsWithCatalog(ctx, SettingsPatch{Role: &role}, nil)
		return err
	}
	if err := become("boss"); !errors.Is(err, ErrInvalid) {
		t.Fatalf("an unknown role gave %v", err)
	}
	if err := become(RoleHelper); err != nil {
		t.Fatal(err)
	}
	if err := s.SetMainComputer(ctx, &Computer{ID: "mac", Name: "Studio Mac"}); err != nil {
		t.Fatal(err)
	}
	if err := become(RoleMain); !errors.Is(err, ErrBelongs) {
		t.Fatalf("one that belongs to another became a main computer: %v", err)
	}
	if err := s.SetMainComputer(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if err := become(RoleMain); err != nil {
		t.Fatal(err)
	}
	newProject(t, s, "First")
	if err := become(RoleHelper); !errors.Is(err, ErrInUse) {
		t.Fatalf("a computer with projects became one that belongs to another: %v", err)
	}
}
