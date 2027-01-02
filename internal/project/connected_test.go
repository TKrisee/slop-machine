package project

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/TKrisee/slop-machine/internal/store"
)

// flowerShop is another project, connected with this one. asks has its Lead write to the
// Lead here, and hears is what came back last, or "".
func (f *chatFixture) flowerShop() (asks func(text string) store.Message, hears func() string) {
	f.t.Helper()
	shop, room, err := f.cfg.Store.CreateProject(f.t.Context(), "", store.ProjectInput{Name: "Flower shop", Folder: f.t.TempDir()})
	handled(f.t, err)
	_, err = f.cfg.Store.UpdateSettingsWithCatalog(f.t.Context(), store.SettingsPatch{ConnectedProjects: &[][2]string{{shop.ID, f.state.ProjectID}}}, nil)
	handled(f.t, err)
	asks = func(text string) store.Message {
		f.t.Helper()
		_, _, err := f.say(f.t.Context(), store.ChatPost{ProjectID: shop.ID, From: leadID(shop.ID), To: leadID(f.state.ProjectID), Text: text})
		handled(f.t, err)
		waiting := f.waitingHere()
		return waiting[len(waiting)-1]
	}
	return asks, func() string {
		messages, err := f.cfg.Store.FilterMessages(f.t.Context(), room.ID, "", false, 0, 50)
		handled(f.t, err)
		if last := messages[len(messages)-1]; last.TargetMemberID == leadID(shop.ID) && last.ReplyTo != nil {
			return last.Text
		}
		return ""
	}
}

// waitingHere is what waits in this project's chat. Nobody works in the other one.
func (f *chatFixture) waitingHere() []store.Message {
	return slices.DeleteFunc(f.waiting(), func(m store.Message) bool { return m.ChannelID != f.state.ChannelID })
}

// What another project's Lead wants changed becomes work when the Lead here agrees, also
// in a finished project, and nobody asks the customer.
func TestTheLeadDecidesWhatAnotherProjectGets(t *testing.T) {
	t.Parallel()
	for _, finished := range []bool{false, true} {
		f := newChatFixture(t)
		asks, hears := f.flowerShop()
		next := f.state.Plan
		prior := next.Revision
		next.Revision, next.BasedOn, next.Changes = prior+1, &prior, planChanges{Keep: []string{"p-main", "p-tests"}}
		next.Parts = slices.Clone(next.Parts[:1])
		next.Parts[0].ID, next.Parts[0].Goal = "p-hours", "Write the opening hours on the sign"
		out := leadTurn{Plan: &next}
		if finished {
			f.state.Done = true
			next.Milestone = milestone{Number: len(f.state.Roadmap) + 1, Title: "Hours", TryIt: "read the sign", Requirements: []string{"r-hours"}}
			next.Changes.Keep, next.Parts[0].Requirements = nil, next.Milestone.Requirements
			out.Roadmap = &roadmapChange{Requirements: []requirement{{ID: "r-hours", Text: "The sign has the opening hours."}}, Milestones: []milestone{next.Milestone}}
		}
		asked := asks("We need our opening hours on the sign.")
		out.Replies = []reply{{Text: "They come with the next version.", On: asked.Seq}}
		f.answer = func(string) leadTurn { return out }
		if err := answerChat(t, f.Engine, f.state); err != nil {
			t.Fatal(err)
		}
		if f.state.Plan.part("p-hours").ID == "" || f.state.Done || hears() != "They come with the next version." || len(f.waitingHere()) != 0 {
			t.Fatalf("finished before %t: the other Lead hears %q, and the plan is %+v", finished, hears(), f.state.Plan)
		}
		if prompt := f.lead[0]; !strings.Contains(prompt, "Lead of Flower shop → Lead: We need our opening hours on the sign.") {
			t.Fatalf("the Lead reads %s", prompt)
		}
		if cards, err := f.cfg.Store.OpenQuestions(t.Context(), f.state.ChannelID); err != nil || len(cards) != 0 {
			t.Fatalf("the customer is asked: %+v %v", cards, err)
		}
	}
}

