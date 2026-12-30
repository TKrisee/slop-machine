package project

import (
	"context"
	"strings"
	"testing"

	"github.com/TKrisee/slop-machine/internal/runner"
	"github.com/TKrisee/slop-machine/internal/store"
)

// took takes what a turn was told since the last call.
func (r *recordedSteer) took() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	said := strings.Join(r.inputs, "\n---\n")
	r.inputs = nil
	return said
}

// next has the engine look once more, and wait until what it gives has arrived.
func (f *chatFixture) next(seats ...*seat) (talk bool) {
	f.t.Helper()
	handled(f.t, f.save(f.t.Context(), f.state))
	talk = f.look(f.t.Context(), loadState(f.t, f.Engine, f.state.ChannelID))
	for _, at := range seats {
		at.giving.Wait()
	}
	return talk
}

func (f *chatFixture) remove(message store.Message) {
	f.t.Helper()
	_, err := f.cfg.Store.DeleteMessage(f.t.Context(), message.ID)
	handled(f.t, err)
}

func (f *chatFixture) edit(message store.Message, text string) {
	f.t.Helper()
	_, err := f.cfg.Store.EditMessage(f.t.Context(), message.ID, text)
	handled(f.t, err)
}

// An agent at work that has a message hears at once that the customer deleted it, with
// what it said. Whoever hasn't got it never does. What an agent still writes to it is
// refused.
func TestADeletedMessageIsTakenBackFromWhoHasIt(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	first, second := f.worker("p-main"), f.worker("p-tests")
	at, helps := f.takeLead(f.state), &seat{member: first, channelID: f.state.ChannelID}
	lead, works := &recordedSteer{}, &recordedSteer{}
	defer f.listen(at, lead)()
	defer f.listen(helps, works)()

	never := f.send("Make it green.", "")
	f.remove(never)
	f.next(at, helps)
	if said := lead.took() + works.took(); said != "" || len(f.waiting()) != 0 {
		t.Fatalf("a message nobody had read was passed on: %s", said)
	}

	wish, sign, later := f.send("Make it blue.", ""), f.send("Paint the sign.", first), f.send("And the roof.", second)
	f.next(at, helps)
	if !strings.Contains(lead.took(), "Make it blue.") || !strings.Contains(works.took(), "Paint the sign.") {
		t.Fatal("the messages didn't arrive")
	}
	for _, message := range []store.Message{wish, sign, later} {
		f.remove(message)
	}
	f.next(at, helps)
	f.next(at, helps)
	for name, said := range map[string]string{"Make it blue.": lead.took(), "Paint the sign.": works.took()} {
		if strings.Count(said, "deleted") != 1 || !strings.Contains(said, "“"+name+"”") || strings.Contains(said, "Answer the sender") {
			t.Errorf("of the deletion of %q its agent hears %q", name, said)
		}
	}
	if left := f.waiting(); len(left) != 1 || left[0].ID != wish.ID {
		t.Errorf("these wait: %+v", left)
	}
	for _, from := range []string{leadID(f.state.ProjectID), first} {
		for _, text := range []string{"Blue it is.", "👍"} {
			if _, _, err := f.say(t.Context(), store.ChatPost{ProjectID: f.state.ProjectID, From: from, Text: text, On: wish.Seq}); err == nil {
				t.Errorf("a deleted message gets an answer: %q", text)
			}
		}
	}
	out := leadTurn{Replies: []reply{{Text: "Blue it is.", On: wish.Seq}, {Text: "The door is done."}}}
	handled(t, f.speak(t.Context(), f.state, &out, "key", at.heard))
	if chat := f.read(); strings.Contains(chat, "Blue it is.") || !strings.Contains(chat, "The door is done.") {
		t.Errorf("the chat says:\n%s", chat)
	}
	handled(t, f.cfg.Store.MarkProjectInput(t.Context(), messageIDs(at.heard)...))
	if left := f.waiting(); len(left) != 0 {
		t.Errorf("these still wait: %+v", left)
	}
}

// Without a turn, a deletion starts one for the Lead: what it planned from the message
// may be unfinished. A worker that begins hears of it at its start.
func TestADeletedMessageWaitsForWhoHasIt(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	first := f.worker("p-main")
	read := func(text string, to ...string) store.Message {
		t.Helper()
		message := f.send(text, to...)
		handled(t, f.cfg.Store.MarkProjectInput(t.Context(), message.ID))
		return message
	}
	f.remove(read("Make it blue."))
	if !f.next() {
		t.Error("the Lead doesn't hear of it while the work goes on")
	}
	handled(t, f.cfg.Store.MarkProjectInput(t.Context(), messageIDs(f.waiting())...))
	f.remove(read("Paint the sign.", first))
	if f.next() || len(f.waiting()) != 1 {
		t.Errorf("a worker that hasn't finished has %d waiting", len(f.waiting()))
	}
	chat, err := f.workerChat(t.Context(), f.state.ProjectID, first)
	if err != nil || !strings.Contains(chat, "deleted") || !strings.Contains(chat, "“Paint the sign.”") || strings.Contains(chat, "These waited for you") || len(f.waiting()) != 0 {
		t.Errorf("it starts with %s, %v", chat, err)
	}
}

