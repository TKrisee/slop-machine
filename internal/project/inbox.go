package project

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/TKrisee/slop-machine/internal/store"
)

// How a message reaches its agent. The database is the queue: a message
// waits there until the agent it is for has it, also over a restart.
//
//   - A worker or the Lead in a running turn gets it at its next step. A command
//     of the app's that runs then goes on by itself, so that step comes at once.
//   - A worker that isn't running gets it with its assignment.
//   - Every other message is the Lead's, which answers in a turn of its own
//     (talk.go), beside whatever the project does.

// steerer is a running provider turn that takes input at its next step.
type steerer interface {
	Steer(context.Context, string) error
}

// seat is a member at work. The messages it has heard count as handled once
// what came of them is saved.
type seat struct {
	member, name, channelID string
	packet                  string          // the file with the project's state, for the Lead's work
	early                   bool            // it is at work on the next milestone
	heard                   []store.Message // guarded by activeMu while a turn runs
	giving                  sync.WaitGroup
}

type seatKey struct{}

// liveTurn is a running turn and the messages offered to it. The rest is for
// checkIn: the agent's last sign of life, since when it hasn't taken the app's
// question, and whether the customer knows that.
type liveTurn struct {
	*seat
	turn         steerer
	offered      map[string]bool
	spoke, asked time.Time
	began        time.Time
	mute         bool
}

// listen makes the turn take its member's messages until the returned
// function is called. That one waits for messages still on their way.
func (e *Engine) listen(at *seat, turn steerer) func() {
	e.activeMu.Lock()
	e.live[at.member] = &liveTurn{seat: at, turn: turn, offered: map[string]bool{}, spoke: time.Now(), began: time.Now()}
	e.activeMu.Unlock()
	e.Wake()
	return func() {
		e.activeMu.Lock()
		delete(e.live, at.member)
		e.activeMu.Unlock()
		at.giving.Wait()
		e.Wake()
	}
}

// takeLead gives out the Lead's seat, one at a time in a project: to the
// project's own work, or to a talk. It returns nil while the seat is taken.
func (e *Engine) takeLead(s *projectState) *seat {
	e.activeMu.Lock()
	defer e.activeMu.Unlock()
	if e.seats[s.ChannelID] {
		return nil
	}
	e.seats[s.ChannelID] = true
	return &seat{member: leadID(s.ProjectID), name: "Lead", channelID: s.ChannelID}
}

// leave frees the Lead's seat. Messages it heard that aren't handled by now
// wait for the Lead again.
func (e *Engine) leave(at *seat) {
	e.letGo(at.heard...)
	e.activeMu.Lock()
	delete(e.seats, at.channelID)
	e.wakeBuild(at.channelID)
	e.activeMu.Unlock()
	e.Wake()
}

// letGo makes messages wait again, unless they are handled.
func (e *Engine) letGo(messages ...store.Message) {
	e.activeMu.Lock()
	defer e.activeMu.Unlock()
	for _, message := range messages {
		delete(e.given, message.HeardAs())
	}
}

// addressee is the member who gets a message: the worker it names, or the Lead.
func (s *projectState) addressee(message store.Message) string {
	if message.TargetMemberID == "" || s.instead(message) != "" {
		return leadID(s.ProjectID)
	}
	return message.TargetMemberID
}

// instead says why the Lead gets a message and not the agent it names, in words
// that follow that agent's name in the chat. It is empty when that agent gets it:
// a worker whose part is unfinished and who, when it is the customer's, can go on.
func (s *projectState) instead(message store.Message) string {
	at := slices.IndexFunc(s.Plan.Parts, func(part partSpec) bool {
		_, done := s.Completed[part.ID]
		return !done && workerID(s.storedID(part)) == message.TargetMemberID
	})
	switch {
	case message.Deleted && at >= 0 && !s.Done:
		return message.Instead // whoever has it hears of that
	case message.TargetMemberID == leadID(s.ProjectID):
		return ""
	case message.Told > 1:
		return "hasn't answered"
	case !strings.HasPrefix(message.TargetMemberID, workerID("")):
		return "doesn't read messages"
	case at < 0 || s.Done:
		return "has finished"
	case message.Author.Kind != "operator":
		return ""
	case message.Beside() && message.Skill != "status":
		return "doesn't answer /" + message.Skill
	case s.Control != "" || s.paused():
		return "is paused"
	case s.allHeld:
		return "waits for your answer"
	}
	return s.held[s.Plan.Parts[at].ID]
}

