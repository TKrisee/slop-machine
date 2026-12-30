package project

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/TKrisee/slop-machine/internal/bench"
	"github.com/TKrisee/slop-machine/internal/credential"
	"github.com/TKrisee/slop-machine/internal/credential/credentialtest"
	"github.com/TKrisee/slop-machine/internal/githubpr"
	"github.com/TKrisee/slop-machine/internal/gittest"
	"github.com/TKrisee/slop-machine/internal/runner"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

// noGitHub fails the test on any GitHub API call (only github.com
// remotes use it).
type noGitHub struct{ t *testing.T }

func (g noGitHub) Find(context.Context, githubpr.Repository, string, string) (githubpr.PullRequest, error) {
	g.t.Error("GitHub Find called")
	return githubpr.PullRequest{}, githubpr.ErrRefused
}
func (g noGitHub) Open(context.Context, githubpr.Request) (githubpr.PullRequest, error) {
	g.t.Error("GitHub Open called")
	return githubpr.PullRequest{}, githubpr.ErrRefused
}
func (g noGitHub) Checks(context.Context, githubpr.Repository, string) (githubpr.Checks, error) {
	g.t.Error("GitHub Checks called")
	return "", githubpr.ErrRefused
}
func (g noGitHub) Merge(context.Context, githubpr.Repository, githubpr.PullRequest, string) error {
	g.t.Error("GitHub Merge called")
	return githubpr.ErrRefused
}
func (g noGitHub) Feedback(context.Context, githubpr.Repository, githubpr.PullRequest, string) (string, error) {
	g.t.Error("GitHub Feedback called")
	return "", githubpr.ErrRefused
}

// anyRemoteRunner is one worker that writes the milestone's file and runs
// its check, and a Lead that accepts.
func anyRemoteRunner(current *int) scriptedRunner {
	return func(_ context.Context, opts runner.SessionOptions) (runner.Channel, error) {
		milestone := *current
		return scriptedChannel(func(ctx context.Context, turn runner.TurnOptions) (*runner.Turn, error) {
			switch opts.Role {
			case "worker":
				name := fmt.Sprintf("m%d.txt", milestone)
				if err := os.WriteFile(filepath.Join(opts.CWD, name), []byte("done\n"), 0600); err != nil {
					return nil, err
				}
				if err := callRunCheck(ctx, opts); err != nil {
					return nil, err
				}
				return jsonTurn(workerReport{Status: "done", Summary: "Wrote " + name})
			case "lead":
				accepted := &review{Milestone: milestone, Revision: milestone, Verdict: "accept", Summary: "Milestone ready."}
				return jsonTurn(leadTurn{Done: true, Review: accepted})
			}
			return nil, fmt.Errorf("unexpected role %s", opts.Role)
		}), nil
	}
}

type anyRemoteProject struct {
	engine *Engine
	state  *projectState
	fake   scriptedRunner
	// milestone is the milestone the fake works on
	milestone *int
	db        *store.Store
	folder    string
}

// newAnyRemoteProject attaches a one-commit repository. remote returns the
// remote URL to configure given the fixture root; nil is no remote.
func newAnyRemoteProject(t *testing.T, push bool, remote func(root string) string) anyRemoteProject {
	t.Helper()
	ctx := t.Context()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	folder := filepath.Join(root, "project")
	gittest.Repo(t, folder, gittest.Files{"README.md": "seed\n"})
	if remote != nil {
		url := remote(root)
		gittest.Git(t, folder, "remote", "add", "origin", url)
		gittest.Git(t, folder, "config", "branch.main.remote", "origin")
		gittest.Git(t, folder, "config", "branch.main.merge", "refs/heads/main")
	}
	plan, goal := initialPlan()
	plan.Parts = plan.Parts[:1]
	plan.Parts[0].Requirements, plan.Parts[0].Narrow = goal.Requirements, true
	plan.Parts[0].Check = checkSpec{Timeout: 20, Command: `test "$(cat m1.txt)" = done`}
	milestone := 1
	fake := anyRemoteRunner(&milestone)
	engine, state, db := attachFolder(t, root, folder, plan, goal, fake)
	engine.cfg.PullRequests = noGitHub{t}
	if _, err := db.UpdateSettingsWithCatalog(ctx, store.SettingsPatch{AllowPush: &push}, nil); err != nil {
		t.Fatal(err)
	}
	return anyRemoteProject{engine: engine, state: state, fake: fake, milestone: &milestone, db: db, folder: folder}
}

