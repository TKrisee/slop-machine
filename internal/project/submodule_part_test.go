package project

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/TKrisee/slop-machine/internal/checks"
	"github.com/TKrisee/slop-machine/internal/githubpr"
	"github.com/TKrisee/slop-machine/internal/gittest"
	"github.com/TKrisee/slop-machine/internal/runner"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

// submodulePart is the provider of one worker that edits the scene and both
// submodules, and a Lead that reviews the changed submodules and accepts.
// roles records each session's role.
type submodulePart struct {
	roles []string
	round int
	moved func() // the operator's commit while the worker runs
}

func (r *submodulePart) provider() scriptedRunner {
	return func(_ context.Context, opts runner.SessionOptions) (runner.Channel, error) {
		r.roles = append(r.roles, opts.Role)
		round, moved := r.round, r.moved
		return scriptedChannel(func(ctx context.Context, turn runner.TurnOptions) (*runner.Turn, error) {
			switch opts.Role {
			case "worker":
				if opts.WritableRoot != opts.CWD {
					return nil, fmt.Errorf("worker did not receive the parent scope")
				}
				if _, err := os.Stat(filepath.Join(opts.CWD, "unused", ".git")); !os.IsNotExist(err) {
					return nil, fmt.Errorf("unused submodule was materialized")
				}
				edits := map[string]string{"scene.txt": "art/asset.txt audio/asset.txt\n", "art/asset.txt": "updated art\n", "audio/asset.txt": "updated audio\n"}
				if round == 2 {
					edits = map[string]string{"scene.txt": "Second scene revision\n", "art/asset.txt": "second art\n"}
				}
				for path, content := range edits {
					if err := os.WriteFile(filepath.Join(opts.CWD, path), []byte(content), 0600); err != nil {
						return nil, err
					}
				}
				if err := callRunCheck(ctx, opts); err != nil {
					return nil, err
				}
				if moved != nil {
					moved()
				}
				return jsonTurn(workerReport{Status: "done", Summary: "The scene uses the updated assets."})
			case "lead":
				rereview := round == 2 && strings.HasPrefix(turn.Input, "Operator follow-up")
				if opts.WritableRoot != "" || !rereview && (!strings.Contains(turn.Input, "Submodule art: pointer") ||
					round != 2 && !strings.Contains(turn.Input, "Submodule audio: pointer")) {
					return nil, fmt.Errorf("lead did not receive the changed read-only submodule review entries")
				}
				accepted := &review{Milestone: 1, Revision: 1, Verdict: "accept", Summary: "The scene and assets are ready."}
				if round == 2 {
					accepted.Milestone, accepted.Revision = 2, 2
				}
				return jsonTurn(leadTurn{Done: true, Review: accepted})
			}
			return nil, fmt.Errorf("unexpected role %s", opts.Role)
		}), nil
	}
}

// submoduleMilestone attaches a folder with three submodules and plans one
// part that changes the scene and two of them. It returns the submodules'
// commits.
func submoduleMilestone(t *testing.T, fake *submodulePart) (*Engine, *projectState, map[string]string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	parent := filepath.Join(root, "project")
	pins := gittest.SubmoduleParent(t, parent, "art", "audio", "unused")
	plan, goal := initialPlan()
	plan.Parts = plan.Parts[:1]
	plan.Parts[0].Submodules, plan.Parts[0].Narrow = []string{"art", "audio"}, true
	plan.Parts[0].Check = checkSpec{Timeout: 20, Command: `test "$(cat art/asset.txt)" = "updated art" && test "$(cat audio/asset.txt)" = "updated audio" && test "$(cat scene.txt)" = "art/asset.txt audio/asset.txt"`}
	engine, state, _ := attachFolder(t, root, parent, plan, goal, fake.provider())
	return engine, state, pins
}