// takesLater reports what another project's Lead writes while the work is stopped or
// paused. It gets an answer (answerOnce), and the Lead takes it up once the work goes on.
func (s *projectState) takesLater(message store.Message) bool {
	return message.Asks() && s.onHold()
}

// whoAnswers is instead with what the engine knows of the turns: what the chat says
// stays while someone has the message, and a worker without a turn answers no /status.
func (e *Engine) whoAnswers(s *projectState, message store.Message) string {
	e.activeMu.Lock()
	defer e.activeMu.Unlock()
	if s == nil || e.given[message.HeardAs()] {
		return message.Instead
	}
	why := s.instead(message)
	if message.Skill == "status" && strings.HasPrefix(message.TargetMemberID, workerID("")) && e.live[message.TargetMemberID] == nil {
		why = cmp.Or(why, "isn't at work right now")
	}
	return why
}

// handOver gives a project's waiting messages to the turns that run, and
// reports whether some wait for a turn of the Lead.
func (e *Engine) handOver(ctx context.Context, s *projectState, messages []store.Message) (talk bool) {
	lead := leadID(s.ProjectID)
	for _, message := range messages {
		member := s.addressee(message)
		e.activeMu.Lock()
		live := e.live[member]
		if member == lead && (message.Skill != "" || message.Author.Kind == "app") {
			live = nil // a turn that opens with the skill, or with the server the app names
		}
		switch {
		case e.given[message.HeardAs()], !message.Says(s.instead(message)): // the next look has it as it is now
		case live == nil && member == lead:
			talk = true
		case live == nil:
			e.wakeBuild(s.ChannelID) // it may be what the member's part waits for
		case !live.offered[message.HeardAs()]:
			e.wakeBuild(s.ChannelID) // another part may wait for this answer
			e.given[message.HeardAs()], live.offered[message.HeardAs()] = true, true
			live.giving.Go(func() { e.give(ctx, s, live, message) })
		}
		e.activeMu.Unlock()
	}
	return talk
}

// takenBack is what an agent that has a message reads once the customer has deleted it.
func takenBack(message store.Message) string {
	return fmt.Sprintf("The customer has deleted their message #%d from the project chat: “%s” Take it as if they had never written it: don't answer it or mention it, and drop what you do only because of it. What is finished stays. "+
		"The Lead also tells the agents it had passed it on to. When unfinished work is planned only because of it, the Lead returns a revised plan without that and tells the customer in a sentence what it took out.", message.Seq, cmp.Or(message.Was, "only files"))
}

// give hands one message to a running turn. A turn that ends first leaves it
// waiting. A worker has its message then, and owes the operator an answer; the
// Lead's is handled once its result is saved, because that can carry the answer
// or a new plan.
func (e *Engine) give(ctx context.Context, s *projectState, live *liveTurn, message store.Message) {
	defer e.Wake()
	_, text, err := e.invocation(ctx, message)
	if err != nil {
		_ = e.rejectSkillCommand(ctx, message, err)
		return
	}
	then := "Answer the sender now with " + postTool + ", in a sentence or two and with the message's number as `on`. The customer always gets an answer; when their message needs no words, such as a thank-you, an emoji on it is enough. Another agent gets one only if it needs it. Then go on with your work and take the message into account."
	if message.Deleted {
		then = "Go on with your work."
	}
	if live.member == leadID(s.ProjectID) {
		then += " If it changes the plan or answers an open question, say so in this turn's result."
	}
	e.activeMu.Lock()
	_, answered := e.unheard[message.HeardAs()]
	e.activeMu.Unlock()
	patient := ctx
	if live.member == leadID(s.ProjectID) && (message.Author.Kind == "operator" || message.Asks()) && !message.Deleted && !answered {
		var stop context.CancelFunc
		patient, stop = context.WithTimeout(ctx, e.patience)
		defer stop()
	}
	err = live.turn.Steer(patient, "A message for you in the project chat:\n"+e.leadLine(ctx, s, live.member, message, text)+"\n\nIt is "+time.Now().Format(clock)+". "+then)
	if err != nil && patient.Err() != nil && ctx.Err() == nil {
		e.activeMu.Lock()
		e.unheard[message.HeardAs()] = true
		delete(live.offered, message.HeardAs())
		e.activeMu.Unlock()
		return // answerOnce answers it, and then it is offered again
	}
	now := false
	if err == nil && live.member == leadID(s.ProjectID) {
		now, _ = e.cfg.Store.Heard(ctx, message.HeardAs())
	} else if err == nil {
		_ = e.cfg.Store.TakenByWorker(ctx, message.HeardAs()) // or it waits for the next turn
	}
	if !now {
		e.letGo(message)
		return
	}
	e.activeMu.Lock()
	live.heard = append(slices.DeleteFunc(live.heard, func(old store.Message) bool { return old.ID == message.ID }), message)
	e.activeMu.Unlock()
}

