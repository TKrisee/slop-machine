package project

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/TKrisee/slop-machine/internal/bench"
	"github.com/TKrisee/slop-machine/internal/store"
)

// runningPart is a part whose worker is at work, until its result is in.
type runningPart struct {
	stop    context.CancelFunc
	leave   func() // gives its place back
	dropped bool   // the plan has no use for it any more
	yields  bool   // it is of the next milestone, and makes room for one of this
}

// runParts builds the milestone. It starts every part whose dependencies are
// done, combines each one as it finishes and starts the next, until all are
// done or the work waits. A part that stops goes to the Lead and holds up only
// what builds on it. A decision from the chat applies between two of these
// steps: the parts a new plan drops stop, those it keeps run on, and its new
// ones start at once. The worker limits bound how many run at the same time
// (places). Beside that, finished parts go online.
//
// Parts of the next milestone run on places that are left, and one of them stops
// for each part of this one that finds no place. Once the milestone itself is
// done, its delivery comes first: whoever is still at work writes down where they
// are and stops, and goes on when their milestone begins.
func (e *Engine) runParts(ctx context.Context, s *projectState, packet string) error {
	if err := e.syncIntegration(ctx, s); err != nil {
		return err
	}
	pause, _ := ctx.Value(pausingKey{}).(*pauseSwitch)
	if pause == nil {
		ctx, pause = withPause(ctx)
	}
	work, stopWork := context.WithCancel(ctx)
	defer stopWork()
	changed, closeBuild := e.openBuild(s.ChannelID)
	defer closeBuild()
	running := map[string]*runningPart{}
	finished := make(chan startedPart)
	steps, published := make(chan func()), make(chan struct{})
	turn := func(step func() error) error {
		done := make(chan error, 1)
		select {
		case steps <- func() { done <- step() }:
			return <-done
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	fresh, publishing, ending := true, false, false
	revision := s.Plan.Revision
	var failures error
	for {
		if s.Plan.Revision != revision {
			revision = s.Plan.Revision
			for id, part := range running {
				if !slices.Contains(s.Plan.Changes.Keep, id) {
					part.dropped = true
					part.stop()
				}
			}
			_, err := e.contextPacket(ctx, s) // workers read the plan there
			failures = errors.Join(failures, err)
		}
		s.left = slices.DeleteFunc(s.left, func(old partReceipt) bool {
			if running[old.ID] != nil {
				return false // it is still stopping
			}
			e.dropCopy(ctx, s, old.Attempt)
			return true
		})
		if !ending && s.milestoneDone() && !s.onHold() && slices.ContainsFunc(slices.Collect(maps.Values(running)), func(part *runningPart) bool { return !part.dropped }) {
			ending = true
			pause.now(e.grace, stopWork, true)
			_, err := e.cfg.Store.SendAppMessage(ctx, store.AppMessageInput{ChannelID: s.ChannelID, ClientID: fmt.Sprintf("ending:%d:%d", s.Plan.Milestone.Number, s.Plan.Revision),
				Text: fmt.Sprintf("Everything planned for milestone %d is done. Whoever is at work on the next one writes down where they are and stops, after 3 minutes at the latest, and goes on once this one is reviewed.", s.Plan.Milestone.Number)})
			failures = errors.Join(failures, err)
		}
		var awaited time.Time // until when a part waits for a computer that can't be reached, or for a spare place
		if failures == nil && ctx.Err() == nil && !ending {
			var ready []partSpec
			ready, awaited, failures = e.nextParts(ctx, s, running)
			for _, part := range ready {
				at, err := e.getInLine(ctx, s.ProjectID)
				failures = errors.Join(failures, err)
				select {
				case <-at.ready:
				default: // every place is taken
					if part.Milestone != 0 {
						at.leave()
						if again := time.Now().Add(time.Minute); awaited.IsZero() || again.Before(awaited) {
							awaited = again
						}
						continue
					}
					for id, other := range running {
						if s.Plan.part(id).Milestone != 0 && !other.yields {
							other.yields = true
							other.stop()
							break
						}
					}
				}
				partCtx, stop := context.WithCancel(work)
				running[part.ID] = &runningPart{stop: stop, leave: at.leave}
				go func() { finished <- e.startPart(partCtx, s, part, packet, at) }()
			}
		}
		var look <-chan time.Time
		if s.online() && !publishing && !ending && failures == nil && ctx.Err() == nil && !s.onHold() {
			if wait := time.Until(e.publishesAt(s)); fresh || s.BranchMode.Left && wait <= 0 {
				fresh, publishing = false, true
				go func() {
					e.publish(ctx, s, turn)
					published <- struct{}{}
				}()
			} else if s.BranchMode.Left {
				look = time.After(wait)
			}
		}
		if len(running) == 0 && !publishing && (awaited.IsZero() || failures != nil) {
			s.waitForDrops()
			if err := errors.Join(ctx.Err(), failures); err != nil {
				return err
			}
			if ending {
				return errInputPending
			}
			if !s.milestoneDone() && s.Control == "" && e.hasOpenQuestion(ctx, s) {
				if err := e.showQuestion(ctx, s); err != nil {
					return err
				}
			}
			return e.flushCleanup(ctx, s)
		}
		var over <-chan time.Time
		var stop <-chan struct{}
		if !awaited.IsZero() { // maybe nothing runs whose end would be noticed
			over, stop = time.After(time.Until(awaited)), ctx.Done()
		}
		select {
		case <-over:
		case <-stop:
		case <-changed:
			failures = errors.Join(failures, e.applyHanded(ctx, s))
			s.setPause(ctx)
		case step := <-steps:
			step()
		case <-published:
			publishing = false
		case <-look:
		case item := <-finished:
			part := running[item.result.part.ID]
			part.stop()
			part.leave()
			delete(running, item.result.part.ID)
			if stopped := item.result; ctx.Err() == nil && !part.dropped && (ending || part.yields) && errors.Join(item.setup, stopped.err) != nil && !errors.Is(stopped.err, errBlocked) {
				failures = errors.Join(failures, e.partProgress(ctx, s, stopped.part, "queued", "It stopped, as the milestone before it comes first", stopped.tree, stopped.provider, stopped.model))
			} else if ctx.Err() == nil && !part.dropped {
				// A part whose next turn a pause refused goes on after it.
				if err := e.settlePart(ctx, s, item, packet); !errors.Is(err, errInputPending) {
					failures = errors.Join(failures, err)
				}
				_, done := s.Completed[item.result.part.ID]
				fresh = fresh || done
			}
			if s.onHold() { // by the third failure in a row
				s.setPause(ctx)
			}
		}
	}
}

// nextParts are the parts that can start now. One that waits for the operator
// or the Lead can't, and one that waits for a computer can at the time returned.
func (e *Engine) nextParts(ctx context.Context, s *projectState, running map[string]*runningPart) (ready []partSpec, awaited time.Time, err error) {
	if err := e.offerPersonalSkills(ctx, s); err != nil || e.parked(ctx, s) {
		return nil, awaited, err
	}
	select {
	case <-pausing(ctx): // the press itself is applied next
		return nil, awaited, nil
	default:
	}
	pending, err := e.cfg.Store.PendingProjectInputs(ctx)
	if err != nil {
		return nil, awaited, err
	}
	held, _ := e.heldParts(ctx, s)
	held = append(held, s.stopped(pending)...)
	ready = slices.DeleteFunc(s.ready(), func(part partSpec) bool {
		return running[part.ID] != nil || slices.Contains(held, part.ID)
	})
	// This milestone's first.
	slices.SortStableFunc(ready, func(a, b partSpec) int { return cmp.Compare(a.Milestone, b.Milestone) })
	for i, part := range ready { // what turned out on another computer
		ready[i].AccessNeeds = slices.Concat(part.AccessNeeds, s.known(part.ID).lacked)
	}
	if ready, awaited, err = e.withoutAwaited(ctx, s, ready); err != nil || len(ready) == 0 {
		return nil, awaited, err
	}
	if err := e.progress(ctx, s, "running", "Building milestone"); err != nil {
		return nil, awaited, err
	}
	waits, err := e.cfg.Store.PartWaits(ctx, s.ProjectID, s.Plan.Milestone.Number)
	if err != nil {
		return nil, awaited, err
	}
	for i, part := range ready {
		if ready[i], err = e.settlePartSkills(ctx, s, part); err != nil {
			return ready[:i], awaited, err
		}
		ready[i].waited = e.came(ctx, s, waits[s.partID(part)])
	}
	_, err = e.contextPacket(ctx, s) // with the answers since the last one
	return ready, awaited, err
}

// startedPart is a part's run, or the preparation of its folder that failed.
type startedPart struct {
	result partResult
	setup  error
	on     string // the ID of the computer it was on, "" for the main one
}

// startPart waits for its worker's place, prepares the part's folder and runs
// the worker.
func (e *Engine) startPart(ctx context.Context, s *projectState, part partSpec, packet string, at *place) startedPart {
	if err := at.wait(ctx); err != nil {
		return startedPart{result: partResult{part: part, err: err}}
	}
	prep, clear := e.activity(ctx, "", "Preparing the part's workspace", s.ChannelID, "thread:"+s.partID(part))
	begins, err := e.prepareWavePart(prep, s, part)
	clear()
	if errors.Is(err, errBlocked) { // for the Lead, like a worker's
		return startedPart{result: partResult{part: part, err: err}}
	}
	// A part cancelled while its folder was prepared reports that instead.
	if err != nil || ctx.Err() != nil {
		return startedPart{result: partResult{part: part, tree: begins.tree, err: ctx.Err()}, setup: err, on: begins.on}
	}
	if begins.on != "" { // the Lead's connections and the yes to a program are the main computer's
		needs := slices.DeleteFunc(slices.Clone(part.Needs), func(need connectorNeed) bool { return need.Role != "lead" })
		programs := slices.DeleteFunc(slices.Clone(part.AccessNeeds), func(need accessRequest) bool { return need.Program == "" })
		if err := e.partAccess(ctx, s, partSpec{Needs: needs, AccessNeeds: programs}); err != nil {
			return startedPart{result: partResult{part: part, tree: begins.tree, err: err}}
		}
	}
	return startedPart{result: e.runPart(ctx, s, part, begins, packet), on: begins.on}
}

// settlePart combines a finished part, or says why its work can't go on.
func (e *Engine) settlePart(ctx context.Context, s *projectState, item startedPart, packet string) error {
	if settled, err := e.notThere(ctx, s, &item); settled || err != nil {
		return err
	}
	result := item.result
	if item.setup != nil && result.err == nil {
		return item.setup
	}
	s.mu.Lock()
	s.LearningEvidence = append(s.LearningEvidence, result.failures...)
	s.mu.Unlock()
	if e.switchProvider(ctx, s, result) {
		return nil // the part runs again on another provider
	}
	if errors.Is(result.err, errInputPending) {
		return result.err // Pause refused its next turn; Resume runs it
	}
	if result.err != nil {
		// A part that needs access waits for the one card; the rest of the
		// milestone runs on. A card answered before settles at once, and the
		// part runs as it decided.
		asked, err := e.pauseForPermission(ctx, s, result.err, result.part.ID)
		if err != nil {
			return err
		}
		if asked && s.Wait.asks() {
			return e.partProgress(ctx, s, result.part, "queued", "Waits for your Allow or Deny", result.tree, result.provider, result.model)
		}
		if asked {
			return nil
		}
		if len(limitedProviders(result.err)) != 0 && result.part.Milestone == 0 {
			return errors.Join(partExecutionError(result.part.ID, result.err),
				e.partProgress(ctx, s, result.part, "queued", "Waits for new allowance", result.tree, result.provider, result.model))
		}
		return e.partStopped(ctx, s, result)
	}
	if result.part.Milestone != 0 { // it comes in with its milestone
		return e.partStopped(ctx, s, result)
	}
	err := e.combine(ctx, s, result, packet)
	if result.tree.On != "" && (errors.Is(err, bench.ErrAway) || errors.Is(err, bench.ErrGone)) { // its files for the customer didn't all arrive
		item.result.err = err
		_, err = e.notThere(ctx, s, &item)
		return err
	}
	if err == nil || errors.Is(err, errInputPending) || ctx.Err() != nil {
		return err
	}
	// A part that is saved as finished but not on the project's tip yet stops
	// the others from building on a tip without it, until syncIntegration.
	if _, saved := s.Completed[result.part.ID]; saved || len(limitedProviders(err)) != 0 {
		return partExecutionError(result.part.ID, err)
	}
	result.err = fmt.Errorf("the finished part couldn't be combined with the others: %w", err)
	return e.partStopped(ctx, s, result)
}