// A part that the Lead lists again goes on with its work, also what isn't
// committed yet: in its folder when only what it may write there changes, and in
// a new one when it needs other submodules. What it could change before stays open.
func TestAPartListedAgainKeepsItsWork(t *testing.T) {
	t.Parallel()
	e, s, _ := submoduleMilestone(t, &submodulePart{})
	t.Cleanup(func() { e.drops.Here(s.ProjectID) }) // of the folder that its work moves out of
	try := func(writable, readable []string) (workspace.Worktree, error) {
		t.Helper()
		next := s.Plan
		next.Parts, next.Changes = slices.Clone(next.Parts), planChanges{Cancel: []string{s.Plan.Parts[0].ID}}
		next.Parts[0].Submodules, next.Parts[0].ReadSubmodules = writable, readable
		applyRevision(s, next)
		if err := e.projectPlan(t.Context(), s); err != nil {
			t.Fatal(err)
		}
		b, err := e.prepareWavePart(t.Context(), s, s.Plan.Parts[0])
		return b.tree, err
	}
	begin := func(writable, readable []string) workspace.Worktree {
		t.Helper()
		tree, err := try(writable, readable)
		if err != nil {
			t.Fatal(err)
		}
		return tree
	}
	has := func(tree workspace.Worktree, writable []string, files ...string) {
		t.Helper()
		for _, file := range files {
			if text, err := os.ReadFile(filepath.Join(tree.Path, file)); err != nil || string(text) != "begun\n" {
				t.Errorf("what was done in %s isn't there: %q, %v", file, text, err)
			}
		}
		if got := slices.Sorted(slices.Values(tree.Writable())); !slices.Equal(got, writable) {
			t.Errorf("its worker can change %q", got)
		}
	}
	first := begin([]string{"art"}, []string{"audio"})
	for _, file := range []string{"scene.txt", "art/asset.txt"} {
		gittest.Write(t, first.Path, file, "begun\n")
	}
	same := begin([]string{"art", "audio"}, nil)
	if !sameFolder(same, first) || len(s.left) != 0 {
		t.Fatalf("it went on in %s, not in %s", same.Path, first.Path)
	}
	has(same, []string{"art", "audio"}, "scene.txt", "art/asset.txt")
	gittest.Write(t, same.Path, "audio/asset.txt", "begun\n")
	// The Lead hears of what can't go along, and nothing is lost.
	gittest.Write(t, same.Path, ".env", "KEY=1\n")
	if _, err := try([]string{"unused"}, []string{"art"}); !errors.Is(err, errBlocked) || !strings.Contains(err.Error(), ".env") {
		t.Fatalf("a file with a key: %v", err)
	}
	if back := begin([]string{"art", "audio"}, nil); !sameFolder(back, first) {
		t.Fatal("its worker can't go back and take the file out")
	}
	if err := os.Remove(filepath.Join(same.Path, ".env")); err != nil {
		t.Fatal(err)
	}
	// The app was stopped in the middle of a check, which had changed a file.
	if _, err := e.cfg.Workspaces.BeginCheck(t.Context(), same, "Part"); err != nil {
		t.Fatal(err)
	}
	gittest.Write(t, same.Path, "scene.txt", "by the check\n")
	other := begin(nil, []string{"unused", "art"})
	if sameFolder(other, first) {
		t.Fatal("its folder doesn't have the other submodule")
	}
	// Its worker and the check before the delivery go by the plan.
	if part := s.Plan.Parts[0]; !slices.Equal(part.Submodules, []string{"art", "audio"}) || !slices.Equal(part.ReadSubmodules, []string{"unused"}) {
		t.Errorf("the plan has %q to write in and %q to read", part.Submodules, part.ReadSubmodules)
	}
	has(other, []string{"art", "audio"}, "scene.txt", "art/asset.txt", "audio/asset.txt")
	if _, err := os.Stat(filepath.Join(other.Path, "unused/asset.txt")); err != nil {
		t.Error(err)
	}
	// It is cancelled, and a later plan lists it again.
	for _, file := range []string{"scene.txt", "art/asset.txt"} {
		gittest.Write(t, other.Path, file, "begun\n\n")
	}
	part := s.Plan.Parts[0]
	next := s.Plan
	next.Parts = nil
	applyRevision(s, next)
	e.dropCopy(t.Context(), s, other)
	e.drops.Here(s.ProjectID)
	next.Parts = []partSpec{part}
	applyRevision(s, next)
	b, err := e.prepareWavePart(t.Context(), s, part)
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range []string{"scene.txt", "art/asset.txt"} {
		if text, err := os.ReadFile(filepath.Join(b.tree.Path, file)); err != nil || string(text) != "begun\n\n" {
			t.Errorf("the last of its work in %s isn't there: %q, %v", file, text, err)
		}
	}
}

