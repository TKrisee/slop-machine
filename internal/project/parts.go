package project

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/TKrisee/slop-machine/internal/bench"
	"github.com/TKrisee/slop-machine/internal/checks"
	"github.com/TKrisee/slop-machine/internal/runner"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

type partResult struct {
	part            partSpec
	tree            workspace.Worktree
	commit, summary string
	provider, model string
	workerName      string
	awaits          string // the name of the worker that this one waits for
	turn            bool   // it waits for its turn on its computer
	check           checks.Result
	review          string // what came of the Reviewer's look
	err             error
	failures        []learningFailure
}

// readyParts are the parts that can start once those in completed are done.
func readyParts[T any](p plan, completed map[string]T) []partSpec {
	open := func(id string) bool { _, done := completed[id]; return !done }
	return slices.DeleteFunc(slices.Clone(p.Parts), func(part partSpec) bool {
		return !open(part.ID) || slices.ContainsFunc(part.Dependencies, open)
	})
}

// ready are the parts that can start now. Of the next milestone that is none once
// this one is done, because its delivery comes first.
func (s *projectState) ready() []partSpec {
	if s.milestoneDone() {
		return nil
	}
	return readyParts(s.Plan, s.Completed)
}

// milestoneDone reports whether every part of the milestone is finished.
func (s *projectState) milestoneDone() bool {
	return !slices.ContainsFunc(s.Plan.current().Parts, func(part partSpec) bool { _, done := s.Completed[part.ID]; return !done })
}

// building reports whether the milestone has begun and some of its parts can
// run now.
func (s *projectState) building() bool {
	return s.BranchMode != nil && s.BranchMode.Number == s.Plan.Milestone.Number && s.Delivery == nil &&
		slices.ContainsFunc(s.ready(), func(part partSpec) bool { return s.held[part.ID] == "" })
}

// subject is the message of the part's commit.
func (p partSpec) subject() string {
	return cmp.Or(strings.TrimSpace(p.CommitTitle), "Part "+p.ID+": "+p.Title)
}

// reopen makes a part of p count as not done, and with it every part that
// built on it.
func (s *projectState) reopen(p plan, id string) {
	receipt, done := s.Completed[id]
	if !done {
		return
	}
	delete(s.Completed, id)
	s.left = append(s.left, leftCopy{id: id, tree: receipt.Attempt})
	for _, part := range p.Parts {
		if slices.Contains(part.Dependencies, id) {
			s.reopen(p, part.ID)
		}
	}
}

// received are the files that the parts this one builds on, directly or through
// others, gave the customer. Where one of them made a file anew that it got from
// another, the new one counts.
func (s *projectState) received(part partSpec) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var before, files []string // before is from delivered milestones
	seen := map[string]bool{}
	var add func(partSpec)
	add = func(part partSpec) {
		before = append(before, part.Received...)
		for _, id := range part.Dependencies {
			if !seen[id] {
				seen[id] = true
				add(s.Plan.part(id))
				files = append(files, s.Completed[id].Files...)
			}
		}
	}
	add(part)
	return workspace.LastOfName(append(before, files...))
}

// beginning is what a part's worker finds when it begins.
type beginning struct {
	tree    workspace.Worktree
	on      string // the ID of the computer it is on, or was to be, "" for the main one
	resumed bool   // the work of an earlier worker of the part is in the folder
}