// Only the customer has stopped or paused work go on. Another project gets an answer
// meanwhile, and the Lead takes up what it wants once the work goes on.
func TestAnotherProjectDoesNotHaveStoppedWorkGoOn(t *testing.T) {
	t.Parallel()
	for name, rest := range map[string]func(*projectState){
		"stopped": func(s *projectState) { s.Control = "stop" }, "failed": func(s *projectState) { s.pause(time.Time{}, "No room on the disk.") },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newChatFixture(t)
			asks, hears := f.flowerShop()
			rest(f.state)
			if err := f.save(t.Context(), f.state); err != nil {
				t.Fatal(err)
			}
			runEngine(t, f.Engine)
			asked := asks("We need our opening hours on the sign.")
			waitFor(t, "the answer", func() bool { return hears() == "It is made from your own pictures." })
			f.send("How far are you?", "") // a talk about something else leaves it
			f.waitFor("the Lead's answer", func() bool { return len(f.lead) == 2 && strings.Contains(f.read(), "It goes well.") })
			if s := loadState(t, f.Engine, f.state.ChannelID); !s.onHold() || strings.Contains(f.lead[1], "New for you in the project chat:\n#"+strconv.FormatInt(asked.Seq, 10)) || f.inputQueued(t.Context(), s) != nil {
				t.Fatalf("the work goes on, or the Lead has it already:\n%s", f.lead[1])
			}
			if left := f.waitingHere(); len(left) != 1 || left[0].ID != asked.ID {
				t.Fatalf("waiting: %+v", left)
			}
			press(t, f.Engine, f.state.ProjectID, "resume")
			f.waitFor("the Lead's turn", func() bool { return len(f.lead) == 3 })
			if prompt := f.lead[2]; !strings.Contains(prompt, "We need our opening hours on the sign.") || !strings.Contains(prompt, "You have already answered this: “It is made from your own pictures.”") {
				t.Fatalf("the Lead reads %s", prompt)
			}
			waitFor(t, "it to be handled", func() bool { return len(f.waitingHere()) == 0 })
		})
	}
}

// The work can stop while the Lead reads what another project wants, also when a part waits
// for an access card. Its plan doesn't have it go on then: the Lead takes that up again later.
func TestAPlanForAnotherProjectDoesNotEndAPause(t *testing.T) {
	t.Parallel()
	for name, card := range map[string]*operatorWait{"no card": nil, "a card": {Kind: waitAccess, Payload: waitPayload{Parts: []string{"p-main"}}}} {
		f := newChatFixture(t)
		asks, _ := f.flowerShop()
		asked := asks("We need our opening hours on the sign.")
		next := f.state.Plan
		prior := next.Revision
		next.Revision, next.BasedOn, next.Changes = prior+1, &prior, planChanges{Keep: []string{"p-main", "p-tests"}}
		f.state.Wait = card
		f.state.pause(time.Time{}, "No room on the disk.")
		if f.given[asked.HeardAs()] = true; f.aside(f.state, asked) {
			t.Fatalf("%s: it is answered again while the Lead has it", name)
		}
		change := leadChange{out: leadTurn{Plan: &next}, revision: prior}
		if err := f.applyChange(t.Context(), f.state, change, leadSource{key: "talk", messages: []store.Message{asked}}); err != nil {
			t.Fatal(err)
		}
		if !f.state.onHold() || f.state.Plan.Revision != prior || len(f.waitingHere()) != 1 {
			t.Fatalf("%s: on hold: %t, plan %d, %d messages wait", name, f.state.onHold(), f.state.Plan.Revision, len(f.waitingHere()))
		}
	}
}

