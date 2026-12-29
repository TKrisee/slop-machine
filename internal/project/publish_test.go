package project

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TKrisee/slop-machine/internal/githubpr"
	"github.com/TKrisee/slop-machine/internal/gittest"
	"github.com/TKrisee/slop-machine/internal/runner"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

// fakeGitHub merges pull requests in the bare repositories under root, as
// GitHub does: with a merge commit, and only at the commit it is asked for.
type fakeGitHub struct {
	t      *testing.T
	root   string
	mu     sync.Mutex
	refuse error           // what it answers to a new pull request
	barred error           // what it answers to a merge
	unread error           // what it answers to a look at the checks
	checks githubpr.Checks // "" is none
	looked int             // how often the checks were read
	onOpen func()
	// unchecked is a commit that GitHub runs no checks for.
	unchecked string
	open      map[string]githubpr.PullRequest
	opened    []githubpr.Request
	merged    []string // as in "app#1"
}

func (g *fakeGitHub) Ensure(_ context.Context, r githubpr.Request) (githubpr.PullRequest, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.refuse != nil {
		return githubpr.PullRequest{}, g.refuse
	}
	key := r.Repository.Name + ":" + r.Head
	if _, ok := g.open[key]; !ok {
		if g.onOpen != nil {
			g.onOpen()
		}
		g.opened = append(g.opened, r)
		n := len(g.opened)
		g.open[key] = githubpr.PullRequest{Number: n, State: "OPEN", URL: fmt.Sprintf("https://github.com/%s/%s/pull/%d", r.Repository.Owner, r.Repository.Name, n)}
	}
	return g.open[key], nil
}

func (g *fakeGitHub) Checks(_ context.Context, _ githubpr.Repository, commit string) (githubpr.Checks, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.looked++
	if commit == g.unchecked {
		return githubpr.ChecksNone, g.unread
	}
	return g.checks, g.unread
}

func (g *fakeGitHub) Merge(_ context.Context, repo githubpr.Repository, pr githubpr.PullRequest, head string) error {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.barred != nil {
		return g.barred
	}
	bare := filepath.Join(g.root, repo.Owner, repo.Name+".git")
	for key, open := range g.open {
		if open == pr {
			branch := strings.TrimPrefix(key, repo.Name+":")
			if gittest.Git(g.t, bare, "rev-parse", branch) != head {
				return githubpr.ErrRefused
			}
			merged, err := exec.Command("git", "-C", bare, "merge-tree", "--write-tree", "main", head).Output()
			if err != nil {
				return fmt.Errorf("%w: it has conflicts", githubpr.ErrRefused)
			}
			files := strings.TrimSpace(string(merged))
			gittest.Git(g.t, bare, "update-ref", "refs/heads/main", gittest.Git(g.t, bare, "commit-tree", files, "-p", "main", "-p", head, "-m", "Merge pull request"))
			g.merged = append(g.merged, fmt.Sprintf("%s#%d", repo.Name, pr.Number))
			delete(g.open, key)
			return nil
		}
	}
	return githubpr.ErrRefused
}

func (g *fakeGitHub) Feedback(context.Context, githubpr.Repository, githubpr.PullRequest, string) (string, error) {
	return strings.Repeat("A long comment. ", 300) + "\n- check build: FAILURE", nil
}

// goOnline allows pushing and gives the engine a GitHub with the bare
// repositories under root.
func goOnline(t *testing.T, e *Engine, root string) *fakeGitHub {
	t.Helper()
	allow := true
	if _, err := e.cfg.Store.UpdateSettingsWithCatalog(t.Context(), store.SettingsPatch{AllowPush: &allow}, nil); err != nil {
		t.Fatal(err)
	}
	github := &fakeGitHub{t: t, root: root, open: map[string]githubpr.PullRequest{}}
	e.cfg.PullRequests, e.settling = github, 0
	return github
}

func followOnline(t *testing.T, folder, url string) {
	t.Helper()
	gittest.Git(t, folder, "remote", "add", "origin", url)
	gittest.Git(t, folder, "config", "branch.main.remote", "origin")
	gittest.Git(t, folder, "config", "branch.main.merge", "refs/heads/main")
}

// onlineProject is a project whose finished parts go online: its worker
// writes a file named after the part, m1.txt when it is the only one.
type onlineProject struct {
	anyRemoteProject
	github *fakeGitHub
	online string // the bare repository of its remote
	// during runs while a part's worker is at work, before it writes.
	during func(part string)
	mu     sync.Mutex
	lead   []string // the Lead's prompts
}

