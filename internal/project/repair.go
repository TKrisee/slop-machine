package project

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"

	"github.com/TKrisee/slop-machine/internal/store"
)

// errBlocked is a worker that can't go on without an answer or something else
// it lacks. It hasn't failed.
var errBlocked = errors.New("worker blocked")

// errStuck is a part that stopped again and again.
var errStuck = errors.New("stuck")

// stoppedNote begins the ID of the app's note to the Lead that a part stopped,
// or without a part's ID that nothing can go on before the Lead has looked.
// The part waits until the Lead has handled the note, its one record.
const stoppedNote = "stopped:"

// stopped lists the plan's parts that wait for the Lead's word on how they go
// on.
func (s *projectState) stopped(pending []store.Message) (parts []string) {
	for _, part := range s.Plan.Parts {
		_, done := s.Completed[part.ID]
		if !done && slices.ContainsFunc(pending, func(m store.Message) bool {
			return m.ChannelID == s.ChannelID && (strings.HasPrefix(m.ClientID, stoppedNote+part.ID+":") || strings.HasPrefix(m.ClientID, stoppedNote+":"))
		}) {
			parts = append(parts, part.ID)
		}
	}
	return parts
}

// heardNote says whether these messages have a note of the app's of this kind,
// which is how its ID begins.
func heardNote(heard []store.Message, kind string) bool {
	return slices.ContainsFunc(heard, func(m store.Message) bool { return strings.HasPrefix(m.ClientID, kind) })
}

// partStopped has the Lead decide at once how a part goes on, while the rest
// of the milestone runs. The third failure in a row, with no part finished in
// between, pauses the project: a large milestone may have more of them, but not
// one where nothing works. Several before the Lead has looked count as one.
// So does the third stop of one part without a word from outside: the Lead
// and its worker can't solve it alone. One that only waits rests then, as long as
// another part goes on. For another worker or project it does so at once, without the Lead.
// One that waits for its turn on its computer may go on on another one instead.
// One of the next milestone that is ready waits for that. When it stops, it goes to
// the Lead like the others, but it pauses nothing: it rests instead, and so it does
// without allowance or once this milestone is done.
func (e *Engine) partStopped(ctx context.Context, s *projectState, r partResult) error {
	if r.turn && errors.Is(r.err, errBlocked) {
		to, err := e.freer(ctx, s, r.part)
		if err != nil {
			return err
		}
		if to.ID != "" {
			s.known(r.part.ID, func(f *partFacts) { f.to, f.waited = to.ID, append(f.waited, cmp.Or(r.tree.On, store.MainComputer)) })
			slog.Info("A part that waits for its turn goes to another computer", "project", s.ProjectID, "part", r.part.ID, "to", to.Name)
			return e.partProgress(ctx, s, r.part, "queued", "", r.tree, r.provider, r.model)
		}
	}
	early := r.part.Milestone != 0
	if early {
		asks, err := e.cfg.Store.WaitForAnswer(ctx, s.ChannelID, workerID(s.partID(r.part)), r.part.ID)
		switch {
		case asks != "":
			return errors.Join(err, e.rest(ctx, s, r.part.ID, asks))
		case r.err == nil:
			return errors.Join(err, e.rest(ctx, s, r.part.ID, store.MilestoneID(s.ProjectID, r.part.Milestone)))
		case err != nil || len(limitedProviders(r.err)) != 0 || s.milestoneDone():
			return errors.Join(err, e.restEarly(ctx, s, r))
		}
	}
	waits, waitsErr := e.waits(ctx, s)
	on, onErr := e.cfg.Store.Awaited(ctx, s.ProjectID, s.Plan.Milestone.Number, r.awaits)
	if waits[r.part.ID] = on; errors.Is(r.err, errBlocked) && s.canWait(waits, r.part.ID, nil) {
		return errors.Join(waitsErr, onErr, e.rest(ctx, s, r.part.ID, on))
	}
	pending, err := e.cfg.Store.PendingProjectInputs(ctx)
	err = errors.Join(err, waitsErr, onErr, e.partProgress(ctx, s, r.part, "blocked", r.err.Error(), r.tree, r.provider, r.model))
	if err != nil || s.paused() {
		return err
	}
	note := fmt.Sprintf("%s%s:%d:", stoppedNote, r.part.ID, s.Plan.Milestone.Number) // another milestone may have the same ID
	if before, err := e.cfg.Store.AppNotesSince(ctx, s.ChannelID, note, workerID(s.partID(r.part))); err != nil || before >= 2 {
		if early {
			return errors.Join(err, e.restEarly(ctx, s, r))
		}
		held, _ := e.heldParts(ctx, s)
		for _, other := range readyParts(s.Plan, s.Completed) {
			if errors.Is(r.err, errBlocked) && r.workerName != "" && other.ID != r.part.ID && other.Milestone == 0 && held[other.ID] == "" && !slices.Contains(s.stopped(pending), other.ID) {
				return errors.Join(err, e.rest(ctx, s, r.part.ID, other.ID))
			}
		}
		return errors.Join(err, e.pauseOnFailure(ctx, s, fmt.Errorf("%w on “%s”: %w", errStuck, r.part.Title, r.err)))
	}
	if !early && !errors.Is(r.err, errBlocked) && !slices.ContainsFunc(s.stopped(pending), func(id string) bool { return s.Plan.part(id).Milestone == 0 }) {
		if s.Failures >= 2 || errors.Is(r.err, errAllowance) {
			return e.pauseOnFailure(ctx, s, r.err)
		}
		err = e.change(ctx, s, func() { s.Failures++ })
	}
	_, sendErr := e.cfg.Store.SendAppMessage(ctx, store.AppMessageInput{ChannelID: s.ChannelID, ClientID: note + rand.Text(), TargetMemberID: leadID(s.ProjectID),
		Text: "The work on “" + r.part.Title + "” can't go on yet. The Lead looks at it.", Detail: "Part " + r.part.ID + ": " + learningTail(r.err.Error())})
	e.Wake()
	return errors.Join(err, sendErr)
}