// The operator commits to their branch before the first candidate exists:
// Git re-applies the milestone onto it, the app checks it again and delivers
// the folder with the submodules the one worker changed.
func TestMilestoneReappliesWhenBranchMovesBeforeFirstCandidate(t *testing.T) {
	t.Parallel()
	fake := &submodulePart{}
	engine, state, pins := submoduleMilestone(t, fake)
	parent := state.Repository.Folder
	var checked []string
	engine.cfg.Checks = shellChecks{merged: func(r checks.Request) { checked = append(checked, r.TreeID) }}
	var operator string
	fake.moved = func() { operator = gittest.Commit(t, parent, gittest.Files{"operator.txt": "operator\n"}) }
	if err := engine.executeMilestone(t.Context(), state); err != nil {
		t.Fatal(err)
	}
	if !state.Done || strings.Join(fake.roles, ",") != "worker,lead" {
		t.Fatalf("expected one worker and one review: done=%v roles=%v", state.Done, fake.roles)
	}
	expectDelivered(t, parent, "operator.txt")
	if !slices.Contains(checked, gittest.Git(t, parent, "rev-parse", "HEAD")) || gittest.Git(t, parent, "rev-parse", "HEAD^") != operator {
		t.Fatalf("the re-applied milestone was not checked and delivered on the operator's commit: %v", checked)
	}
	for name, old := range pins {
		got := gittest.Git(t, filepath.Join(parent, name), "rev-parse", "HEAD")
		want := gittest.Git(t, parent, "rev-parse", "HEAD:"+name)
		if got != want || (got == old) != (name == "unused") {
			t.Fatalf("unexpected delivered gitlink for %s", name)
		}
	}
	if data, err := os.ReadFile(filepath.Join(parent, "scene.txt")); err != nil || string(data) != "art/asset.txt audio/asset.txt\n" {
		t.Fatalf("delivered parent scene missing: %v", err)
	}
}

// Changed submodules go online before the project that records them.
func TestChangedSubmodulesAreMergedFirst(t *testing.T) {
	t.Parallel()
	engine, state, pins := submoduleMilestone(t, &submodulePart{})
	parent := state.Repository.Folder
	github := goOnline(t, engine, filepath.Dir(parent))
	for _, path := range []string{"", "art", "audio", "unused"} {
		folder, name := filepath.Join(parent, path), "example/"+cmp.Or(path, "app")+".git"
		sshRemote(t, github.root, folder, name)
		followOnline(t, folder, "ssh://git@github.com/"+name)
	}
	if err := engine.executeMilestone(t.Context(), state); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(github.merged, " "); !state.Done || got != "art#1 audio#2 app#3" && got != "audio#1 art#2 app#3" {
		t.Fatalf("merged %q", got)
	}
	if body := github.opened[2].Body; !strings.Contains(body, "https://github.com/example/") {
		t.Fatalf("the project's pull request doesn't link the submodule's: %s", body)
	}
	for name, old := range pins {
		online := filepath.Join(github.root, "example", name+".git")
		recorded := gittest.Git(t, filepath.Join(github.root, "example/app.git"), "rev-parse", "main:"+name)
		if gittest.Git(t, online, "merge-base", recorded, "main") != recorded || (recorded == old) != (name == "unused") {
			t.Fatalf("main records %s for %s, which isn't in its main", recorded, name)
		}
		if gittest.Git(t, filepath.Join(parent, name), "rev-parse", "HEAD") != recorded {
			t.Fatalf("the folder's %s isn't what is online", name)
		}
	}
}