func newOnlineProject(t *testing.T, url string, parts ...string) *onlineProject {
	t.Helper()
	var root string
	path := url[strings.Index(url, "/")+2:]
	path = path[strings.Index(path, "/")+1:]
	p := &onlineProject{anyRemoteProject: newAnyRemoteProject(t, true, func(at string) string {
		root = at
		sshRemote(t, root, filepath.Join(root, "project"), path)
		return url
	})}
	p.online, p.github = filepath.Join(root, path), goOnline(t, p.engine, root)
	if len(parts) == 0 {
		return p
	}
	only := p.state.Plan.Parts[0]
	p.state.Plan.Parts = nil
	for i, id := range parts {
		part := only
		part.ID, part.Title, part.Check.Command = id, "Write "+id, "test -f "+id+".txt"
		if i > 0 {
			part.Dependencies = []string{parts[i-1]}
		}
		p.state.Plan.Parts = append(p.state.Plan.Parts, part)
	}
	named := regexp.MustCompile(`Your part is (p-\S+) `)
	p.engine.cfg.Runner = &testRouter{Providers: map[string]runner.Runner{"codex": scriptedRunner(func(_ context.Context, opts runner.SessionOptions) (runner.Channel, error) {
		return scriptedChannel(func(ctx context.Context, turn runner.TurnOptions) (*runner.Turn, error) {
			write := func(name, body string) (*runner.Turn, error) {
				if err := os.WriteFile(filepath.Join(opts.CWD, name), []byte(body), 0o600); err != nil {
					return nil, err
				}
				return jsonTurn(workerReport{Status: "done", Summary: "Wrote " + name + ".\nMore about it."})
			}
			if opts.Role == "lead" {
				p.mu.Lock()
				p.lead = append(p.lead, turn.Input)
				p.mu.Unlock()
				if strings.Contains(turn.Input, "say in a reply what you found") {
					return jsonTurn(leadTurn{Replies: []reply{{Text: "GitHub couldn't load a package."}}})
				}
				if !strings.Contains(turn.Input, "Review milestone ") {
					return jsonTurn(leadTurn{}) // it reads the app's messages, and says nothing
				}
				return jsonTurn(leadTurn{Done: true, Review: &review{Milestone: 1, Revision: p.state.Plan.Revision, Verdict: "accept", Summary: "Ready."}})
			}
			if rest, ok := strings.CutPrefix(turn.Input, "Resolve the merge conflicts in "); ok {
				name, _, _ := strings.Cut(rest, ". ")
				return write(name, "both\n")
			}
			id := named.FindStringSubmatch(turn.Input)[1]
			if p.during != nil {
				p.during(id)
			}
			answer, err := write(id+".txt", id+"\n")
			return answer, errors.Join(err, callRunCheck(ctx, opts))
		}), nil
	})}}
	return p
}

// run builds the milestone, with the Lead reading what the app tells it.
func (p *onlineProject) run(t *testing.T) {
	t.Helper()
	err := p.engine.executeMilestone(t.Context(), p.state)
	for ; errors.Is(err, errInputPending); err = p.engine.executeMilestone(t.Context(), p.state) {
		if err := answerChat(t, p.engine, p.state); err != nil {
			t.Fatal(err)
		}
	}
	if err != nil || !p.state.Done {
		t.Fatalf("the milestone did not finish: %v", err)
	}
}

