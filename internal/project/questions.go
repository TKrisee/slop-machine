package project

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/TKrisee/slop-machine/internal/store"
)

func validateQuestions(questions []question, current plan) error {
	seen := make(map[string]bool, len(questions))
	for i, question := range questions {
		text := strings.TrimSpace(question.Text)
		if text == "" || seen[text] {
			return fmt.Errorf("questions[%d].text must be distinct and nonblank", i)
		}
		if !question.Blocking && absent(question.Assumption) {
			return fmt.Errorf("questions[%d].assumption must state how work continues while awaiting an answer", i)
		}
		for _, id := range question.Parts {
			if !slices.ContainsFunc(current.Parts, func(part partSpec) bool { return part.ID == id }) {
				return fmt.Errorf("questions[%d].parts names %q, which isn't a part of the plan", i, id)
			}
		}
		seen[text] = true
	}
	return nil
}

// hasOpenQuestion reports whether open cards in the project's chat hold up
// all the work that is left. One that names the parts it is about holds only
// those. An unreadable store counts as waiting.
func (e *Engine) hasOpenQuestion(ctx context.Context, s *projectState) bool {
	held, all := e.heldParts(ctx, s)
	if all || len(held) == 0 || s.milestoneDone() { // then what is left belongs to the next one
		return all
	}
	return !slices.ContainsFunc(s.ready(), func(part partSpec) bool { return held[part.ID] == "" })
}

// heldParts says of the unfinished parts that wait for another part, or for the
// answer to an open question or access card, what their worker does, as the chat
// shows it. all means that one holds the whole project.
// Questions are read from the store, their only record; an access card holds
// something only while it is the project's wait.
func (e *Engine) heldParts(ctx context.Context, s *projectState) (held map[string]string, all bool) {
	held = map[string]string{}
	cards, err := e.cfg.Store.OpenQuestions(ctx, s.ChannelID)
	if err != nil {
		return held, true
	}
	var waiting [][]string
	if s.Wait.asks() {
		waiting = append(waiting, s.Wait.Payload.Parts)
		if later := s.Wait.Payload.Later; len(later) != 0 {
			waiting = append(waiting, later)
		}
	}
	for _, card := range cards {
		if card.Card.Blocking && card.Card.Answered == "" && card.Card.Permission == nil {
			waiting = append(waiting, card.Card.WaitingParts)
		}
	}
	for _, parts := range waiting {
		if len(parts) == 0 || slices.Contains(parts, "") {
			return held, true
		}
		for _, part := range s.Plan.Parts {
			if _, done := s.Completed[part.ID]; !done && slices.Contains(parts, part.ID) {
				held[part.ID] = "waits for your answer"
			}
		}
	}
	waits, err := e.waits(ctx, s)
	if err != nil {
		return held, true
	}
	for id, on := range waits {
		switch {
		case held[id] != "" || !s.canWait(waits, id, cards):
		case s.rests(waits, id):
			held[id] = "waits for the next milestone"
		case s.Plan.part(on).ID != "" || strings.HasPrefix(on, s.nextFinished()) || strings.HasPrefix(on, leadID("")):
			held[id] = "waits for other work"
		default:
			held[id] = "waits for your answer"
		}
	}
	return held, false
}

// waits is what the unfinished parts wait for, both by ID. A message to a part's
// worker ends its wait, also when the part can't start yet, but not that for the
// part's milestone.
func (e *Engine) waits(ctx context.Context, s *projectState) (map[string]string, error) {
	waits := map[string]string{}
	stored, err := e.cfg.Store.PartWaits(ctx, s.ProjectID, s.Plan.Milestone.Number)
	pending, pendingErr := e.cfg.Store.PendingProjectInputs(ctx)
	for _, part := range s.Plan.Parts {
		id := s.storedID(part)
		_, done := s.Completed[part.ID]
		unread, _ := strconv.ParseInt(strings.TrimPrefix(stored[id], s.nextFinished()), 10, 64)
		if on := stored[id]; on != "" && !done && (on == store.MilestoneID(s.ProjectID, part.Milestone) ||
			!slices.ContainsFunc(pending, func(m store.Message) bool { return m.Wakes(workerID(id)) && m.Seq > unread })) {
			waits[part.ID] = on
		}
	}
	return waits, errors.Join(err, pendingErr)
}

