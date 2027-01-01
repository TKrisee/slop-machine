package project

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"iter"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/TKrisee/slop-machine/internal/checks"
	"github.com/TKrisee/slop-machine/internal/platform"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

// deliveryIntent is a checked milestone on its way into the folders it
// changes. Git decides what is delivered already: a folder whose branch
// contains its candidate. Review stays empty until the Lead accepts it.
type deliveryIntent struct {
	Members []memberDelivery
	Review  leadTurn
	// Check proves the combined work: the worker's run of the one part every
	// other part leads to, or its run again on the operator's newest state. It
	// is nil when the parts were only checked on their own.
	Check *checks.Result `json:",omitempty"`
	// Aside are the operator's files in the delivery's way that go to Git's
	// stash for it, and PutAside where they are there until bringBack pops
	// them. Left holds the delivery. Open names the write-protected folders that
	// they let it into.
	Aside    []string          `json:",omitempty"`
	PutAside []workspace.Stash `json:",omitempty"`
	Left     *leftFiles        `json:",omitempty"`
	Open     []string          `json:",omitempty"`
}

// leftFiles are files in the delivery's way the operator chose to leave.
// CardID is their question's, which holds while they stay as they are.
type leftFiles struct {
	Files  []string
	CardID string
}

// memberDelivery is one changed folder's candidate.
type memberDelivery struct {
	ID        string
	Candidate workspace.Delivery
}

// lost says that the Lead can't look at it any more, as on the computer that
// goes on from a backup.
func (intent *deliveryIntent) lost() bool {
	_, err := os.Stat(intent.Members[0].Candidate.Worktree.Path)
	return intent.Review.Review == nil && errors.Is(err, os.ErrNotExist)
}

func (intent *deliveryIntent) member(id string) *memberDelivery {
	for i := range intent.Members {
		if intent.Members[i].ID == id {
			return &intent.Members[i]
		}
	}
	return nil
}

// delivering are the folders that the delivery changes, with their candidates.
func (s *projectState) delivering() iter.Seq2[memberState, *memberDelivery] {
	return func(yield func(memberState, *memberDelivery) bool) {
		for _, member := range s.Members {
			if m := s.Delivery.member(member.ID); m != nil && !yield(member, m) {
				return
			}
		}
	}
}

// sinks are the parts no other part depends on. A lone part is its own
// sink. An integration part that depends on all the others is the only
// one: it starts once they are combined, so its check runs on the combined
// work. Several sinks mean the merged check was skipped.
func (p plan) sinks() []partSpec {
	return slices.DeleteFunc(slices.Clone(p.Parts), func(part partSpec) bool {
		return slices.ContainsFunc(p.Parts, func(other partSpec) bool { return slices.Contains(other.Dependencies, part.ID) })
	})
}

// checkedAgain are the parts of p whose checks catchUp may run once more before
// their milestone's delivery, in their own copies. Parts that go online as they
// finish have none.
func (s *projectState) checkedAgain(p plan) []partSpec {
	if s.online() {
		return nil
	}
	return p.current().sinks()
}

func (s *projectState) setStart(id, base, carried string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for i := range s.Members {
		if s.Members[i].ID == id {
			s.Members[i].Anchor, s.Members[i].Carried = base, carried
		}
	}
}