// prepareWavePart gives a part its folder: the one an earlier worker of the
// part left, or a new one on the computer that is chosen for it. Where an
// earlier one can't go on, has other submodules than the plan wants now, or went
// when a plan cancelled the part, the new one has the last commit from there.
func (e *Engine) prepareWavePart(ctx context.Context, s *projectState, part partSpec) (b beginning, err error) {
	member, err := s.member(part.Folder)
	if err != nil {
		return b, err
	}
	s.mu.Lock()
	old := s.Attempts[part.ID].Allow(part.Submodules)
	s.mu.Unlock()
	there, listed := e.computer(old.On)
	stays, err := e.stays(ctx, s, part, old)
	if err != nil {
		return b, err
	}
	var to bench.Computer
	if s.known(part.ID).to != "" { // things may have changed since it left
		defer s.known(part.ID, func(f *partFacts) { f.to = "" })
		if to, err = e.freer(ctx, s, part); err != nil {
			return b, err
		}
		s.known(part.ID, func(f *partFacts) { f.to = to.ID })
	}
	// A part that moved to another folder starts again.
	same := old.Path != "" && old.Project.Equal(member.Repository) && len(old.Siblings) == len(s.Members)-1
	stays = same && stays && to.ID == ""
	begun := workspace.Worktree{Project: member.Repository}
	if same {
		begun, b = old, beginning{tree: old, on: old.On, resumed: true}
		resume := stays && old.Has(selectedSubmodules(part))
		at, err := e.benchOf(old)
		if err == nil && resume {
			err = at.Resume(ctx, old)
		} else if err == nil { // all of its work, for a new folder
			begun, err = at.Save(ctx, s.job(part, old.Project), old)
		}
		waits := listed && bench.GivenUp(there, e.since).After(time.Now())
		switch {
		case err == nil && resume:
			e.gave(there.ID)
			s.mu.Lock()
			defer s.mu.Unlock()
			if sameFolder(s.Attempts[part.ID], old) { // the plan may have dropped it meanwhile
				s.Attempts[part.ID] = old
			}
			return b, errors.Join(e.cfg.Workspaces.NameWork(ctx, s.ProjectID, s.storedID(part), old), e.saveLocked(ctx, s))
		case errors.Is(err, workspace.ErrUnsafe):
			return b, fmt.Errorf("%w: it needs a new folder, and its work can't go along: %w", errBlocked, err)
		case err != nil && old.On != "" && !stays: // what has come from there has to do
		case err != nil && old.On == "" && !errors.Is(err, bench.ErrGone), errors.Is(err, bench.ErrAway) && waits, err != nil && !errors.Is(err, bench.ErrAway) && !errors.Is(err, bench.ErrGone):
			return b, err
		case errors.Is(err, bench.ErrGone):
			s.known(part.ID, func(f *partFacts) { f.gone = old.Path })
		}
	}
	if old.Path == "" { // the plan may have just cancelled it, with its work still on its way
		if err := e.drops.Of(bench.WithPause(ctx, pausing(ctx)), e.cfg.Computers, s.partID(part)); err != nil {
			return b, err
		}
	}
	commit, err := e.cfg.Workspaces.LastWork(ctx, s.ProjectID, s.partID(part), &begun)
	if errors.Is(err, workspace.ErrUnsafe) {
		return b, fmt.Errorf("%w: what was done before can't go along: %w", errBlocked, err)
	} else if err != nil {
		return b, err
	}
	c := bench.Chosen{Computer: to}
	if to.ID == "" {
		c, err = e.partComputer(ctx, s, part, true)
	} else {
		e.gave(to.ID)
	}
	switch {
	case err != nil:
		return beginning{}, err
	case !c.Until.IsZero():
		return beginning{on: c.Awaited.ID}, bench.ErrAway
	case c.ID == "":
		return beginning{}, fmt.Errorf("%w: none of the customer's computers can do this part now. %s", errBlocked, strings.Join(c.Why, "; "))
	}
	b = beginning{resumed: commit != ""}
	if c.ID != store.MainComputer {
		b.on = c.ID
	}
	if b.tree, err = e.preparePartAttempt(ctx, s, part, c.Computer, begun, commit); err != nil {
		return b, err
	}
	e.drops.Leave(s.partID(part))
	e.dropCopy(ctx, s, old)
	return b, nil
}

