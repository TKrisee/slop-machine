package project

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/TKrisee/slop-machine/internal/bench"
	"github.com/TKrisee/slop-machine/internal/githubpr"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

// Each finished part goes into the operator's branch online, usually main,
// while the milestone is still being built. The app pushes the project's
// private branch and, on GitHub, opens a pull request and merges it. Git says
// what is in there already, so a pass that stopped halfway just runs again.

// onlineMode is decided once per milestone, before any part runs: with
// pushing allowed and every folder's branch on a remote, the finished parts
// go online.
type onlineMode struct {
	Number  int
	Enabled bool
	// Left says that finished work isn't online yet, so the app looks again.
	Left bool `json:",omitempty"`
	// Branch is the milestone that the app's branch online is named after, until
	// all that went there is merged. Later milestones go on there meanwhile, so
	// that no pull request is left behind.
	Branch int `json:",omitempty"`
	// Why says for each folder what keeps its finished work from being online, in
	// words for the chat.
	Why map[string]string `json:",omitempty"`
}

const (
	checksLook   = time.Minute      // when GitHub's checks still run
	publishRetry = 10 * time.Minute // when something failed
)

// online reports whether the milestone's finished parts go online.
func (s *projectState) online() bool {
	return s.BranchMode != nil && s.BranchMode.Number == s.Plan.Milestone.Number && s.BranchMode.Enabled
}

// pushAllowed reads the project's push setting as it is now.
func (e *Engine) pushAllowed(ctx context.Context, s *projectState) bool {
	allowed, err := e.cfg.Store.ProjectPushAllowed(ctx, s.ProjectID)
	return err == nil && allowed
}

// prepareMilestoneMode decides at the start of a milestone whether its parts
// go online, and moves each folder's private ref to where its workers start.
func (e *Engine) prepareMilestoneMode(ctx context.Context, s *projectState) error {
	if s.BranchMode != nil && s.BranchMode.Number == s.Plan.Milestone.Number {
		return nil
	}
	online := e.pushAllowed(ctx, s)
	for _, member := range s.Members {
		online = online && e.cfg.Workspaces.HasUpstream(ctx, member.Repository)
	}
	var misfits error
	for _, member := range s.Members {
		base, start, misfit, err := e.milestoneBase(ctx, s, member, online)
		if err != nil {
			return fmt.Errorf("%s: %w", member.Name, err)
		}
		misfits = errors.Join(misfits, misfit)
		if start != member.Anchor {
			tip, err := e.cfg.Workspaces.InternalTip(ctx, member.Repository)
			if err == nil {
				err = e.cfg.Workspaces.Advance(ctx, member.Repository, tip, start)
			}
			if err != nil {
				return fmt.Errorf("%s: %w", member.Name, err)
			}
		}
		s.setStart(member.ID, base, start)
	}
	before := cmp.Or(s.BranchMode, &onlineMode{})
	s.BranchMode = &onlineMode{Number: s.Plan.Milestone.Number, Enabled: online, Branch: before.Branch, Why: before.Why}
	if err := e.save(ctx, s); err != nil {
		return err
	}
	if misfits != nil {
		return &workFailure{cause: misfits}
	}
	return nil
}

// milestoneBase is where the milestone starts in one folder: base is where
// its own changes are measured from, start where the workers begin, with the
// operator's chosen commits carried on top. Delivered into the operator's
// branch only, it starts where the last delivery left the folder. Going
// online, the first milestone starts from what is there, without what the
// operator hasn't pushed, and a later one brings that into the work so far.
func (e *Engine) milestoneBase(ctx context.Context, s *projectState, member memberState, online bool) (base, start string, misfit, err error) {
	repo, base := member.Repository, member.Anchor
	if online {
		upstream, err := e.cfg.Workspaces.Upstream(ctx, repo)
		if err != nil {
			return "", "", nil, err
		}
		base, upstream.Commit = upstream.Main, member.Anchor
		if err := e.sayNews(ctx, s, member, upstream, ""); err != nil {
			return "", "", nil, err
		}
		if s.Plan.Milestone.Number > 1 {
			if base, err = e.join(ctx, s, repo, member.Anchor, upstream.Main, othersChanges); err != nil {
				return "", "", nil, err
			}
		}
	}
	start, misfit, err = e.carryOperatorChanges(ctx, s, repo, member.Name, base)
	if !online {
		base = start // the operator's branch has their commits already
	}
	return base, start, misfit, err
}