// prepareDelivery makes the milestone one commit in every folder it changed,
// or takes the parts' own commits when they go online, and saves them as one
// draft, which the Lead then reviews. They hold the files the workers checked.
func (e *Engine) prepareDelivery(ctx context.Context, s *projectState) error {
	// Checks may run again here, and the customer opens the result here.
	if programs, _, _ := e.programs(ctx, s.Plan.current().Parts...); len(programs) != 0 {
		doing, clear := e.activity(ctx, "App", "The app is getting the programs ready that the milestone needs", s.ChannelID)
		tryInstall(doing, e.local, workspace.Worktree{}, programs)
		clear()
	}
	intent := &deliveryIntent{}
	var folders []workspace.Checkout
	var built []memberState
	tips, commits := map[string]string{}, map[string]string{}
	for _, member := range s.Members {
		tip, err := e.cfg.Workspaces.InternalTip(ctx, member.Repository)
		if err != nil {
			return err
		}
		if tips[member.ID] = tip; tip != member.Anchor || s.gaveFiles(member) {
			built = append(built, member)
		}
		commits[member.Repository.CommonDir] = tip
	}
	intent.Check = e.proof(ctx, s, commits)
	if len(built) == 0 {
		// The milestone only tried something, or a worker built nothing. The
		// Lead hears that no file changed, and its review says which it is.
		built = s.Members
	}
	for _, member := range built {
		id, tip := member.ID, tips[member.ID]
		var candidate workspace.Delivery
		var err error
		if s.online() || tip == member.Anchor || len(s.titled(member)) != 0 && !e.cfg.Workspaces.Signs(ctx, member.Repository.Folder) { // the parts' own commits aren't signed
			candidate, err = e.cfg.Workspaces.DeliverAsIs(ctx, member.Repository, member.Anchor, tip, tip)
		} else {
			candidate, err = e.cfg.Workspaces.PrepareDelivery(ctx, member.Repository, member.Anchor, tip, s.deliveryMessage(member))
		}
		if err != nil {
			return fmt.Errorf("%s: %w", member.Name, err)
		}
		folders = append(folders, workspace.Checkout{Project: member.Repository, Commit: candidate.Candidate, Submodules: candidate.ChangedSubmodules()})
		intent.Members = append(intent.Members, memberDelivery{ID: id, Candidate: candidate})
	}
	trees, err := e.cfg.Workspaces.PrepareFolders(ctx, folders)
	if err != nil {
		return err
	}
	for i, tree := range trees {
		intent.Members[i].Candidate.Worktree = tree
	}
	s.Delivery = intent
	return e.save(ctx, s)
}

// titled are the messages of the parts that changed this folder and have one in
// the repository's own form.
func (s *projectState) titled(member memberState) (messages []string) {
	for _, part := range s.Plan.current().Parts {
		if done := s.Completed[part.ID]; part.CommitTitle != "" && done.Integration.Commit != "" && done.Attempt.Project.Equal(member.Repository) {
			messages = append(messages, part.subject())
		}
	}
	return messages
}

// deliveryMessage is that of a milestone which this folder gets as one commit.
func (s *projectState) deliveryMessage(member memberState) string {
	return cmp.Or(strings.Join(s.titled(member), "\n\n"), s.Plan.Milestone.Title)
}

// gaveFiles says whether the customer got files out of this folder's parts.
func (s *projectState) gaveFiles(member memberState) bool {
	for _, receipt := range s.Completed {
		if len(receipt.Files) != 0 && receipt.Attempt.Project.Equal(member.Repository) {
			return true
		}
	}
	return false
}

// clearFinished deletes what earlier milestones packed for the customer, where
// this one packed something. What their button opens stays, and so does what a
// part that was planned early builds on.
func (s *projectState) clearFinished(launch *store.LaunchSpec) {
	packed, used := []string{}, append(slices.Clone(launch.Command), launch.Path)
	for _, part := range s.Plan.Parts {
		packed = append(packed, s.Completed[part.ID].Files...)
		if part.Milestone != 0 {
			used = append(used, s.received(part)...)
		}
	}
	for _, member := range s.Members {
		workspace.ClearFinished(member.Repository.Folder, packed, used)
	}
}