// runPart runs the part's worker in its folder.
func (e *Engine) runPart(ctx context.Context, s *projectState, part partSpec, begins beginning, packet string) (result partResult) {
	tree, resumed := begins.tree, begins.resumed
	result.part, result.tree = part, tree
	at, err := e.benchOf(tree)
	off, offErr := e.connectorsOff(ctx, s.ProjectID, tree.On, "worker")
	if result.err = errors.Join(err, offErr); result.err != nil {
		return
	}
	if result.err = e.partAccess(ctx, s, part, tree.On); result.err != nil {
		return
	}
	for _, need := range part.Needs { // one that is on by now, but not on this computer
		if need.Role == "worker" && slices.Contains(off["worker"], need.Server) {
			result.err = &accessNeed{access: "mcp", what: "the connection to " + need.Server, server: need.Server, role: need.Role}
			return
		}
	}
	if result.err = e.installPrograms(ctx, s, part, at, tree); result.err != nil {
		return
	}
	partID := s.partID(part)
	member := workerID(partID)
	ctx, clear := e.activity(ctx, "Worker", "Worker is setting up the part", s.ChannelID, "thread:"+partID)
	defer clear()
	setComputer(ctx, tree.On)
	place, err := at.Sit(ctx, s.job(part, tree.Project), tree)
	if err != nil {
		result.err = err
		return
	}
	model, effort, role := "", "", "worker"
	if part.Model != nil && part.Effort != nil {
		model, effort = *part.Model, *part.Effort
	}
	if part.Narrow {
		model, effort, role = "", "low", "narrow"
	}
	limited := s.known(part.ID).limited
	who := bench.Seat{Role: role, Member: member, Model: model, Effort: effort, Image: part.Image, Skills: part.Skills, Needs: s.demand(part).Servers, Chat: e.chatGuidance(ctx, s),
		Tools: append(e.chatTools(s.ProjectID, member), e.updateTool(s, part, place), e.historyTool(s.ProjectID))}
	if limited != nil {
		who.Avoid = limited.Provider
	}
	channel, err := place.Open(ctx, who)
	if err != nil {
		result.err = err
		if limited != nil {
			result.err = errors.Join(limited, err) // no other provider: the usage limit waits
		}
		return
	}
	result.provider, result.model, effort = bench.Choice(channel, model)
	worker, err := e.cfg.Store.SetPartWorker(ctx, s.ProjectID, partID, true, result.provider, result.model, effort, e.computerName(tree.On))
	if err != nil {
		bench.Close(channel)
		result.err = err
		return
	}
	actor := worker.Name
	defer e.finishPartWorker(ctx, s, partID)
	defer func() {
		if err := bench.Close(channel); errors.Is(err, bench.ErrServersRun) {
			result.err = &modelOutcomeError{Outcome: runner.OutcomeFailed, Detail: "MCP upstream exit could not be confirmed", Cause: err}
		}
	}()
	result.workerName = actor
	author := store.Author{ID: member, Name: actor, Kind: "worker", Provider: result.provider, Model: result.model}
	setActor(ctx, actor, "is setting up the part")
	moved, news := s.known(part.ID).moved, ""
	if resumed {
		if news, result.err = e.bringIn(ctx, s, part, place); result.err != nil {
			return
		}
		result.tree = place.Tree()
	}
	last := ""
	if resumed || moved { // there may be a report without any files yet
		if last, result.err = e.finishedBefore(ctx, s, &result, place, moved); result.err != nil {
			return
		}
	}
	if err := e.partProgress(ctx, s, part, "running", "", tree, result.provider, result.model); err != nil {
		result.err = err
		return
	}
	var report workerReport
	turnCtx, untried := bench.Untried(context.WithValue(ctx, seatKey{}, &seat{member: member, name: actor, channelID: s.ChannelID, early: part.Milestone != 0}))
	briefed := false
	// turn has the worker work until its check passes. Its message is for the
	// customer, or for the member it answers.
	turn := func(input, to string) error {
		defer func() { // told last, so that nothing it does then changes anything about its part
			ctx, cancel := context.WithTimeout(turnCtx, 2*time.Minute)
			defer cancel()
			if owed, err := e.cfg.Store.Remind(ctx, member); err == nil && len(owed) != 0 {
				_ = e.ask(ctx, channel, s, "WorkerReport", "The customer still waits for your answer to "+strings.Join(owed, ", ")+". Give it now with "+postTool+", in a sentence or two and with their message's number as `on`. If you have answered already, or if it needs no words, an emoji on their message is enough. Do nothing else, and then return your last report again.", &workerReport{})
			}
		}()
		// Before it counts as told what waits for it.
		e.cfg.Gate.Admit(ctx)
		defer func() { result.tree = place.Tree() }() // it may have been brought up to date
		setActor(ctx, actor, "is working on the part")
		if !briefed {
			chat, err := e.workerChat(ctx, s.ProjectID, member)
			if err != nil {
				return err
			}
			brief := workerPartInput(packet, tree.Path, s.needs(part), part) + tree.SubmoduleNote() + fmt.Sprintf("\nConnectors of the customer's that you don't have yet and can ask for, by exact name (blocked, with access mcp): %q\n", off["worker"]) + chat
			if siblings := tree.SiblingFolders(); len(siblings) != 0 {
				brief += "\nRead-only sibling checkouts at frozen integration tips:\n" + strings.Join(siblings, "\n")
			}
			if resumed {
				brief += "\nThis part was worked on before, and that work is still in this folder. If you remember doing it, go on where you were: what ran then has ended, and your $TMPDIR is empty. If not, look at it first. Keep what fits the assignment. The customer knows that the work goes on, so don't write that you're back." + news
			}
			if last != "" {
				brief += "\nThe last report on it, which may be older than some of what is in the folder: " + last
			}
			if moved {
				brief += "\nThis part was begun in another folder, maybe on another computer. A program or connector that was missing there may be here, so look yourself. What Git doesn't keep isn't here: do again what this part needs of it, such as installed packages and files for the customer."
			}
			input, briefed = strings.TrimSpace(brief+part.waited+"\n"+input), true
		}
		rules, err := e.rulesText(ctx, s.ProjectID, false) // they may have changed since its last turn
		if err != nil {
			return err
		}
		check := "call the project tool run_check with no arguments"
		if tree.On != "" { // no command of the main computer's runs there without an agent
			check = fmt.Sprintf("call the project tool run_check with the command that proves on this computer what the planned check proves, which is `%s`,", part.Check.Command)
		}
		input += rules + "\nAfter your final edit, " + check + " and wait for its result. Do not separately run the planned check in a shell. Only report completion after the tool confirms success."
		if err := e.askValid(turnCtx, channel, s, "WorkerReport", input, &report, func() error { return e.validateReport(turnCtx, report, off["worker"], untried) }); err != nil {
			return err
		}
		s.known(part.ID, func(f *partFacts) { f.lost, f.moved = 0, false })
		result.summary = strings.TrimSpace(result.summary + "\n" + report.Summary)
		if strings.TrimSpace(report.Summary) != "" {
			if err := e.cfg.Store.SendPartMessage(ctx, store.PartMessageInput{
				ProjectID: s.ProjectID, PartID: partID, ClientID: "report:" + report.runID, Text: report.Summary, Author: author,
			}); err != nil {
				return err
			}
		}
		if report.paused {
			return errInputPending // whoever goes on reads the report
		}
		if report.Status == "blocked" {
			e.sayReport(ctx, s, member, "", report)
			result.awaits, result.turn = report.Blocker.WaitsFor, report.Blocker.TurnHere && report.Blocker.Access == ""
			err := fmt.Errorf("%w: %s", errBlocked, report.Summary)
			if need := report.Blocker; need.Access != "" {
				err = errors.Join(err, &accessNeed{access: need.Access, what: cmp.Or(need.What, need.Program, need.Server), program: need.Program, server: need.Server, NewServer: need.NewServer, role: "worker"})
			}
			return err
		}
		// The worker's own run_check result for these exact files is the proof.
		checked, err := place.Checked(ctx)
		if err != nil {
			return err
		}
		if err := e.cfg.Store.RecordPartCheck(ctx, store.PartCheckInput{ProjectID: s.ProjectID, PartID: partID, Check: *checkSummary(checked)}); err != nil {
			return err
		}
		if !checked.Passed {
			// The worker was told to report only after its check passed; the
			// Lead decides what happens to a part reported with a failing check.
			result.failures = append(result.failures, learningFailure{Part: part.ID, Command: checked.Command, Stdout: learningTail(checked.Stdout)})
			return checkFailure(checked)
		}
		result.commit, result.check = checked.TreeID, checked
		e.sayReport(ctx, s, member, to, report)
		return nil
	}
	if result.commit == "" {
		if result.err = turn("", ""); result.err != nil {
			return
		}
	}
	result.err = e.reviewPart(ctx, s, &result, packet, place, func(input string) error { return turn(input, reviewerID(s.ProjectID)) })
	return
}

