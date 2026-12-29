package project

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"time"

	"github.com/TKrisee/slop-machine/internal/bench"
	"github.com/TKrisee/slop-machine/internal/mcpproxy"
	"github.com/TKrisee/slop-machine/internal/runner"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

// The Tester tries an imported project out the way a customer would, while
// the Lead reads through it. Nothing waits for it. It tells the Lead in the
// chat what it found, so the start card has it, or a new card does when it
// comes later. When the project needs a program that isn't allowed yet, such as
// Unity, it tries again once the customer has allowed that for the work. A run
// is only in memory: until there is a card, a restart of the app starts a new
// one.

type testRun struct {
	projectID, channelID, request string
	folders                       []workspace.Checkout // the main folder first
	provider, model, effort       string
	computer                      string // its name, "" for the main one
	allowed                       string // what the customer has allowed since the first run
	// Guarded by activeMu.
	found *findings
	needs string // what the project must allow before the Tester can use it
	ended bool
}

// findings are what one session of the Tester's noted. A session that ended
// because its computer got out of reach leaves its own behind.
type findings struct {
	mu    sync.Mutex // held while the files of one are read, which may take long on another computer
	notes []string
	files []store.WorkerAttachment // what the notes show
}

type testerReport struct {
	Summary string  `json:"summary"`
	Needs   *string `json:"needs"`
}

func testerKey(channelID string) string { return "tester:" + channelID }

func testerID(projectID string) string { return "tester:" + projectID }

// newTest is the run an imported project starts with, or the second one once
// the project allows what the first one lacked. It is nil when none is needed.
func (e *Engine) newTest(ctx context.Context, s *projectState) *testRun {
	if s.Repository.AppCreated || s.Control != "" || s.Done {
		return nil
	}
	e.activeMu.Lock()
	before := e.tests[s.ProjectID]
	first, again := before == nil && s.Starting && s.Plan.Revision == 0, before != nil && before.ended && before.needs != ""
	e.activeMu.Unlock()
	if again {
		settings, err := e.cfg.Store.ProjectWorkspace(ctx, s.ProjectID)
		again = err == nil && settings.Access.Programs()
	}
	if !first && !again {
		return nil
	}
	e.activeMu.Lock()
	defer e.activeMu.Unlock()
	run := &testRun{projectID: s.ProjectID, channelID: s.ChannelID, request: s.Request, found: &findings{}}
	if again {
		run.allowed = before.needs
	}
	for _, member := range s.Members {
		run.folders = append(run.folders, wholeCopy(member.Repository, member.start()))
	}
	if e.tests == nil {
		e.tests = map[string]*testRun{}
	}
	e.tests[s.ProjectID] = run
	return run
}

// wholeCopy is a folder of the project with all of its submodules.
func wholeCopy(project workspace.Project, commit string) workspace.Checkout {
	folder := workspace.Checkout{Project: project, Commit: commit}
	for _, child := range project.Submodules {
		folder.Submodules = append(folder.Submodules, child.Path)
	}
	return folder
}

// testing reports whether a Tester works in folders of the project's.
func (e *Engine) testing(projectID string) bool {
	e.activeMu.Lock()
	defer e.activeMu.Unlock()
	run := e.tests[projectID]
	return run != nil && !run.ended
}

// tryOut runs the Tester and says in the chat what came of it.
func (e *Engine) tryOut(ctx context.Context, run *testRun) error {
	if err := e.testerIs(ctx, run, "running"); err != nil {
		return err
	}
	activity, clear := e.activity(ctx, "Tester", "Tester is trying out the project", run.channelID)
	text, err := e.test(activity, run)
	clear()
	e.activeMu.Lock()
	run.ended = true
	if ctx.Err() != nil {
		delete(e.tests, run.projectID) // stopped, so Resume starts a new one
	}
	found, needs := run.found, run.needs
	e.activeMu.Unlock()
	found.mu.Lock()
	notes, files := found.notes, found.files
	found.mu.Unlock()
	settle, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	defer e.testerIs(settle, run, "offline")
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		slog.Warn("The Tester could not finish", "project", run.projectID, "error", err)
		text = "I couldn't try out your project here. The work goes on without it."
		if len(notes) != 0 {
			text = "I couldn't finish trying out your project, so there may be more to find."
		}
	}
	post := store.ChatPost{ProjectID: run.projectID, From: testerID(run.projectID), Text: text, Files: files}
	if len(notes) != 0 {
		post.To, post.Text = "Lead", text+"\n- "+strings.Join(notes, "\n- ")
	}
	if needs != "" { // for the Lead to plan with
		post.To, post.Detail = "Lead", "The project needs outside_sandbox: "+needs+"."
		post.Text += "\n\nIf you want me to try again, set “Access level” to Medium in this project's Settings."
	}
	_, _, err = e.say(ctx, post)
	return err
}

func (e *Engine) testerIs(ctx context.Context, run *testRun, state string) error {
	return e.cfg.Store.UpdateMember(ctx, store.Member{ID: testerID(run.projectID), ProjectID: run.projectID, Name: "Tester", Kind: "tester",
		Provider: run.provider, Model: run.model, Effort: run.effort, Computer: run.computer, State: state, Doing: "trying out the project"})
}