// catchUp is what happens when the operator's branches moved while the
// agents worked. Right before the delivery, Git puts the work on the newest
// state of every folder that moved, and the check of every sink part runs
// once more there, with the folders the milestone didn't change as the
// operator has them now. Work that no longer fits goes to the Lead. Parts that
// are online already stay as they are: they only join what the operator has.
func (e *Engine) catchUp(ctx context.Context, s *projectState) error {
	if s.online() {
		return e.joinFolders(ctx, s)
	}
	intent := s.Delivery
	caughtUp, others := map[string]workspace.Delivery{}, map[string]string{}
	moved, commits := map[string]string{}, map[string]string{}
	for _, member := range s.Members {
		id, commit := member.ID, member.Anchor
		if d := intent.member(id); d != nil {
			candidate := d.Candidate
			state, err := e.cfg.Workspaces.DeliveryState(ctx, member.Repository, candidate)
			if err == nil && state == workspace.Moved {
				candidate, err = e.cfg.Workspaces.CatchUp(ctx, member.Repository, candidate, s.deliveryMessage(member))
				caughtUp[id] = candidate
			}
			if conflict := (*workspace.ConflictError)(nil); errors.As(err, &conflict) {
				return e.restart(ctx, s, map[string]string{id: conflict.Onto}, "", fmt.Errorf("the operator's branch moved and the milestone no longer fits it: %w", err))
			}
			if err != nil {
				return err
			}
			if commit = candidate.Candidate; candidate.Parent != member.Anchor {
				moved[id] = candidate.Parent
			}
		} else {
			var err error
			if commit, err = e.cfg.Workspaces.TargetTip(ctx, member.Repository); err != nil {
				return err
			}
			if commit != member.Anchor {
				moved[id], others[id] = commit, commit
			}
		}
		commits[member.Repository.CommonDir] = commit
	}
	if len(caughtUp) == 0 && len(others) == 0 {
		return nil
	}
	for _, part := range s.Plan.current().sinks() {
		if part.System != "" && part.System != runtime.GOOS || e.proven(ctx, s, part, commits) {
			continue
		}
		if err := e.cfg.AdmitWork(s.Repository.Folder); err != nil {
			return err
		}
		_, clear := e.activity(ctx, "App", "The app is checking “"+part.Title+"” again, together with everything else", s.ChannelID)
		result, err := e.checkAgain(ctx, s, part, commits)
		clear()
		if ctx.Err() != nil {
			return ctx.Err() // a Stop, not a failing check
		}
		if err == nil && !result.Passed {
			err = checkFailure(result)
		}
		if err != nil {
			return e.restart(ctx, s, moved, part.ID, fmt.Errorf("the milestone was checked again on the operator's moved branches and failed there: %w", err))
		}
	}
	intent.Check = e.proof(ctx, s, commits)
	for id, candidate := range caughtUp {
		intent.member(id).Candidate = candidate
	}
	for id, base := range others {
		if err := e.follow(ctx, s, id, base); err != nil {
			return err
		}
	}
	return e.save(ctx, s)
}

// proven reports whether a part's check ran on the files of these commits, which
// are by repository.
func (e *Engine) proven(ctx context.Context, s *projectState, part partSpec, commits map[string]string) bool {
	return !slices.ContainsFunc(s.Members, func(m memberState) bool {
		return !e.cfg.Workspaces.SameFiles(ctx, m.Repository, s.Completed[part.ID].CheckedOn[m.Repository.CommonDir], commits[m.Repository.CommonDir])
	})
}

// proof is the check that proves the milestone on these commits, or nil: that of
// its only last part, if it ran on them.
func (e *Engine) proof(ctx context.Context, s *projectState, commits map[string]string) *checks.Result {
	if ends := s.Plan.current().sinks(); len(ends) == 1 && e.proven(ctx, s, ends[0], commits) {
		return new(s.Completed[ends[0].ID].Check)
	}
	return nil
}

// joinFolders brings the milestone together with the operator's own commits
// in every folder that has some. The project's private branch stays without
// them: only the operator puts those online.
func (e *Engine) joinFolders(ctx context.Context, s *projectState) error {
	moved := false
	for member, m := range s.delivering() {
		repo, d := member.Repository, &m.Candidate
		state, err := e.cfg.Workspaces.DeliveryState(ctx, repo, *d)
		if err != nil {
			return err
		}
		if state != workspace.Moved {
			continue
		}
		mine, err := e.cfg.Workspaces.TargetTip(ctx, repo)
		if err != nil {
			return err
		}
		both, err := e.join(ctx, s, repo, mine, d.Candidate, "They come from the operator's own commits in the project's folder. Keep what both sides are for.")
		if err != nil {
			return err
		}
		next, err := e.cfg.Workspaces.DeliverAsIs(ctx, repo, d.Anchor, d.Tip, both)
		if err != nil {
			return err
		}
		next.Worktree = d.Worktree
		*d, moved, s.Delivery.Check = next, true, nil // it ran without them
	}
	if !moved {
		return nil
	}
	return e.save(ctx, s)
}

// follow moves a folder's private ref and base to target.
func (e *Engine) follow(ctx context.Context, s *projectState, id, target string) error {
	member, err := s.member(id)
	if err != nil {
		return err
	}
	expected, err := e.cfg.Workspaces.InternalTip(ctx, member.Repository)
	if err == nil {
		err = e.cfg.Workspaces.Advance(ctx, member.Repository, expected, target)
	}
	if err == nil {
		s.setStart(id, target, "")
	}
	return err
}