// finishedBefore takes up a part whose worker had finished when the work was
// stopped: its last check passed on the files as they are, and nobody has
// written to the worker since. Nobody can tell that of files that parts before
// it gave the customer, which may have been made anew. Only the Reviewer's look is missing. It returns
// that worker's last report, which the next one reads otherwise.
func (e *Engine) finishedBefore(ctx context.Context, s *projectState, r *partResult, place bench.Place, moved bool) (string, error) {
	report, check, err := e.cfg.Store.PartReport(ctx, s.ProjectID, s.partID(r.part))
	if err != nil || moved || !check.Passed || len(s.received(r.part)) != 0 || check.Command != r.part.Check.Command && r.tree.On == "" { // elsewhere the worker writes it
		return report, err
	}
	last := checks.Result{TreeID: check.TreeID, Command: check.Command, Passed: true, ExitCode: check.ExitCode, Stdout: check.OutputTail}
	if same, err := place.TakeUp(ctx, last); err != nil || !same {
		return report, err
	}
	r.summary, r.commit, r.check = report, last.TreeID, last
	return report, nil
}

// switchProvider runs a part again after its worker hit a usage limit, when
// the operator's switch setting is on. The next attempt avoids the limited
// provider, and Resolve picks another. A second limit waits for the reset.
func (e *Engine) switchProvider(ctx context.Context, s *projectState, r partResult) bool {
	var outcome *modelOutcomeError
	if !errors.As(r.err, &outcome) || outcome.Outcome != runner.OutcomeLimited || outcome.Provider == "" ||
		r.part.Image || s.known(r.part.ID).limited != nil {
		return false
	}
	settings, err := e.cfg.Store.Settings(ctx)
	if err != nil || !settings.SwitchWorkersOnLimit {
		return false
	}
	s.known(r.part.ID, func(f *partFacts) { f.limited = outcome })
	return true
}