const othersChanges = "They come from changes that others put online meanwhile. Keep what both sides are for."

// join brings what is on other into tip. An agent resolves what conflicts.
func (e *Engine) join(ctx context.Context, s *projectState, repo workspace.Project, tip, other, about string) (string, error) {
	joined, err := e.cfg.Workspaces.Join(ctx, repo, tip, other)
	conflict := (*workspace.ConflictError)(nil)
	if !errors.As(err, &conflict) {
		return joined, err
	}
	ctx, leave := e.cfg.Gate.Hold(ctx) // what the agent does is lost until it is saved
	defer leave()
	folder, err := e.cfg.Workspaces.PrepareConflict(ctx, repo, conflict)
	defer e.dropCopy(ctx, s, folder.Worktree)
	if err != nil {
		return "", err
	}
	channel, err := e.local.Conflict(ctx, s.job(partSpec{}, repo), folder.Worktree, bench.Session{Project: s.ProjectID})
	if err != nil {
		return "", err
	}
	if folder, err = e.resolveConflicts(ctx, s, channel, folder, about, "Bring both sides together"); err != nil {
		return "", err
	}
	return e.cfg.Workspaces.JoinResolved(ctx, repo, tip, other, folder.Commit)
}

// notOnline is why finished work can't go online now, in words for the chat.
// The Lead acts on what an agent can fix, the customer on the rest. What may
// pass by itself is said only when the next look fails too. With wait, which is
// when to look again, nothing failed: it only takes its time.
type notOnline struct {
	text             string
	forLead, passing bool
	wait             time.Duration
	cause            error
}

func (n *notOnline) Error() string { return fmt.Sprintf("%s %v", n.text, n.cause) }
func (n *notOnline) Unwrap() error { return n.cause }

// inTurn runs a step that reads or changes the project's state between two
// steps of the job that owns it.
type inTurn func(step func() error) error

// publish is one pass over the project's folders that brings the finished
// parts online. It keeps when to look again; what failed is said once.
func (e *Engine) publish(ctx context.Context, s *projectState, turn inTurn) {
	e.publishAgain(s, publishRetry)
	if !e.pushAllowed(ctx, s) {
		return
	}
	var folders []memberState
	var mode onlineMode
	if turn(func() error {
		return e.change(ctx, s, func() {
			s.BranchMode.Branch = cmp.Or(s.BranchMode.Branch, s.BranchMode.Number)
			folders, mode = slices.Clone(s.Members), *s.BranchMode
		})
	}) != nil {
		return
	}
	var again time.Duration
	why := map[string]string{}
	for _, member := range folders {
		err := e.publishFolder(ctx, s, member, mode, turn)
		if ctx.Err() != nil || errors.Is(err, errInputPending) || errors.Is(err, errPushingOff) {
			return // it goes on after the Stop or Pause, or once it is allowed
		}
		if left := e.sayNotOnline(ctx, s, member, mode.Number, err); left != nil {
			wait := cmp.Or(left.wait, publishRetry)
			again, why[member.ID] = min(cmp.Or(again, wait), wait), left.text
		}
	}
	e.publishAgain(s, again)
	_ = turn(func() error {
		defer e.noteFolders(ctx, s)
		return e.change(ctx, s, func() {
			if s.BranchMode.Left, s.BranchMode.Why = again != 0, why; again == 0 {
				s.BranchMode.Branch = 0
			}
		})
	})
}

// LookOnline has every project with work left look now, because the operator
// may just have allowed or merged it on GitHub.
func (e *Engine) LookOnline() {
	e.activeMu.Lock()
	clear(e.publishAt)
	for channel := range e.builds {
		e.wakeBuild(channel)
	}
	e.activeMu.Unlock()
	e.Wake()
}

func (e *Engine) publishAgain(s *projectState, wait time.Duration) {
	e.activeMu.Lock()
	defer e.activeMu.Unlock()
	e.publishAt[s.ChannelID] = time.Now().Add(wait)
}

// publishesAt is when a project with work left looks again.
func (e *Engine) publishesAt(s *projectState) time.Time {
	e.activeMu.Lock()
	defer e.activeMu.Unlock()
	return e.publishAt[s.ChannelID]
}