// A submodule that changes again while the checks of its first change run goes
// online as a whole before the project records it.
func TestTheProjectNeverRecordsASubmoduleThatIsNotOnline(t *testing.T) {
	t.Parallel()
	engine, state, _ := submoduleMilestone(t, &submodulePart{})
	parent := state.Repository.Folder
	github := goOnline(t, engine, filepath.Dir(parent))
	github.checks = githubpr.ChecksPending
	for _, path := range []string{"", "art", "audio", "unused"} {
		folder, name := filepath.Join(parent, path), "example/"+cmp.Or(path, "app")+".git"
		sshRemote(t, github.root, folder, name)
		followOnline(t, folder, "ssh://git@github.com/"+name)
	}
	if err := engine.executeMilestone(t.Context(), state); err != nil {
		t.Fatal(err)
	}
	integrateFiles(t, engine.cfg.Workspaces, state.Repository, gittest.Files{"art/more.txt": "more\n", "audio/more.txt": "more\n"}, "art", "audio")
	// Somebody adds to a submodule's branch, and the next milestone begins.
	art, clone := filepath.Join(github.root, "example/art.git"), t.TempDir()
	gittest.Git(t, clone, "clone", "--quiet", "--template=", "--branch="+gittest.Git(t, art, "for-each-ref", "--format=%(refname:short)", "refs/heads/slop-machine"), art, ".")
	gittest.Commit(t, clone, gittest.Files{"theirs.txt": "theirs\n"})
	gittest.Git(t, clone, "push", "--quiet", "origin", "HEAD")
	state.BranchMode.Number++
	github.checks = githubpr.ChecksPassed
	engine.publish(t.Context(), state, func(step func() error) error { return step() })
	for _, name := range []string{"art", "audio"} {
		online := filepath.Join(github.root, "example", name+".git")
		recorded := gittest.Git(t, filepath.Join(github.root, "example/app.git"), "rev-parse", "main:"+name)
		if gittest.Git(t, online, "merge-base", recorded, "main") != recorded || gittest.Git(t, online, "show", "main:more.txt") != "more" {
			t.Fatalf("main records %s for %s, which isn't online; merged %q", recorded, name, github.merged)
		}
	}
}

// On other hosts Git alone brings each submodule into its own main before the
// project's records it. Where one is protected, the project waits too.
func TestSubmodulesGoFirstOnAnyGitHost(t *testing.T) {
	t.Parallel()
	engine, state, _ := submoduleMilestone(t, &submodulePart{})
	parent := state.Repository.Folder
	root := filepath.Dir(parent)
	goOnline(t, engine, root)
	engine.cfg.PullRequests = noGitHub{t}
	for _, path := range []string{"", "art", "audio", "unused"} {
		folder, name := filepath.Join(parent, path), "example/"+cmp.Or(path, "app")+".git"
		sshRemote(t, root, folder, name)
		followOnline(t, folder, "ssh://git@host.example/"+name)
	}
	art, audio, app := filepath.Join(root, "example/art.git"), filepath.Join(root, "example/audio.git"), filepath.Join(root, "example/app.git")
	clone := t.TempDir() // others work in a submodule too, which the project doesn't take in
	gittest.Git(t, clone, "clone", "--quiet", "--template=", art, ".")
	gittest.Commit(t, clone, gittest.Files{"theirs.txt": "theirs\n"})
	gittest.Git(t, clone, "push", "--quiet", "origin", "HEAD")
	gittest.Hook(t, audio, "update", `[ "$1" != refs/heads/main ]`)
	before := gittest.Git(t, app, "rev-parse", "main")
	if err := engine.executeMilestone(t.Context(), state); err != nil {
		t.Fatal(err)
	}
	if gittest.Git(t, app, "rev-parse", "main") != before || !state.BranchMode.Left {
		t.Fatal("the project records a submodule's commit that isn't in its main")
	}
	gittest.Hook(t, audio, "update", "")
	engine.publish(t.Context(), state, func(step func() error) error { return step() })
	for name, want := range map[string]string{"art": "main^1", "audio": "main", "unused": "main"} {
		if recorded, there := gittest.Git(t, app, "rev-parse", "main:"+name), gittest.Git(t, filepath.Join(root, "example", name+".git"), "rev-parse", want); recorded != there {
			t.Errorf("main records %s for %s, where %s is %s", recorded, name, want, there)
		}
	}
	gittest.Git(t, art, "cat-file", "-e", "main:theirs.txt")
	if state.BranchMode.Left || gittest.Git(t, app, "rev-parse", "main") == before {
		t.Error("the project isn't online")
	}
}
