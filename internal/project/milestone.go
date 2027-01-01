package project

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/TKrisee/slop-machine/internal/bench"
	"github.com/TKrisee/slop-machine/internal/platform"
	"github.com/TKrisee/slop-machine/internal/runner"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

func (e *Engine) execute(ctx context.Context, s *projectState) error {
	if until := s.until(); !until.IsZero() && !time.Now().Before(until) && s.Control == "" {
		s.resume()
		return e.save(ctx, s)
	}
	if err := e.showWait(ctx, s); err != nil {
		return err
	}
	if e.hasOpenQuestion(ctx, s) {
		return errors.Join(e.save(ctx, s), e.showQuestion(ctx, s), e.flushCleanup(ctx, s))
	}
	if s.Done || e.parked(ctx, s) {
		return e.flushCleanup(ctx, s)
	}
	err := e.executeMilestone(ctx, s)
	if refused := (*workspace.DeliveryRefusedError)(nil); errors.As(err, &refused) && ctx.Err() == nil {
		err = e.settleRefusedDelivery(ctx, s, refused)
	}
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		var lowDisk *platform.LowDiskError
		if errors.As(err, &lowDisk) {
			return e.waitForStorage(ctx, s, lowDisk)
		}
		if errors.Is(err, errInputPending) {
			return err // the run loop hands the queued message to the Lead first
		}
		if limited, waitErr := e.waitForProvider(ctx, s, err); limited {
			return waitErr
		}
		if handled, repairErr := e.repairWorkFailure(ctx, s, err); handled {
			if repairErr == nil || errors.Is(repairErr, errInputPending) {
				return repairErr
			}
			err = errors.Join(err, repairErr)
		}
		// A failed or stalled turn runs again in a fresh session on the next
		// pass. It shares the milestone's two repairs, then the project pauses.
		var turn *modelOutcomeError
		if (errors.As(err, &turn) || errors.Is(err, errInvalidResult)) && s.Repairs < 2 && s.Control == "" {
			slog.Warn("A turn failed and runs again", "project", s.ProjectID, "error", err)
			s.Repairs++
			e.releaseLead(s.ProjectID)
			return errors.Join(e.save(ctx, s), e.progress(ctx, s, "running", "Trying the lead's turn again"))
		}
		return e.pauseOnFailure(ctx, s, err)
	}
	return nil
}

func (e *Engine) waitForStorage(ctx context.Context, s *projectState, disk *platform.LowDiskError) error {
	s.pause(time.Time{}, "not enough free disk space")
	shown := errors.Join(e.save(ctx, s), e.progress(ctx, s, "paused", "Waiting for free disk space"))
	_, err := e.cfg.Store.SendAppMessage(ctx, store.AppMessageInput{
		ChannelID: s.ChannelID, ClientID: fmt.Sprintf("disk:%d", s.Plan.Revision),
		Title: "Waiting for free disk space", Text: "Waiting for free disk space. Now: " + disk.Error() + ". Press Resume once there is room.", MentionOperator: true,
	})
	return errors.Join(shown, err)
}

// pauseOnFailure pauses the project on a failure nothing else handled. An
// open access card stays the wait, and answering it lets the work go on,
// so then the message says that instead of asking for Resume.
func (e *Engine) pauseOnFailure(ctx context.Context, s *projectState, err error) error {
	detail := learningTail(err.Error())
	s.pause(time.Time{}, detail)
	brief := "The milestone is paused. Review the details before resuming."
	if errors.Is(err, errStuck) {
		brief = "The agents are stuck on a task and can't solve it alone. The details say what stops them. Write here how to go on, or press Resume to let them try again."
	}
	if s.Starting {
		brief = "I couldn't finish reading your request. Press Resume to try again."
	}
	if s.Wait.asks() {
		brief = "The milestone hit a problem. It goes on when you answer the open question."
	}
	journalErr := e.save(ctx, s)
	viewErr := e.cfg.Store.SetProjectProgress(ctx, s.ProjectID, store.ProjectProgress{
		Status: "blocked", StatusText: brief, Detail: detail, Rev: s.Plan.Revision, Milestone: s.milestoneSummary(),
	})
	_, postErr := e.cfg.Store.SendAppMessage(ctx, store.AppMessageInput{
		ChannelID: s.ChannelID, Text: brief, Detail: detail,
	})
	return errors.Join(journalErr, viewErr, postErr) // the pause holds the work, not the error
}