// attachFolder attaches the Git folder under root as a project with plan,
// saved in its own store, and an engine that runs one worker at a time
// through provider.
func attachFolder(t *testing.T, root, folder string, plan plan, goal milestone, provider runner.Runner) (*Engine, *projectState, *store.Store) {
	t.Helper()
	ctx := t.Context()
	ws, err := workspace.New(filepath.Join(root, "worktrees"))
	if err != nil {
		t.Fatal(err)
	}
	repo := attachRepo(t, ws, folder)
	db, err := store.Open(filepath.Join(root, "state.sqlite3"), credential.New(credentialtest.New(), root))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	source, err := db.Send(ctx, store.SendInput{ClientID: "request", ChannelID: store.ShopID, Text: "Work on the project"})
	if err != nil {
		t.Fatal(err)
	}
	project, channel, err := db.CreateProject(ctx, source.ID, store.ProjectInput{Name: "Project", Folder: folder})
	if err != nil {
		t.Fatal(err)
	}
	state := &projectState{ProjectID: project.ID, ChannelID: channel.ID, Repository: repo,
		Plan: plan, Roadmap: []milestone{goal}, Members: []memberState{mainMember(repo, repo.InitialTip)}, Allowance: 10,
		Completed: map[string]partReceipt{}, Attempts: map[string]workspace.Worktree{}}
	engine := New(Config{Config: bench.Config{Skills: noSkills(t), Store: db, Workspaces: ws, Checks: shellChecks{},
		Runner: &testRouter{Providers: map[string]runner.Runner{"codex": provider}}}})
	serveTools(engine)
	t.Cleanup(engine.closeLeads)
	limitWorkers(t, engine, 1)
	if err := engine.save(ctx, state); err != nil {
		t.Fatal(err)
	}
	return engine, state, db
}

func (p anyRemoteProject) run(t *testing.T) {
	t.Helper()
	if err := p.engine.executeMilestone(t.Context(), p.state); err != nil {
		t.Fatal(err)
	}
	if !p.state.Done {
		t.Fatalf("milestone %d did not finish", *p.milestone)
	}
}

// next starts a second milestone the way a Lead's revision does.
func (p anyRemoteProject) next(t *testing.T) {
	t.Helper()
	next := p.state.Plan
	next.Revision, next.Milestone.Number, next.Milestone.Title = 2, 2, "Second"
	next.Parts[0].Check.Command = `test "$(cat m1.txt m2.txt)" = "$(printf 'done\ndone')"`
	p.state.Roadmap = append(p.state.Roadmap, next.Milestone)
	applyRevision(p.state, next)
	p.state.Done, p.state.Turns, p.state.Allowance = false, 0, 10
	*p.milestone = 2
	p.engine.releaseLead(p.state.ProjectID)
}