func (e *Engine) combine(ctx context.Context, s *projectState, r partResult, packet string) error {
	partID := s.partID(r.part)
	ctx, clear := e.activity(ctx, "App", "The app is adding the finished part to the project", s.ChannelID, "thread:"+partID)
	defer clear()
	// What an agent does here about a conflict is lost until all of it is saved.
	ctx, leave := e.cfg.Gate.Hold(ctx)
	defer leave()
	receipt := partReceipt{ID: r.part.ID, Summary: r.summary, Provider: r.provider, Model: r.model, WorkerName: r.workerName,
		Attempt: r.tree, Check: r.check, Review: r.review}
	tip, err := e.cfg.Workspaces.InternalTip(ctx, r.tree.Project)
	if err != nil {
		return err
	}
	integration, err := e.cfg.Workspaces.Combine(ctx, r.tree.Project, tip, r.tree.Base, r.commit, r.part.subject())
	if conflict := (*workspace.ConflictError)(nil); errors.As(err, &conflict) {
		integration, err = e.cfg.Workspaces.PrepareConflict(ctx, r.tree.Project, conflict)
		defer e.dropCopy(ctx, s, integration.Worktree)
		if err != nil {
			return err
		}
		seat := bench.Seat{Member: workerID(partID), Model: r.provider + ":" + r.model, Effort: "low", Skills: r.part.Skills}
		if r.part.Model != nil && r.part.Effort != nil && *r.part.Model == seat.Model { // one that took over works at low effort
			seat.Effort = *r.part.Effort
		}
		policy, costErr := e.local.Cost(ctx, s.ProjectID)
		if costErr != nil {
			return costErr
		}
		if policy != nil { // the worker's computer may have had other models
			seat.Model, seat.Effort = policy.InPlaceOf(s.ProjectID, seat.Model, seat.Effort)
		}
		channel, openErr := e.local.Conflict(ctx, s.job(r.part, r.tree.Project), integration.Worktree, bench.Session{Project: s.ProjectID, Reads: []string{filepath.Dir(packet)}, Narrow: r.part.Narrow, Seat: seat})
		if openErr != nil {
			return openErr
		}
		provider, model, effort := bench.Choice(channel, "")
		if _, presenceErr := e.cfg.Store.SetPartWorker(ctx, s.ProjectID, partID, true, provider, model, effort, ""); presenceErr != nil {
			bench.Close(channel)
			return presenceErr
		}
		integration, err = e.resolveConflicts(ctx, s, channel, integration, "Preserve both parts. Context: "+packet, r.part.subject())
		e.finishPartWorker(ctx, s, partID)
	}
	if err != nil {
		return err
	}
	if e.cfg.Workspaces.SameFiles(ctx, r.tree.Project, r.tree.Base, tip) { // then combining changed no file that it was checked with
		receipt.CheckedOn = map[string]string{r.tree.Project.CommonDir: integration.Commit}
		for _, other := range r.tree.Siblings {
			receipt.CheckedOn[other.Project.CommonDir] = other.Base
		}
	}
	if integration.Commit == tip {
		// A part that changed nothing, such as one that only tests the others,
		// is finished once its check passed. It has no commit to combine.
		integration = workspace.Integration{Worktree: workspace.Worktree{Project: r.tree.Project}}
	}
	receipt.Integration = integration
	if receipt.Files, err = e.giveFiles(ctx, s, r); err != nil {
		return err
	}
	return e.finishPart(ctx, s, receipt)
}