// publishFolder brings one folder's finished parts online. What keeps them from
// it is a notOnline.
func (e *Engine) publishFolder(ctx context.Context, s *projectState, member memberState, mode onlineMode, turn inTurn) error {
	git, repo, link := e.cfg.Workspaces, member.Repository, ""
	branch := func(milestone int) string {
		return fmt.Sprintf("slop-machine/milestone-%d-%s", milestone, safeID(s.ProjectID)[:6])
	}
	for {
		tip, err := git.InternalTip(ctx, repo)
		if err != nil {
			return err
		}
		// What others add to the branch in a submodule isn't taken in, and then
		// nothing more can go there. So each milestone has a new one there.
		pubs, err := git.Publications(ctx, repo, tip, branch(mode.Branch), branch(mode.Number))
		if err != nil {
			return &notOnline{text: "The app couldn't look at the project online. It tries again by itself.", passing: true, cause: err}
		}
		own := pubs[len(pubs)-1]
		if err := e.sayNews(ctx, s, member, own, link); err != nil {
			return err
		}
		for _, other := range own.Others {
			if tip, err = e.takeIn(ctx, s, member, other, turn); err != nil {
				return err
			}
		}
		if git.Contains(ctx, repo, own.Main, tip) {
			return nil
		}
		if tip != own.Commit {
			continue // with what others changed, or a part that finished meanwhile
		}
		if link, err = e.mergeOnline(ctx, s, pubs, mode.Number, turn); err != nil || link == "" {
			return err
		}
	}
}

// takeIn brings what others put online into the project's private branch. From
// here on the parts combined on it stay as they are, since they are online or
// on their way there. It returns the branch's tip.
func (e *Engine) takeIn(ctx context.Context, s *projectState, member memberState, other string, turn inTurn) (tip string, err error) {
	git, repo := e.cfg.Workspaces, member.Repository
	err = turn(func() error {
		before, err := git.InternalTip(ctx, repo)
		if err != nil {
			return err
		}
		if tip, err = e.join(ctx, s, repo, before, other, othersChanges); err != nil {
			if errors.Is(err, errInputPending) {
				return err
			}
			return &notOnline{text: "Others changed the same things online as the finished tasks, and bringing both together failed. The Lead looks at it.", forLead: true, cause: err}
		}
		now, err := s.member(member.ID)
		if err != nil {
			return err
		}
		if now.start() == tip && before == tip {
			return nil
		}
		if err := e.change(ctx, s, func() { now.Carried, s.BranchMode.Left = tip, true }); err != nil {
			return err
		}
		return git.Advance(ctx, repo, before, tip)
	})
	return tip, err
}

// mergeOnline brings the finished work into the upstream, submodules first.
// link is that of the last pull request.
func (e *Engine) mergeOnline(ctx context.Context, s *projectState, pubs []workspace.Publication, number int, turn inTurn) (link string, err error) {
	var theirs error // what the operator merges themselves
	for _, pub := range pubs {
		if pub.In {
			continue
		}
		if pub.Owner == "" {
			if _, err := e.upload(ctx, s, pub); err != nil {
				return "", err
			}
			text := fmt.Sprintf("The finished tasks go online on the branch %s. The app can merge them only on GitHub, so merge them into %s where the project is hosted.", pub.Branch, pub.Upstream)
			if err := e.sayOnce(ctx, s, number, "", text, ""); err != nil {
				return "", err
			}
			theirs = &notOnline{text: text, wait: publishRetry}
			continue
		}
		if theirs != nil {
			return "", theirs // its submodule isn't merged yet
		}
		// What was uploaded before is merged first, once its checks have passed:
		// work on top of it would start them again each time.
		checks := githubpr.ChecksNone
		if pub.Pushed != "" { // when they can't be read, the upload below says why
			checks, _ = e.cfg.PullRequests.Checks(ctx, githubpr.Repository{Owner: pub.Owner, Name: pub.Repo}, pub.Pushed)
		}
		if checks == githubpr.ChecksPending || checks == githubpr.ChecksPassed {
			first := pub
			first.Commit = pub.Pushed
			link, err := e.mergePull(ctx, s, first, link, turn)
			if refused := (*notOnline)(nil); !errors.As(err, &refused) || !refused.forLead {
				return link, err // the rest is compared again
			}
			// It doesn't go in as it is, such as when others changed the same.
			// The newest work has theirs in it.
		}
		if link, err = e.mergePull(ctx, s, pub, link, turn); err != nil {
			return "", err
		}
	}
	return link, theirs
}