func (p anyRemoteProject) chat(t *testing.T) string {
	t.Helper()
	messages, err := p.db.FilterMessages(t.Context(), p.state.ChannelID, "", false, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var all []string
	for _, m := range messages {
		all = append(all, m.Text)
	}
	return strings.Join(all, "\n")
}

// sshRemote serves ssh URLs from bare repositories under root through the
// repository's own core.sshCommand, the way any Git host is reached.
func sshRemote(t *testing.T, root, folder, path string) {
	t.Helper()
	script := filepath.Join(root, "fake-ssh")
	body := "#!/bin/sh\n# simple variant: $1 is the host, $2 the remote command\ncd '" + root + "' || exit 1\n" +
		"exec sh -c \"$(printf '%s' \"$2\" | sed -e \"s|^git-|git |\" -e \"s|'/|'|\")\"\n"
	if err := os.WriteFile(script, []byte(body), 0700); err != nil {
		t.Fatal(err)
	}
	bare := filepath.Join(root, path)
	if err := os.MkdirAll(filepath.Dir(bare), 0700); err != nil {
		t.Fatal(err)
	}
	gittest.Git(t, root, "clone", "--quiet", "--bare", "--template=", folder, bare)
	gittest.Git(t, folder, "config", "core.sshCommand", filepath.ToSlash(script))
	gittest.Git(t, folder, "config", "ssh.variant", "simple")
}

// appBranch is the app's own branch online, "" when there is none.
func (p *onlineProject) appBranch(t *testing.T) string {
	t.Helper()
	return gittest.Git(t, p.online, "for-each-ref", "--format=%(refname:short)", "refs/heads/slop-machine")
}

func (p *onlineProject) look(t *testing.T) {
	t.Helper()
	p.engine.publish(t.Context(), p.state, func(step func() error) error { return step() })
}

// Git alone brings the finished work into main on any host, with nothing left
// beside it, also when somebody else is faster.
func TestFinishedWorkGoesIntoMainOnAnyGitHost(t *testing.T) {
	t.Parallel()
	p := newOnlineProject(t, "ssh://git@gitlab.example/team/app.git")
	p.engine.cfg.PullRequests = noGitHub{t}
	p.run(t)
	if gittest.Git(t, p.online, "rev-parse", "main") != gittest.Git(t, p.folder, "rev-parse", "HEAD") || p.appBranch(t) != "" {
		t.Fatalf("online are\n%s", gittest.Git(t, p.online, "for-each-ref"))
	}
	clone := t.TempDir()
	gittest.Git(t, clone, "clone", "--quiet", "--template=", p.online, ".")
	gittest.Commit(t, clone, gittest.Files{"theirs.txt": "theirs\n"})
	gittest.Hook(t, p.folder, "pre-push", `[ -e "`+filepath.ToSlash(clone)+`/pushed" ] && exit
touch "`+filepath.ToSlash(clone)+`/pushed"
unset GIT_DIR GIT_PREFIX
git -C "`+filepath.ToSlash(clone)+`" push --quiet origin HEAD:main`)
	p.next(t)
	p.run(t)
	expectDelivered(t, p.folder, "m1.txt", "m2.txt")
	if files := gittest.Git(t, p.online, "ls-tree", "--name-only", "main"); files != "README.md\nm1.txt\nm2.txt\ntheirs.txt" || p.appBranch(t) != "" {
		t.Fatalf("main holds %q beside %q:\n%s", files, p.appBranch(t), p.chat(t))
	}
	if chat := p.chat(t); strings.Count(chat, "merged into main online") != 2 || strings.Contains(chat, "pull request") || strings.Contains(chat, "may not") {
		t.Fatalf("the chat says:\n%s", chat)
	}
}

// Where main is protected, the work waits beside it on one branch, and the
// customer reads once what they can do. The app goes on trying.
func TestWorkWaitsBesideAProtectedMain(t *testing.T) {
	t.Parallel()
	p := newOnlineProject(t, "ssh://git@gitlab.example/team/app.git")
	before := gittest.Git(t, p.online, "rev-parse", "main")
	gittest.Hook(t, p.online, "update", `[ "$1" != refs/heads/main ] || { echo "GitLab: $3 may not go into a protected branch." >&2; exit 1; }`)
	p.run(t)
	branch := p.appBranch(t)
	first := gittest.Git(t, p.online, "rev-parse", branch)
	if first != gittest.Git(t, p.folder, "rev-parse", "HEAD") {
		t.Fatal("the folder doesn't have the commit that is online")
	}
	integrateFiles(t, p.engine.cfg.Workspaces, p.state.Repository, gittest.Files{"newer.txt": "newer\n"})
	p.look(t)
	waits := "they wait there on the branch " + branch
	if said := p.said(t, waits); len(said) != 1 || said[0].TargetMemberID != "" || !strings.Contains(said[0].Detail, "may not go into a protected branch") {
		t.Fatalf("said %+v", said)
	}
	if text, _ := p.engine.leadChat(t.Context(), p.state, nil); !strings.Contains(text, waits) {
		t.Fatalf("the Lead reads: %s", text)
	}
	p.next(t)
	p.run(t)
	expectDelivered(t, p.folder, "m1.txt", "m2.txt")
	if p.appBranch(t) != branch || gittest.Git(t, p.online, "rev-parse", branch+"~2") != first || gittest.Git(t, p.online, "rev-parse", "main") != before {
		t.Fatal("the second milestone doesn't go on where the first one waits")
	}
	gittest.Hook(t, p.online, "update", "")
	// The customer merges it there, as the chat says, and more is finished.
	clone := t.TempDir()
	gittest.Git(t, clone, "clone", "--quiet", "--template=", p.online, ".")
	gittest.Git(t, clone, "merge", "--quiet", "--no-ff", "-m", "Merge the app's branch", "origin/"+branch)
	gittest.Git(t, clone, "push", "--quiet", "origin", "HEAD")
	integrateFiles(t, p.engine.cfg.Workspaces, p.state.Repository, gittest.Files{"newest.txt": "newest\n"})
	p.look(t)
	if gittest.Git(t, p.online, "ls-tree", "--name-only", "main", "newest.txt") == "" || p.state.BranchMode.Left {
		t.Fatalf("the work still waits:\n%s", p.chat(t))
	}
}

// Pull requests are an extra on GitHub: without them Git alone merges there
// too, and the customer reads once how to have them.
func TestWithoutPullRequestsGitAloneMergesOnGitHub(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		refuse error
		text   string
	}{
		"no sign-in": {githubpr.ErrSignedOut, "sign in to GitHub"},
		"no access":  {githubpr.ErrNotAllowed, "press Choose repos"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newOnlineProject(t, onGitHub)
			p.github.refuse = tc.refuse
			p.run(t)
			p.next(t)
			p.run(t)
			if files := gittest.Git(t, p.online, "ls-tree", "--name-only", "main"); files != "README.md\nm1.txt\nm2.txt" || p.appBranch(t) != "" || len(p.github.opened) != 0 {
				t.Fatalf("main holds %q beside %q:\n%s", files, p.appBranch(t), p.chat(t))
			}
			if said := p.said(t, tc.text); len(said) != 1 {
				t.Fatalf("said %+v", said)
			}
		})
	}
}

