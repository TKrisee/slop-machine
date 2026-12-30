package store

import (
	"fmt"
	"testing"
)

// An agent looks for what it sees of a message, and that is more than its text.
func TestASearchFindsAMessageByAllThatAgentsSeeOfIt(t *testing.T) {
	ctx := t.Context()
	s := newStore(t)
	p, room, worker := chatRoomFixture(t, s)
	post := func(in ChatPost) Message {
		t.Helper()
		in.ProjectID = p.ID
		message, _, err := s.Post(ctx, in)
		if err != nil {
			t.Fatal(err)
		}
		return message
	}
	upload, err := s.SaveAttachment(ctx, room.ID, "Front-Door.png", "image/png", "image", []byte("door"))
	if err != nil {
		t.Fatal(err)
	}
	wish, err := s.Send(ctx, SendInput{ChannelID: room.ID, ClientID: "wish", Text: "The red door, please", AttachmentIDs: []string{upload.ID}})
	if err != nil {
		t.Fatal(err)
	}
	asked := post(ChatPost{From: worker, To: "Lead", Text: "Is the door red or a big one?", Detail: "door.width = 120"})
	told := post(ChatPost{From: "lead:" + p.ID, To: "Worker 1", Text: "A red one."})
	card, err := s.SaveQuestion(ctx, QuestionInput{ChannelID: room.ID, ClientID: "ask", Question: "Shall it open?", Options: []QuestionOption{{ID: "option-1", Label: "Yes"}}})
	if err != nil {
		t.Fatal(err)
	}
	number := fmt.Sprint(told.Seq)
	for find, want := range map[string][]Message{
		"red DOOR":       {wish}, // and not what only has both words
		"front-door.png": {wish},
		"customer":       {wish},
		"width = 120":    {asked},
		"#" + number:     {told},
		number:           {told},
		"@worker 1":      {asked, told},
		"big door":       {asked},
		told.At.Local().Format("2 Jan 15:04") + " one.": {told},
		"question to the customer":                      {card},
		"#1":                                            nil, // and not every number that begins so
		"blue":                                          nil,
	} {
		found, err := s.Find(ctx, p.ID, find, true)
		if err != nil || len(found.Messages) != len(want) || found.AllMessages != len(want) {
			t.Fatalf("%q finds %+v instead of %d messages: %v", find, found, len(want), err)
		}
		for i := range want {
			if found.Messages[i].ID != want[i].ID {
				t.Errorf("%q finds “%s” instead of “%s”", find, found.Messages[i].Text, want[i].Text)
			}
		}
	}
	if wish, err = s.Message(ctx, wish.ID); err != nil || !wish.read {
		t.Fatalf("a found message of the customer doesn't count as read: %+v %v", wish, err)
	}
}

// What a worker reported is no message, so it says which part and milestone it is
// about, and takes no message's place.
func TestASearchFindsReportsOfEarlierMilestones(t *testing.T) {
	ctx := t.Context()
	s := newStore(t)
	p, _, worker := chatRoomFixture(t, s)
	other, _, elsewhere := chatRoomFixture(t, s)
	report := func(project, worker, text string) {
		t.Helper()
		err := s.SendPartMessage(ctx, PartMessageInput{ProjectID: project, PartID: worker[len("worker:"):], ClientID: text, Text: text, Author: Author{ID: worker, Kind: "worker", Name: "Worker 1"}})
		if err != nil {
			t.Fatal(err)
		}
	}
	for i := range maxFoundReports + 2 {
		report(p.ID, worker, fmt.Sprintf("The gate jams when it is pushed, try %d.", i))
	}
	report(p.ID, worker, "Stuck. It is fixed now.")
	report(other.ID, elsewhere, "Another project's gate.")
	next := Part{ID: ProjectPartID(p.ID, 2, "paint"), ProjectID: p.ID, Title: "Paint", Status: "queued", Milestone: 2}
	if err := s.SaveProjectPlan(ctx, p.ID, ProjectPlan{Revision: 2, Milestone: 2, Parts: []Part{next}}); err != nil {
		t.Fatal(err)
	}
	for i := range maxFound + 2 {
		if _, _, err := s.Post(ctx, ChatPost{ProjectID: p.ID, From: "lead:" + p.ID, Text: fmt.Sprintf("About the gate, %d.", i)}); err != nil {
			t.Fatal(err)
		}
	}
	only, _, err := s.Post(ctx, ChatPost{ProjectID: p.ID, From: "lead:" + p.ID, Text: "Is it stuck.", Detail: "gate.go"})
	if err != nil {
		t.Fatal(err)
	}
	found, err := s.Find(ctx, p.ID, "gate", true)
	if err != nil || len(found.Messages) != maxFound || found.AllMessages != maxFound+3 || len(found.Reports) != maxFoundReports || found.AllReports != maxFoundReports+2 {
		t.Fatalf("%d of %d messages and %d of %d reports: %v", len(found.Messages), found.AllMessages, len(found.Reports), found.AllReports, err)
	}
	if last := found.Messages[maxFound-1]; last.ID == only.ID {
		t.Fatalf("one that has it only in its detail took the place of one that says it: %+v", last)
	}
	if last := found.Reports[maxFoundReports-1]; last.Part.Title != "Build" || last.Part.Milestone != 1 || last.Text != fmt.Sprintf("The gate jams when it is pushed, try %d.", maxFoundReports+1) {
		t.Fatalf("the latest report: %+v", last)
	}
	if found, err = s.Find(ctx, p.ID, "build", true); err != nil || found.AllReports != maxFoundReports+3 || found.Reports[maxFoundReports-1].Text != "Stuck. It is fixed now." {
		t.Fatalf("the reports on a part by its title: %+v %v", found, err)
	}
	// Reports take no message's place, also when only they have it as it is written.
	if found, err = s.Find(ctx, p.ID, "stuck. it", true); err != nil || len(found.Messages) != 1 || found.Messages[0].ID != only.ID {
		t.Fatalf("a message with all the words: %+v %v", found, err)
	}
	if found, err = s.Find(ctx, p.ID, "jams", false); err != nil || len(found.Messages)+len(found.Reports) != 0 {
		t.Fatalf("found without the reports: %+v %v", found, err)
	}
}
