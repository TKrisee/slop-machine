package project

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/TKrisee/slop-machine/internal/runner"
	"github.com/TKrisee/slop-machine/internal/store"
)

// The Lead answers another project's in a turn that can't change its own project, also
// when that is finished or stopped. What the other one wants changed becomes a card.
func TestAnotherProjectsLeadGetsAnAnswerAndNoWork(t *testing.T) {
	t.Parallel()
	for name, change := range map[string]func(*projectState){
		"at work": func(*projectState) {}, "finished": func(s *projectState) { s.Done, s.Delivery = true, nil }, "stopped": func(s *projectState) { s.Control = "stop" },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, s, _ := checkedDelivery(t)
			change(s)
			if err := e.save(t.Context(), s); err != nil {
				t.Fatal(err)
			}
			db := e.cfg.Store
			shop, shopChat, err := db.CreateProject(t.Context(), "", store.ProjectInput{Name: "Flower shop", Folder: t.TempDir()})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := db.UpdateSettingsWithCatalog(t.Context(), store.SettingsPatch{ConnectedProjects: &[][2]string{{shop.ID, s.ProjectID}}}, nil); err != nil {
				t.Fatal(err)
			}
			said := []string{`{"answer":"80 cm.","request":""}`, `{"answer":"I have asked the customer.","request":"Flower shop needs its opening hours on the sign. Add them?"}`, "", `{"answer":"","request":""}`}
			opened := make(chan runner.SessionOptions, 10)
			e.cfg.Runner = scriptedRunner(func(_ context.Context, opts runner.SessionOptions) (runner.Channel, error) {
				return scriptedChannel(func(_ context.Context, turn runner.TurnOptions) (*runner.Turn, error) {
					if !strings.Contains(turn.Input, "Lead of Flower shop") || strings.Contains(string(turn.Schema), "roadmap") {
						return nil, errors.New("another turn of the project's own work")
					}
					opened <- opts
					answer := said[0]
					if said = said[1:]; answer == "" {
						return nil, errors.New("no provider")
					}
					return finalTurn([]byte(answer)), nil
				}), nil
			})
			ctx := runEngine(t, e)
			for _, answer := range []string{"80 cm.", "I have asked the customer.", "I can't answer right now. Please ask me again later."} {
				if _, _, err := e.say(ctx, store.ChatPost{ProjectID: shop.ID, From: leadID(shop.ID), To: leadID(s.ProjectID), Text: "How wide is the sign?"}); err != nil {
					t.Fatal(err)
				}
				for {
					messages, err := db.FilterMessages(ctx, shopChat.ID, "", false, 0, 50)
					if err != nil {
						t.Fatalf("no answer: %v", err)
					}
					if last := messages[len(messages)-1]; last.TargetMemberID == leadID(shop.ID) {
						if last.Text != answer || last.ReplyTo == nil {
							t.Fatalf("the answer is %+v", last)
						}
						break
					}
					time.Sleep(20 * time.Millisecond)
				}
				if opts := <-opened; !opts.ReplyOnly || opts.WritableRoot != "" {
					t.Fatalf("the turn can change something: %+v", opts)
				}
			}
			// What needs no answer gets none.
			told, _, err := e.say(ctx, store.ChatPost{ProjectID: shop.ID, From: leadID(shop.ID), To: leadID(s.ProjectID), Text: "The page shows it now."})
			if err != nil {
				t.Fatal(err)
			}
			for <-opened; ; time.Sleep(20 * time.Millisecond) {
				if waiting, err := db.PendingProjectInputs(ctx); err != nil {
					t.Fatalf("it still waits: %v", err)
				} else if !slices.ContainsFunc(waiting, store.Message.Asks) {
					break
				}
			}
			if messages, err := db.FilterMessages(ctx, shopChat.ID, "", false, 0, 50); err != nil || messages[len(messages)-1].ID != told.ID {
				t.Fatalf("an answer to it: %+v %v", messages[len(messages)-1], err)
			}
			here, err := db.FilterMessages(ctx, s.ChannelID, "", false, 0, 50)
			if err != nil {
				t.Fatal(err)
			}
			cards := slices.DeleteFunc(here, func(m store.Message) bool { return !m.Card.AgentQuestion() })
			if len(cards) != 1 || !strings.HasSuffix(cards[0].Text, "Add them?") || len(cards[0].Card.Options) != 2 || cards[0].ReplyTo.AuthorName != "Lead of Flower shop" {
				t.Fatalf("cards for the customer: %+v", cards)
			}
		})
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