// giveFiles brings the files that a finished part gives the customer, such as
// a packed game, into their project folder and tells them where they are.
func (e *Engine) giveFiles(ctx context.Context, s *projectState, r partResult) ([]string, error) {
	at, err := e.benchOf(r.tree)
	if err != nil {
		return nil, err
	}
	handed, err := at.HandOver(ctx, r.tree, r.part.Title)
	if err != nil || handed.Folder == "" {
		return nil, err
	}
	_, err = e.cfg.Store.SendAppMessage(ctx, store.AppMessageInput{ChannelID: s.ChannelID, Folder: handed.Folder,
		Text: fmt.Sprintf("Finished and in your project folder, under **%s**: %s\n\nThe next milestone’s files take their place. To keep these, copy them to another folder.", workspace.FinishedFolder, strings.Join(handed.Names, ", ")), Detail: handed.Folder})
	return handed.Paths(), err
}

// resolveConflicts has the worker on channel resolve the folder's merge
// conflicts, closes the channel and commits the result.
func (e *Engine) resolveConflicts(ctx context.Context, s *projectState, channel runner.Channel, integration workspace.Integration, prompt, subject string) (workspace.Integration, error) {
	var report workerReport
	rules, err := e.rulesText(ctx, s.ProjectID, false)
	if err == nil {
		prompt = "Resolve the merge conflicts in " + strings.Join(integration.Conflicts, ", ") + ". The app commits the resolution. " + prompt + "\n" + rules
		err = e.askValid(ctx, channel, s, "WorkerReport", prompt, &report, func() error {
			if report.Status != "done" && !report.paused {
				return errors.New("a successful conflict resolution is required")
			}
			return nil
		})
	}
	if err == nil && report.paused {
		err = errInputPending
	}
	bench.Close(channel)
	if err != nil {
		return integration, err
	}
	integration.Conflicts = nil
	integration.Commit, err = e.cfg.Workspaces.Commit(ctx, integration.Worktree, subject)
	return integration, err
}

