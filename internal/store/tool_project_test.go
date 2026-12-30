package store

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// A tool is offered once, whatever the answer. Again only when the operator asks for it, or
// when the app couldn't copy it.
func TestAToolIsOfferedOnce(t *testing.T) {
	ctx := t.Context()
	s := newStore(t)
	game, room := newProject(t, s, "Harbour game")
	offer := func(asked bool, top string, files ...string) error {
		return s.OfferTool(ctx, game.ID, game.Folder, Tool{Title: "Sound " + top, What: "You hear two sounds side by side.", Piece: Piece{Top: top, Files: files}, Handover: "Open index.html."}, asked)
	}
	last := func() Message {
		cards := chatOf(t, s, room)
		return cards[len(cards)-1]
	}
	press := func(option string) Message {
		t.Helper()
		answered, err := s.QueueAnswer(ctx, last().ID, "press", "", option)
		if err != nil {
			t.Fatal(err)
		}
		return answered
	}
	refused := func(why string, err error) {
		t.Helper()
		if !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), why) {
			t.Fatalf("not refused because of %q: %v", why, err)
		}
	}
	for _, err := range []error{offer(false, "docs/sounds"), offer(true, "docs/sounds"), offer(false, "tools", "levels.html", "shared.js"), offer(false, "tools", "maps.html", "shared.js")} {
		if err != nil {
			t.Fatal(err)
		}
	}
	cards := chatOf(t, s, room)
	if first, card := cards[0], cards[1]; len(cards) != 4 || first.Card.Answered != replacedCard || card.Card.Answered != "" || card.Card.Blocking ||
		!strings.Contains(card.Text, "“Sound docs/sounds” as a project of its own?") || !strings.Contains(card.Text, "You hear two sounds side by side.") {
		t.Fatalf("the cards: %+v", cards)
	}
	refused("is open already", offer(false, "docs", "sounds"))
	if _, err := s.SaveQuestion(ctx, QuestionInput{ChannelID: room.ID, ClientID: "start", Question: "Start?", Start: &StartCard{First: "The menu"}, Replaces: true}); err != nil {
		t.Fatal(err)
	}
	if card := chatOf(t, s, room)[1]; card.Card.Answered != "" {
		t.Fatalf("new work closed the offer: %+v", card.Card.QuestionCard)
	}
	if err := offer(true, "docs/sounds"); err != nil {
		t.Fatal(err)
	}
	if said := press("decline_permission"); said.Card.Answered != "No, thanks" || len(chatOf(t, s, room)) != 6 {
		t.Fatalf("a no: %+v", said.Card.QuestionCard)
	}
	refused("the answer was “No, thanks”", offer(false, "docs/sounds", "index.html"))
	if open, err := s.ToolsToOpen(ctx); err != nil || len(open) != 0 {
		t.Fatalf("a no opens it: %+v %v", open, err)
	}
	if err := offer(true, "docs/sounds"); err != nil {
		t.Fatal(err)
	}
	card := press(allowPermission)
	if open, err := s.ToolsToOpen(ctx); err != nil || len(open) != 1 || open[0].ID != card.ID {
		t.Fatalf("after the yes: %+v %v", open, err)
	}
	refused("the answer was “Make it a project”", offer(false, "docs/sounds"))
	if err := s.ToolNotOpened(ctx, card, "there is no scripts folder"); err != nil {
		t.Fatal(err)
	}
	pending, err := s.PendingProjectInputs(ctx)
	if err != nil || len(pending) != 1 || pending[0].TargetMemberID != "lead:"+game.ID || pending[0].Detail == "" {
		t.Fatalf("the Lead hears: %+v %v", pending, err)
	}
	if open, err := s.ToolsToOpen(ctx); err != nil || len(open) != 0 {
		t.Fatalf("it is tried again by itself: %+v %v", open, err)
	}
	if err := offer(false, "docs"); err != nil {
		t.Fatalf("it can't be offered again after a failure: %v", err)
	}
}

// The new project, the connection with the first and the word about it in both chats are one
// write, and nobody has to act on it.
func TestAToolsProjectIsConnectedWithTheOneItIsFrom(t *testing.T) {
	ctx := t.Context()
	s := newStore(t)
	game, room := newProject(t, s, "Harbour game")
	other, _ := newProject(t, s, "Bookshop")
	if _, err := s.UpdateSettingsWithCatalog(ctx, SettingsPatch{ConnectedProjects: &[][2]string{{game.ID, other.ID}}}, nil); err != nil {
		t.Fatal(err)
	}
	if err := s.OfferTool(ctx, game.ID, game.Folder, Tool{Title: "Sound review", What: "You hear two sounds.", Piece: Piece{Top: "sounds"}, Handover: "Open it."}, false); err != nil {
		t.Fatal(err)
	}
	card, err := s.QueueAnswer(ctx, chatOf(t, s, room)[0].ID, "press", "", allowPermission)
	if err != nil {
		t.Fatal(err)
	}
	folder := t.TempDir()
	tool, there, err := s.CreateProject(ctx, card.ID, ProjectInput{Name: "Sound review", Folder: folder})
	if err != nil {
		t.Fatal(err)
	}
	settings, err := s.Settings(ctx)
	if err != nil || !settings.connected(tool.ID, game.ID) || !settings.connected(game.ID, other.ID) {
		t.Fatalf("connected: %v %v", settings.ConnectedProjects, err)
	}
	here, new := chatOf(t, s, room), chatOf(t, s, there)
	if said := here[len(here)-1]; len(here) != 2 || said.ProjectChannelID != there.ID || !strings.Contains(said.Text, "“Sound review” is a project of its own now") {
		t.Fatalf("the first project's chat: %+v", here)
	}
	if len(new) != 1 || new[0].Folder != folder || !strings.Contains(new[0].Text, "Harbour game") {
		t.Fatalf("the new project's chat: %+v", new)
	}
	pending, err := s.PendingProjectInputs(ctx)
	open, openErr := s.ToolsToOpen(ctx)
	if err := errors.Join(err, openErr); err != nil || len(pending) != 0 || len(open) != 0 {
		t.Fatalf("left to do: %+v %+v %v", pending, open, err)
	}
	if _, _, err := s.CreateProject(ctx, card.ID, ProjectInput{Name: "Again", Folder: t.TempDir()}); err == nil {
		t.Fatal("one card opened two projects")
	}
	if snapshot, err := s.Snapshot(ctx); err != nil || slices.ContainsFunc(snapshot.Projects, func(p Project) bool { return p.Name == "Again" }) {
		t.Fatalf("half a project is left: %v", err)
	}
}