// waitOnline waits until main has a file online.
func (p *onlineProject) waitOnline(t *testing.T, name string) {
	for end := time.Now().Add(20 * time.Second); !slices.Contains(strings.Fields(gittest.Git(t, p.online, "ls-tree", "--name-only", "main")), name); {
		if time.Now().After(end) {
			t.Errorf("%s isn't in main online", name)
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// addOnline commits a file to main online, as somebody else would.
func (p *onlineProject) addOnline(t *testing.T, name, body string) {
	clone := t.TempDir()
	gittest.Git(t, clone, "clone", "--quiet", "--template=", p.online, ".")
	gittest.Commit(t, clone, gittest.Files{name: body})
	gittest.Git(t, clone, "push", "--quiet", "origin", "HEAD:main")
}

// lookBeforeTheSecond keeps part p-two at work until the app has looked at
// GitHub's checks for p-one.
func (p *onlineProject) lookBeforeTheSecond() {
	p.during = func(part string) {
		for p.github.mu.Lock(); part == "p-two" && p.github.looked == 0; p.github.mu.Lock() {
			p.github.mu.Unlock()
			time.Sleep(20 * time.Millisecond)
		}
		p.github.mu.Unlock()
	}
}

// behind is how much of the finished work the customer's folder lacks.
func (p *onlineProject) behind() int {
	behind, _ := p.engine.OnTheWay(p.state.ProjectID)
	return behind
}

// said returns the app's messages with this text.
func (p *onlineProject) said(t *testing.T, text string) []store.Message {
	t.Helper()
	messages, err := p.db.FilterMessages(t.Context(), p.state.ChannelID, "", false, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(messages, func(m store.Message) bool { return !strings.Contains(m.Text, text) })
}

const onGitHub = "ssh://git@github.com/example/app.git"

// The details of a merge say what changed and what the Reviewer tried, as far as
// the app knows the commit.
func TestAMergeSaysWhatChanged(t *testing.T) {
	t.Parallel()
	p, _ := initialPlan()
	s := &projectState{Plan: p, Completed: map[string]partReceipt{"p-main": {Summary: "The command takes input.", Review: "The Reviewer typed three words.",
		Integration: workspace.Integration{Commit: "c2"}}}}
	// The first is of an earlier milestone, whose part had the same title.
	_, got := s.merged([]workspace.Commit{{ID: "c1", Subject: p.Parts[0].subject()}, {ID: "c2", Subject: p.Parts[0].subject()}, {ID: "c3", Subject: "Format the code"}})
	if want := "Build command\n\nBuild command\nThe command takes input.\nThe Reviewer typed three words.\n\nFormat the code"; got != want {
		t.Fatalf("got %q", got)
	}
}

// A folder that gets a milestone as one commit has the titles of its parts in
// it, where the repository has a form for them. A part that changed nothing has none.
func TestAMilestoneInOneCommitNamesItsParts(t *testing.T) {
	t.Parallel()
	p, _ := initialPlan()
	done := func(commit string) partReceipt {
		return partReceipt{Integration: workspace.Integration{Commit: commit}}
	}
	s := &projectState{Plan: p, Completed: map[string]partReceipt{"p-main": done("c1"), "p-tests": done("c2")}}
	if got := s.deliveryMessage(memberState{}); got != "Runnable tool" {
		t.Fatalf("without a form: %q", got)
	}
	p.Parts[0].CommitTitle, p.Parts[1].CommitTitle = "fix: read the input", "feat: say what is wrong"
	if got := s.deliveryMessage(memberState{}); got != "fix: read the input\n\nfeat: say what is wrong" {
		t.Fatalf("with a form: %q", got)
	}
	s.Completed["p-tests"] = done("")
	if got := s.deliveryMessage(memberState{}); got != "fix: read the input" {
		t.Fatalf("a part without a change: %q", got)
	}
}

// A finished part is in main online while the next one is still at work, with
// a pull request of its own. The customer's folder gets both with the
// milestone, as the very commits that are online, and the Lead knows.
func TestEachFinishedPartIsMergedAtOnce(t *testing.T) {
	t.Parallel()
	p := newOnlineProject(t, onGitHub, "p-one", "p-two")
	p.during = func(part string) {
		if part == "p-two" {
			p.waitOnline(t, "p-one.txt")
			if _, err := os.Stat(filepath.Join(p.folder, "p-one.txt")); err == nil {
				t.Error("the customer's folder changed during the milestone")
			}
		}
	}
	p.state.Plan.Parts[1].CommitTitle = "feat!: write the second\n\nBREAKING CHANGE: the first has to go" // the repository has a form for titles
	p.run(t)
	if got := strings.Join(p.github.merged, " "); got != "app#1 app#2" {
		t.Fatalf("merged %q", got)
	}
	if second := p.github.opened[1]; second.Title != "feat!: write the second" || second.Body != "- **feat!: write the second**: Wrote p-two.txt.\n" {
		t.Fatalf("the pull request with a title of the repository's form: %+v", second)
	}
	if first := p.github.opened[0]; first.Title != "Write p-one" || first.Body != "- **Write p-one**: Wrote p-one.txt.\n" || first.Base != "main" {
		t.Fatalf("the pull request: %+v", first)
	}
	p.waitOnline(t, "p-two.txt")
	expectDelivered(t, p.folder, "p-one.txt", "p-two.txt")
	if titles := gittest.Git(t, p.online, "log", "--format=%B", "main"); !strings.Contains(titles, "\nfeat!: write the second\n\nBREAKING CHANGE: the first has to go\n") {
		t.Fatalf("the commits online:\n%s", titles)
	}
	if gittest.Git(t, p.online, "merge-base", "main", gittest.Git(t, p.folder, "rev-parse", "HEAD")) != gittest.Git(t, p.folder, "rev-parse", "HEAD") {
		t.Fatal("the folder has commits that aren't online")
	}
	for _, part := range []string{"p-one", "p-two"} {
		if said := p.said(t, "“Write "+part+"” is merged into main online, [#"); len(said) != 1 {
			t.Fatalf("the merge of %s was said %d times:\n%s", part, len(said), p.chat(t))
		} else if said[0].Detail != "Write "+part+"\nWrote "+part+".txt.\nMore about it." {
			t.Fatalf("the details of the merge of %s: %q", part, said[0].Detail)
		}
	}
	review := p.lead[len(p.lead)-1]
	if !strings.Contains(review, "All finished parts are merged.") || !strings.Contains(review, "The customer's own project folder doesn't have these yet.") || !strings.Contains(review, "- feat!: write the second") {
		t.Fatalf("the Lead isn't told where the work is:\n%s", review)
	}
	if text := p.engine.whereWorkIs(t.Context(), p.state); !strings.Contains(text, "The customer's own project folder has all finished parts.") {
		t.Fatalf("after the delivery the Lead reads: %s", text)
	}
}

// A finished part's check never runs again once it is online, so its copy goes
// while the others still build, also one no other part builds on.
func TestTheCopyOfAPartThatIsOnlineGoes(t *testing.T) {
	t.Parallel()
	p := newOnlineProject(t, onGitHub, "p-one", "p-two")
	p.state.Plan.Parts[1].Dependencies = nil
	limitWorkers(t, p.engine, 2)
	p.during = func(part string) {
		if part != "p-two" {
			return
		}
		p.waitOnline(t, "p-one.txt")
		p.state.mu.Lock()
		folder := p.state.Completed["p-one"].Attempt.Path
		p.state.mu.Unlock()
		if slices.Contains(p.state.liveCopies(), folder) {
			t.Error("a start of the app would keep the copy")
		}
		for end := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
			if _, err := os.Stat(folder); folder != "" && errors.Is(err, os.ErrNotExist) {
				return
			}
			if time.Now().After(end) {
				t.Errorf("the copy of the finished part stays: %q", folder)
				return
			}
		}
	}
	p.run(t)
	expectDelivered(t, p.folder, "p-one.txt", "p-two.txt")
}

// What others put online comes into the work, an agent brings a clash
// together, and the Lead hears of it.
func TestWhatOthersPutOnlineComesIn(t *testing.T) {
	t.Parallel()
	p := newOnlineProject(t, onGitHub, "p-one", "p-two")
	p.during = func(part string) {
		if part == "p-one" {
			p.addOnline(t, "p-one.txt", "theirs\n")
			p.addOnline(t, "other.txt", "other\n")
		} else {
			p.waitOnline(t, "p-one.txt")
		}
	}
	p.run(t)
	expectDelivered(t, p.folder, "p-one.txt", "p-two.txt", "other.txt")
	if got := gittest.Git(t, p.online, "show", "main:p-one.txt"); got != "both" {
		t.Fatalf("the clash became %q", got)
	}
	if said := p.said(t, "Others changed main online."); len(said) == 0 || said[0].TargetMemberID != leadID(p.state.ProjectID) || said[0].Detail == "" {
		t.Fatalf("the Lead didn't hear of it: %+v", said)
	}
}

// When GitHub doesn't let the app merge, the reason is in the chat once, the
// milestone still reaches the customer's folder, and the app tries again by
// itself, also after the project's last milestone.
func TestWhatCannotBeMergedIsSaidOnceAndTriedAgain(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		refuse  error
		barred  error
		unread  error
		checks  githubpr.Checks
		text    string
		detail  string
		forLead bool
	}{
		"no access":     {refuse: githubpr.ErrNotAllowed, text: "press Choose repos", detail: "a permission is missing"},
		"no answer":     {refuse: githubpr.ErrRefused, text: "couldn't open a pull request for the finished tasks", detail: "could not perform"},
		"may not merge": {barred: githubpr.ErrNotAllowed, text: "doesn't let the app merge pull request [#1]", detail: "a permission is missing"},
		"may not read":  {unread: githubpr.ErrNotAllowed, text: "doesn't let the app read the checks of pull request [#1]", detail: "a permission is missing"},
		"no sign-in":    {refuse: githubpr.ErrSignedOut, text: "sign in to GitHub"},
		"failed checks": {checks: githubpr.ChecksFailed, text: "checks failed on pull request [#1]", detail: "- check build: FAILURE", forLead: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newOnlineProject(t, onGitHub, "p-one", "p-two")
			p.github.refuse, p.github.barred, p.github.unread, p.github.checks = tc.refuse, tc.barred, tc.unread, tc.checks
			times := 1
			if tc.forLead { // the second part can be the repair of the first
				times = 2
				p.lookBeforeTheSecond()
			}
			p.run(t)
			expectDelivered(t, p.folder, "p-one.txt", "p-two.txt")
			said := p.said(t, tc.text)
			if len(said) != times || !strings.Contains(said[0].Detail, tc.detail) || (said[0].TargetMemberID == leadID(p.state.ProjectID)) != tc.forLead {
				t.Fatalf("said %+v", said)
			}
			if text, _ := p.engine.leadChat(t.Context(), p.state, nil); !strings.Contains(text, "Not merged yet:\n- Write p-one\n- Write p-two") {
				t.Fatalf("the Lead reads: %s", text)
			}
			p.github.mu.Lock()
			p.github.refuse, p.github.barred, p.github.unread, p.github.checks = nil, nil, nil, ""
			p.github.mu.Unlock()
			ctx, stop := context.WithCancel(t.Context())
			done := make(chan error, 1)
			go func() { done <- p.engine.Run(ctx) }()
			p.engine.LookOnline() // the operator comes back from GitHub
			p.waitOnline(t, "p-two.txt")
			for end := time.Now().Add(20 * time.Second); loadState(t, p.engine, p.state.ChannelID).BranchMode.Left; time.Sleep(20 * time.Millisecond) {
				if time.Now().After(end) {
					t.Fatal("the app goes on looking")
				}
			}
			stop()
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			if said := p.said(t, "“Write p-one” and 1 more are merged into main online"); len(said) != 1 {
				t.Fatalf("the merge wasn't said:\n%s", p.chat(t))
			}
		})
	}
}

// The chat says that the Lead looks at a failed check, and the app doesn't run
// it again. So the Lead can't keep what it found to itself, or nobody would know
// why the work of a finished project still waits.
func TestTheLeadSaysWhatItFoundAboutAFailedCheck(t *testing.T) {
	t.Parallel()
	p := newOnlineProject(t, onGitHub, "p-one")
	p.github.checks = githubpr.ChecksPending
	p.run(t)
	p.github.checks = githubpr.ChecksFailed
	p.engine.publish(t.Context(), p.state, func(step func() error) error { return step() })
	if err := answerChat(t, p.engine, p.state); err != nil {
		t.Fatal(err)
	}
	if said := p.said(t, "couldn't load a package"); len(said) != 1 || said[0].Author.Kind != "lead" {
		t.Fatalf("the last word is the app's:\n%s", p.chat(t))
	}
}

// A milestone is delivered although its work isn't merged online yet. The Lead
// reviews it knowing why, and the page says so until that work is in, also once
// the next milestone has begun. Newer work that waits is no matter of the delivery.
func TestADeliveryThatIsNotMergedYetSaysWhy(t *testing.T) {
	t.Parallel()
	p := newOnlineProject(t, onGitHub, "p-one")
	expect := func(when, want string) {
		t.Helper()
		if _, why := p.engine.OnTheWay(p.state.ProjectID); !strings.HasPrefix(why, want) || want == "" && why != "" {
			t.Errorf("%s, the page says %q", when, why)
		}
	}
	look := func(checks githubpr.Checks) {
		p.github.checks = checks
		p.engine.publish(t.Context(), p.state, func(step func() error) error { return step() })
	}
	p.github.checks = githubpr.ChecksPending
	p.run(t)
	runs, failed := "GitHub still runs its checks on pull request [#1](https://github.com/example/app/pull/1).", "GitHub's checks failed on pull request [#1](https://github.com/example/app/pull/1)"
	expect("with the checks still running", runs)
	if review := p.lead[len(p.lead)-1]; !strings.Contains(review, "Not merged yet:\n- Write p-one\n"+runs) {
		t.Errorf("the Lead reviews with: %s", review)
	}
	look(githubpr.ChecksPending)
	expect("a minute later", runs)
	look(githubpr.ChecksFailed)
	expect("after they failed", failed)
	p.next(t)
	p.engine.noteFolders(t.Context(), p.state)
	expect("before the next milestone", failed)
	p.addOnline(t, "theirs.txt", "theirs\n")
	if err := p.engine.prepareMilestoneMode(t.Context(), p.state); err != nil {
		t.Fatal(err)
	}
	p.engine.noteFolders(t.Context(), p.state)
	expect("in the next milestone", failed)
	integrateFiles(t, p.engine.cfg.Workspaces, p.state.Repository, gittest.Files{"later.txt": "later\n"})
	for branch, pr := range p.github.open { // the customer merges it
		if err := p.github.Merge(t.Context(), githubpr.Repository{Owner: "example", Name: "app"}, pr, gittest.Git(t, p.online, "rev-parse", strings.TrimPrefix(branch, "app:"))); err != nil {
			t.Fatal(err)
		}
	}
	look(githubpr.ChecksPending)
	expect("once it is merged, with newer work on its way", "")
	if why := p.state.BranchMode.Why[p.state.Members[0].ID]; !strings.Contains(why, "[#2]") {
		t.Errorf("the newer work waits because %q", why)
	}
}

// A connection that fails once is nothing to write about: the note would stay
// as the last word on work that the app looks at again soon.
func TestAConnectionThatFailsOnceIsNotSaid(t *testing.T) {
	t.Parallel()
	p := newOnlineProject(t, onGitHub, "p-one")
	p.github.checks = githubpr.ChecksFailed // which isn't a connection that failed
	p.run(t)
	for i, look := range []struct {
		unread error
		said   int
	}{{githubpr.ErrRefused, 0}, {nil, 0}, {githubpr.ErrRefused, 0}, {githubpr.ErrRefused, 1}} {
		p.github.mu.Lock()
		p.github.unread = look.unread
		p.github.mu.Unlock()
		p.engine.publish(t.Context(), p.state, func(step func() error) error { return step() })
		if said := p.said(t, "couldn't read GitHub's checks"); len(said) != look.said {
			t.Fatalf("look %d: said %+v", i+1, said)
		}
	}
}

// While GitHub's checks run on a part, the next one waits: on the same branch
// it would start them again, and nothing would ever be merged.
func TestPartsWaitForTheChecksOfTheOneBefore(t *testing.T) {
	t.Parallel()
	p := newOnlineProject(t, onGitHub, "p-one", "p-two")
	p.github.checks = githubpr.ChecksPending
	p.lookBeforeTheSecond()
	p.run(t)
	expectDelivered(t, p.folder, "p-one.txt", "p-two.txt") // the milestone doesn't wait for GitHub
	branch := gittest.Git(t, p.online, "for-each-ref", "--format=%(refname:short)", "refs/heads/slop-machine")
	if files := gittest.Git(t, p.online, "ls-tree", "--name-only", branch); files != "README.md\np-one.txt" {
		t.Fatalf("the branch holds %q while its checks run", files)
	}
	p.github.checks = githubpr.ChecksPassed
	p.engine.publish(t.Context(), p.state, func(step func() error) error { return step() })
	if got := strings.Join(p.github.merged, " "); got != "app#1 app#2" || p.github.opened[1].Title != "Write p-two" {
		t.Fatalf("merged %q", got)
	}
}

// When others change the same while the checks run, what was uploaded doesn't
// go in any more. The work with both sides in it does.
func TestAClashDuringTheChecksIsResolvedOnTop(t *testing.T) {
	t.Parallel()
	p := newOnlineProject(t, onGitHub, "p-one")
	p.github.checks = githubpr.ChecksPending
	p.run(t)
	p.addOnline(t, "p-one.txt", "theirs\n")
	p.github.checks = githubpr.ChecksPassed
	p.engine.publish(t.Context(), p.state, func(step func() error) error { return step() })
	if got := gittest.Git(t, p.online, "show", "main:p-one.txt"); got != "both" || p.state.BranchMode.Left {
		t.Fatalf("main holds %q online:\n%s", got, p.chat(t))
	}
}

// Others add commits to the app's own branch too, such as a job on GitHub that
// formats the code. They come in, and what goes into main has GitHub's checks
// behind it, which don't run for the commit of such a job.
func TestWhatIsAddedToTheAppsBranchComesIn(t *testing.T) {
	t.Parallel()
	for name, more := range map[string]gittest.Files{"nothing newer": nil, "newer work": {"newer.txt": "newer\n"}, "the same work": {"formatted.txt": "formatted\n"}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			p := newOnlineProject(t, onGitHub, "p-one")
			p.github.checks = githubpr.ChecksPending
			p.run(t)
			clone := t.TempDir()
			gittest.Git(t, clone, "clone", "--quiet", "--template=", "--branch="+gittest.Git(t, p.online, "for-each-ref", "--format=%(refname:short)", "refs/heads/slop-machine"), p.online, ".")
			p.github.unchecked = gittest.Commit(t, clone, gittest.Files{"formatted.txt": "formatted\n"})
			gittest.Git(t, clone, "push", "--quiet", "origin", "HEAD")
			if more != nil {
				integrateFiles(t, p.engine.cfg.Workspaces, p.state.Repository, more)
			}
			p.github.checks = githubpr.ChecksPassed
			p.engine.publish(t.Context(), p.state, func(step func() error) error { return step() })
			files := gittest.Git(t, p.online, "ls-tree", "--name-only", "main")
			if !strings.Contains(files, "formatted.txt") || name == "newer work" && !strings.Contains(files, "newer.txt") || p.state.BranchMode.Left {
				t.Fatalf("main holds %q online:\n%s", files, p.chat(t))
			}
			if len(p.github.merged) != 1 || gittest.Git(t, p.online, "rev-parse", "main^2") == p.github.unchecked {
				t.Fatalf("merged %q without checks", p.github.merged)
			}
		})
	}
}

