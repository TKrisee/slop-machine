package store

import (
	"errors"
	"strings"
	"testing"
)

// The Lead's wish to publish is one card at a time. A press is no message in the chat,
// and what the operator said yes to is on its way until the app has said how it went.
func TestTheCardToPublishAVersion(t *testing.T) {
	ctx := t.Context()
	s := newStore(t)
	shop, room := newProject(t, s, "Flower shop")
	ask := func(version string) {
		t.Helper()
		if err := s.AskToPublish(ctx, shop.ID, "git.example.com/shop/site", "- Slots can be moved.", Release{Version: version, Tag: "tag of " + version}); err != nil {
			t.Fatal(err)
		}
	}
	press := func(card Message, option string) Message {
		t.Helper()
		answered, err := s.QueueAnswer(ctx, card.ID, "press", "", option)
		if err != nil {
			t.Fatal(err)
		}
		return answered
	}
	ask("v1.0.0")
	ask("v1.1.0")
	if _, err := s.SaveQuestion(ctx, QuestionInput{ChannelID: room.ID, ClientID: "start", Question: "Start?", Start: &StartCard{First: "The menu"}, Replaces: true}); err != nil {
		t.Fatal(err) // new work leaves the version of what is finished
	}
	cards := chatOf(t, s, room)
	old, card := cards[0], cards[1]
	if len(cards) != 3 || old.Card.Answered != replacedCard || card.Card.Answered != "" || card.Card.Blocking || card.Card.AgentQuestion() ||
		!strings.Contains(card.Text, "Publish v1.1.0?") || !strings.Contains(card.Text, "Slots can be moved") || !strings.Contains(card.Card.Continuing, "git.example.com/shop/site") {
		t.Fatalf("the cards: %+v and %+v", old.Card.QuestionCard, card.Card.QuestionCard)
	}
	if _, err := s.QueueAnswer(ctx, card.ID, "typed", "yes", ""); !errors.Is(err, ErrInvalid) {
		t.Fatalf("typed words published it: %v", err)
	}
	onTheWay := func() int {
		t.Helper()
		cards, err := s.Publishing(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return len(cards)
	}
	if onTheWay() != 0 {
		t.Fatal("it goes out without a press")
	}
	if card = press(card, allowPermission); card.Card.Answered != "Publish" || len(chatOf(t, s, room)) != 3 || onTheWay() != 1 {
		t.Fatalf("after the press: %+v", card.Card.QuestionCard)
	}
	if err := s.Published(ctx, card, "v1.1.0 is online.", ""); err != nil {
		t.Fatal(err)
	}
	pending, err := s.PendingProjectInputs(ctx)
	if err != nil || len(pending) != 1 || pending[0].Text != "v1.1.0 is online." || pending[0].TargetMemberID != "lead:"+shop.ID || onTheWay() != 0 {
		t.Fatalf("the Lead hears: %+v %v", pending, err)
	}
	ask("v1.2.0")
	cards = chatOf(t, s, room)
	if card = press(cards[len(cards)-1], "decline_permission"); card.Card.Answered != "Not now" || onTheWay() != 0 {
		t.Fatalf("a no published it: %+v", card.Card.QuestionCard)
	}
}
