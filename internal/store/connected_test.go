package store

import (
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
)

// twoProjects are two projects with a Lead each, as their chats name them.
func twoProjects(t *testing.T) (s *Store, shop, signs Project, shopRoom, signsRoom Channel) {
	t.Helper()
	s = newStore(t)
	shop, shopRoom = newProject(t, s, "Flower shop")
	signs, signsRoom = newProject(t, s, "Sign maker")
	for _, p := range []Project{shop, signs} {
		if err := s.UpdateMember(t.Context(), idleLead(p.ID)); err != nil {
			t.Fatal(err)
		}
	}
	return s, shop, signs, shopRoom, signsRoom
}

func connectAll(t *testing.T, s *Store, pairs ...[2]string) {
	t.Helper()
	if _, err := s.UpdateSettingsWithCatalog(t.Context(), SettingsPatch{ConnectedProjects: &pairs}, nil); err != nil {
		t.Fatal(err)
	}
}

func chatOf(t *testing.T, s *Store, room Channel) []Message {
	t.Helper()
	messages, err := s.FilterMessages(t.Context(), room.ID, "", false, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	return messages
}

func leadPosts(t *testing.T, s *Store, p Project, in ChatPost) (Message, string) {
	t.Helper()
	in.ProjectID, in.From = p.ID, "lead:"+p.ID
	message, gets, err := s.Post(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	return message, gets
}

// A question and its answer are in both chats, each with the other project's name, and
// wait only for the Lead that is to read them.
func TestALeadAsksAConnectedProject(t *testing.T) {
	s, shop, signs, shopRoom, signsRoom := twoProjects(t)
	connectAll(t, s, [2]string{shop.ID, signs.ID})
	if members, err := s.ChatMembers(t.Context(), signs.ID, "lead:"+signs.ID); err != nil || len(members) != 2 || members[1].Name != "Lead of Flower shop" {
		t.Fatalf("the Lead doesn't see whom it can write to: %+v %v", members, err)
	}
	if members, err := s.ChatMembers(t.Context(), signs.ID, "worker:any"); err != nil || len(members) != 1 {
		t.Fatalf("a worker sees another project's Lead: %+v %v", members, err)
	}
	picture, err := NewWorkerAttachment("door.png", testWorkerPNG(t))
	if err != nil {
		t.Fatal(err)
	}
	question, gets := leadPosts(t, s, shop, ChatPost{To: "Lead of Sign maker", Text: "How wide is the sign?", Detail: "In cm.", Files: []WorkerAttachment{picture}})
	if !strings.Contains(gets, "Lead of Sign maker answers in this chat") {
		t.Fatalf("the sender is told: %s", gets)
	}
	there := chatOf(t, s, signsRoom)
	if len(there) != 1 || !there[0].Asks() || there[0].Author.Name != "Lead of Flower shop" || there[0].TargetMemberID != "lead:"+signs.ID ||
		there[0].Text != question.Text || there[0].Detail != "In cm." || len(there[0].Attachments) != 1 {
		t.Fatalf("the question arrived as %+v", there)
	}
	if waiting := waitingIDs(t, s); !slices.Equal(waiting, []string{there[0].ID}) {
		t.Fatalf("waiting: %v", waiting)
	}
	for _, p := range []Project{shop, signs} { // in this order: the first one's agents take it out of the database
		file := there[0].Attachments[0]
		if err := s.GiveAttachment(t.Context(), p.ID, file); err != nil {
			t.Fatal(err)
		}
		if _, err := os.Stat(s.AttachmentPath(p.ID, file)); err != nil {
			t.Fatalf("the Lead of %s can't open the picture: %v", p.Name, err)
		}
	}

	if err := s.MarkProjectInput(t.Context(), there[0].ID); err != nil {
		t.Fatal(err)
	}
	answer, _ := leadPosts(t, s, signs, ChatPost{Text: "80 cm.", On: there[0].Seq}) // it is for who asked, also when it doesn't say so
	here := chatOf(t, s, shopRoom)
	if len(here) != 2 || here[1].Asks() || here[1].Author.Name != "Lead of Sign maker" || here[1].ReplyTo == nil || here[1].ReplyTo.MessageID != question.ID || here[1].CopyOf != answer.ID {
		t.Fatalf("the answer arrived as %+v", here)
	}
	if waiting := waitingIDs(t, s); !slices.Equal(waiting, []string{here[1].ID}) {
		t.Fatalf("waiting: %v", waiting)
	}
	if to := s.NamesOf(t.Context(), shop.ID, here[0]); to != "Lead of Sign maker" {
		t.Fatalf("the question reads as one to %s", to)
	}

	// What is written about an answer is a new question or request. Otherwise a wish could
	// come as an answer, also while the work there is stopped, and never count for mostAsked.
	leadPosts(t, s, shop, ChatPost{To: "Lead of Sign maker", Text: "Please make it 90.", On: here[1].Seq})
	if there = chatOf(t, s, signsRoom); len(there) != 3 || !there[2].Asks() {
		t.Fatalf("a wish arrived as an answer: %+v", there[len(there)-1])
	}
	leadPosts(t, s, signs, ChatPost{Text: "Please add a footer.", On: there[0].Seq}) // that question has its answer
	if here = chatOf(t, s, shopRoom); !here[len(here)-1].Asks() {
		t.Fatalf("a wish arrived as a second answer: %+v", here[len(here)-1])
	}

	// Each project finds in its own chat what the other one wrote and sent.
	if page, err := s.Search(t.Context(), "how wide", signs.ID, 0, 10); err != nil || len(page.Hits) != 1 {
		t.Fatalf("found: %+v %v", page.Hits, err)
	}
	if page, err := s.Search(t.Context(), "door.png", signs.ID, 0, 10); err != nil || len(page.Hits) != 1 || page.Hits[0].File != "door.png" {
		t.Fatalf("found by its file: %+v %v", page.Hits, err)
	}
	if files, err := s.FileLog(t.Context(), signs.ID, 0, 10); err != nil || len(files) != 1 || files[0].ID != there[0].ID {
		t.Fatalf("files: %+v %v", files, err)
	}
}

// The operator names a project by # and its name, as the message box writes it, by its
// name or by a part of it.
func TestALeadFindsTheProjectThatATagNames(t *testing.T) {
	s, shop, signs, _, _ := twoProjects(t)
	longer, _ := newProject(t, s, "Sign maker: the big one")
	accents, _ := newProject(t, s, "Émile’s café")
	newProject(t, s, "C#")
	tools, _ := newProject(t, s, "C++ tools")
	for name, want := range map[string]string{
		"Lead of #sign-maker": signs.ID, "Lead of sign-maker": signs.ID, "lead of Sign maker": signs.ID,
		"Lead of #sign-maker-the-big-one": longer.ID, "Lead of the big": longer.ID, "Lead of #émile-s-café": accents.ID, "Lead of C++": tools.ID,
		"Lead of #sign": "", "Lead of #bakery": "",
	} {
		if lead, err := otherLead(t.Context(), s.db, shop.ID, name); strings.TrimPrefix(lead.ID, "lead:") != want || (err == nil) != (want != "") {
			t.Errorf("%s: %q %v, want %q", name, lead.ID, err, want)
		}
	}
}

// Projects that the operator hasn't connected don't reach each other. A card asks them,
// and the message goes out when they allow it.
func TestAQuestionToAnotherProjectWaitsForTheOperator(t *testing.T) {
	ctx := t.Context()
	s, shop, signs, shopRoom, signsRoom := twoProjects(t)
	other, _ := newProject(t, s, "Sign museum")
	ask := func(to string) error {
		_, _, err := s.Post(ctx, ChatPost{ProjectID: shop.ID, From: "lead:" + shop.ID, To: to, Text: "How wide is the sign?"})
		return err
	}
	for _, to := range []string{"Lead of Bakery", "Lead of sign", "Lead of Flower shop"} { // none, two, and itself
		if err := ask(to); !errors.Is(err, ErrInvalid) || strings.Contains(err.Error(), "maker") || strings.Contains(err.Error(), "museum") {
			t.Fatalf("%s: %v", to, err)
		}
	}
	for _, allow := range []bool{false, true} {
		if err := ask("lead of sign MAKER"); err != nil {
			t.Fatal(err)
		}
		here := chatOf(t, s, shopRoom)
		card := here[len(here)-1]
		if card.Card == nil || card.Text != "Let this project and Sign maker talk to each other?" || card.ReplyTo == nil || len(waitingIDs(t, s)) != 0 || len(chatOf(t, s, signsRoom)) != 0 {
			t.Fatalf("before the operator says yes: %+v", card)
		}
		if err := ask("Lead of Sign maker"); !errors.Is(err, ErrInvalid) || len(chatOf(t, s, shopRoom)) != len(here) {
			t.Fatalf("a second card for the same: %v", err)
		}
		pressed := "decline_permission"
		if allow {
			pressed = allowPermission
		}
		// The start card that the same turn brings leaves it open.
		if _, err := s.SaveQuestion(ctx, QuestionInput{ChannelID: shopRoom.ID, ClientID: "start " + pressed, Question: "Start?", Replaces: true}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.QueueAnswer(ctx, card.ID, "press", "", pressed); err != nil {
			t.Fatal(err)
		}
		if there := chatOf(t, s, signsRoom); allow != (len(there) == 1 && there[0].Asks()) {
			t.Fatalf("allowed %v: %+v", allow, there)
		}
	}
	settings, err := s.Settings(ctx)
	if err != nil || !settings.connected(signs.ID, shop.ID) || settings.connected(signs.ID, other.ID) {
		t.Fatalf("connected: %+v %v", settings.ConnectedProjects, err)
	}

	// Once the connection has ended, an answer stays where it was written.
	connectAll(t, s)
	leadPosts(t, s, signs, ChatPost{Text: "80 cm.", On: chatOf(t, s, signsRoom)[0].Seq})
	if here := chatOf(t, s, shopRoom); here[len(here)-1].Text == "80 cm." {
		t.Fatal("an answer reached a project that isn't connected any more")
	}

	// Whoever connects them in the settings has answered the card too.
	open := func() int {
		cards, err := s.OpenQuestions(ctx, shopRoom.ID)
		if err != nil {
			t.Fatal(err)
		}
		return len(cards)
	}
	before, cards := len(chatOf(t, s, signsRoom)), open()
	select { // what woke the engine until now
	case <-s.ProjectAccessChanges():
	default:
	}
	for _, to := range []string{"Lead of Sign maker", "Lead of Sign museum"} {
		if err := ask(to); err != nil {
			t.Fatal(err)
		}
	}
	connectAll(t, s, [2]string{shop.ID, signs.ID}, [2]string{other.ID, signs.ID})
	if there := chatOf(t, s, signsRoom); len(there) != before+1 || open() != cards+1 {
		t.Fatalf("%d messages arrived, %d cards are open", len(there)-before, open()-cards)
	}
	select {
	case <-s.ProjectAccessChanges():
	default:
		t.Fatal("nobody wakes the engine for the message")
	}

	// A removed project takes its card and its connections with it.
	if err := s.DeleteProject(ctx, other.ID); err != nil {
		t.Fatal(err)
	}
	if settings, err = s.Settings(ctx); err != nil || len(settings.ConnectedProjects) != 1 || open() != cards {
		t.Fatalf("after a removal: %+v %v, %d cards", settings.ConnectedProjects, err, open()-cards)
	}
	if err := s.DeleteProject(ctx, shop.ID); err != nil {
		t.Fatal(err)
	}
	if waiting := waitingIDs(t, s); len(waiting) != 0 {
		t.Fatalf("a question of a project that is gone still waits: %v", waiting)
	}
}

// The Lead that wanted a change hears what the operator pressed on the card for it.
func TestTheAskerHearsWhatTheOperatorSaid(t *testing.T) {
	for _, said := range []string{"Yes", "No"} {
		s, shop, signs, shopRoom, signsRoom := twoProjects(t)
		connectAll(t, s, [2]string{shop.ID, signs.ID})
		leadPosts(t, s, shop, ChatPost{To: "Lead of Sign maker", Text: "We need our opening hours on the sign."})
		request := chatOf(t, s, signsRoom)[0]
		card, _ := leadPosts(t, s, signs, ChatPost{Text: "Flower shop needs its opening hours on the sign. Add them?", On: request.Seq, Ask: []string{"Yes", "No"}})
		if len(chatOf(t, s, shopRoom)) != 1 {
			t.Fatal("the question to the operator went to the other project")
		}
		pressed := map[string]string{"Yes": "1", "No": "2"}[said]
		press, err := s.QueueAnswer(t.Context(), card.ID, "press", "", pressed)
		if err != nil {
			t.Fatal(err)
		}
		here := chatOf(t, s, shopRoom)
		if last := here[len(here)-1]; last.Text != "The customer's answer: "+said || last.Asks() || last.ReplyTo == nil {
			t.Fatalf("the asker hears %+v", last)
		}
		if waiting := waitingIDs(t, s); !slices.Contains(waiting, press.ID) || !press.ForAgent() {
			t.Fatal("the Lead there doesn't get the operator's word")
		}
	}
}

// Two Leads can't go on for ever without the operator.
func TestALeadCanAskOnlySoOften(t *testing.T) {
	s, shop, signs, shopRoom, signsRoom := twoProjects(t)
	connectAll(t, s, [2]string{shop.ID, signs.ID})
	ask := func() error {
		_, _, err := s.Post(t.Context(), ChatPost{ProjectID: shop.ID, From: "lead:" + shop.ID, To: "Lead of Sign maker", Text: "And now?"})
		return err
	}
	for range 2 {
		for range mostAsked {
			if err := ask(); err != nil {
				t.Fatal(err)
			}
		}
		if err := ask(); !errors.Is(err, ErrInvalid) {
			t.Fatalf("it can go on for ever: %v", err)
		}
		if _, err := s.Send(t.Context(), SendInput{ChannelID: shopRoom.ID, ClientID: "more" + shopRoom.ID, Text: "Ask them again."}); err != nil {
			t.Fatal(err)
		}
	}
	if there := chatOf(t, s, signsRoom); len(there) != 2*mostAsked {
		t.Fatalf("%d messages arrived", len(there))
	}
	leadPosts(t, s, signs, ChatPost{Text: "Now it is done.", On: chatOf(t, s, signsRoom)[0].Seq}) // an answer always arrives
}

// What a part waits for from another project reaches its worker too, and both projects say
// that they wait for each other. Without the connection nobody waits.
func TestAWorkerHearsTheLeadItsPartWaitsFor(t *testing.T) {
	s, shop, signs, shopRoom, signsRoom := twoProjects(t)
	connectAll(t, s, [2]string{shop.ID, signs.ID})
	ctx := t.Context()
	waits := func(p, on Project) string {
		part := Part{ID: ProjectPartID(p.ID, 1, "door"), ProjectID: p.ID, Title: "Door", Status: "queued", Milestone: 1}
		err := s.SaveProjectPlan(ctx, p.ID, ProjectPlan{Revision: 1, Milestone: 1, Parts: []Part{part}})
		lead, leadErr := s.Awaited(ctx, p.ID, 1, "Lead of "+on.Name)
		part.WaitsFor = lead
		if err := errors.Join(err, leadErr, s.UpdatePart(ctx, part)); err != nil || lead != "lead:"+on.ID {
			t.Fatalf("it waits for %q: %v", lead, err)
		}
		return "worker:" + part.ID
	}
	says := func(p Project, room Channel, line, text string) {
		t.Helper()
		for range 2 { // the second time it has been said
			if got, err := s.AwaitProjects(ctx, p.ID, room.ID, 1, true); err != nil || got != line {
				t.Fatalf("the status is %q, %v", got, err)
			}
		}
		if all := chatOf(t, s, room); !strings.Contains(all[len(all)-1].Text, text) || len(all) > 1 && all[len(all)-2].Text == all[len(all)-1].Text {
			t.Fatalf("the chat says %+v", all)
		}
	}
	worker := waits(shop, signs)
	if err := s.SetProjectProgress(ctx, signs.ID, ProjectProgress{Status: "running"}); err != nil {
		t.Fatal(err)
	}
	says(shop, shopRoom, "Waiting for “Sign maker”", "goes on by itself when the lead there writes.")
	if err := s.SetProjectProgress(ctx, shop.ID, ProjectProgress{Status: "waiting"}); err != nil {
		t.Fatal(err)
	}
	waits(signs, shop)
	says(signs, signsRoom, "Waiting for “Flower shop”", "“Flower shop” waits too")
	card := Part{ID: ProjectPartID(signs.ID, 1, "door"), ProjectID: signs.ID, Status: "queued", WaitsFor: "message-card"}
	if err := s.UpdatePart(ctx, card); err != nil {
		t.Fatal(err)
	}
	says(signs, signsRoom, "", "“Flower shop” waits too") // the operator's answer comes first

	leadPosts(t, s, signs, ChatPost{To: "Lead of Flower shop", Text: "The sign is ready."})
	here := chatOf(t, s, shopRoom)
	lead, told := here[len(here)-2], here[len(here)-1]
	if !lead.Asks() || told.Asks() || !told.Wakes(worker) || told.Text != "The sign is ready." || told.Author.Name != "Lead of Sign maker" {
		t.Fatalf("it arrived as %+v", here)
	}
	if page, err := s.Search(ctx, "ready", shop.ID, 0, 10); err != nil || len(page.Hits) != 1 {
		t.Fatalf("found: %+v %v", page.Hits, err)
	}
	if err := s.DeleteProject(ctx, signs.ID); err != nil {
		t.Fatal(err)
	}
	if left, err := s.PartWaits(ctx, shop.ID, 1); err != nil || len(left) != 0 {
		t.Fatalf("it waits for a project that is gone: %v %v", left, err)
	}
}