func TestLocalDeliveryWithoutRemoteOrPushing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		push bool
		url  func(root string) string
	}{
		{"pushing on, no remote", true, nil},
		{"pushing on, branch without an upstream", true, func(string) string { return "https://github.com/example/app.git" }},
		{"pushing off, GitHub remote", false, func(string) string { return "https://github.com/example/app.git" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newAnyRemoteProject(t, tc.push, tc.url)
			if tc.push && tc.url != nil {
				gittest.Git(t, p.folder, "branch", "--unset-upstream")
			}
			before := gittest.Git(t, p.folder, "rev-parse", "HEAD")
			p.run(t)
			first := p.state.Plan.Milestone.Title
			p.next(t)
			p.state.Plan.Parts[0].CommitTitle = "feat: add the second file" // the repository has a form for titles
			p.run(t)
			if titles := gittest.Git(t, p.folder, "log", "-2", "--format=%s"); titles != "feat: add the second file\n"+first {
				t.Fatalf("the milestones' commits: %q", titles)
			}
			if gittest.Git(t, p.folder, "rev-parse", "HEAD^^") != before || gittest.Git(t, p.folder, "status", "--porcelain") != "" {
				t.Fatal("both milestones were not delivered into the operator's branch")
			}
			for _, name := range []string{"m1.txt", "m2.txt"} {
				if _, err := os.Stat(filepath.Join(p.folder, name)); err != nil {
					t.Fatal(err)
				}
			}
			if chat := strings.ToLower(p.chat(t)); strings.Contains(chat, "pull request") || strings.Contains(chat, "online") {
				t.Fatalf("local delivery talks about pushing:\n%s", chat)
			}
		})
	}
}