// settled checks that the Lead's turn says how each part goes on that stopped.
// One it says nothing about waits for the answer to its worker's own question.
// A message starts a part's worker again, so one that waits gets none.
func (e *Engine) settled(ctx context.Context, s *projectState, out leadTurn, heard []store.Message) error {
	stopped := s.stopped(heard)
	held, all := e.heldParts(ctx, s)
	if out.Plan != nil || all || len(stopped) == 0 {
		return nil
	}
	if heardNote(heard, stoppedNote+":") &&
		!slices.ContainsFunc(out.Questions, func(q question) bool { return q.Blocking && len(q.Parts) == 0 }) {
		return errors.New("nothing goes on as planned: return a revised plan, or a blocking question without parts")
	}
	pending, err := e.cfg.Store.PendingProjectInputs(ctx)
	open, openErr := e.cfg.Store.OpenQuestions(ctx, s.ChannelID)
	waits, waitsErr := e.waits(ctx, s)
	err = errors.Join(err, openErr, waitsErr)
	writes := func(name string) bool {
		return slices.ContainsFunc(out.Replies, func(r reply) bool {
			return slices.ContainsFunc(r.To, func(to string) bool { return strings.EqualFold(to, name) })
		})
	}
	maps.DeleteFunc(waits, func(id, _ string) bool { // who gets a message goes on
		worker, err := e.cfg.Store.Member(ctx, s.ProjectID, workerID(s.partID(s.Plan.part(id))))
		return err == nil && writes(worker.Name)
	})
	for _, wait := range out.Waiting {
		if waits[wait.Part] = wait.On; !slices.Contains(stopped, wait.Part) {
			err = errors.Join(err, fmt.Errorf("waiting names %q, which isn't a part that stopped", wait.Part))
		}
	}
	for _, id := range stopped {
		worker, memberErr := e.cfg.Store.Member(ctx, s.ProjectID, workerID(s.partID(s.Plan.part(id))))
		if waits[id] != "" {
			if !s.canWait(waits, id, open) && e.came(ctx, s, id, waits[id]) == "" {
				err = errors.Join(err, fmt.Errorf("the part %s can't wait for %q: name an unfinished part of this milestone that doesn't wait for this one or need it, the number of an open question, or the Lead of a connected project. When two wait for each other, write to the worker who goes first", id, waits[id]))
			}
			if writes(worker.Name) {
				err = errors.Join(err, fmt.Errorf("a reply to %s starts the part %s again: send it, or let the part wait", worker.Name, id))
			}
			continue
		}
		if memberErr == nil && held[id] == "" &&
			!slices.ContainsFunc(out.Questions, func(q question) bool { return q.Blocking && (len(q.Parts) == 0 || slices.Contains(q.Parts, id)) }) &&
			!writes(worker.Name) &&
			!slices.ContainsFunc(pending, func(m store.Message) bool { return m.Wakes(worker.ID) }) {
			asked, askedErr := e.cfg.Store.WaitForAnswer(ctx, s.ChannelID, worker.ID, id)
			if asked != "" {
				askedErr = errors.Join(askedErr, e.rest(ctx, s, id, asked))
			}
			if err = errors.Join(err, askedErr); asked == "" {
				err = errors.Join(err, fmt.Errorf("say how the stopped part %s goes on: a reply to %s, a revised plan, what it waits for in waiting, or a blocking question that names it in parts", id, worker.Name))
			}
		}
	}
	return err
}