// A pull request that isn't merged when its milestone ends is the next one's
// too, with what others added to it: none stays open behind one that is merged.
// Once it is in, the work has a branch of its own milestone again.
func TestTheNextMilestoneGoesOnInAnOpenPullRequest(t *testing.T) {
	t.Parallel()
	p := newOnlineProject(t, onGitHub)
	look := func() { p.engine.publish(t.Context(), p.state, func(step func() error) error { return step() }) }
	p.github.checks = githubpr.ChecksPending
	p.run(t)
	branch, clone := gittest.Git(t, p.online, "for-each-ref", "--format=%(refname:short)", "refs/heads/slop-machine"), t.TempDir()
	gittest.Git(t, clone, "clone", "--quiet", "--template=", "--branch="+branch, p.online, ".")
	p.github.unchecked = gittest.Commit(t, clone, gittest.Files{"formatted.txt": "formatted\n"})
	gittest.Git(t, clone, "push", "--quiet", "origin", "HEAD")
	p.next(t)
	p.run(t)
	p.github.checks = githubpr.ChecksPassed
	look()
	for _, opened := range p.github.opened {
		if opened.Head != branch {
			t.Errorf("a pull request of %s was opened beside the one of %s", opened.Head, branch)
		}
	}
	integrateFiles(t, p.engine.cfg.Workspaces, p.state.Repository, gittest.Files{"later.txt": "later\n"})
	look()
	if files := gittest.Git(t, p.online, "ls-tree", "--name-only", "main"); files != "README.md\nformatted.txt\nlater.txt\nm1.txt\nm2.txt" {
		t.Errorf("main holds %q online:\n%s", files, p.chat(t))
	}
	if last := p.github.opened[len(p.github.opened)-1].Head; len(p.github.open) != 0 || !strings.HasPrefix(last, "slop-machine/milestone-2-") {
		t.Errorf("the last pull request is of %s, and %+v is still open", last, p.github.open)
	}
}