// test is the Tester's one turn, on a computer that is chosen like a part's.
// When that one gets out of reach, another one starts over.
func (e *Engine) test(ctx context.Context, run *testRun) (text string, err error) {
	need := bench.Demand{}
	if run.allowed != "" {
		need.Access = store.AccessMedium
	}
	for {
		moved := e.computersChanged()
		on, err := e.chooseFor(ctx, run.projectID, need, nil, true)
		if err != nil {
			return "", err
		}
		if !on.Until.IsZero() {
			select {
			case <-moved:
			case <-time.After(time.Until(on.Until)):
			case <-ctx.Done():
				return "", ctx.Err()
			}
			continue
		}
		if on.ID == "" {
			return "", fmt.Errorf("no computer can do it now: %s", strings.Join(on.Why, "; "))
		}
		if text, err = e.testOn(ctx, run, on.Computer); !errors.Is(err, bench.ErrAway) {
			return text, err
		}
	}
}

func (e *Engine) testOn(ctx context.Context, run *testRun, on bench.Computer) (string, error) {
	var report testerReport
	found := &findings{}
	e.activeMu.Lock()
	run.found = found
	e.activeMu.Unlock()
	err := e.visit(ctx, on, run.projectID, run.folders, nil, tryLimit, bench.Seat{Role: "tester", Member: testerID(run.projectID), Tools: []mcpproxy.Internal{found.tool()}}, func(ctx context.Context, place bench.Place, channel runner.Channel) (bool, error) {
		setComputer(ctx, on.ID)
		run.provider, run.model, run.effort = bench.Choice(channel, "")
		if run.computer = ""; on.ID != store.MainComputer {
			run.computer = on.Name
		}
		if err := e.testerIs(ctx, run, "running"); err != nil {
			return false, err
		}
		input := "Try out the project in " + place.Tree().Path + "."
		if roots := place.Tree().SiblingFolders(); len(roots) != 0 {
			input += " Its other folders, read-only: " + strings.Join(roots, ", ") + "."
		}
		input += "\nWhat the customer asked for is only for you to know what matters to them and which language they write. Others do that work:\n" + run.request
		if run.allowed != "" {
			input += "\n\nYou have tried it before, without " + run.allowed + ". The customer has allowed that now, so try what you couldn't."
		}
		err := e.ask(ctx, channel, nil, "Tester", input, &report)
		// Only the main computer goes by the project's access level.
		if err == nil && report.Needs != nil && !place.Programs() && on.ID == store.MainComputer {
			e.activeMu.Lock()
			run.needs = strings.TrimSpace(*report.Needs)
			e.activeMu.Unlock()
		}
		return false, err
	})
	return report.Summary, err
}

// visit has an agent do one thing on a computer, in folders of the project
// that go with everything in them, except for the warm folders there when do
// returns true (bench.Finish). Closing the channel ends what it started.
func (e *Engine) visit(ctx context.Context, on bench.Computer, projectID string, folders []workspace.Checkout, programs []string, limit time.Duration, seat bench.Seat,
	do func(context.Context, bench.Place, runner.Channel) (keep bool, err error)) error {
	if on.ID == store.MainComputer {
		if err := e.cfg.AdmitWork(folders[0].Project.Folder); err != nil {
			return err
		}
	}
	job := bench.Job{Project: projectID, Folders: folders, Warm: true}
	tree, err := on.Bench.Folder(ctx, job)
	if err != nil {
		return err
	}
	keep := false
	defer func() {
		ending, err := context.WithoutCancel(ctx), error(nil)
		if keep {
			err = on.Bench.Finish(ending, tree)
		}
		if err = errors.Join(err, on.Bench.Drop(ending, projectID, tree)); err != nil && !errors.Is(err, bench.ErrAway) {
			slog.Warn("Slop Machine couldn't clear away a copy of a project that was only tried out", "project", projectID, "computer", on.Name, "error", err)
		}
	}()
	tryInstall(ctx, on.Bench, tree, programs)
	place, err := on.Bench.Sit(ctx, job, tree)
	if err != nil {
		return err
	}
	ctx, cancel := tryFor(e.cfg.Gate.Admit(ctx), limit) // the first copy on another computer may take long to get there
	defer cancel()
	channel, err := place.Open(ctx, seat)
	if err != nil {
		return err
	}
	defer bench.Close(channel)
	keep, err = do(ctx, place, channel)
	return err
}

// tool takes the Tester's findings one by one, so a run that ends
// early has still told what it found.
func (f *findings) tool() mcpproxy.Internal {
	return mcpproxy.Internal{
		Name: "note_finding", Description: "Note one thing that is broken or confusing, as soon as you have seen it. The customer reads it.",
		InputSchema: map[string]any{
			"type": "object", "additionalProperties": false, "required": []string{"finding"},
			"properties": map[string]any{
				"finding": map[string]any{"type": "string", "minLength": 1, "description": "One or two short sentences in plain words: what happens, and what it means for the people who use it."},
				"files":   filesArgument,
			},
		},
		Handle: func(ctx context.Context, args json.RawMessage) (string, error) {
			var in struct {
				Finding string
				Files   []string
			}
			if err := json.Unmarshal(args, &in); err != nil || strings.TrimSpace(in.Finding) == "" {
				return "", errors.New("give the finding in plain words")
			}
			f.mu.Lock()
			defer f.mu.Unlock()
			files, err := bench.Files(ctx, in.Files, f.files...)
			if err != nil {
				return "", err
			}
			f.notes, f.files = append(f.notes, strings.TrimSpace(in.Finding)), files
			return "Noted.", nil
		},
	}
}
