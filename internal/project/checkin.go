package project

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/TKrisee/slop-machine/internal/store"
)

// silence is how long a project may be silent, and an agent not take a question.
const silence = 10 * time.Minute

// clock is how agents read a time in the chat.
const clock = "2 Jan 15:04"

// checkIn asks the longest silent agent of a silent project how far it is: the
// customer can't tell long work from a hang. It tells them when that agent
// doesn't even take the question.
func (e *Engine) checkIn(ctx context.Context, now time.Time) {
	if e.chatter(ctx) == "brief" {
		return
	}
	e.activeMu.Lock()
	defer e.activeMu.Unlock()
	last, longest := map[string]time.Time{}, map[string]*liveTurn{}
	for _, live := range e.live {
		id := live.channelID
		if live.spoke.After(last[id]) {
			last[id] = live.spoke
		}
		if first := longest[id]; !live.mute && (first == nil || live.spoke.Before(first.spoke)) {
			longest[id] = live
		}
	}
	for id, live := range longest {
		calls, err := e.cfg.Store.WaitingCalls(ctx, id)
		switch {
		case err == nil && len(calls) != 0: // it is the customer who is awaited
			live.spoke, live.asked = now, time.Time{}
		case live.asked.IsZero() && now.Sub(last[id]) >= silence:
			live.asked = now
			live.giving.Go(func() {
				if live.turn.Steer(ctx, fmt.Sprintf("The customer has read nothing new for a while and can't see whether you are stuck. It is %s, and you began at %s. Tell them now with %s"+
					", in one short sentence, also when nothing has changed: what you are at, how far it is and when you expect to be done. Then go on with your work.",
					now.Format(clock), live.began.Format(clock), postTool)) == nil {
					e.alive(live.member)
				}
			})
		case !live.asked.IsZero() && now.Sub(live.asked) >= silence:
			live.mute = true // until it gives a sign of life
			live.giving.Go(func() {
				if _, err := e.cfg.Store.SendAppMessage(ctx, store.AppMessageInput{ChannelID: id, MentionOperator: true, Text: live.name +
					" hasn't answered for 10 minutes. It may be in one very long step, or stuck. You can wait, or press **Stop** and then **Resume**: it then goes on from its saved work."}); err != nil {
					slog.Warn("Could not say that an agent is silent", "error", err)
				}
			})
		}
	}
}

// idleFor is how long a worker's place is free before the Lead plans early
// work for it.
const idleFor = 5 * time.Minute

// offerWork asks the Lead, once for each milestone, to plan what can begin now of
// the next one, when a worker's place stays free although the milestone being
// built isn't done.
func (e *Engine) offerWork(ctx context.Context, now time.Time) error {
	states, err := e.load(ctx)
	if err != nil {
		return err
	}
	for id, s := range states {
		free, number := false, s.Plan.Milestone.Number
		if err := e.changePlaces(ctx, func(p *places) { free = p.limits.WorkerFree(s.ProjectID, p.taken) }); err != nil {
			return err
		}
		e.activeMu.Lock()
		planning := e.seats[id]
		e.activeMu.Unlock()
		begun := s.BranchMode != nil && s.BranchMode.Number == number && !s.milestoneDone()
		if !free || planning || !begun || s.Done || s.onHold() || s.allHeld || number >= len(s.Roadmap) || len(s.Plan.current().Parts) < len(s.Plan.Parts) {
			delete(e.idle, id)
		} else if e.idle[id].IsZero() {
			e.idle[id] = now
		} else if now.Sub(e.idle[id]) >= idleFor {
			if _, err := e.cfg.Store.SendAppMessage(ctx, store.AppMessageInput{ChannelID: id, ClientID: fmt.Sprintf(offerNote+"%d", number+1), TargetMemberID: leadID(s.ProjectID),
				Text: "Workers are free. The Lead looks at what can begin now of the next milestone."}); err != nil {
				return err
			}
			e.Wake()
		}
	}
	return nil
}

// offerNote begins the ID of the app's note about that.
const offerNote = "next:"

// alive notes a sign of life of a member whose turn runs.
func (e *Engine) alive(member string) {
	e.activeMu.Lock()
	defer e.activeMu.Unlock()
	if live := e.live[member]; live != nil {
		live.spoke, live.asked, live.mute = time.Now(), time.Time{}, false
	}
}