// The next milestone can wait for the customer's answer for days. What was
// delivered before it is merged meanwhile.
func TestADeliveredPullRequestIsMergedWhileTheNextMilestoneWaits(t *testing.T) {
	t.Parallel()
	p := newOnlineProject(t, onGitHub, "p-one")
	p.github.checks = githubpr.ChecksPending
	p.run(t)
	p.next(t)
	if err := p.engine.saveQuestions(t.Context(), p.state, []question{{Text: "Which colour?", Blocking: true, Parts: []string{p.state.Plan.Parts[0].ID}}}, leadSource{key: "test"}); err != nil {
		t.Fatal(err)
	}
	if err := p.engine.save(t.Context(), p.state); err != nil {
		t.Fatal(err)
	}
	p.github.checks = githubpr.ChecksPassed
	runEngine(t, p.engine)
	p.engine.LookOnline()
	p.waitOnline(t, "p-one.txt")
}

// Nothing goes on top of work that waits only for a permission.
func TestWorkThatMayNotBeMergedStaysAsItIs(t *testing.T) {
	t.Parallel()
	p := newOnlineProject(t, onGitHub, "p-one")
	p.github.checks, p.github.barred = githubpr.ChecksPassed, githubpr.ErrNotAllowed
	p.run(t)
	uploaded := gittest.Git(t, p.online, "for-each-ref", "refs/heads/slop-machine")
	integrateFiles(t, p.engine.cfg.Workspaces, p.state.Repository, gittest.Files{"newer.txt": "newer\n"})
	p.engine.publish(t.Context(), p.state, func(step func() error) error { return step() })
	if now := gittest.Git(t, p.online, "for-each-ref", "refs/heads/slop-machine"); uploaded == "" || now != uploaded {
		t.Fatalf("uploaded %q, then %q", uploaded, now)
	}
	p.github.barred = nil
	for range 2 {
		p.engine.publish(t.Context(), p.state, func(step func() error) error { return step() })
	}
	if got := gittest.Git(t, p.online, "show", "main:newer.txt"); got != "newer" {
		t.Fatalf("main holds %q\n%s", got, p.chat(t))
	}
}