// restart starts the milestone over on the operator's moved branches when
// the work no longer fits them: Git can't re-apply it, or its check fails on
// the operator's moved branches. The delivery is dropped, each moved folder's
// private ref moves to the operator's branch, the failed part, the parts
// combined in those folders and the ones that built on them no longer count, and the Lead
// revises the milestone from the cause, like any failed work. Once a folder
// has the milestone, the project pauses with the cause instead.
func (e *Engine) restart(ctx context.Context, s *projectState, moved map[string]string, failed string, cause error) error {
	if e.deliveryStarted(ctx, s) {
		return cause
	}
	s.Delivery = nil
	s.reopen(s.Plan, failed)
	for id, target := range moved {
		if err := e.follow(ctx, s, id, target); err != nil {
			return errors.Join(err, e.save(ctx, s))
		}
		member, err := s.member(id)
		if err != nil {
			return errors.Join(err, e.save(ctx, s))
		}
		for part, receipt := range s.Completed {
			if len(s.Members) < 2 || receipt.Integration.Worktree.Project.Equal(member.Repository) {
				s.reopen(s.Plan, part)
			}
		}
	}
	if err := e.save(ctx, s); err != nil {
		return err
	}
	return &workFailure{cause: cause}
}

// reviewDelivery asks the Lead to review the checked candidates. On rework
// the delivery is dropped and the revised plan runs; on acceptance the
// review is saved with the delivery.
func (e *Engine) reviewDelivery(ctx context.Context, s *projectState) error {
	intent := s.Delivery
	if err := e.progress(ctx, s, "running", "Reviewing checked milestone"); err != nil {
		return err
	}
	var roots, candidates []string
	for member, m := range s.delivering() {
		tree := m.Candidate.Worktree.Path
		candidate := fmt.Sprintf("%s at %s (commit %s)", member.Name, tree, m.Candidate.Candidate)
		for _, child := range m.Candidate.Children {
			candidate += fmt.Sprintf("\nSubmodule %s: pointer %s -> %s. Review its changed files under %s.", child.Path, child.Parent, child.Candidate, filepath.Join(tree, child.Path))
		}
		roots, candidates = append(roots, tree), append(candidates, candidate)
	}
	finished := ""
	for _, member := range s.Members {
		if given := workspace.Given(member.Repository.Folder); len(given) != 0 {
			finished += fmt.Sprintf("\nThe customer has these finished files in their project folder %s, the newest last: %s.", member.Repository.Folder, strings.Join(given, ", "))
			roots = append(roots, filepath.Join(member.Repository.Folder, workspace.FinishedFolder))
		}
	}
	channel, at, err := e.lead(ctx, s, roots...)
	if err != nil {
		return err
	}
	defer e.leave(at)
	// The lead was opened with these candidates' folders; the next turn opens afresh.
	defer e.releaseLead(s.ProjectID)

	evidence := "Each part passed its own check, and there was no separate check of the combined work; do not claim there was one."
	if intent.Check != nil {
		evidence = fmt.Sprintf("The verified check %q succeeded; output:\n%s\n%s", intent.Check.Command, intent.Check.Stdout, intent.Check.Stderr)
	}
	var unchanged []string
	for _, part := range s.Plan.current().Parts {
		if receipt := s.Completed[part.ID]; len(receipt.Files) == 0 && receipt.Integration.Commit == "" {
			unchanged = append(unchanged, fmt.Sprintf("%s (%s)", part.ID, part.Title))
		}
	}
	if len(unchanged) != 0 {
		evidence += "\nThese parts changed no file, whatever their summary says: " + strings.Join(unchanged, ", ") + ". That is right for a part that only tests or tries something. If one was meant to change something, ask for rework."
	}
	evidence += finished + s.reviews()
	goal := ""
	if done := s.Roadmap[s.Plan.Milestone.Number-1].Goal; done != "" {
		goal = "\nIt's done when: " + done
	}
	prompt := fmt.Sprintf("Review milestone %d revision %d against the candidate: %s. Context: %s.%s\n%s\nReturn review with the exact current revision. On acceptance include launch when the project can be tried: kind open with the path of a file to open, also a finished one, or kind run with the start command as argv (run in the project folder) and the local http://127.0.0.1:PORT URL it serves, and the folder it is in. Otherwise set launch to null. On accept and remaining milestones, return the very next plan with revision+1 and current based_on_revision. Its parts that are planned already go on by themselves, so write only those that are missing. To change one, write it again with the same id; to drop one, put it in changes.cancel. On final success use done=true and plan=null. On rework return a new revision of the same milestone.",
		s.Plan.Milestone.Number, s.Plan.Revision, strings.Join(candidates, "; "), at.packet, goal, evidence)
	var output leadTurn
	key := fmt.Sprintf("review:%d:%s", s.Plan.Revision, intent.Members[0].Candidate.Candidate)
	if err := e.askLead(ctx, channel, s, at, "Reviewing milestone", prompt, &output, func() error {
		if output.Review == nil && output.Plan == nil && output.pauses(at.heard) {
			return nil
		}
		if err := validateReview(s, output); err != nil {
			return err
		}
		return s.validateLaunch(intent, output.Review)
	}); err != nil {
		return err
	}
	source := leadSource{key: key, messages: at.heard}
	if output.Review == nil {
		source.key = "pause:" + rand.Text()                                 // the same review can be paused again
		return cmp.Or(e.applyLead(ctx, s, output, source), errInputPending) // Resume has it reviewed
	}
	err = e.applyLead(ctx, s, output, source)
	if err == nil && s.Delivery == nil {
		err = e.flushCleanup(ctx, s)
	}
	return err
}