// finishPart saves the combined part, then moves the folder's private
// integration ref to it with Git's compare-and-swap. A crash in between is
// settled from the saved parts by syncIntegration.
func (e *Engine) finishPart(ctx context.Context, s *projectState, item partReceipt) error {
	part := s.Plan.part(item.ID)
	err := e.cfg.Workspaces.ForgetWork(ctx, s.partID(partSpec{ID: item.ID}), item.Attempt.Project)
	s.mu.Lock()
	s.Completed[item.ID] = item
	s.Failures = 0
	delete(s.Attempts, item.ID)
	err = errors.Join(err, e.saveLocked(ctx, s))
	s.mu.Unlock()
	if err != nil {
		return err
	}
	if item.Integration.Commit != "" {
		if err := e.cfg.Workspaces.Advance(ctx, item.Integration.Worktree.Project, item.Integration.Worktree.Base, item.Integration.Commit); err != nil {
			return err
		}
	}
	at, err := e.benchOf(item.Attempt)
	if err == nil {
		err = at.Finish(ctx, item.Attempt)
	}
	s.known(item.Attempt.On, func(f *partFacts) { f.lost = 0 })
	if on := item.Attempt.On; err == nil && s.known(item.ID).not[on] != "" { // what it lacked there was there after all
		err = e.cfg.Store.SaveReadiness(ctx, s.ProjectID, on, store.Readiness{Ready: true, At: time.Now()})
	}
	if err != nil && item.Attempt.On == "" { // elsewhere there is only a folder left, which goes below
		return err
	}
	if part.ID != "" {
		if err := e.partProgress(ctx, s, part, "merged", item.Review, workspace.Worktree{}, item.Provider, item.Model); err != nil {
			return err
		}
	}
	if item.Attempt.On != "" || !slices.ContainsFunc(s.checkedAgain(s.Plan), func(part partSpec) bool { return part.ID == item.ID }) {
		e.dropCopy(ctx, s, item.Attempt)
	}
	e.Wake() // messages for the worker are the Lead's from now on
	return nil
}

// dropCopy removes a folder nothing uses any more. The other parts may still
// build for hours, and a copy can be large. That also takes a while, so the
// work doesn't wait for it; runParts does before it returns, but not for
// another computer.
func (e *Engine) dropCopy(ctx context.Context, s *projectState, tree workspace.Worktree) {
	e.dropLeft(ctx, s, leftCopy{tree: tree})
}

// dropLeft does so with what a plan has no use for now. A part that a later one
// lists again goes on with the work in it (prepareWavePart).
func (e *Engine) dropLeft(ctx context.Context, s *projectState, old leftCopy) {
	if at, err := e.benchOf(old.tree); err == nil && old.tree.Path != "" { // a computer that isn't listed any more removes it by itself
		e.drops.Drop(ctx, e.cfg.Computers, at, s.ProjectID, old.name, old.tree)
	}
}

// syncIntegration lines each folder's private integration ref up with the
// parts the saved milestone counts as done: the saved parts are the record,
// and Git's ref follows them after a crash or once a part was reopened.
func (e *Engine) syncIntegration(ctx context.Context, s *projectState) error {
	changed, err := e.lineUp(ctx, s, s.Plan, slices.Collect(maps.Keys(s.Completed)))
	if err != nil || !changed {
		return err
	}
	return e.save(ctx, s)
}