// Turned off between the upload and the merge, uploading ends there.
func TestNothingIsMergedOncePushingIsOff(t *testing.T) {
	t.Parallel()
	p := newOnlineProject(t, onGitHub, "p-one")
	off := false
	p.github.onOpen = func() {
		if _, err := p.db.UpdateSettingsWithCatalog(t.Context(), store.SettingsPatch{AllowPush: &off}, nil); err != nil {
			t.Error(err)
		}
	}
	p.run(t)
	if len(p.github.merged) != 0 || len(p.github.opened) != 1 {
		t.Fatalf("merged %q after pushing was turned off", p.github.merged)
	}
	expectDelivered(t, p.folder, "p-one.txt")
}

// A part the Lead drops after it went online stays in the work: only a new
// part can undo it.
func TestADroppedPartThatIsOnlineStays(t *testing.T) {
	t.Parallel()
	p := newOnlineProject(t, onGitHub, "p-one", "p-two")
	p.during = func(part string) {
		if part != "p-two" {
			return
		}
		p.waitOnline(t, "p-one.txt")
		applied := make(chan struct{})
		p.engine.hand(p.state.ChannelID, func(_ context.Context, s *projectState) error {
			defer close(applied)
			next := s.Plan
			next.Revision, next.Parts = 2, slices.Clone(next.Parts[1:])
			next.Parts[0].Dependencies, next.Changes = nil, planChanges{Keep: []string{"p-two"}, Cancel: []string{"p-one"}}
			applyRevision(s, next)
			return nil
		})
		<-applied
	}
	p.run(t)
	expectDelivered(t, p.folder, "p-one.txt", "p-two.txt")
	p.waitOnline(t, "p-two.txt")
}