// validateLaunch checks the Lead's launch against the candidate of the folder
// it names, or against what the customer has in their Finished folder: its
// shape, and that the file to open is there.
func (s *projectState) validateLaunch(intent *deliveryIntent, review *review) error {
	if review == nil || review.Launch == nil {
		return nil
	}
	member, err := s.member(review.Launch.Folder)
	if err != nil {
		return err
	}
	spec, folder := review.Launch, member.Repository.Folder
	if !strings.HasPrefix(spec.Path, workspace.FinishedFolder+"/") {
		if d := intent.member(member.ID); d != nil { // the milestone changes nothing in the others
			folder = d.Candidate.Worktree.Path
		}
	}
	spec.Folder = member.ID
	if review.Verdict != "accept" {
		return errors.New("a review can describe a launch only for an accepted checked candidate")
	}
	if err := store.ValidateLaunch(*spec); err != nil || spec.Kind == "run" {
		return err
	}
	file := filepath.Join(folder, filepath.FromSlash(spec.Path))
	info, err := os.Stat(file)
	if err != nil {
		return errors.New("launch.open must name a file in the checked candidate, or one of the customer's finished files with its whole path from " + workspace.FinishedFolder + "/ on")
	}
	if info.IsDir() && platform.ProgramFor(file) == "" {
		return errors.New("launch.open names a folder; name the file in it that the customer starts or opens")
	}
	return nil
}

// deliveryStarted reports whether Git shows the accepted candidate in some folder
// already. A started delivery finishes before new chat is handled, so all
// folders change or none.
func (e *Engine) deliveryStarted(ctx context.Context, s *projectState) bool {
	if s.Delivery == nil || s.Delivery.Review.Review == nil {
		return false
	}
	for member, m := range s.delivering() {
		if m.Candidate.Tip != m.Candidate.Anchor {
			if state, err := e.cfg.Workspaces.DeliveryState(ctx, member.Repository, m.Candidate); err == nil && state == workspace.Delivered {
				return true
			}
		}
	}
	return false
}

// deliver brings the reviewed milestone into every folder it changes, all
// or none. The work catches up with branches the operator moved, then Git's
// dry run runs in every folder, and only then does each branch move. A folder
// that already has its candidate, from before a crash or a hold, is left as
// it is.
func (e *Engine) deliver(ctx context.Context, s *projectState) error {
	if s.Delivery.Review.Review == nil {
		if err := e.reviewDelivery(ctx, s); err != nil || s.Delivery == nil || e.hasOpenQuestion(ctx, s) {
			return err
		}
	}
	intent := s.Delivery
	started := e.deliveryStarted(ctx, s)
	if err := e.catchUp(ctx, s); err != nil {
		return err
	}
	// Git's own dry run in every folder before the first write.
	refused := &workspace.DeliveryRefusedError{}
	for member, m := range s.delivering() {
		err := e.cfg.Workspaces.CheckDelivery(ctx, member.Repository, m.Candidate)
		var folder *workspace.DeliveryRefusedError
		switch {
		case errors.As(err, &folder) && len(s.Members) > 1:
			refused.AddFolder(member.Name, folder)
		case errors.As(err, &folder):
			refused = folder
		case err != nil:
			return err
		}
		if m.Candidate.Open = nil; folder != nil {
			m.Candidate.Open = slices.Clone(folder.Protected) // it goes ahead once all of them are allowed
		}
	}
	refused.Protected = slices.DeleteFunc(refused.Protected, func(name string) bool { return slices.Contains(intent.Open, name) })
	if len(refused.Paths) != 0 || len(refused.Protected) != 0 || refused.Detail != "" {
		return refused
	}
	if !started {
		if e.parked(ctx, s) {
			return errInputPending
		}
		if err := e.inputQueued(ctx, s); err != nil {
			return err
		}
	}
	programs := e.programsIn(ctx, s)
	for member, m := range s.delivering() {
		if err := e.cfg.Workspaces.Deliver(ctx, member.Repository, m.Candidate); err != nil {
			return fmt.Errorf("%s: %w", member.Name, err)
		}
	}
	return e.finishDelivery(ctx, s, programs)
}