// An agent that has a message hears of its new text like of a new message, also when it
// had answered the old one, and what it had is no answer to the new one.
func TestAnEditedMessageReachesWhoHasTheOldOne(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newChatFixture(t)
	first := f.worker("p-main")
	at, helps := f.takeLead(f.state), &seat{member: first, channelID: f.state.ChannelID}
	lead, works := &recordedSteer{}, &recordedSteer{}
	leave := f.listen(at, lead)
	defer f.listen(helps, works)()
	wish, sign := f.send("Make it blue.", ""), f.send("Paint the sign.", first)
	f.next(at, helps)
	lead.took()
	works.took()
	_, _, err := f.say(ctx, store.ChatPost{ProjectID: f.state.ProjectID, From: first, Text: "I paint it.", On: sign.Seq})
	handled(t, err)

	f.edit(wish, "Make it green.")
	f.edit(sign, "Paint the sign red.")
	f.next(at, helps)
	f.next(at, helps)
	if said := lead.took(); strings.Count(said, "Make it green.") != 1 || !strings.Contains(said, "changed this message") || !strings.Contains(said, "Answer the sender") {
		t.Errorf("the Lead hears %q", said)
	}
	if said := works.took(); strings.Count(said, "Paint the sign red.") != 1 || !strings.Contains(said, "You have already answered this: “I paint it.”") {
		t.Errorf("the worker hears %q", said)
	}
	if now, err := f.cfg.Store.Message(ctx, sign.ID); err != nil || !now.Waiting {
		t.Errorf("the chat says that the worker has answered: %v", err)
	}

	// The turn ends before it hears of the last one.
	leave()
	f.edit(wish, "Make it yellow.")
	handled(t, f.cfg.Store.MarkProjectInput(ctx, messageIDs(at.heard)...))
	f.leave(at)
	if left := f.waiting(); len(left) != 1 || left[0].Text != "Make it yellow." || !f.next() {
		t.Errorf("the last text waits for nobody: %+v", left)
	}
	again := f.send("Make it round.", "")
	f.edit(again, "Make it square.")
	if now, err := f.cfg.Store.Message(ctx, again.ID); err != nil || now.Edited.ConsumedBefore {
		t.Errorf("it says that an agent had read what nobody had: %v", err)
	}
}

// The Lead reads messages as they are when its turn begins, and nothing comes of a turn
// that hadn't heard what became of them.
func TestATalkGoesByWhatTheCustomerLastWrote(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	f := newChatFixture(t)
	gone, wish := f.send("Make it round.", ""), f.send("Make it blue.", "")
	at := f.takeLead(f.state)
	handled(t, f.forLead(ctx, f.state, at))
	f.remove(gone)
	f.edit(wish, "Make it green.")
	turns := 0
	f.answer = func(string) leadTurn {
		if turns++; turns == 1 {
			f.remove(wish)
		}
		return leadTurn{Replies: []reply{{Text: "Green it is."}}}
	}
	handled(t, f.talk(ctx, at))
	if len(f.lead) != 1 || !strings.Contains(f.lead[0], "Make it green.") || strings.Contains(f.lead[0], "Make it blue.") || strings.Contains(f.lead[0], "Make it round.") {
		t.Fatalf("the Lead reads %q", f.lead)
	}
	if chat := f.read(); strings.Contains(chat, "Green it is.") {
		t.Errorf("a deleted message was answered:\n%s", chat)
	}
	if left := f.waiting(); len(left) != 1 || !left[0].Deleted || !left[0].Edited.ConsumedBefore {
		t.Fatalf("these wait: %+v", left)
	}
	f.answer = func(string) leadTurn { return leadTurn{} }
	handled(t, f.talk(ctx, f.takeLead(f.state)))
	if len(f.lead) != 2 || !strings.Contains(f.lead[1], "deleted") || !strings.Contains(f.lead[1], "“Make it green.”") || len(f.waiting()) != 0 {
		t.Errorf("then it reads %q", f.lead[1:])
	}
}

// An answer that is written beside a busy Lead isn't posted once its message is deleted.
func TestAnAnswerBesideTheWorkComesTooLate(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	asked := f.send("Where are these from?", "")
	f.unheard[asked.HeardAs()] = true
	f.cfg.Runner = oneChannel(func(context.Context, runner.TurnOptions) (*runner.Turn, error) {
		f.remove(asked)
		return jsonTurn(map[string]string{"answer": "It is made from your own pictures."})
	})
	handled(t, f.answerOnce(t.Context(), f.state, asked))
	if chat := f.read(); strings.Contains(chat, "It is made from your own pictures.") {
		t.Errorf("a deleted message was answered:\n%s", chat)
	}
	if left := f.waiting(); len(left) != 1 || !left[0].Deleted {
		t.Errorf("the busy Lead doesn't hear of it: %+v", left)
	}
}