func (e *Engine) executeMilestone(ctx context.Context, s *projectState) error {
	if s.Starting {
		return e.prepareStart(ctx, s)
	}
	if err := e.flushCleanup(ctx, s); err != nil {
		return err
	}
	if s.Delivery != nil {
		// Files put aside before a crash come back first.
		if err := e.bringBack(ctx, s, s.Delivery); err != nil {
			return err
		}
		if !s.Delivery.lost() {
			return e.deliver(ctx, s)
		}
		s.Delivery = nil // and is made again
	}

	if s.BranchMode == nil || s.BranchMode.Number != s.Plan.Milestone.Number {
		if waiting, err := e.judgeOperatorChanges(ctx, s); err != nil || waiting {
			return err
		}
	}
	if err := e.prepareMilestoneMode(ctx, s); err != nil {
		return err
	}

	_, clearSetup := e.activity(ctx, "App", "The app is preparing the milestone", s.ChannelID)
	defer clearSetup()
	if err := e.projectPlan(ctx, s); err != nil {
		return err
	}
	if err := e.progress(ctx, s, "running", "Building milestone"); err != nil {
		return err
	}
	packet, err := e.contextPacket(ctx, s)
	if err != nil {
		return err
	}
	clearSetup()
	if err := e.runParts(ctx, s, packet); err != nil {
		return err
	}
	if e.parked(ctx, s) || !s.milestoneDone() {
		return nil // a wait, or a decision the next pass runs
	}
	if err := e.inputQueued(ctx, s); err != nil {
		return err // such as a Pause that came as the last part went in
	}
	if err := e.prepareDelivery(ctx, s); err != nil {
		return err
	}
	return e.deliver(ctx, s)
}

func validateReview(state *projectState, output leadTurn) error {
	current := state.Plan
	review := output.Review
	if review == nil || review.Milestone != current.Milestone.Number || review.Revision != current.Revision ||
		strings.TrimSpace(review.Summary) == "" {
		return errors.New("review must name the exact checked milestone and revision")
	}
	_, roadmap := state.changedRoadmap(output.Roadmap)
	last := current.Milestone.Number == len(roadmap)
	switch review.Verdict {
	case "accept":
		if last {
			if len(current.current().Parts) < len(current.Parts) {
				return errors.New("parts of the next milestone are planned already, so that milestone stays in the roadmap: return its plan, and cancel there what isn't needed")
			}
			if output.Done && output.Plan == nil {
				return nil
			}
			return errors.New("final acceptance requires done=true and plan=null")
		}
		if output.Done || output.Plan == nil {
			return errors.New("acceptance requires the next milestone plan")
		}
		number := current.Milestone.Number + 1
		return errors.Join(state.validateRevision(output, number), output.Plan.tooLarge(state.before(number), mostParts))
	case "rework":
		if output.Done || output.Plan == nil {
			return errors.New("rework requires a revised current milestone")
		}
		if !slices.ContainsFunc(output.Plan.Parts, func(part partSpec) bool {
			return part.Milestone == 0 && !slices.Contains(output.Plan.Changes.Keep, part.ID)
		}) &&
			!slices.ContainsFunc(output.Questions, func(q question) bool { return q.Blocking }) {
			return errors.New("a rework without a new part leads to the same review again: add the part that puts it right, or ask the customer with a blocking question")
		}
		return state.validateRevision(output, current.Milestone.Number)
	default:
		return errors.New("review verdict must be accept or rework")
	}
}

// applyRevision makes next the plan. A new milestone starts with fresh
// turn and repair counts. Work the Lead adds to this one brings its turns. What
// a failure or the Lead's review adds doesn't, or that could go on for ever.
func applyRevision(s *projectState, next plan) {
	if next.Milestone.Number != s.Plan.Milestone.Number {
		s.Turns, s.Allowance, s.Repairs, s.Failures = 0, 3*len(next.current().Parts)+6, 0, 0
	} else if s.Failures == 0 && !s.milestoneDone() {
		s.Allowance = max(s.Allowance, 3*len(next.current().Parts)+6)
	}
	kept := map[string]partReceipt{}
	attempts := map[string]workspace.Worktree{}
	for _, id := range next.Changes.Keep {
		if receipt, ok := s.Completed[id]; ok {
			kept[id] = receipt
		}
	}
	// An unfinished part that is listed again goes on with its work, whatever
	// it needs now (prepareWavePart, bringIn).
	for i, part := range next.Parts {
		if slices.Contains(next.Changes.Keep, part.ID) { // they may have changed while the Lead wrote
			was := s.Plan.part(part.ID)
			next.Parts[i].AccessNeeds, next.Parts[i].Needs = was.AccessNeeds, was.Needs
		}
		tree, unfinished := s.Attempts[part.ID]
		if !unfinished {
			continue
		}
		attempts[part.ID] = tree
		member, err := s.member(part.Folder)
		for _, path := range tree.Writable() { // its work may have changes there
			if err == nil && member.Repository.Equal(tree.Project) && !slices.Contains(part.Submodules, path) {
				next.Parts[i].Submodules = append(slices.Clone(next.Parts[i].Submodules), path)
				next.Parts[i].ReadSubmodules = slices.DeleteFunc(slices.Clone(next.Parts[i].ReadSubmodules), func(read string) bool { return read == path })
			}
		}
	}
	for id, tree := range s.Attempts {
		if !sameFolder(attempts[id], tree) {
			s.left = append(s.left, partReceipt{ID: id, Attempt: tree})
		}
	}
	again := s.checkedAgain(next)
	for id, receipt := range s.Completed {
		if _, ok := kept[id]; !ok || !slices.ContainsFunc(again, func(part partSpec) bool { return part.ID == id }) {
			s.left = append(s.left, receipt)
		}
	}
	for _, part := range s.Plan.Parts {
		if !slices.Contains(next.Changes.Keep, part.ID) { // the new one may need something else
			delete(s.facts, part.ID)
		}
	}
	s.Completed = kept
	s.Attempts = attempts
	if next.Workspace == nil {
		next.Workspace = s.Plan.Workspace
	}
	s.setPlan(next)
}

