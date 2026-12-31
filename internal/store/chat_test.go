package store

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

// chatRoomFixture is a project with one part, whose worker runs.
func chatRoomFixture(t *testing.T, s *Store) (Project, Channel, string) {
	t.Helper()
	ctx := t.Context()
	p, room := newProject(t, s, "Project")
	part := Part{ID: ProjectPartID(p.ID, 1, "build"), ProjectID: p.ID, Title: "Build", Status: "queued", Milestone: 1}
	if err := s.SaveProjectPlan(ctx, p.ID, ProjectPlan{Revision: 1, Milestone: 1, Parts: []Part{part}}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetPartWorker(ctx, p.ID, part.ID, true, "claude", "worker-model", "high", ""); err != nil {
		t.Fatal(err)
	}
	return p, room, "worker:" + part.ID
}

func TestEveryChatMessageIsSharedAndWaitsForTheMemberItNames(t *testing.T) {
	ctx := t.Context()
	s := newStore(t)
	p, room, worker := chatRoomFixture(t, s)
	lead := "lead:" + p.ID
	post := func(in ChatPost) (Message, string) {
		t.Helper()
		in.ProjectID = p.ID
		message, gets, err := s.Post(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		return message, gets
	}
	long := strings.Repeat("The opening hours are in /Users/me/site and at https://example.com. ", 40)
	update, gets := post(ChatPost{From: worker, ClientID: "report", Text: long})
	if gets != "" || update.Text != strings.TrimSpace(long) || update.Author.Name != "Worker 1" || update.Author.Model != "worker-model" {
		t.Fatalf("update changed or misattributed: %+v", update)
	}
	if again, _ := post(ChatPost{From: worker, ClientID: "report", Text: long}); again.ID != update.ID {
		t.Fatal("a repeated post was saved twice")
	}
	question, gets := post(ChatPost{From: worker, To: "@lead", Text: "Which times can be booked?"})
	if question.TargetMemberID != lead || !strings.HasPrefix(gets, "Lead gets it right away") {
		t.Fatalf("question reached %q: %s", question.TargetMemberID, gets)
	}
	answer, _ := post(ChatPost{From: lead, To: "Worker 1", Text: "Half hours from nine."})
	told, err := s.Send(ctx, SendInput{ChannelID: room.ID, ClientID: "tag", Text: "Make it blue", TargetMemberIDs: []string{worker}})
	if err != nil || !told.Waiting {
		t.Fatalf("customer message isn't shown as waiting: %+v %v", told, err)
	}
	if _, _, err := s.Post(ctx, ChatPost{ProjectID: p.ID, From: worker, To: "Worker 7", Text: "Hello"}); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "write to Lead") {
		t.Fatalf("unknown member: %v", err)
	}
	// Neither reads the chat for messages, so nobody is told that they do.
	for _, kind := range []string{"tester", "reviewer"} {
		if err := s.UpdateMember(ctx, Member{ID: kind + ":" + p.ID, ProjectID: p.ID, Name: kind, Kind: kind, State: "running"}); err != nil {
			t.Fatal(err)
		}
		if _, _, err := s.Post(ctx, ChatPost{ProjectID: p.ID, From: lead, To: kind, Text: "Try the phone too"}); !errors.Is(err, ErrInvalid) {
			t.Fatalf("the Lead wrote to the %s: %v", kind, err)
		}
	}

	pending, err := s.PendingProjectInputs(ctx)
	if err != nil || len(pending) != 3 || pending[0].ID != question.ID || pending[1].ID != answer.ID || pending[2].ID != told.ID {
		t.Fatalf("waiting messages: %+v %v", pending, err)
	}
	if err := s.MarkProjectInput(ctx, question.ID, answer.ID, told.ID); err != nil {
		t.Fatal(err)
	}
	if pending, err := s.PendingProjectInputs(ctx); err != nil || len(pending) != 0 {
		t.Fatalf("handled messages still wait: %+v %v", pending, err)
	}
	everyone, err := s.ChatLog(ctx, p.ID, "", 40)
	if err != nil || len(everyone) != 4 || everyone[3].ID != told.ID || everyone[3].Waiting {
		t.Fatalf("project chat: %+v %v", everyone, err)
	}
	if found, err := s.Find(ctx, p.ID, "HALF hours", true); err != nil || len(found.Messages) == 0 || found.Messages[0].ID != answer.ID {
		t.Fatalf("looked up: %+v %v", found, err)
	}
	thread, err := s.FilterMessages(ctx, room.ID, strings.TrimPrefix(worker, "worker:"), false, 0, 20)
	if err != nil || len(thread) != 4 {
		t.Fatalf("the part's page misses its worker's chat: %+v %v", thread, err)
	}
	said, _ := post(ChatPost{From: worker, Text: "It works now."})
	if again, _ := post(ChatPost{From: worker, ClientID: "report-2", Text: "It works now."}); again.ID != said.ID {
		t.Fatal("a report repeated what its worker had just said")
	}
}

func TestNobodyAnswersAPressOnResume(t *testing.T) {
	ctx := t.Context()
	s := newStore(t)
	p, _, worker := chatRoomFixture(t, s)
	press, err := s.QueueControl(ctx, p.ID, "press", "resume")
	if err != nil {
		t.Fatal(err)
	}
	answer, _, err := s.Post(ctx, ChatPost{ProjectID: p.ID, From: worker, Text: "I go on with the page.", On: press.Seq})
	if err != nil {
		t.Fatal(err)
	}
	if answer.ReplyTo != nil {
		t.Fatalf("the press shows as a message that was answered: %+v", answer.ReplyTo)
	}
	if found, err := s.Find(ctx, p.ID, "Pause", true); err != nil || !slices.ContainsFunc(found.Messages, func(m Message) bool { return m.ID == press.ID }) {
		t.Fatalf("the worker doesn't learn of the press: %+v %v", found, err)
	}
}

func TestAnEmojiGoesOnTheMessageWithThatNumber(t *testing.T) {
	ctx := t.Context()
	s := newStore(t)
	p, room, worker := chatRoomFixture(t, s)
	wish, err := s.Send(ctx, SendInput{ChannelID: room.ID, ClientID: "wish", Text: "Make it blue"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReactMessage(ctx, wish.ID, Reaction{Emoji: "👍"}, true); err != nil {
		t.Fatal(err)
	}
	for _, post := range []ChatPost{{Text: "👍", On: wish.Seq}, {Text: "👍", On: wish.Seq}, {Text: "❤️", On: wish.Seq}, {Text: "It is blue.", On: wish.Seq}, {Text: "🎉"}, {Text: "👀", On: 9999}, {Text: "😄", On: wish.Seq, Detail: "The button was green."}} {
		post.ProjectID, post.From = p.ID, worker
		if _, _, err := s.Post(ctx, post); err != nil {
			t.Fatalf("%+v: %v", post, err)
		}
	}
	later, err := s.Send(ctx, SendInput{ChannelID: room.ID, ClientID: "later", Text: "And round"})
	if err != nil {
		t.Fatal(err)
	}
	for _, emoji := range []string{"👀", "👍"} {
		if _, err := s.ReactMessage(ctx, later.ID, Reaction{Emoji: emoji}, true); err != nil {
			t.Fatal(err)
		}
	}
	if snapshot, err := s.Snapshot(ctx); err != nil || !slices.Equal(snapshot.Reactions, []string{"👍", "👀"}) {
		t.Fatalf("the customer's most used emojis: %v %v", snapshot.Reactions, err)
	}
	// The customer takes only their own back.
	if _, err := s.ReactMessage(ctx, wish.ID, Reaction{Emoji: "👍"}, false); err != nil {
		t.Fatal(err)
	}
	log, err := s.ChatLog(ctx, p.ID, "", 10)
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, message := range log {
		texts = append(texts, message.Text)
	}
	if want := []Reaction{{"❤️", "Worker 1"}, {"👍", "Worker 1"}}; !slices.Equal(log[0].Reactions, want) {
		t.Fatalf("reactions: %+v", log[0].Reactions)
	}
	if want := []string{"Make it blue", "It is blue.", "🎉", "👀", "😄", "And round"}; !slices.Equal(texts, want) {
		t.Fatalf("messages: %q", texts)
	}
	// Words on a message are an answer to it.
	if to := log[1].ReplyTo; to == nil || to.MessageID != wish.ID || to.AuthorKind != "operator" || log[2].ReplyTo != nil || log[3].ReplyTo != nil {
		t.Fatalf("answers: %+v %+v %+v", to, log[2].ReplyTo, log[3].ReplyTo)
	}
}

func TestAFinishedWorkerStaysAMemberUntilTheNextMilestone(t *testing.T) {
	ctx := t.Context()
	s := newStore(t)
	p, room, worker := chatRoomFixture(t, s)
	partID := strings.TrimPrefix(worker, "worker:")
	if err := s.UpdatePart(ctx, Part{ID: partID, ProjectID: p.ID, Status: "merged"}); err != nil {
		t.Fatal(err)
	}
	members, err := s.ChatMembers(ctx, p.ID, "")
	if err != nil || len(members) != 2 || members[0].Kind != "lead" || members[1].State != "offline" {
		t.Fatalf("members: %+v %v", members, err)
	}
	if _, err := s.Send(ctx, SendInput{ChannelID: room.ID, ClientID: "late", Text: "One more thing", TargetMemberIDs: []string{worker}}); err != nil {
		t.Fatalf("a finished worker can't be written to: %v", err)
	}
	next := Part{ID: ProjectPartID(p.ID, 2, "next"), ProjectID: p.ID, Title: "Next", Status: "queued", Milestone: 2}
	if err := s.SaveProjectPlan(ctx, p.ID, ProjectPlan{Revision: 2, Milestone: 2, Parts: []Part{next}}); err != nil {
		t.Fatal(err)
	}
	members, err = s.ChatMembers(ctx, p.ID, "")
	if err != nil || len(members) != 2 || members[1].ID != "worker:"+next.ID || members[1].Name != "Worker 1" || members[1].State != "waiting" {
		t.Fatalf("members of the next milestone: %+v %v", members, err)
	}
}

func TestAMessageCanAnswerTheLeadsQuestion(t *testing.T) {
	ctx := t.Context()
	s := newStore(t)
	p, room, _ := chatRoomFixture(t, s)
	card, err := s.SaveQuestion(ctx, QuestionInput{ChannelID: room.ID, ClientID: "q", Question: "Which colour?", Assumption: "Blue"})
	if err != nil {
		t.Fatal(err)
	}
	said, err := s.Send(ctx, SendInput{ChannelID: room.ID, ClientID: "said", Text: "Green, please"})
	if err != nil {
		t.Fatal(err)
	}
	more, err := s.Send(ctx, SendInput{ChannelID: room.ID, ClientID: "more", Text: "And smaller letters."})
	if err != nil {
		t.Fatal(err)
	}
	other, err := s.SaveQuestion(ctx, QuestionInput{ChannelID: room.ID, ClientID: "other", Question: "Which day?", Assumption: "None", Options: []QuestionOption{{ID: "1", Label: "Friday"}}})
	if err != nil {
		t.Fatal(err)
	}
	press, err := s.QueueAnswer(ctx, other.ID, "press", "", "1")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.EditMessage(ctx, more.ID, "And larger letters."); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := s.AnswerQuestion(ctx, card.ID, []Message{press, more, said}); err != nil {
			t.Fatal(err)
		}
	}
	if open, err := s.OpenQuestions(ctx, room.ID); err != nil || len(open) != 0 {
		t.Fatalf("question still open: %+v %v", open, err)
	}
	answers, err := s.Answers(ctx, p.ID)
	if err != nil || len(answers) != 2 || answers[0].Answered != "Green, please\nAnd larger letters." {
		t.Fatalf("answers: %+v %v", answers, err)
	}
	// The app's own news can close one too. The Inbox doesn't call that the operator's answer.
	asks, err := s.SaveQuestion(ctx, QuestionInput{ChannelID: room.ID, ClientID: "connection", Question: "Please turn on the connection.", Assumption: "None"})
	if err != nil {
		t.Fatal(err)
	}
	news, err := s.SendAppMessage(ctx, AppMessageInput{ChannelID: room.ID, Text: "The connection works now."})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AnswerQuestion(ctx, asks.ID, []Message{news}); err != nil {
		t.Fatal(err)
	}
	inbox, err := listInbox(ctx, s.db, room.ID, 0, 0)
	if err != nil || len(inbox) != 3 || !inbox[0].Resolved || inbox[0].Answer != "" || inbox[2].Answer != "Green, please And larger letters." {
		t.Fatalf("inbox: %+v %v", inbox, err)
	}
}

// What an agent needs the operator's word on stays open until they give it, by
// a press, an emoji or a reply, and the answer waits for the one who asked.
func TestAnAgentsQuestionStaysOpenUntilTheOperatorAnswersIt(t *testing.T) {
	ctx := t.Context()
	s := newStore(t)
	p, room, worker := chatRoomFixture(t, s)
	upload, err := s.SaveAttachment(ctx, room.ID, "door.txt", "text/plain", "text", []byte("oak"))
	if err != nil {
		t.Fatal(err)
	}
	for name, answer := range map[string]func(question Message) error{
		"Looks good": func(q Message) error {
			_, err := s.QueueAnswer(ctx, q.ID, "press", "", "1")
			return err
		},
		"👍": func(q Message) error {
			_, err := s.ReactMessage(ctx, q.ID, Reaction{Emoji: "👍"}, true)
			return err
		},
		"Make it red": func(q Message) error {
			_, err := s.QueueAnswer(ctx, q.ID, "typed", "Make it red", "")
			return err
		},
		"Like this": func(q Message) error {
			_, err := s.Send(ctx, SendInput{ChannelID: room.ID, ClientID: "picture", Text: "Like this", ReplyTo: q.ID, AttachmentIDs: []string{upload.ID}})
			return err
		},
	} {
		question, _, err := s.Post(ctx, ChatPost{ProjectID: p.ID, From: worker, Text: "Is this door right? " + name, Ask: []string{"Looks good", "Change it"}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.ReactMessage(ctx, question.ID, Reaction{Emoji: "👀", By: "Lead"}, true); err != nil {
			t.Fatal(err)
		}
		if _, err := s.SaveQuestion(ctx, QuestionInput{ChannelID: room.ID, ClientID: "card " + name, Question: "Start?", Start: &StartCard{First: name}, Replaces: true}); err != nil {
			t.Fatal(err)
		}
		open := func() bool {
			items, err := listInbox(ctx, s.db, room.ID, question.Seq-1, question.Seq)
			if err != nil || len(items) != 1 || items[0].Kind != "question" || items[0].Title != "Question from Worker 1" {
				t.Fatalf("inbox: %+v %v", items, err)
			}
			if from, answer := items[0].From, items[0].Answer; from != "Worker 1" || answer != "" && answer != name || (answer != "") != items[0].Resolved {
				t.Fatalf("inbox: from %q, answered %q", from, answer)
			}
			return !items[0].Resolved
		}
		if _, err := s.Send(ctx, SendInput{ChannelID: room.ID, ClientID: "skill " + name, ReplyTo: question.ID, Skill: "bro"}); err != nil {
			t.Fatal(err)
		}
		if !open() {
			t.Fatalf("%s: closed before the operator answered", name)
		}
		if err := answer(question); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if question, err = s.Message(ctx, question.ID); err != nil || open() || question.Card.Answered != name {
			t.Fatalf("%s: %+v %v", name, question.Card, err)
		}
		if files := question.Card.AnswerFiles; (name == "Like this") != (len(files) == 1 && files[0].ID == upload.ID) {
			t.Fatalf("%s: came with %+v", name, files)
		}
		said, err := s.Message(ctx, question.Card.AnswerMessageID)
		if err != nil || !said.Waiting || !said.ForAgent() || said.TargetMemberID != worker || said.Text != name || said.ReplyTo.MessageID != question.ID {
			t.Fatalf("%s: the worker gets %+v, %v", name, said, err)
		}
	}
}

func TestChatterSettingHasTwoChoices(t *testing.T) {
	ctx := t.Context()
	s := newStore(t)
	settings, err := s.Settings(ctx)
	if err != nil || settings.Chatter != "chatty" {
		t.Fatalf("default: %q %v", settings.Chatter, err)
	}
	brief, unknown := "brief", "normal"
	if settings, err = s.UpdateSettingsWithCatalog(ctx, SettingsPatch{Chatter: &brief}, nil); err != nil || settings.Chatter != brief {
		t.Fatalf("brief: %q %v", settings.Chatter, err)
	}
	if _, err := s.UpdateSettingsWithCatalog(ctx, SettingsPatch{Chatter: &unknown}, nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("unknown choice accepted: %v", err)
	}
}

func TestAPressWaitsUntilTheAppHasDoneIt(t *testing.T) {
	s, ctx := newStore(t), t.Context()
	p, _ := newProject(t, s, "Project")
	for _, control := range []string{"pause", "pause-now", "resume"} {
		if _, err := s.QueueControl(ctx, p.ID, control, control); err != nil {
			t.Fatal(err)
		}
	}
	press, err := s.QueueControl(ctx, p.ID, "press", "stop")
	if err != nil || !press.Waiting {
		t.Fatalf("a press isn't shown as waiting: %+v %v", press, err)
	}
	if all, err := s.ChatLog(ctx, p.ID, "worker:someone", 9); err != nil || len(all) != 4 {
		t.Fatalf("an agent reads %d of the four presses: %v", len(all), err)
	}
	for _, find := range []string{"/resume", "Pause now"} {
		if found, err := s.Find(ctx, p.ID, find, true); err != nil || len(found.Messages) != 4 {
			t.Fatalf("an agent that looks for %q finds %d of the four presses: %v", find, len(found.Messages), err)
		}
	}
	if err := s.MarkProjectInput(ctx, press.ID); err != nil {
		t.Fatal(err)
	}
	if press, err = s.Message(ctx, press.ID); err != nil || press.Waiting {
		t.Fatalf("a press that is done still waits: %+v %v", press, err)
	}
}

// The chat shows a press on its card only, so what is about the press goes
// there too.
func TestAPressOnAQuestionShowsOnItsCard(t *testing.T) {
	ctx := t.Context()
	s := newStore(t)
	p, room, worker := chatRoomFixture(t, s)
	card, err := s.SaveQuestion(ctx, QuestionInput{ChannelID: room.ID, ClientID: "ask", Question: "Which colour?", Options: []QuestionOption{{ID: "option-1", Label: "Blue"}}})
	if err != nil {
		t.Fatal(err)
	}
	press, err := s.QueueAnswer(ctx, card.ID, "press", "", "option-1")
	if err != nil || !press.ForAgent() || press.Text != "Blue" {
		t.Fatalf("no agent reads the press: %+v %v", press, err)
	}
	if on, _, err := s.Post(ctx, ChatPost{ProjectID: p.ID, From: worker, Text: "👍", On: press.Seq}); err != nil || on.ID != card.ID || len(on.Reactions) != 1 {
		t.Fatalf("the reaction isn't on the card: %+v %v", on, err)
	}
	if found, err := s.Search(ctx, "blue", "", 0, 10); err != nil || len(found.Hits) != 1 || found.Hits[0].MessageID != card.ID {
		t.Fatalf("the search finds more than the card: %+v %v", found, err)
	}
	start, err := s.SaveQuestion(ctx, QuestionInput{ChannelID: room.ID, ClientID: "start", Question: "Shall I start?", Start: &StartCard{First: "A page."}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ResolveQuestion(ctx, start.ID, press.ID); err != nil {
		t.Fatalf("the press can't say yes to another card, as a typed message can: %v", err)
	}
}

// A file sent without a word is an answer like any other.
func TestTheChatLogHasAMessageThatIsOnlyAFile(t *testing.T) {
	ctx := t.Context()
	s := newStore(t)
	p, room, worker := chatRoomFixture(t, s)
	upload, err := s.SaveAttachment(ctx, room.ID, "logo.png", "image/png", "image", []byte("logo"))
	if err != nil {
		t.Fatal(err)
	}
	sent, err := s.Send(ctx, SendInput{ChannelID: room.ID, ClientID: "logo", TargetMemberIDs: []string{worker}, AttachmentIDs: []string{upload.ID}})
	if err != nil {
		t.Fatal(err)
	}
	log, err := s.ChatLog(ctx, p.ID, worker, 10)
	if err != nil || !slices.ContainsFunc(log, func(m Message) bool { return m.ID == sent.ID && len(m.Attachments) == 1 }) {
		t.Fatalf("the log leaves the file out: %+v %v", log, err)
	}
}