// restEarly has a part of the next milestone wait for nextFinished. A message ends
// that, but not one that its worker had no turn to read: it would only stop again.
func (e *Engine) restEarly(ctx context.Context, s *projectState, r partResult) error {
	pending, err := e.cfg.Store.PendingProjectInputs(ctx)
	unread := int64(0)
	if n := len(pending); n != 0 && (r.workerName == "" || len(limitedProviders(r.err)) != 0) {
		unread = pending[n-1].Seq
	}
	return errors.Join(err, e.rest(ctx, s, r.part.ID, fmt.Sprint(s.nextFinished(), unread)))
}

// rest has a part wait for another one, an answer, another project, nextFinished or its
// milestone, which its record keeps.
func (e *Engine) rest(ctx context.Context, s *projectState, part, on string) error {
	note := "Waits for “" + s.Plan.part(on).Title + "”"
	switch {
	case on == store.MilestoneID(s.ProjectID, s.Plan.part(part).Milestone):
		note = "It is ready, and comes in when its milestone begins"
	case strings.HasPrefix(on, s.nextFinished()):
		note = "It stopped, and tries again when another task is finished or its milestone begins"
	case strings.HasPrefix(on, leadID("")):
		names, _ := e.cfg.Store.ProjectNames(ctx)
		note = "Waits for “" + names[strings.TrimPrefix(on, leadID(""))] + "”"
	case s.Plan.part(on).ID == "":
		note = "Waits for your answer"
	}
	return e.cfg.Store.UpdatePart(ctx, store.Part{ID: s.partID(s.Plan.part(part)), ProjectID: s.ProjectID, Status: "queued", Note: note, WaitsFor: on})
}

// came tells a part's worker that what the part waited for is there. A
// message that ended the wait says so itself.
func (e *Engine) came(ctx context.Context, s *projectState, part, on string) (told string) {
	if _, done := s.Completed[on]; done {
		return "\nYour part waited for “" + s.Plan.part(on).Title + "”, which is finished now. get_finished_work brings it into your folder."
	}
	cards, _ := e.cfg.Store.AnswersTo(ctx, on, part)
	for _, card := range cards {
		if card.AnswerMessageID == "" && !card.PermissionGranted {
			told += "\nYour part waited for the answer to “" + card.Question + "”. The question was closed without one."
			continue
		}
		e.keepFiles(ctx, s.ProjectID, card.AnswerFiles)
		told += fmt.Sprintf("\nYour part waited for the answer to “%s”. It is: %s\nThat is newer than your assignment, your last report and any answer above, so where they differ, it counts. Go on by it now.", card.Question, card.Answered+e.attachedTo(s.ProjectID, card.AnswerFiles))
	}
	return told
}

// workFailure is the milestone's work failing: a finished part that isn't on
// the project's tip yet, or a failing milestone check. The Lead decides what
// happens next, up to twice per milestone.
type workFailure struct{ cause error }

func (f *workFailure) Error() string { return f.cause.Error() }
func (f *workFailure) Unwrap() error { return f.cause }

func partExecutionError(part string, cause error) error {
	return &workFailure{cause: fmt.Errorf("part %s: %w", part, cause)}
}

func (e *Engine) repairWorkFailure(ctx context.Context, s *projectState, cause error) (bool, error) {
	var failure *workFailure
	if !errors.As(cause, &failure) || s.Repairs >= 2 || s.Control != "" || s.Delivery != nil {
		return false, nil
	}
	// A waiting message reaches the Lead first; the failure is retried after it.
	channel, at, err := e.lead(ctx, s)
	if err != nil {
		return true, err
	}
	defer e.leave(at)
	e.cfg.Gate.Admit(ctx)
	if err := e.change(ctx, s, func() { s.Repairs++ }); err != nil {
		return true, err
	}
	prompt := fmt.Sprintf("The milestone's work failed. Project context: %s. Failure: %s. Return a revised plan for this milestone, or a blocking question.", at.packet, learningTail(cause.Error()))
	var output leadTurn
	err = e.askLead(ctx, channel, s, at, "Adapting after a failed check", prompt, &output, func() error {
		if output.Review != nil || output.Done {
			return errors.New("repair cannot review or complete an unchecked change")
		}
		if output.Plan == nil {
			if slices.ContainsFunc(output.Questions, func(q question) bool { return q.Blocking }) {
				return nil
			}
			return errors.New("return a corrected plan, or a genuine blocking question")
		}
		return s.validateRevision(output, s.Plan.Milestone.Number)
	})
	if err != nil {
		return true, err
	}
	err = e.applyLead(ctx, s, output, leadSource{key: fmt.Sprintf("repair:%d:%d", s.Plan.Revision, s.Repairs), messages: at.heard})
	return true, e.dropElsewhere(ctx, s, err)
}