// setPlan also gives the milestone in the roadmap the plan's words.
func (s *projectState) setPlan(next plan) {
	s.Plan = next
	target := &s.Roadmap[next.Milestone.Number-1]
	target.Name, target.Title, target.TryIt = next.Milestone.Name, next.Milestone.Title, next.Milestone.TryIt
}

// askLead runs a Lead turn. Chat messages reach it at its next step, and at
// keeps them for the caller; a turn without at takes none.
func (e *Engine) askLead(ctx context.Context, channel runner.Channel, s *projectState, at *seat, doing, prompt string, out *leadTurn, valid func() error) error {
	if at != nil {
		ctx = context.WithValue(ctx, seatKey{}, at)
	}
	ctx, clear := e.activity(ctx, "Lead", "Lead is "+strings.ToLower(doing), s.ChannelID)
	defer clear()
	off, offErr := e.connectorsOff(ctx, s.ProjectID, "", "lead", "worker")
	access, accessErr := e.cfg.Store.ProjectWorkspace(ctx, s.ProjectID)
	if err := errors.Join(offErr, accessErr); err != nil {
		return err
	}
	chat, err := e.leadChat(ctx, s, at)
	if err != nil {
		return err
	}
	connectors, _ := json.Marshal(off)
	prompt += "\nThe customer's connectors that are off in this project, by role and exact name: " + string(connectors) + e.personalSkillPlanningNote() + chat
	prompt += fmt.Sprintf("\nWhat the project's workers may use: outside_sandbox=%t, home_folder=%t, full_access=%t. Ignored folders their copies begin with (`workspace`): %q.", access.Access.Programs(), access.Access >= store.AccessHigh, access.Access == store.AccessFull, access.WarmFolders)
	ask := func(current runner.Channel) error {
		if err := e.leadProgress(ctx, s, "running", doing, current); err != nil {
			return err
		}
		policy, err := e.local.Cost(ctx, s.ProjectID)
		if err == nil {
			err = e.askValid(ctx, current, s, "LeadTurn", prompt+e.costGuidance(ctx, policy, fmt.Sprintf("lead:%s:%d", s.ProjectID, s.Plan.Revision)), out, func() error {
				current := s.Plan
				if out.Plan != nil {
					number := out.Plan.Milestone.Number
					out.Plan.fillKept(s.before(number), number != s.Plan.Milestone.Number)
					current = *out.Plan
				}
				if out.Start != nil && !s.Starting {
					return errors.New("the project has started, so change its plan instead of the start card")
				}
				if err := validateQuestions(out.Questions, current); err != nil {
					return err
				}
				if err := e.validateReplies(ctx, s, out); err != nil {
					return err
				}
				if err := e.validateNotes(ctx, s, out); err != nil {
					return err
				}
				said := len(out.Questions) != 0 || slices.ContainsFunc(out.Replies, func(r reply) bool { return len(r.To) == 0 && !store.IsEmoji(r.Text) })
				if out.Plan == nil && !said && at != nil && heardNote(at.heard, onlineNote) {
					return errors.New("the customer waits for your word on what the app wrote about the work online: say in a reply what you found and how it goes on, or plan the repair")
				}
				if out.Plan == nil {
					return valid()
				}
				if err := s.validateMemberPlan(out.Plan); err != nil {
					return err
				}
				if err := valid(); err != nil {
					return err
				}
				if err := e.validatePrograms(ctx, out.Plan); err != nil {
					return err
				}
				if err := e.validateComputers(s, out.Plan); err != nil {
					return err
				}
				if out.Plan.Workspace != nil {
					if err := e.cfg.Workspaces.ValidateWarmFolders(ctx, s.Repository, out.Plan.Workspace.Folders); err != nil {
						return err
					}
				}
				return validatePlanCost(out.Plan, policy)
			})
		}
		closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		return errors.Join(err, e.leadProgress(closeCtx, s, "idle", "", current))
	}
	err = ask(channel)
	if !errors.Is(err, runner.ErrChannelPolicyChanged) || !errors.Is(err, runner.ErrTurnNotDispatched) || ctx.Err() != nil {
		return err
	}
	e.leadMu.Lock()
	if e.leads[s.ProjectID] == channel {
		delete(e.leads, s.ProjectID)
		delete(e.leadMCP, s.ProjectID)
	}
	e.leadMu.Unlock()
	bench.Close(channel)
	fresh, err := bench.Reopen(ctx, channel)
	if err != nil {
		return err
	}
	defer bench.Close(fresh)
	return ask(fresh)
}