// leadLine is a message as an agent reads it, with what that agent has already
// answered to it.
func (e *Engine) leadLine(ctx context.Context, s *projectState, member string, message store.Message, text string) string {
	if message.Deleted {
		return takenBack(message)
	}
	line := e.chatLine(ctx, s.ProjectID, e.quoted(ctx, s.ProjectID, message), text)
	if said, err := e.cfg.Store.AnswerTo(ctx, message.ID, member); err == nil && said != "" {
		line += "\n(You have already answered this: “" + said + "” Don't say it again, only what is new. Do what the message still asks for.)"
	}
	return line
}

// quoted is a message with all of the one it is about, and with that one's
// files: it can be from long ago, so that its reader no longer has it.
func (e *Engine) quoted(ctx context.Context, projectID string, message store.Message) store.Message {
	if message.ReplyTo != nil {
		if old, err := e.cfg.Store.Message(ctx, message.ReplyTo.MessageID); err == nil {
			about := *message.ReplyTo
			if card, err := json.Marshal(old.Card); err == nil && old.Card != nil && old.Text == "" { // the plan's message has no other words
				old.Text = fmt.Sprintf("%.2000s", card)
			}
			e.keepFiles(ctx, projectID, old.Attachments)
			about.Excerpt = cmp.Or(old.Text, about.Excerpt) + e.attachedTo(projectID, old.Attachments)
			message.ReplyTo = &about
		}
	}
	return message
}

// Reacted tells the agents at work that the customer put an emoji on a message:
// the one who wrote it, and the Lead. The others see it when they read the chat.
// What the customer wrote about that message comes along: it may have gone to the
// Lead alone, and the author would ask what they mean.
func (e *Engine) Reacted(ctx context.Context, on store.Message, emoji string) {
	if on.Card.AgentQuestion() && on.Card.Answered == emoji {
		e.Wake() // the answer to their question reaches them as a message
		return
	}
	meant := "When the message has more than one thing in it and you can't tell which they mean, ask them in a sentence."
	if wrote, err := e.cfg.Store.AnswerTo(ctx, on.ID, store.OperatorID); err == nil && wrote != "" {
		meant = "They also wrote about that message: “" + wrote + "” Don't ask them what they have said there."
	}
	what := fmt.Sprintf("The customer put %s on message #%d in the project chat, which %s wrote: %s\n\nTake it as if they had said it in words, but don't answer it. "+
		"When it goes against what you are doing or were told to do next, stop that and tell whoever decides it. %s", emoji, on.Seq, on.Author.Name, on.Text, meant)
	channel, err := e.cfg.Store.ProjectChannel(ctx, on.ChannelID)
	if err != nil {
		return // the Shop has no agents at work
	}
	e.tell(ctx, channel, what, func(live *liveTurn) bool { return live.member == on.Author.ID || live.name == "Lead" })
}

// tell says something to those of a project's running turns.
func (e *Engine) tell(ctx context.Context, channel, what string, to func(*liveTurn) bool) {
	e.activeMu.Lock()
	defer e.activeMu.Unlock()
	for _, live := range e.live {
		if live.channelID == channel && to(live) {
			live.giving.Go(func() { _ = live.turn.Steer(ctx, what) })
		}
	}
}