// The customer's own commits join the work in their folder, and never go
// online by themselves.
func TestTheCustomersOwnCommitsStayTheirs(t *testing.T) {
	t.Parallel()
	p := newOnlineProject(t, onGitHub, "p-one")
	p.during = func(string) {
		gittest.Commit(t, p.folder, gittest.Files{"mine.txt": "mine\n", "p-one.txt": "mine\n"})
	}
	p.run(t)
	expectDelivered(t, p.folder, "mine.txt", "p-one.txt")
	if got := gittest.Git(t, p.folder, "show", "HEAD:p-one.txt"); got != "both" {
		t.Fatalf("the clash became %q", got)
	}
	if files := gittest.Git(t, p.online, "ls-tree", "--name-only", "main"); files != "README.md\np-one.txt" {
		t.Fatalf("online are %q", files)
	}
	for _, card := range p.said(t, "") {
		if card.Card != nil && card.Card.DeliveryCard != nil && card.Card.DeliveryCard.Check != nil {
			t.Fatalf("a check without their commits proves the delivery: %+v", card.Card.DeliveryCard.Check)
		}
	}
}

// The customer's own files go aside only for the update. One that clashes
// with the finished work stays in Git's stash, and the app says so.
func TestFilesInTheWayAreKept(t *testing.T) {
	t.Parallel()
	p := newOnlineProject(t, onGitHub, "p-one", "p-two")
	p.during = func(part string) {
		if part != "p-two" {
			return
		}
		p.waitOnline(t, "p-one.txt")
		gittest.Write(t, p.folder, "p-one.txt", "mine\n")
		gittest.Write(t, p.folder, "README.md", "mine\nseed\n")
		got, err := p.engine.UpdateFolder(t.Context(), p.state.ProjectID, true, []string{"p-one.txt"})
		if err != nil || !strings.Contains(got.Note, "clash with them") {
			t.Errorf("the update: %+v %v", got, err)
		}
		if kept := gittest.Git(t, p.folder, "show", "stash@{0}^3:p-one.txt"); kept != "mine" {
			t.Errorf("the stash has %q", kept)
		}
		if own, err := os.ReadFile(filepath.Join(p.folder, "README.md")); err != nil || string(own) != "mine\nseed\n" {
			t.Errorf("a file that wasn't in the way became %q: %v", own, err)
		}
	}
	p.run(t)
	expectDelivered(t, p.folder, "p-one.txt", "p-two.txt")
}