// A Lead that is busy for long answers another project like the customer, and one that
// can't answer at all says so: a task there can wait for it.
func TestAnotherProjectHearsFromALeadThatCannotAnswer(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	asks, hears := f.flowerShop()
	f.patience = 20 * time.Millisecond
	at, turn := f.takeLead(f.state), &deafSteer{awake: make(chan struct{}), heard: make(chan string, 9)}
	leave := f.listen(at, turn)
	runEngine(t, f.Engine)
	asks("How wide is the sign?")
	waitFor(t, "the answer", func() bool { return hears() == "It is made from your own pictures." })
	close(turn.awake)
	if heard := <-turn.heard; !strings.Contains(heard, "Lead of Flower shop → Lead: How wide is the sign?") || !strings.Contains(heard, "You have already answered this") {
		t.Fatalf("heard %q", heard)
	}
	leave()

	asked := asks("And how high?")
	if err := f.unreadable(t.Context(), f.state, &seat{channelID: f.state.ChannelID, heard: []store.Message{asked}}, errors.New("no provider")); err != nil {
		t.Fatal(err)
	}
	if answer := hears(); answer != "I can't take this up right now. Please ask me again later." {
		t.Fatalf("it hears %q", answer)
	}
}

// What a Lead's reply can't bring to the other project any more, the customer reads, and
// for whom it was.
func TestTheCustomerReadsWhatWasAskedTooOften(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	signs, _, err := f.cfg.Store.CreateProject(t.Context(), "", store.ProjectInput{Name: "Sign maker", Folder: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.cfg.Store.UpdateSettingsWithCatalog(t.Context(), store.SettingsPatch{ConnectedProjects: &[][2]string{{f.state.ProjectID, signs.ID}}}, nil); err != nil {
		t.Fatal(err)
	}
	out := &leadTurn{}
	for range 21 {
		out.Replies = append(out.Replies, reply{To: []string{"Lead of Sign maker"}, Text: "And now?"})
	}
	if err := f.speak(t.Context(), f.state, out, "turn", nil); err != nil {
		t.Fatal(err)
	}
	messages, err := f.cfg.Store.FilterMessages(t.Context(), f.state.ChannelID, "", false, 0, 50)
	if last := messages[len(messages)-1]; err != nil || last.TargetMemberID != "" || last.Text != "For Lead of Sign maker: And now?" || messages[len(messages)-2].TargetMemberID == "" {
		t.Fatalf("%+v %v", last, err)
	}
}

// A part that waits for another project is no failure, however often it stops: the chat says
// once what it waits for, and it goes on with the next word of that project's Lead.
func TestAPartWaitsForAnotherProject(t *testing.T) {
	t.Parallel()
	for _, says := range []string{"worker", "lead"} {
		t.Run(says, func(t *testing.T) {
			t.Parallel()
			f := newChatFixture(t)
			ctx, db := t.Context(), f.cfg.Store
			signs, _, err := db.CreateProject(ctx, "", store.ProjectInput{Name: "Sign maker", Folder: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			connect := func(pairs ...[2]string) {
				if _, err := db.UpdateSettingsWithCatalog(ctx, store.SettingsPatch{ConnectedProjects: &pairs}, nil); err != nil {
					t.Fatal(err)
				}
			}
			connect([2]string{signs.ID, f.state.ProjectID})
			if err := errors.Join(db.UpdateMember(ctx, store.Member{ID: leadID(signs.ID), ProjectID: signs.ID, Name: "Lead", Kind: "lead"}),
				db.SetProjectProgress(ctx, signs.ID, store.ProjectProgress{Status: "paused", StatusText: "Paused"})); err != nil {
				t.Fatal(err)
			}
			turns := 0 // of the Lead about it
			if says == "worker" {
				f.awaits = "Lead of Sign maker"
			} else {
				turns = 4
				f.answer = func(string) leadTurn {
					return leadTurn{Waiting: []partWait{{Part: "p-main", On: "Lead of Sign maker"}}}
				}
			}
			runEngine(t, f.Engine)
			f.waitFor("both workers", func() bool { return len(f.workers) == 2 })
			f.finish["p-tests"] <- "Done."
			waitFor(t, "the other part", func() bool { return f.workersDone("p-tests") })
			waits := func() bool {
				status, err := db.ProjectStatus(ctx, f.state.ProjectID)
				return err == nil && status == "Waiting for “Sign maker”"
			}
			for stop := range 4 {
				f.mu.Lock()
				delete(f.workers, "p-main")
				f.mu.Unlock()
				f.finish["p-main"] <- "I need the sign first?"
				waitFor(t, "the project to wait", waits)
				word := "Not yet, number " + strings.Repeat("I", stop+1)
				if _, _, err := f.say(ctx, store.ChatPost{ProjectID: signs.ID, From: leadID(signs.ID), To: leadID(f.state.ProjectID), Text: word}); err != nil {
					t.Fatal(err)
				}
				f.waitFor("the worker to hear it", func() bool { return strings.Contains(f.workers["p-main"], word) })
			}
			messages, err := db.FilterMessages(ctx, f.state.ChannelID, "", false, 0, 50)
			if err != nil {
				t.Fatal(err)
			}
			said := slices.DeleteFunc(messages, func(m store.Message) bool { return !strings.Contains(m.Text, "needs something from “Sign maker”") })
			if len(said) != 1 || !strings.Contains(said[0].Text, "press Resume there") {
				t.Errorf("the chat says %+v", said)
			}
			f.mu.Lock()
			asked := len(slices.DeleteFunc(slices.Clone(f.lead), func(prompt string) bool { return !strings.Contains(prompt, "The work on a part stopped") }))
			f.mu.Unlock()
			if asked != turns {
				t.Errorf("the Lead was asked %d times", asked)
			}
			// Nobody waits for a project that isn't connected any more.
			f.finish["p-main"] <- "I need the sign first?"
			waitFor(t, "the project to wait", waits)
			f.mu.Lock()
			delete(f.workers, "p-main")
			f.mu.Unlock()
			connect()
			f.Wake()
			f.waitFor("the worker to go on", func() bool { return f.workers["p-main"] != "" })
		})
	}
}

// waitsForSigns has p-main wait for a connected project, "Sign maker", with nothing else
// left to do. Its plan with p-more in place of p-main comes back too.
func waitsForSigns(t *testing.T, f *chatFixture) (signs store.Project, next plan) {
	t.Helper()
	ctx, db, s := t.Context(), f.cfg.Store, f.state
	signs, _, err := db.CreateProject(ctx, "", store.ProjectInput{Name: "Sign maker", Folder: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.UpdateSettingsWithCatalog(ctx, store.SettingsPatch{ConnectedProjects: &[][2]string{{signs.ID, s.ProjectID}}}, nil); err != nil {
		t.Fatal(err)
	}
	s.Completed["p-tests"] = partReceipt{ID: "p-tests"}
	if err := errors.Join(db.UpdateMember(ctx, store.Member{ID: leadID(signs.ID), ProjectID: signs.ID, Name: "Lead", Kind: "lead"}),
		db.SetProjectProgress(ctx, signs.ID, store.ProjectProgress{Status: "running"}), f.rest(ctx, s, "p-main", leadID(signs.ID)), f.save(ctx, s)); err != nil {
		t.Fatal(err)
	}
	next = s.Plan
	prior, more := next.Revision, next.Parts[0]
	more.ID = "p-more"
	next.Revision, next.BasedOn, next.Parts = prior+1, &prior, []partSpec{more, next.part("p-tests")}
	next.Changes.Keep, next.Changes.Cancel = []string{"p-tests"}, []string{"p-main"}
	return signs, next
}

// saidToWait counts the app's notes that the project waits for the Sign maker.
func (f *chatFixture) saidToWait() (n int) {
	f.t.Helper()
	messages, err := f.cfg.Store.FilterMessages(f.t.Context(), f.state.ChannelID, "", false, 0, 50)
	if err != nil {
		f.t.Fatal(err)
	}
	return len(slices.DeleteFunc(messages, func(m store.Message) bool { return !strings.Contains(m.Text, "needs something from “Sign maker”") }))
}

// A plan that moves what waits for another project isn't followed by the note that it waits.
func TestNoWordOfAWaitThatTheNewPlanEnds(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t, "p-more")
	_, next := waitsForSigns(t, f)
	if err := f.applyLead(t.Context(), f.state, leadTurn{Plan: &next}, leadSource{key: "test"}); err != nil {
		t.Fatal(err)
	}
	if said := f.saidToWait(); said != 0 {
		t.Fatalf("the chat says %d times that it waits", said)
	}
}

// When all that is left waits for another project, the Lead is asked once to plan around
// it, and again when that project stands otherwise, but not for what the customer writes.
func TestTheLeadPlansAroundAWait(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t, "p-more")
	signs, next := waitsForSigns(t, f)
	f.answer = func(prompt string) leadTurn {
		if strings.Contains(prompt, "Make it blue") {
			return leadTurn{Plan: &next}
		}
		return leadTurn{}
	}
	ctx := runEngine(t, f.Engine)
	turns := func(about string) int {
		return len(slices.DeleteFunc(slices.Clone(f.lead), func(prompt string) bool { return !strings.Contains(prompt, about) }))
	}
	const wait = "needs something from “Sign maker”"
	f.waitFor("the Lead to be asked", func() bool { return turns(wait) == 1 })
	f.send("How is it going?")
	f.waitFor("the customer to be heard", func() bool { return turns("How is it going?") == 1 })
	if err := f.cfg.Store.SetProjectProgress(ctx, signs.ID, store.ProjectProgress{Status: "paused"}); err != nil {
		t.Fatal(err)
	}
	f.Wake()
	f.waitFor("the Lead to hear of the pause", func() bool { return turns("press Resume there") == 1 })
	f.send("Make it blue")
	f.waitFor("the new part", func() bool { return f.workers["p-more"] != "" })
	f.mu.Lock()
	asked := turns(wait)
	f.mu.Unlock()
	if said := f.saidToWait(); asked != 2 || said != 2 {
		t.Fatalf("the Lead was asked %d times, and the chat says it %d times", asked, said)
	}
}

// The Lead isn't asked while it has the word, the customer does, or the work is paused.
func TestNobodyPlansAroundAWaitTooEarly(t *testing.T) {
	t.Parallel()
	f := newChatFixture(t)
	waitsForSigns(t, f)
	ctx, s := t.Context(), f.state
	quiet := func(when string) {
		t.Helper()
		if err := f.restStatus(ctx, s); err != nil || f.saidToWait() != 0 {
			t.Fatalf("asked %s: %v", when, err)
		}
	}
	at := f.takeLead(s)
	quiet("while the Lead is at work")
	if status, err := f.cfg.Store.ProjectStatus(ctx, s.ProjectID); err != nil || status != "Waiting for “Sign maker”" {
		t.Fatalf("it shows %q, %v", status, err)
	}
	f.leave(at)
	s.Control = "pause"
	quiet("while the work is paused")
	s.Control = ""
	card, err := f.cfg.Store.SaveQuestion(ctx, store.QuestionInput{ChannelID: s.ChannelID, ClientID: "open", Question: "Which colour?", Blocking: true})
	if err != nil {
		t.Fatal(err)
	}
	quiet("while the customer has a question")
	if err := errors.Join(f.cfg.Store.CloseQuestion(ctx, card.ID, "No longer needed."), f.restStatus(ctx, s)); err != nil || f.saidToWait() != 1 || f.waiting()[0].TargetMemberID != leadID(s.ProjectID) || f.waiting()[0].Detail != "What waits: p-main" {
		t.Fatalf("not asked after that: %v", err)
	}
}
