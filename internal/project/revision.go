package project

import (
	"context"
	"errors"
	"slices"

	"github.com/TKrisee/slop-machine/internal/store"
)

// change does this to the project's state and saves it. The messages in inputs
// count as handled with it.
func (e *Engine) change(ctx context.Context, s *projectState, do func(), inputs ...string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	do()
	return e.saveLocked(ctx, s, inputs...)
}

// leadSource names what a Lead turn answered: the key its questions and
// replies are saved under, and the chat messages it read.
type leadSource struct {
	key      string
	messages []store.Message
}

// applyLead saves what a Lead turn decided, the same way after every turn:
// its questions, replies and assumptions and, when it revises the work, the
// revised plan. A plan that comes with an accepting review is the next
// milestone's: it waits for that delivery.
// The turn's messages count as handled once this is saved.
func (e *Engine) applyLead(ctx context.Context, s *projectState, out leadTurn, source leadSource) error {
	if err := e.saveQuestions(ctx, s, out.Questions, source); err != nil {
		return err
	}
	if err := e.speak(ctx, s, &out, source.key, source.messages); err != nil {
		return err
	}
	revise := out.Plan != nil && (out.Review == nil || out.Review.Verdict == "rework")
	if revise {
		out.Plan.settleChanges()
	}
	if revise && !s.Done {
		s.Delivery = nil // if this fails halfway, another one is prepared and reviewed
		// The parts it cancels leave the combined work before the plan is saved.
		if _, err := e.lineUp(ctx, s, *out.Plan, out.Plan.Changes.Keep); err != nil {
			return err
		}
	}
	var closes []string
	s.mu.Lock()
	if revise {
		s.Requirements, s.Roadmap = s.changedRoadmap(out.Roadmap)
		s.Done = false // a follow-up reopens a finished roadmap
		closes = s.revise(*out.Plan)
		if asked := operatorMessage(source.messages); asked.ID != "" {
			s.Turns, s.Allowance, s.Repairs, s.Failures = 0, 3*len(s.Plan.current().Parts)+6, 0, 0
			s.LearningCorrections = append(s.LearningCorrections, learningTail(asked.Text))
		}
		s.resume() // the Lead has planned the work again, which ends a pause
	} else if out.Review != nil {
		s.Delivery.Review = out // accepted, and only now, with all that came along saved
	}
	s.keepNotes(out)
	err := e.saveLocked(ctx, s, messageIDs(source.messages)...)
	s.mu.Unlock()
	if err != nil || !revise {
		return err
	}
	return errors.Join(e.closeQuestions(ctx, s, closes), e.projectPlan(ctx, s), e.showRest(ctx, s))
}

// revise makes next the plan. It returns what has no use after that: the
// access card nothing needs any more, and the workers whose parts are dropped.
func (s *projectState) revise(next plan) (closes []string) {
	for _, id := range next.Changes.Cancel {
		closes = append(closes, workerID(s.storedID(s.Plan.part(id))))
	}
	applyRevision(s, next)
	return append(closes, s.dropCard())
}

// closeQuestions closes these cards, and what these workers asked.
func (e *Engine) closeQuestions(ctx context.Context, s *projectState, of []string) error {
	open, err := e.cfg.Store.OpenQuestions(ctx, s.ChannelID)
	for _, question := range open {
		if slices.Contains(of, question.ID) || slices.Contains(of, question.Author.ID) {
			err = errors.Join(err, e.cfg.Store.CloseQuestion(ctx, question.ID, "No longer needed."))
		}
	}
	return err
}