// errPushingOff is the customer turning uploading off in the middle of a pass.
var errPushingOff = errors.New("pushing was turned off")

func (e *Engine) upload(ctx context.Context, s *projectState, pub workspace.Publication) (moved bool, err error) {
	if !e.pushAllowed(ctx, s) {
		return false, errPushingOff
	}
	if moved, err = e.cfg.Workspaces.Push(ctx, pub); err != nil {
		return false, &notOnline{text: "The app couldn't upload the finished tasks. It tries again by itself.", passing: true, cause: err}
	}
	return moved, nil
}

const (
	triesAgain    = "The app tries again when you come back to this page, and every ten minutes."
	allowOnGitHub = "Open the app's settings with the gear at the bottom left, then MCP servers, and press Choose repos next to GitHub. There, add this project's repository, and accept new permissions if GitHub shows any. " + triesAgain
)

// mergePull pushes the work and merges its pull request on GitHub.
func (e *Engine) mergePull(ctx context.Context, s *projectState, pub workspace.Publication, child string, turn inTurn) (link string, err error) {
	repo, github := githubpr.Repository{Owner: pub.Owner, Name: pub.Repo}, e.cfg.PullRequests
	moved, err := e.upload(ctx, s, pub)
	if err != nil {
		return "", err
	}
	var title, body string
	if err := turn(func() error { title, body = s.pullRequestText(pub.New, child); return nil }); err != nil {
		return "", err
	}
	pr, err := github.Ensure(ctx, githubpr.Request{Repository: repo, Base: pub.Upstream, Head: pub.Branch, Title: title, Body: body})
	switch {
	case errors.Is(err, githubpr.ErrNoProgram):
		return "", &notOnline{text: "The finished tasks are uploaded, but the app can't merge them because GitHub's program gh isn't installed on this computer. Get it from https://cli.github.com. " + triesAgain, cause: err}
	case errors.Is(err, githubpr.ErrSignedOut):
		return "", &notOnline{text: "The finished tasks are uploaded, but the app can't merge them because it isn't signed in to GitHub. Open the app's settings with the gear at the bottom left, then MCP servers, and sign in to GitHub. " + triesAgain, cause: err}
	case err != nil && !errors.Is(err, githubpr.ErrNotAllowed):
		return "", &notOnline{text: "The app couldn't open a pull request for the finished tasks on GitHub. It tries again by itself.", passing: true, cause: err}
	case err != nil:
		return "", &notOnline{text: fmt.Sprintf("The finished tasks are uploaded, but GitHub didn't let the app open a pull request in %s/%s. ", pub.Owner, pub.Repo) + allowOnGitHub, cause: err}
	}
	if moved { // GitHub starts the checks of a new commit a moment later
		select {
		case <-time.After(e.settling):
		case <-pausing(ctx):
			return "", errInputPending
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	at := fmt.Sprintf("[#%d](%s)", pr.Number, pr.URL)
	checks, err := github.Checks(ctx, repo, pub.Commit)
	if errors.Is(err, githubpr.ErrNotAllowed) {
		return "", &notOnline{text: "GitHub doesn't let the app read the checks of pull request " + at + ", so it isn't merged yet. " + allowOnGitHub, cause: err}
	} else if err != nil {
		return "", &notOnline{text: "The app couldn't read GitHub's checks of pull request " + at + ", so it isn't merged yet. The app tries again by itself.", passing: true, cause: err}
	}
	switch checks {
	case githubpr.ChecksPending:
		return "", &notOnline{text: "GitHub still runs its checks on pull request " + at + ". The app merges it once they pass.", wait: checksLook}
	case githubpr.ChecksFailed:
		return "", e.refusedOnline(ctx, repo, pr, pub.Commit, "GitHub's checks failed on pull request "+at+", so the finished tasks in it aren't merged yet. The Lead looks at it.",
			fmt.Errorf("commit %.8s", pub.Commit)) // said again when a repair fails the same way
	}
	if !e.pushAllowed(ctx, s) { // turned off meanwhile
		return "", errPushingOff
	}
	if err := github.Merge(ctx, repo, pr, pub.Commit); errors.Is(err, githubpr.ErrNotAllowed) {
		return "", &notOnline{text: "GitHub doesn't let the app merge pull request " + at + ". " + allowOnGitHub, cause: err}
	} else if err != nil {
		return "", e.refusedOnline(ctx, repo, pr, pub.Commit, "GitHub didn't merge pull request "+at+" yet. The app tries again by itself.", err)
	}
	return at, nil
}

// refusedOnline gives the Lead what reviewers and checks said on GitHub.
func (e *Engine) refusedOnline(ctx context.Context, repo githubpr.Repository, pr githubpr.PullRequest, commit, text string, cause error) error {
	if said, err := e.cfg.PullRequests.Feedback(ctx, repo, pr, commit); err == nil && said != "" {
		cause = errors.Join(errors.New(strings.TrimSpace(said)), cause) // a long text loses its start
	}
	return &notOnline{text: text, forLead: true, cause: cause}
}

// sayNotOnline says why finished work isn't online, each reason once per
// milestone, and returns it. Without an error it only notes that the look went
// well.
func (e *Engine) sayNotOnline(ctx context.Context, s *projectState, member memberState, number int, err error) *notOnline {
	why, to, folder := &notOnline{}, "", s.ProjectID+"/"+member.ID
	if err != nil && !errors.As(err, &why) {
		why = &notOnline{text: "The app couldn't bring the finished tasks online. It tries again by itself.", passing: true, cause: err}
	}
	e.activeMu.Lock()
	before := e.offline[folder]
	e.offline[folder] = why.passing
	e.activeMu.Unlock()
	if err == nil {
		return nil
	} else if why.wait != 0 || why.passing && !before {
		return why
	}
	if why.forLead {
		to = leadID(s.ProjectID)
	}
	_ = e.sayOnce(ctx, s, number, to, why.text, member.Name+": "+bench.Tail(why.cause.Error(), 4000))
	return why
}

// onlineNote begins the ID of a note about finished work that isn't online.
const onlineNote = "online:"

func (e *Engine) sayOnce(ctx context.Context, s *projectState, number int, to, text, detail string) error {
	return e.sayNew(ctx, s, fmt.Sprintf(onlineNote+"%d:%s", number, safeID(text+detail)), to, text, detail, to == "")
}

// sayNews says what is new online since the last look: the finished parts
// that are in now, whoever merged them, and what others changed, which the
// Lead looks at.
func (e *Engine) sayNews(ctx context.Context, s *projectState, member memberState, pub workspace.Publication, link string) error {
	git, repo := e.cfg.Workspaces, member.Repository
	seen := git.Seen(ctx, repo)
	if seen == pub.Main {
		return nil
	}
	if seen != "" {
		news, err := git.Missing(ctx, repo, pub.Main, seen)
		if err != nil {
			return err
		}
		others, err := git.Missing(ctx, repo, pub.Main, seen, pub.Commit)
		if err != nil {
			return err
		}
		ours := slices.DeleteFunc(news, func(c workspace.Commit) bool { return slices.Contains(others, c) })
		where := pub.Upstream
		if len(s.folders()) > 1 {
			where += " of " + member.Name
		}
		if len(ours) != 0 {
			titles, details := s.merged(ours)
			text := fmt.Sprintf("“%s” is merged into %s online", titles[0], where)
			if len(ours) > 1 { // others may have added to the finished tasks
				text = fmt.Sprintf("“%s” and %d more are merged into %s online", titles[0], len(ours)-1, where)
			}
			if link != "" {
				text += ", " + link
			}
			if err := e.sayNew(ctx, s, "merged:"+pub.Main, "", text+".", details, false); err != nil {
				return err
			}
		}
		if len(others) != 0 {
			if err := e.sayNew(ctx, s, "others:"+pub.Main, leadID(s.ProjectID),
				fmt.Sprintf("Others changed %s online. The agents work with that from now on, and the Lead looks at what it means.", where), listed(others), false); err != nil {
				return err
			}
		}
	}
	return git.See(ctx, repo, pub.Main)
}

func (e *Engine) sayNew(ctx context.Context, s *projectState, id, to, text, detail string, mention bool) error {
	_, err := e.cfg.Store.SendAppMessage(ctx, store.AppMessageInput{ChannelID: s.ChannelID, ClientID: id, TargetMemberID: to, Text: text, Detail: detail, MentionOperator: mention})
	e.Wake()
	return err
}

// taskTitles are the first lines of commits. Of a part whose repository has no
// form for them, that is the part's title.
func taskTitles(commits []workspace.Commit) []string {
	titles := make([]string, len(commits))
	for i, commit := range commits {
		titles[i] = commit.Subject
		if rest, part := strings.CutPrefix(commit.Subject, "Part p-"); part {
			_, titles[i], _ = strings.Cut(rest, ": ")
		}
	}
	return titles
}

const listedAtMost = 20

// listed is one line for each of the first commits, and how many more there are.
func listed(commits []workspace.Commit) string {
	titles, more := taskTitles(commits), ""
	if len(titles) > listedAtMost {
		more = fmt.Sprintf("\n- and %d more", len(titles)-listedAtMost)
		titles = titles[:listedAtMost]
	}
	return "- " + strings.Join(titles, "\n- ") + more
}

// behind is the plan's part that this commit came from, and what it left.
func (s *projectState) behind(commit workspace.Commit) (partSpec, partReceipt) {
	at := slices.IndexFunc(s.Plan.Parts, func(part partSpec) bool { return s.Completed[part.ID].Integration.Commit == commit.ID })
	if at < 0 {
		return partSpec{}, partReceipt{}
	}
	return s.Plan.Parts[at], s.Completed[s.Plan.Parts[at].ID]
}

// merged says of each of these commits, as the customer knows it, what it is,
// and of all of them what changed and what the Reviewer tried.
func (s *projectState) merged(commits []workspace.Commit) (titles []string, details string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	titles = taskTitles(commits)
	for i, commit := range commits {
		part, left := s.behind(commit)
		titles[i] = cmp.Or(part.Title, titles[i])
		details += strings.TrimSpace(titles[i]+"\n"+left.Summary+"\n"+left.Review) + "\n\n"
	}
	return titles, strings.TrimSpace(details)
}

// pullRequestText is the title and the description of a pull request with
// these commits. child links the pull request of a submodule's part of them.
func (s *projectState) pullRequestText(commits []workspace.Commit, child string) (title, body string) {
	titles := taskTitles(commits)
	if len(titles) == 0 {
		return s.Plan.Milestone.Title, ""
	}
	if title = titles[0]; len(titles) > 1 {
		title += fmt.Sprintf(" and %d more", len(titles)-1)
	}
	for i, commit := range commits {
		body += "- **" + titles[i] + "**"
		_, left := s.behind(commit)
		if summary, _, _ := strings.Cut(strings.TrimSpace(left.Summary), "\n"); summary != "" {
			body += ": " + summary
		}
		body += "\n"
	}
	if child != "" {
		body += "\nThe changes in its submodule are in " + child + ".\n"
	}
	return title, body
}

// whereWorkIs tells the Lead which finished parts aren't online or in the
// customer's folder, as Git shows it now, so also after they merged or pulled
// something themselves, and what the last look said keeps them from it.
func (e *Engine) whereWorkIs(ctx context.Context, s *projectState) string {
	if !s.online() {
		return ""
	}
	text := "\nEach finished part is merged into the project's main branch online by itself, so work that is in there is undone only by a new part."
	for _, member := range s.Members {
		git, repo, at := e.cfg.Workspaces, member.Repository, ""
		if len(s.Members) > 1 {
			at = " of " + member.Name
		}
		tip, err := git.InternalTip(ctx, repo)
		if err != nil {
			return ""
		}
		if seen := git.Seen(ctx, repo); seen != "" {
			if left, err := git.Missing(ctx, repo, tip, seen); err == nil && len(left) != 0 {
				text += " Not merged yet" + at + ":\n" + listed(left) + "\n" + s.BranchMode.Why[member.ID]
			} else if err == nil {
				text += " All finished parts" + at + " are merged."
			}
		}
		if left, err := git.Missing(ctx, repo, tip, repo.TargetRef); err == nil && len(left) != 0 {
			text += " The customer's own project folder" + at + " doesn't have these yet. It gets finished parts when the milestone is delivered, and all of this when the customer presses Update my folder in the project's sidebar:\n" + listed(left) + "\n"
		} else if err == nil {
			text += " The customer's own project folder" + at + " has all finished parts."
		}
	}
	return text
}
