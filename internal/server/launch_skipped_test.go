package server

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"strings"
	"testing"

	"github.com/TKrisee/slop-machine/internal/store"
)

type manualLaunchRecorder struct {
	targets []store.LaunchTarget
	running store.LaunchResult
	err     error
}

func (r *manualLaunchRecorder) Launch(_ context.Context, target store.LaunchTarget) (store.LaunchResult, error) {
	r.targets = append(r.targets, target)
	return store.LaunchResult{}, r.err
}

func (r *manualLaunchRecorder) Stop(string) { r.running = store.LaunchResult{} }

func (r *manualLaunchRecorder) Status(string) store.LaunchResult { return r.running }

func TestExplicitlySkippedCheckPreviewRequiresManualLaunch(t *testing.T) {
	ctx := t.Context()
	st := openStore(t, nil)
	folder := t.TempDir()
	project, _, err := st.CreateProject(ctx, "", store.ProjectInput{Name: "Fixture", Folder: folder})
	if err != nil {
		t.Fatal(err)
	}
	handler := newHandler(t, st, "127.0.0.1:61000")
	controller := &manualLaunchRecorder{}
	handler.Launches = controller
	cookie := signIn(t, handler)
	input := store.DeliveryInput{ProjectID: project.ID,
		Commit: "candidate", Title: "Ready", Milestone: 1, Total: 2,
		Launch: &store.LaunchSpec{Kind: "open", Path: "site/index.html"}, MergedCheckSkipped: true}
	if _, err := st.SaveDelivery(ctx, input); err != nil {
		t.Fatal(err)
	}
	snapshot := apiCall(t, handler, cookie, "GET", "/api/snapshot", "", 200)
	if !strings.Contains(snapshot.Body.String(), `"launch":{"kind":"open","label":"Open project","mergedCheckSkipped":true}`) ||
		len(controller.targets) != 0 {
		t.Fatal("latest skipped-check launch preview missing or auto-launched")
	}
	command := fmt.Sprintf(`{"projectId":%q}`, project.ID)
	apiCall(t, handler, cookie, "POST", "/api/launch", command, 200)
	if len(controller.targets) != 1 || !controller.targets[0].MergedCheckSkipped {
		t.Fatal("manual launch did not use latest explicit skipped-check receipt")
	}
	input.Commit, input.Launch.Path = "packed", "Finished/2026-01-02 Game/Tower.app"
	if _, err := st.SaveDelivery(ctx, input); err != nil {
		t.Fatal(err)
	}
	controller.targets, controller.err = nil, fmt.Errorf("launch file is missing: %w", fs.ErrNotExist)
	if said := apiCall(t, handler, cookie, "POST", "/api/launch", command, 409).Body.String(); !strings.Contains(said, "Tower.app isn't in your project folder any more") {
		t.Fatalf("a finished file that is gone: %s", said)
	}
	controller.targets, controller.err = nil, errors.New("no screen")
	if said := apiCall(t, handler, cookie, "POST", "/api/launch", command, 409).Body.String(); !strings.Contains(said, "2026-01-02 Game") {
		t.Fatalf("where it is, when it can't be opened: %s", said)
	}
	input.Commit, input.Milestone, input.MergedCheckSkipped, input.Launch = "newer", 2, false, nil
	if _, err := st.SaveDelivery(ctx, input); err != nil {
		t.Fatal(err)
	}
	apiCall(t, handler, cookie, "POST", "/api/launch", command, 404)
	if len(controller.targets) != 1 {
		t.Fatal("latest unknown check reused the previous launch")
	}
	// The app of the milestone before runs on, and can still be stopped.
	controller.running = store.LaunchResult{Running: true, URL: "http://127.0.0.1:4000"}
	if snapshot := apiCall(t, handler, cookie, "GET", "/api/snapshot", "", 200).Body.String(); !strings.Contains(snapshot, `"launch":{"kind":"run","label":"","running":true,"url":"http://127.0.0.1:4000"}`) {
		t.Fatalf("the page doesn't know what runs: %s", snapshot)
	}
	if apiCall(t, handler, cookie, "POST", "/api/launch/stop", command, 200); controller.running.Running {
		t.Fatal("it still runs")
	}
}