// nextFinished begins what a part of the next milestone waits for until one more part
// of this one is finished, or this one is over: it is another text then. The number of
// the last message that doesn't end the wait follows.
func (s *projectState) nextFinished() string {
	return fmt.Sprintf("%s:%d:", store.MilestoneID(s.ProjectID, s.Plan.Milestone.Number), len(s.Completed))
}

// rests reports whether a part of the next milestone is ready and waits for that.
func (s *projectState) rests(waits map[string]string, id string) bool {
	early := s.Plan.part(id).Milestone
	return early != 0 && waits[id] == store.MilestoneID(s.ProjectID, early)
}

// canWait reports whether what a part waits for can still come: the answer to
// an open question, a connected project, its milestone, nextFinished, or an unfinished
// part that doesn't itself need this one. The milestone waits for no part of the next one,
// and nobody for one that is ready. A message to its worker ends the wait too.
func (s *projectState) canWait(waits map[string]string, id string, open []store.Message) bool {
	on, early := waits[id], s.Plan.part(id).Milestone
	if slices.ContainsFunc(open, func(card store.Message) bool { return card.ID == on }) || strings.HasPrefix(on, leadID("")) || s.rests(waits, id) || early != 0 && strings.HasPrefix(on, s.nextFinished()) {
		return true
	}
	if _, done := s.Completed[on]; done || s.Plan.part(on).ID == "" || early == 0 && s.Plan.part(on).Milestone != 0 || s.rests(waits, on) {
		return false
	}
	needs := []string{on}
	for i := 0; i < len(needs); i++ {
		if _, done := s.Completed[needs[i]]; done {
			continue
		}
		for _, next := range append(slices.Clone(s.Plan.part(needs[i]).Dependencies), waits[needs[i]]) {
			if !slices.Contains(needs, next) {
				needs = append(needs, next)
			}
		}
	}
	return !slices.Contains(needs, id)
}