// lineUp puts each folder's private integration ref on the combined work of
// the kept parts, with Git's compare-and-swap (`update-ref new old`). They go
// on each other in the order they were combined in before, since a part may
// rest on what another one did without the plan saying so. Where a part between
// them went, Git combines those after it again. A part Git can't re-apply is
// no longer done, so its worker builds it again.
// It reports whether the finished parts changed, which the caller saves; after
// a crash before that, syncIntegration does the same from the saved ones.
func (e *Engine) lineUp(ctx context.Context, s *projectState, next plan, kept []string) (changed bool, err error) {
	for _, member := range s.Members {
		expected, err := e.cfg.Workspaces.InternalTip(ctx, member.Repository)
		if err != nil {
			return changed, err
		}
		var parts []partSpec
		depth := map[string]int{}
		for _, part := range next.Parts {
			receipt, done := s.Completed[part.ID]
			project := receipt.Integration.Worktree.Project
			here := project.Equal(member.Repository) || len(s.Members) == 1 && project.Equal(workspace.Project{})
			if done && slices.Contains(kept, part.ID) && here && receipt.Integration.Commit != receipt.Integration.Worktree.Base &&
				!e.cfg.Workspaces.Contains(ctx, member.Repository, member.start(), receipt.Integration.Commit) { // not one that is online
				parts = append(parts, part)
				if depth[part.ID], err = e.cfg.Workspaces.Depth(ctx, member.Repository, receipt.Integration.Commit); err != nil {
					return changed, err
				}
			}
		}
		slices.SortStableFunc(parts, func(a, b partSpec) int { return cmp.Compare(depth[a.ID], depth[b.ID]) })
		tip, moved := member.start(), map[string]workspace.Integration{}
		for _, part := range parts {
			before := s.Completed[part.ID].Integration
			if before.Worktree.Base == tip {
				tip = before.Commit
				continue
			}
			integration, err := e.cfg.Workspaces.Combine(ctx, member.Repository, tip, before.Worktree.Base, before.Commit, part.subject())
			if errors.Is(err, workspace.ErrConflict) {
				// Parts that built on it go too, in any folder.
				s.mu.Lock()
				s.reopen(next, part.ID)
				s.mu.Unlock()
				_, err := e.lineUp(ctx, s, next, kept)
				return true, err
			}
			if err != nil {
				return changed, fmt.Errorf("re-applying part %s: %w", part.ID, err)
			}
			moved[part.ID], tip = integration, integration.Commit
		}
		s.mu.Lock()
		for id, integration := range moved {
			receipt := s.Completed[id]
			receipt.Integration, changed = integration, true
			s.Completed[id] = receipt
		}
		s.mu.Unlock()
		if err := e.cfg.Workspaces.Advance(ctx, member.Repository, expected, tip); err != nil {
			return changed, err
		}
	}
	return changed, nil
}

func checkFailure(result checks.Result) error {
	return fmt.Errorf("check %q failed: %s", result.Command, strings.TrimSpace(result.Stdout+"\n"+result.Stderr))
}

func workerPartInput(packet, worktree, needs string, part partSpec) string {
	input := fmt.Sprintf("Your part is %s (%s). Work only in %s.\nGoal: %s\nRequirements:\n- %s\nThe rest of the project's state is in %s: the request, the plan, the Lead's notes and the finished parts. It is long, so search it for what you miss here.",
		part.ID, part.Title, worktree, part.Goal, needs, packet)
	for _, need := range part.AccessNeeds {
		if need.Program != "" {
			input += "\nThe app has installed " + need.Program + " on this computer for it."
		}
	}
	if part.Image {
		input += "\nYou have this part because you can generate pictures yourself, with image_gen. Use it where it gives the best result, and draw with code where that does. First open each reference picture the goal names with your tool for viewing images, view_image: image_gen goes by what you have looked at. The app puts what it makes into generated_images/ of your worktree: move it to the project's requested path. Then run the check. Show it in the chat."
	}
	return input
}