// forLead takes the messages that wait for the Lead, for a turn that starts
// now, once the chat says why they do (InputsFor). A skill command is read alone;
// others that came together are read together.
func (e *Engine) forLead(ctx context.Context, s *projectState, at *seat) error {
	pending, err := e.cfg.Store.PendingProjectInputs(ctx)
	if err != nil {
		return err
	}
	e.activeMu.Lock()
	defer e.activeMu.Unlock()
	at.heard = store.Unchanged(at.heard, pending)
	for _, message := range pending {
		if message.ChannelID != s.ChannelID || !message.ForAgent() || message.Beside() || s.takesLater(message) || e.given[message.HeardAs()] || message.With != "" ||
			!message.Says(s.instead(message)) || s.addressee(message) != at.member || len(at.heard) != 0 && (message.Skill != "" || at.heard[0].Skill != "") {
			continue
		}
		e.given[message.HeardAs()] = true
		at.heard = append(at.heard, message)
	}
	return nil
}

// inputQueued returns errInputPending while a message or a decision waits
// that can change the work, so the Lead sees it before the work goes on.
func (e *Engine) inputQueued(ctx context.Context, s *projectState) error {
	inputs, err := e.cfg.Store.PendingProjectInputs(ctx)
	if err != nil {
		return err
	}
	e.activeMu.Lock()
	defer e.activeMu.Unlock()
	if e.seats[s.ChannelID] || len(e.handed[s.ChannelID]) != 0 || slices.ContainsFunc(inputs, func(message store.Message) bool {
		return message.ChannelID == s.ChannelID && !message.Beside() && !s.takesLater(message) && (!e.given[message.HeardAs()] || e.unheard[message.HeardAs()]) &&
			(!message.ForAgent() || s.addressee(message) == leadID(s.ProjectID))
	}) {
		return errInputPending
	}
	return nil
}

// stateChange changes a project's saved state. Only the project's one job
// writes that: a running build applies the change between two of its steps,
// and otherwise the change is a job of its own.
type stateChange func(context.Context, *projectState) error

// hand passes a change to the project's job. Other work than a build stops
// for it, as for Stop, and goes on from its saved state afterwards.
func (e *Engine) hand(channelID string, change stateChange) {
	e.activeMu.Lock()
	e.handed[channelID] = append(e.handed[channelID], change)
	building := e.wakeBuild(channelID)
	e.activeMu.Unlock()
	if !building {
		e.preempt(channelID, "stop")
	}
	e.Wake()
}

// applyHanded applies the changes that wait for the project's job.
func (e *Engine) applyHanded(ctx context.Context, s *projectState) error {
	e.activeMu.Lock()
	changes := e.handed[s.ChannelID]
	delete(e.handed, s.ChannelID)
	e.activeMu.Unlock()
	var failures error
	for _, change := range changes {
		failures = errors.Join(failures, change(ctx, s))
	}
	return failures
}

// openBuild lets changes reach a running build through the channel it
// returns, until the build calls the function.
func (e *Engine) openBuild(channelID string) (<-chan struct{}, func()) {
	wake := make(chan struct{}, 1)
	wake <- struct{}{} // covers a change handed over before
	e.activeMu.Lock()
	e.builds[channelID] = wake
	e.activeMu.Unlock()
	return wake, func() {
		e.activeMu.Lock()
		delete(e.builds, channelID)
		e.activeMu.Unlock()
	}
}

// wakeBuild tells a running build to look again, and reports whether one
// runs. The caller holds activeMu.
func (e *Engine) wakeBuild(channelID string) bool {
	wake, building := e.builds[channelID]
	select {
	case wake <- struct{}{}:
	default:
	}
	return building
}

// toBuild has a running build act on a message, and reports whether one took
// it.
func (e *Engine) toBuild(s *projectState, message store.Message, act stateChange) bool {
	e.activeMu.Lock()
	_, building := e.builds[s.ChannelID]
	given := e.given[message.HeardAs()]
	e.given[message.HeardAs()] = given || building
	e.activeMu.Unlock()
	if building && !given {
		e.hand(s.ChannelID, func(ctx context.Context, s *projectState) error {
			err := act(ctx, s)
			if err != nil {
				e.letGo(message)
			}
			return err
		})
	}
	return building || given
}