func (e *Engine) progress(ctx context.Context, s *projectState, status, text string) error {
	return e.cfg.Store.SetProjectProgress(ctx, s.ProjectID, store.ProjectProgress{
		Status: status, StatusText: text, Rev: s.Plan.Revision, Milestone: s.milestoneSummary(),
	})
}

// milestoneSummary is the milestone being built, or nil before the start.
func (s *projectState) milestoneSummary() *store.MilestoneSummary {
	if s.Starting {
		return nil
	}
	return &store.MilestoneSummary{Index: s.Plan.Milestone.Number, Total: len(s.Roadmap), Title: s.Plan.Milestone.Title}
}

// lead opens the Lead's own session for a turn of the project's work, and
// takes its seat until the caller leaves it.
func (e *Engine) lead(ctx context.Context, s *projectState, readRoots ...string) (runner.Channel, *seat, error) {
	packet, err := e.contextPacket(ctx, s)
	if err = errors.Join(err, e.inputQueued(ctx, s)); err != nil {
		return nil, nil, err
	}
	at := e.takeLead(s)
	if at == nil {
		return nil, nil, errInputPending
	}
	at.packet = packet
	channel, err := e.leadSession(ctx, s, filepath.Dir(packet), readRoots)
	if err != nil {
		e.leave(at)
		return nil, nil, err
	}
	return channel, at, nil
}

func (e *Engine) leadSession(ctx context.Context, s *projectState, path string, readRoots []string) (runner.Channel, error) {
	_, generation, err := e.cfg.Store.MCPRuntimeCatalog(ctx, s.ProjectID, "lead")
	if err != nil {
		return nil, err
	}
	profile, err := e.cfg.Store.ProjectProfile(ctx, s.ProjectID)
	if err != nil {
		return nil, err
	}
	generation += fmt.Sprint(":", e.chatter(ctx), ":", len(e.local.Pictures(ctx, s.ProjectID)) != 0, ":", profile)
	e.leadMu.Lock()
	channel := e.leads[s.ProjectID]
	previousGeneration := e.leadMCP[s.ProjectID]
	e.leadMu.Unlock()
	if channel != nil {
		provider, _, _ := bench.Choice(channel, "")
		if previousGeneration == generation && (provider != "claude" || len(readRoots) == 0) {
			return channel, nil
		}
		e.releaseLead(s.ProjectID)
	}
	fresh, err := e.openLead(ctx, s, path, readRoots)
	if err != nil {
		return nil, err
	}
	e.leadMu.Lock()
	e.leads[s.ProjectID] = fresh
	e.leadMCP[s.ProjectID] = generation
	e.leadMu.Unlock()
	return fresh, nil
}

func (e *Engine) openLead(ctx context.Context, s *projectState, path string, readRoots []string) (runner.Channel, error) {
	return e.local.Open(ctx, bench.Session{Project: s.ProjectID, Folder: path, Reads: readRoots, Servers: s.Repository.Folder,
		Seat: bench.Seat{Role: "lead", Effort: "high", Chat: e.chatGuidance(ctx, s), Tools: e.leadTools(ctx, s)}})
}

func (e *Engine) releaseLead(id string) {
	e.leadMu.Lock()
	channel := e.leads[id]
	delete(e.leads, id)
	delete(e.leadMCP, id)
	e.leadMu.Unlock()
	if channel != nil {
		bench.Close(channel)
	}
}

func (e *Engine) closeLeads() {
	e.leadMu.Lock()
	projects := slices.Collect(maps.Keys(e.leads))
	e.leadMu.Unlock()
	for _, id := range projects {
		e.releaseLead(id)
	}
}