// finishDelivery runs once every folder has its candidate: the next
// milestone starts from what was delivered, and one delivery message says it
// all, also which of the customer's programs had the project open.
func (e *Engine) finishDelivery(ctx context.Context, s *projectState, programs []string) error {
	intent := s.Delivery
	if err := e.bringBack(ctx, s, intent); err != nil {
		return err
	}
	review := intent.Review.Review
	summary := review.Summary
	var files []string
	var folders []store.DeliveryFolder // a one-folder delivery lists none
	submodules := false
	for member, m := range s.delivering() {
		submodules = submodules || !s.online() && slices.ContainsFunc(m.Candidate.Children, func(c workspace.ChildDelivery) bool { return c.Parent != c.Candidate })
		changed, err := e.cfg.Workspaces.ChangedFiles(ctx, member.Repository, m.Candidate.Anchor, m.Candidate.Tip)
		if err != nil {
			return err
		}
		// The next milestone starts from what was delivered, or from the parts
		// as they are online.
		base := m.Candidate.Tip
		if !s.online() {
			if base, err = e.cfg.Workspaces.AdoptDelivery(ctx, member.Repository, m.Candidate); err != nil {
				return fmt.Errorf("%s: %w", member.Name, err)
			}
		}
		s.setStart(m.ID, base, "")
		if len(s.Members) == 1 {
			files = changed
			continue
		}
		if m.Candidate.Candidate == m.Candidate.Anchor && !s.gaveFiles(member) {
			continue // nothing came of it but the Lead's summary
		}
		folders = append(folders, store.DeliveryFolder{ID: member.ID, Name: member.Name, Path: member.Repository.Folder, Commit: m.Candidate.Candidate})
		for _, path := range changed {
			files = append(files, member.Name+"/"+path)
		}
	}
	if again := loadAgain(programs); again != "" {
		summary += "\n\n" + strings.TrimSpace(again)
	}
	if submodules {
		summary += "\n\nPush the submodule branches before you push the main repository."
	}
	var check *store.CheckSummary
	if intent.Check != nil {
		check = checkSummary(*intent.Check)
	}
	p := s.Plan
	done := intent.Review.Done
	goal := s.Roadmap[p.Milestone.Number-1].Goal
	s.Requirements, s.Roadmap = s.changedRoadmap(intent.Review.Roadmap)
	s.Roadmap[p.Milestone.Number-1].Goal = goal // the one it was reviewed against
	commit := intent.Members[0].Candidate.Candidate
	if _, err := e.cfg.Store.SaveDelivery(ctx, store.DeliveryInput{
		ProjectID: s.ProjectID, Commit: commit, Name: p.Milestone.Name, Title: p.Milestone.Title, Text: summary, Folders: folders,
		Milestone: p.Milestone.Number, Total: len(s.Roadmap), TryIt: []string{p.Milestone.TryIt}, Done: done,
		Check: check, ChangedFiles: files, Launch: review.Launch, MergedCheckSkipped: len(p.Parts) != 0 && intent.Check == nil,
	}); err != nil {
		return err
	}
	s.clearFinished(cmp.Or(review.Launch, &store.LaunchSpec{}))
	if err := e.learnFrom(ctx, s); err != nil {
		return err
	}
	s.Delivery = nil
	e.noteFolders(ctx, s)
	if s.Done = done; done { // the next one was given up, and may be another one some day
		s.Plan = s.Plan.current()
	}
	var closes []string
	if intent.Review.Plan != nil {
		closes = s.revise(*intent.Review.Plan)
	}
	s.resume()
	if err := e.save(ctx, s); err != nil {
		return err
	}
	if intent.Review.Plan != nil {
		if err := errors.Join(e.closeQuestions(ctx, s, closes), e.projectPlan(ctx, s)); err != nil {
			return err
		}
	}
	if s.Done || e.parked(ctx, s) {
		e.releaseLead(s.ProjectID)
	}
	return e.flushCleanup(ctx, s)
}