// saveQuestions puts the Lead's questions on cards. A part that stopped waits for
// the first that holds it, and hears all their answers when it goes on.
func (e *Engine) saveQuestions(ctx context.Context, s *projectState, questions []question, source leadSource) error {
	for i, asked := range questions {
		key := "question-" + safeID(source.key+"\n"+asked.Text)
		assumption := *cmp.Or(asked.Assumption, new(string))
		if assumption != "" && !asked.Blocking {
			s.assume(assumption)
		}
		card, err := e.cfg.Store.SaveQuestion(ctx, store.QuestionInput{
			ChannelID: s.ChannelID, ClientID: key,
			Question: asked.Text, Assumption: assumption, Continuing: store.Continuing(asked.Blocking, asked.Parts), Blocking: asked.Blocking,
			Setup: asked.Setup, Options: questionOptions(asked.Options), WaitingParts: asked.Parts, Replaces: s.Starting,
		})
		for _, part := range s.stopped(source.messages) {
			if err == nil && i == slices.IndexFunc(questions, func(q question) bool { return q.Blocking && (len(q.Parts) == 0 || slices.Contains(q.Parts, part)) }) {
				err = e.rest(ctx, s, part, card.ID)
			}
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// showQuestion shows that the project waits for the customer's answer, for their
// Start, or when they have nothing to answer, for other projects. The Lead is told of
// those only once nobody is about to change the plan.
func (e *Engine) showQuestion(ctx context.Context, s *projectState) error {
	cards, err := e.cfg.Store.OpenQuestions(ctx, s.ChannelID)
	text := "Waiting for your answer"
	if slices.ContainsFunc(cards, func(card store.Message) bool { return card.Card.Start != nil }) {
		text = "Ready to start"
	}
	if !s.Wait.asks() && !slices.ContainsFunc(cards, func(card store.Message) bool { return card.Card.Blocking }) {
		others, othersErr := e.cfg.Store.AwaitProjects(ctx, s.ProjectID, s.ChannelID, s.Plan.Milestone.Number, e.inputQueued(ctx, s) == nil)
		text, err = cmp.Or(others, text), errors.Join(err, othersErr)
	}
	return errors.Join(err, e.progress(ctx, s, "waiting", text))
}

// answers are the agents' questions the operator answered so far.
func (e *Engine) answers(ctx context.Context, s *projectState) ([]string, error) {
	cards, err := e.cfg.Store.Answers(ctx, s.ProjectID)
	out := make([]string, len(cards))
	for i, card := range cards {
		out[i] = fmt.Sprintf("Answer to %q: %s", card.Question, card.Answered)
		for _, option := range card.Options {
			if option.Label == card.Answered && option.Detail != "" {
				out[i] += " (" + option.Detail + ")"
			}
		}
	}
	return out, err
}

// assume adds to what the project takes as settled.
func (s *projectState) assume(text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.keepNotes(leadTurn{Assumptions: []string{text}})
}

// keepNotes takes a Lead turn's notes and drops the ones it takes back. One
// said again counts as the latest. The caller holds the state's lock.
func (s *projectState) keepNotes(out leadTurn) {
	kept := slices.DeleteFunc(slices.Clone(s.Assumptions), func(text string) bool {
		return slices.Contains(out.Dropped, noteID(text)) || slices.Contains(out.Assumptions, text)
	})
	s.Assumptions = append(kept, out.Assumptions...)
}

// answerCard applies the answer to a card of the app: the start card, a project
// setting, or files the operator left uncommitted. The Lead's own questions
// are answered in the chat.
func (e *Engine) answerCard(ctx context.Context, s *projectState, message store.Message) error {
	cause := e.applyAnswer(ctx, s, message)
	if cause == nil || ctx.Err() != nil {
		return cause
	}
	limited, err := e.waitForProvider(ctx, s, cause)
	if limited && !s.until().IsZero() {
		return err
	}
	return errors.Join(cause, err) // without a known reset the answer waits for Resume
}

func (e *Engine) applyAnswer(ctx context.Context, s *projectState, message store.Message) error {
	if err := e.showWait(ctx, s); err != nil {
		return err
	}
	if s.Wait.asks() && message.Action.SourceMessageID == s.Wait.CardID {
		resolved, err := e.cfg.Store.ResolveQuestion(ctx, s.Wait.CardID, message.ID) // takes only Allow or Deny
		if err != nil {
			return err
		}
		return e.settleAccess(ctx, s, resolved.Card.QuestionCard.PermissionGranted, message.ID)
	}
	card, err := e.cfg.Store.Message(ctx, message.Action.SourceMessageID)
	if err == nil && s.Starting && card.Card.Start != nil && (card.Card.Answered == "" || card.Card.AnswerMessageID == message.ID) {
		return e.answerStart(ctx, s, message)
	}
	if err == nil {
		card, err = e.cfg.Store.ResolveQuestion(ctx, card.ID, message.ID)
	}
	if errors.Is(err, store.ErrInvalid) || errors.Is(err, store.ErrNotFound) {
		if err := e.post(ctx, s, "That card has changed since. Please look at the newest one, or write in the chat."); err != nil {
			return err
		}
		return e.save(ctx, s, message.ID)
	}
	if err != nil {
		return err
	}
	if strings.HasPrefix(card.ClientID, operatorChangesPrefix) {
		return e.acceptOperatorChangesAnswer(ctx, s, card, message)
	}
	// An access card from an earlier wait: the store applied the answer.
	return e.save(ctx, s, message.ID)
}