// The button brings what is finished into the customer's folder during the
// milestone. Their unsaved files are named first, and put aside only when
// they say so.
func TestTheCustomerUpdatesTheirFolder(t *testing.T) {
	t.Parallel()
	p := newOnlineProject(t, onGitHub, "p-one", "p-two")
	gittest.Write(t, p.folder, "notes.txt", "never saved\n")
	p.engine.cfg.ProgramsWriting = func(_ context.Context, folders []string) []string {
		if !slices.Equal(folders, []string{p.folder}) {
			t.Errorf("looked in %q", folders)
		}
		return []string{"Editor"}
	}
	p.during = func(part string) {
		if part != "p-two" {
			return
		}
		p.waitOnline(t, "p-one.txt")
		for end := time.Now().Add(20 * time.Second); p.behind() != 1 && time.Now().Before(end); {
			time.Sleep(20 * time.Millisecond)
		}
		gittest.Write(t, p.folder, "p-one.txt", "mine\n")
		update := func(anyway bool, seen ...string) store.FolderUpdate {
			got, err := p.engine.UpdateFolder(t.Context(), p.state.ProjectID, anyway, seen)
			if err != nil {
				t.Error(err)
			}
			return got
		}
		if got := update(false); !slices.Equal(got.Files, []string{"p-one.txt"}) || !slices.Equal(got.Programs, []string{"Editor"}) || p.behind() != 1 {
			t.Errorf("files in the way: %+v", got)
		}
		if got := update(true, "other.txt"); !slices.Equal(got.Files, []string{"p-one.txt"}) || p.behind() != 1 {
			t.Errorf("a file the customer hasn't seen named was put aside: %+v", got)
		}
		if err := os.Remove(filepath.Join(p.folder, "p-one.txt")); err != nil {
			t.Error(err)
		}
		gittest.Write(t, p.folder, "README.md", "mine\nseed\n")
		if got := update(false); len(got.Files) != 0 || len(got.Programs) != 1 || p.behind() != 1 {
			t.Errorf("an open program: %+v", got)
		}
		if got := update(true); !strings.HasPrefix(got.Note, "Your project folder is up to date now. The project was open in Editor.") || p.behind() != 0 {
			t.Errorf("the update: %+v", got)
		}
		if got := update(false); got.Note != "Your folder already has everything that is finished." {
			t.Errorf("a second update: %+v", got)
		}
		if said := p.said(t, "Your project folder is up to date now."); len(said) != 1 || said[0].Detail != "New there:\n- Write p-one" {
			t.Errorf("the chat says %+v", said)
		}
	}
	p.run(t)
	expectDelivered(t, p.folder, "p-one.txt", "p-two.txt")
	if said := p.said(t, "The project was open in Editor."); len(said) != 2 { // the update and the milestone
		t.Errorf("the chat says %+v", said)
	}
	if got, err := os.ReadFile(filepath.Join(p.folder, "README.md")); err != nil || string(got) != "mine\nseed\n" {
		t.Fatalf("the customer's own change became %q: %v", got, err)
	}
}
