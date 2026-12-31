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