// The answer to a command that was edited meanwhile isn't posted. The next one is to what
// the command says now.
func TestAnEditedCommandIsAnsweredAsItIsNow(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	f.cfg.Skills = seedSkills(t)
	asked, err := f.cfg.Store.Send(t.Context(), store.SendInput{ChannelID: f.state.ChannelID, ClientID: "how", Skill: "how", Text: "How is it made?"})
	handled(t, err)
	turns := 0
	f.cfg.Runner = oneChannel(func(_ context.Context, turn runner.TurnOptions) (*runner.Turn, error) {
		if turns++; turns == 1 {
			f.edit(asked, "How big is it?")
			return jsonTurn(map[string]string{"answer": "It is made of wood."})
		}
		return jsonTurn(map[string]string{"answer": "It is as big as a door."})
	})
	for range 2 {
		handled(t, f.answerOnce(t.Context(), f.state, f.waiting()[0]))
	}
	if chat := f.read(); strings.Contains(chat, "made of wood") || !strings.Contains(chat, "as big as a door") || len(f.waiting()) != 0 {
		t.Errorf("the chat says:\n%s", chat)
	}
}

// One that is on its way to an agent when it is deleted is taken back too.
func TestADeletionOvertakesNoMessageOnItsWay(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	first := f.worker("p-main")
	at, turn := &seat{member: first, channelID: f.state.ChannelID}, &deafSteer{awake: make(chan struct{}), heard: make(chan string, 9)}
	defer f.listen(at, turn)()
	sign := f.send("Paint the sign.", first)
	f.next()
	f.remove(sign)
	close(turn.awake)
	at.giving.Wait()
	f.next(at)
	if len(turn.heard) != 2 {
		t.Fatalf("it hears %d messages", len(turn.heard))
	}
	if first, then := <-turn.heard, <-turn.heard; !strings.Contains(first, "Paint the sign.") || !strings.Contains(then, "deleted") {
		t.Errorf("it hears %q and then %q", first, then)
	}
	if now, err := f.cfg.Store.Message(t.Context(), sign.ID); err != nil || !now.Edited.ConsumedBefore || len(f.waiting()) != 0 {
		t.Errorf("the chat says that nobody had read it, %v, and these wait: %+v", err, f.waiting())
	}
}

// Claude takes what waits for it all at once, so an edit can have arrived before the
// app has noted that the message did. The turn then has the edit.
func TestAnEditOvertakesItsMessage(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	at := f.takeLead(f.state)
	defer f.listen(at, &recordedSteer{})()
	wish := f.send("Make it blue.", "")
	f.edit(wish, "Make it green.")
	edited := f.waiting()[0]
	for _, message := range []store.Message{edited, wish} {
		f.given[message.HeardAs()] = true
		f.give(t.Context(), f.state, f.live[at.member], message)
	}
	if len(at.heard) != 1 || at.heard[0].Text != "Make it green." || f.given[wish.HeardAs()] {
		t.Fatalf("the turn has %+v", at.heard)
	}
	handled(t, f.cfg.Store.MarkProjectInput(t.Context(), messageIDs(at.heard)...))
	if left := f.waiting(); len(left) != 0 {
		t.Errorf("these still wait: %+v", left)
	}
}

// A command that is deleted while the session for it opens is never read.
func TestACommandDeletedAsItsSessionOpensIsGone(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	f.cfg.Skills = seedSkills(t)
	command, err := f.cfg.Store.Send(t.Context(), store.SendInput{ChannelID: f.state.ChannelID, ClientID: "correct", Skill: "correct", Text: "Never use purple."})
	handled(t, err)
	wish := f.send("Make it blue.", "")
	opened, agents := 0, f.agents()
	f.cfg.Runner = &testRouter{Providers: map[string]runner.Runner{"codex": scriptedRunner(func(ctx context.Context, opts runner.SessionOptions) (runner.Channel, error) {
		if opened++; opened == 1 {
			f.remove(command)
		}
		return agents.Providers["codex"].Open(ctx, opts)
	})}}
	f.answer = func(string) leadTurn { return leadTurn{Replies: []reply{{Text: "Blue it is.", On: wish.Seq}}} }
	handled(t, f.talk(t.Context(), f.takeLead(f.state)))
	if len(f.lead) != 1 || strings.Contains(f.lead[0], "purple") || !strings.Contains(f.lead[0], "Make it blue.") || len(f.waiting()) != 0 {
		t.Errorf("the Lead reads %q, and these wait: %+v", f.lead, f.waiting())
	}
}
