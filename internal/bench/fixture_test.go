package bench

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"path/filepath"
	"testing"

	"github.com/TKrisee/slop-machine/internal/checks"
	"github.com/TKrisee/slop-machine/internal/gittest"
	"github.com/TKrisee/slop-machine/internal/mcpproxy"
	"github.com/TKrisee/slop-machine/internal/runner"
	"github.com/TKrisee/slop-machine/internal/skills"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

func TestMain(m *testing.M) { gittest.Main(m) }

// testBench is this computer's bench with one project. Its provider keeps how
// each session is opened, and answers its turns with turn.
type testBench struct {
	*Local
	t       *testing.T
	project string
	repo    workspace.Project
	opens   []runner.SessionOptions
	turn    func(ctx context.Context, opts runner.SessionOptions, input string) (*runner.Turn, error)
}

func newTestBench(t *testing.T) *testBench {
	t.Helper()
	root := t.TempDir()
	db, err := store.Open(filepath.Join(root, "store.sqlite3"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	git, err := workspace.New(filepath.Join(root, "worktrees"))
	if err != nil {
		t.Fatal(err)
	}
	repo, err := git.Create(t.Context(), filepath.Join(root, "project"))
	if err != nil {
		t.Fatal(err)
	}
	project, _, err := db.CreateProject(t.Context(), "", store.ProjectInput{Name: "Tool", Folder: repo.Folder})
	library, skillsErr := skills.Open(filepath.Join(root, "library"), nil)
	if err := errors.Join(err, skillsErr); err != nil {
		t.Fatal(err)
	}
	b := &testBench{t: t, project: project.ID, repo: repo}
	b.Local = New(&Config{Store: db, Workspaces: git, Skills: library, Runner: b})
	return b
}

func (b *testBench) Open(_ context.Context, opts runner.SessionOptions) (runner.Channel, error) {
	b.opens = append(b.opens, opts)
	return testChannel(func(ctx context.Context, turn runner.TurnOptions) (*runner.Turn, error) {
		return b.turn(ctx, opts, turn.Input)
	}), nil
}

func (*testBench) Close() error { return nil }

func (b *testBench) allow(access store.Access) {
	b.t.Helper()
	if _, err := b.cfg.Store.UpdateProjectSettings(b.t.Context(), b.project, nil, nil, &access, nil); err != nil {
		b.t.Fatal(err)
	}
}

// sit makes a copy for a part, with the project's other folders beside it.
func (b *testBench) sit(command string, siblings ...workspace.Project) *place {
	b.t.Helper()
	job := Job{Project: b.project, Part: "one", Folders: []workspace.Checkout{{Project: b.repo, Commit: b.repo.InitialTip}}, Subject: "Part", Check: command, TimeLimit: longCommand}
	for _, sibling := range siblings {
		job.Folders = append(job.Folders, workspace.Checkout{Project: sibling, Commit: sibling.InitialTip})
	}
	tree, err := b.Folder(b.t.Context(), job)
	if err != nil {
		b.t.Fatal(err)
	}
	at, err := b.Sit(b.t.Context(), job, tree)
	if err != nil {
		b.t.Fatal(err)
	}
	return at.(*place)
}

// inTurn is the context of a tool call by an agent that works in folder.
func inTurn(t *testing.T, folder string) (context.Context, workplace) {
	at := workplace{folders: []string{folder}, temp: t.TempDir(), commands: new(mcpproxy.Background)}
	t.Cleanup(at.commands.Open(t.Context()))
	return context.WithValue(t.Context(), workplaceKey{}, at), at
}

// testChecks stands in for the installed check executor.
type testChecks func(checks.Request) (checks.Result, error)

func (f testChecks) Run(_ context.Context, req checks.Request) (checks.Result, error) { return f(req) }

func (f testChecks) RunWorkerCommand(_ context.Context, req checks.Request) (checks.Result, error) {
	return f(req)
}

type testChannel func(context.Context, runner.TurnOptions) (*runner.Turn, error)

func (f testChannel) Start(ctx context.Context, turn runner.TurnOptions) (*runner.Turn, error) {
	return f(ctx, turn)
}

func (testChannel) Close(context.Context) error { return nil }

// answers is a turn that ends with the answer and with outcome, or completed.
func answers(answer any, outcome string, images ...string) (*runner.Turn, error) {
	data, err := json.Marshal(answer)
	events := make(chan runner.Event, 2)
	events <- runner.Event{Kind: runner.EventFinal, Data: data}
	events <- runner.Event{Kind: runner.EventEnd, Outcome: cmp.Or(outcome, runner.OutcomeCompleted), GeneratedImages: images}
	return &runner.Turn{Events: events}, err
}

func redTile(t *testing.T) []byte {
	t.Helper()
	var data bytes.Buffer
	raster := image.NewRGBA(image.Rect(0, 0, 2, 2))
	raster.Set(0, 0, color.RGBA{R: 220, A: 255})
	if err := png.Encode(&data, raster); err != nil {
		t.Fatal(err)
	}
	return data.Bytes()
}
