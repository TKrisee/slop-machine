package store

import (
	"database/sql"
	"slices"
	"strings"
	"testing"
)

// severalFixture is a project's chat with the Lead and three workers.
func severalFixture(t *testing.T) (s *Store, p Project, room Channel, workers []string) {
	t.Helper()
	s = newStore(t)
	p, room = newProject(t, s, "Project")
	var parts []Part
	for _, name := range []string{"door", "sign", "roof"} {
		part := Part{ID: ProjectPartID(p.ID, 1, name), ProjectID: p.ID, Title: name, Status: "queued", Milestone: 1}
		parts, workers = append(parts, part), append(workers, "worker:"+part.ID)
	}
	if err := s.SaveProjectPlan(t.Context(), p.ID, ProjectPlan{Revision: 1, Milestone: 1, Parts: parts}); err != nil {
		t.Fatal(err)
	}
	return s, p, room, workers
}

func written(t *testing.T, s *Store, room Channel) []Message {
	t.Helper()
	messages, err := s.FilterMessages(t.Context(), room.ID, "", false, 0, 50)
	if err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(messages, func(m Message) bool { return m.Author.Kind != "operator" })
}

func waitingIDs(t *testing.T, s *Store) []string {
	t.Helper()
	pending, err := s.PendingProjectInputs(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	ids := []string{}
	for _, message := range pending {
		ids = append(ids, message.ID)
	}
	return ids
}

// What the operator writes to several agents waits for each of them. The chat
// shows it as one message, so whatever they do with it counts for all of it.
func TestAMessageToSeveralAgentsIsARowForEach(t *testing.T) {
	ctx := t.Context()
	s, p, room, workers := severalFixture(t)
	upload, err := s.SaveAttachment(ctx, room.ID, "logo.png", "image/png", "image", []byte("logo"))
	if err != nil {
		t.Fatal(err)
	}
	input := SendInput{ChannelID: room.ID, ClientID: "red", Text: "Stop using red.", TargetMemberIDs: []string{workers[0], workers[1], workers[0]}, AttachmentIDs: []string{upload.ID}}
	sent, err := s.Send(ctx, input)
	if err != nil {
		t.Fatal(err)
	}
	if again, err := s.Send(ctx, input); err != nil || again.ID != sent.ID {
		t.Fatalf("a retry sends %+v, %v", again, err)
	}
	rows := written(t, s, room)
	if len(rows) != 2 || rows[0].ID != sent.ID || rows[0].TargetMemberID != workers[0] || rows[0].CopyOf != "" || rows[1].TargetMemberID != workers[1] || rows[1].CopyOf != sent.ID {
		t.Fatalf("it is saved as %+v", rows)
	}
	for _, row := range rows {
		if len(row.Attachments) != 1 || row.Attachments[0].ID != upload.ID || !row.Waiting {
			t.Errorf("a row has %+v and waits: %t", row.Attachments, row.Waiting)
		}
	}
	if got := waitingIDs(t, s); !slices.Equal(got, []string{rows[0].ID, rows[1].ID}) {
		t.Errorf("these wait: %v", got)
	}
	if log, err := s.ChatLog(ctx, p.ID, workers[1], "", 10); err != nil || len(log) != 1 || len(log[0].Attachments) != 1 {
		t.Errorf("the second agent reads %+v, %v", log, err)
	}
	if files, err := s.FileLog(ctx, p.ID, 0, 10); err != nil || len(files) != 1 {
		t.Errorf("its picture is listed as %+v, %v", files, err)
	}
	if found, err := s.Search(ctx, "stop using", "", 0, 10); err != nil || len(found.Hits) != 1 || found.Hits[0].MessageID != sent.ID {
		t.Errorf("the search finds %+v, %v", found, err)
	}

	// The operator's own changes, on either row, and an agent's emoji on its own.
	all := func(what string, has func(Message) bool) {
		t.Helper()
		for _, row := range written(t, s, room) {
			if !has(row) {
				t.Errorf("%s doesn't count for %+v", what, row)
			}
		}
	}
	if edited, err := s.EditMessage(ctx, rows[1].ID, "Stop using green."); err != nil || edited.ID != rows[1].ID {
		t.Fatalf("edited %+v, %v", edited, err)
	}
	all("the edit", func(m Message) bool { return m.Text == "Stop using green." && m.Edited != nil })
	if _, err := s.PinMessage(ctx, rows[0].ID, true); err != nil {
		t.Fatal(err)
	}
	all("the pin", func(m Message) bool { return m.Pinned })
	if _, err := s.ReactMessage(ctx, rows[0].ID, Reaction{Emoji: "🎉"}, true); err != nil {
		t.Fatal(err)
	}
	all("the emoji", func(m Message) bool { return len(m.Reactions) == 1 })
	// It counts once among those they use most, so the later one comes first.
	other, err := s.Send(ctx, SendInput{ChannelID: room.ID, ClientID: "other", Text: "Hello"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReactMessage(ctx, other.ID, Reaction{Emoji: "👍"}, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeleteMessage(ctx, other.ID); err != nil {
		t.Fatal(err)
	}
	if now, err := s.Snapshot(ctx); err != nil || !slices.Equal(now.Reactions, []string{"👍", "🎉"}) {
		t.Errorf("the emojis are %q, %v", now.Reactions, err)
	}
	if _, err := s.ReactMessage(ctx, rows[1].ID, Reaction{Emoji: "👍", By: "Worker 2"}, true); err != nil {
		t.Fatal(err)
	}
	if now := written(t, s, room); len(now[0].Reactions) != 1 || len(now[1].Reactions) != 2 {
		t.Errorf("an agent's emoji is on %+v and %+v", now[0].Reactions, now[1].Reactions)
	}
	if _, err := s.DeleteMessage(ctx, rows[0].ID); err != nil {
		t.Fatal(err)
	}
	all("the deletion", func(m Message) bool { return m.Deleted })
	if got := waitingIDs(t, s); !slices.Equal(got, []string{rows[0].ID, rows[1].ID}) { // they were read with the chat's files
		t.Errorf("of the deletion, these have yet to hear: %v", got)
	}

	// All or nothing.
	before := len(written(t, s, room))
	if _, err := s.Send(ctx, SendInput{ChannelID: room.ID, ClientID: "gone", Text: "Hello", TargetMemberIDs: []string{workers[0], "worker:gone"}}); err == nil || len(written(t, s, room)) != before {
		t.Errorf("one to somebody who isn't there is sent: %v", err)
	}
}

// Only a file, sent to several, reaches the last of them too.
func TestEachOfSeveralAgentsGetsAMessageThatIsOnlyAFile(t *testing.T) {
	ctx := t.Context()
	s, p, room, workers := severalFixture(t)
	upload, err := s.SaveAttachment(ctx, room.ID, "logo.png", "image/png", "image", []byte("logo"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Send(ctx, SendInput{ChannelID: room.ID, ClientID: "logo", TargetMemberIDs: workers[:2], AttachmentIDs: []string{upload.ID}}); err != nil {
		t.Fatal(err)
	}
	rows := written(t, s, room)
	if log, err := s.ChatLog(ctx, p.ID, workers[1], "", 10); err != nil || len(log) != 1 {
		t.Errorf("the second agent reads %+v, %v", log, err)
	}
	reply, err := s.Send(ctx, SendInput{ChannelID: room.ID, ClientID: "why", Text: "Did you see it?", ReplyTo: rows[1].ID})
	if err != nil || !reply.ReplyTo.HasAttachment {
		t.Errorf("a reply to the second row quotes %+v, %v", reply.ReplyTo, err)
	}
}

// Tags go before the author of the message that is replied to. A worker's
// question is answered once, whoever else reads the answer.
func TestATaggedReplyGoesToTheTaggedOnly(t *testing.T) {
	ctx := t.Context()
	s, p, room, workers := severalFixture(t)
	asked, _, err := s.Post(ctx, ChatPost{ProjectID: p.ID, From: workers[2], Text: "Which colour?", Ask: []string{"Blue", "Green"}})
	if err != nil {
		t.Fatal(err)
	}
	sent, err := s.Send(ctx, SendInput{ChannelID: room.ID, ClientID: "blue", Text: "Blue", ReplyTo: asked.ID, Ping: true, TargetMemberIDs: workers[:2]})
	if err != nil {
		t.Fatal(err)
	}
	rows := written(t, s, room)
	if len(rows) != 2 || rows[0].TargetMemberID != workers[0] || rows[1].TargetMemberID != workers[1] {
		t.Fatalf("it goes to %+v", rows)
	}
	if asked, err = s.Message(ctx, asked.ID); err != nil || asked.Card.Answered != "Blue" || asked.Card.AnswerMessageID != sent.ID {
		t.Errorf("the question is answered with %+v, %v", asked.Card, err)
	}
}

// The Lead answers once in place of several agents, whenever it turns out that
// they can't. Those that can get their own row whatever the Lead has read.
func TestTheLeadHasAMessageToSeveralOnce(t *testing.T) {
	ctx := t.Context()
	s, _, room, workers := severalFixture(t)
	if _, err := s.Send(ctx, SendInput{ChannelID: room.ID, ClientID: "red", Text: "Stop using red.", TargetMemberIDs: workers}); err != nil {
		t.Fatal(err)
	}
	rows := written(t, s, room)
	instead := func(row Message, why string, had bool) {
		t.Helper()
		row, err := s.Message(ctx, row.ID)
		if err != nil {
			t.Fatal(err)
		}
		if err := s.write(ctx, func(tx *sql.Tx) error { return answeredInstead(ctx, tx, row.ID, why) }); err != nil {
			t.Error(err)
		}
		if row, err = s.Message(ctx, row.ID); err != nil || row.Instead != why || row.Waiting == had {
			t.Errorf("the row says %q and waits: %t, %v", row.Instead, row.Waiting, err)
		}
	}
	instead(rows[0], "is paused", false)
	instead(rows[1], "is paused", false)
	// The project goes on before the Lead has read it, and the first worker starts.
	if err := s.TakenByWorker(ctx, rows[0].ID); err != nil {
		t.Fatal(err)
	}
	if row, err := s.Message(ctx, rows[0].ID); err != nil || row.Instead != "" || !row.Waiting {
		t.Errorf("the row says %q and waits for its answer: %t, %v", row.Instead, row.Waiting, err)
	}
	if got := waitingIDs(t, s); !slices.Equal(got, []string{rows[1].ID, rows[2].ID}) {
		t.Errorf("the first worker has it, and these wait: %v", got)
	}
	instead(rows[1], "has finished", false)
	if err := s.MarkProjectInput(ctx, rows[1].ID); err != nil { // the Lead has read it
		t.Fatal(err)
	}
	if got := waitingIDs(t, s); !slices.Equal(got, []string{rows[2].ID}) {
		t.Errorf("the Lead has the second, and these wait: %v", got)
	}
	instead(rows[2], "has finished", true)
	if got := waitingIDs(t, s); len(got) != 0 {
		t.Errorf("these still wait: %v", got)
	}

	// With the Lead tagged too, and both of the others waiting for it already.
	if _, err := s.Send(ctx, SendInput{ChannelID: room.ID, ClientID: "blue", Text: "Use blue.", TargetMemberIDs: append([]string{"lead:" + room.ProjectID}, workers...)}); err != nil {
		t.Fatal(err)
	}
	rows = written(t, s, room)[3:]
	instead(rows[1], "has finished", false)
	instead(rows[2], "has finished", false)
	if err := s.MarkProjectInput(ctx, rows[0].ID); err != nil {
		t.Fatal(err)
	}
	if got := waitingIDs(t, s); !slices.Equal(got, []string{rows[3].ID}) {
		t.Errorf("the Lead has read it, and these wait: %v", got)
	}

	// One of two can go on before the Lead has read it. The other waits for itself.
	if _, err := s.Send(ctx, SendInput{ChannelID: room.ID, ClientID: "green", Text: "Use green.", TargetMemberIDs: workers[:2]}); err != nil {
		t.Fatal(err)
	}
	green := written(t, s, room)[7:]
	instead(green[0], "is paused", false)
	instead(green[1], "has finished", false)
	if err := s.TakenByWorker(ctx, green[0].ID); err != nil {
		t.Fatal(err)
	}
	if got := waitingIDs(t, s); !slices.Equal(got, []string{rows[3].ID, green[1].ID}) {
		t.Errorf("the first has its own, and these wait: %v", got)
	}
	if row, err := s.Message(ctx, green[1].ID); err != nil || row.With != "" || row.Instead != "" {
		t.Errorf("the Lead answers the second with %s: %q, %v", row.With, row.Instead, err)
	}
	instead(green[1], "has finished", false)

	// So it does when the project goes on. A look from before the message was
	// handled changes nothing.
	if _, err := s.Send(ctx, SendInput{ChannelID: room.ID, ClientID: "grey", Text: "Use grey.", TargetMemberIDs: workers[:2]}); err != nil {
		t.Fatal(err)
	}
	grey := written(t, s, room)[9:]
	instead(grey[0], "is paused", false)
	instead(grey[1], "is paused", false)
	instead(grey[0], "", false)
	before, err := s.Message(ctx, grey[1].ID)
	if err != nil || before.Instead != "" {
		t.Errorf("the other row says %q, %v", before.Instead, err)
	}
	if err := s.MarkProjectInput(ctx, grey[1].ID); err != nil {
		t.Fatal(err)
	}
	if err := s.write(ctx, func(tx *sql.Tx) error { return answeredInstead(ctx, tx, before.ID, "has finished") }); err != nil {
		t.Error(err)
	}
	if after, err := s.Message(ctx, grey[1].ID); err != nil || after.Instead != "" {
		t.Errorf("a handled row says %q, %v", after.Instead, err)
	}

	// The Lead reads what it has already answered of the message, on any row.
	if _, _, err := s.Post(ctx, ChatPost{ProjectID: room.ProjectID, From: "lead:" + room.ProjectID, Text: "Blue it is.", On: rows[0].Seq}); err != nil {
		t.Fatal(err)
	}
	if said, err := s.AnswerTo(ctx, rows[3].ID, "lead:"+room.ProjectID); err != nil || said != "Blue it is." {
		t.Errorf("the Lead has answered %q, %v", said, err)
	}
}

// A message that a worker has waits for its answer: until it writes to the operator,
// or puts an emoji on it. Once the worker's run ends, someone else gets it, and the
// Lead when the worker was told of it twice.
func TestAWorkersAnswerIsOwed(t *testing.T) {
	ctx := t.Context()
	s, p, room, workers := severalFixture(t)
	worker := workers[0]
	part := strings.TrimPrefix(worker, "worker:")
	give := func(name string) string {
		t.Helper()
		message, err := s.Send(ctx, SendInput{ChannelID: room.ID, ClientID: name, Text: name, TargetMemberIDs: []string{worker}})
		if err == nil {
			err = s.TakenByWorker(ctx, message.ID)
		}
		if err != nil {
			t.Fatal(err)
		}
		return message.ID
	}
	stands := func(id string, waits, queued bool, told int) {
		t.Helper()
		message, err := s.Message(ctx, id)
		if err != nil || message.Waiting != waits || slices.Contains(waitingIDs(t, s), id) != queued || message.Told != told {
			t.Errorf("%q waits: %t, in the queue %t, told %d times, %v", message.Text, message.Waiting, message.handled, message.Told, err)
		}
	}
	post := func(to, text string, on int64) {
		t.Helper()
		if _, _, err := s.Post(ctx, ChatPost{ProjectID: p.ID, From: worker, To: to, Text: text, On: on}); err != nil {
			t.Fatal(err)
		}
	}
	first, second := give("first"), give("second")
	stands(first, true, false, 1)
	post("lead:"+p.ID, "What does blue mean?", 0)
	stands(first, true, false, 1)
	if row, err := s.Message(ctx, second); err != nil {
		t.Fatal(err)
	} else {
		post("", "👍", row.Seq)
	}
	stands(first, true, false, 1)
	stands(second, false, false, 0)
	for _, want := range []int{1, 0} {
		if numbers, err := s.Remind(ctx, worker); err != nil || len(numbers) != want {
			t.Errorf("it is told of %q instead of %d, %v", numbers, want, err)
		}
	}
	stands(first, true, false, 2)
	post("", "My part is done.", 0) // which answers nothing
	stands(first, true, false, 2)
	number := func(id string) int64 {
		t.Helper()
		row, err := s.Message(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		return row.Seq
	}
	next, last := give("next"), give("last")
	post("", "Blue it is, and done.", number(next)) // both
	stands(first, false, false, 0)
	stands(next, false, false, 0)
	stands(last, true, false, 1)
	post("", "Yes.", number(last))
	stands(last, false, false, 0)

	// Its run ends.
	third := give("third")
	if _, err := s.Remind(ctx, worker); err != nil {
		t.Fatal(err)
	}
	fourth := give("fourth")
	if _, err := s.SetPartWorker(ctx, p.ID, part, false, "", "", "", ""); err != nil {
		t.Fatal(err)
	}
	stands(second, false, false, 0)
	stands(third, true, true, 2)
	stands(fourth, true, true, 1)
	inputs, err := s.InputsFor(ctx, func(m Message) string {
		if m.Told > 1 {
			return "hasn't answered"
		}
		return ""
	})
	inputs = slices.DeleteFunc(inputs, func(m Message) bool { return m.Author.Kind != "operator" })
	if err != nil || len(inputs) != 2 || inputs[0].Instead != "hasn't answered" || inputs[1].Instead != "" {
		t.Errorf("%+v, %v", inputs, err)
	}
	if err := s.MarkProjectInput(ctx, third); err != nil { // the Lead has answered
		t.Fatal(err)
	}
	if _, err := s.SetPartWorker(ctx, p.ID, part, false, "", "", "", ""); err != nil {
		t.Fatal(err)
	}
	stands(third, false, false, 2)

	// The next run ends early too: the worker isn't given the message a third time.
	if err := s.TakenByWorker(ctx, fourth); err != nil {
		t.Fatal(err)
	}
	if numbers, err := s.Remind(ctx, worker); err != nil || len(numbers) != 0 {
		t.Errorf("it is told of %q again, %v", numbers, err)
	}
	stands(fourth, true, false, 2)

	// The app ends when the chat no longer shows the worker as running.
	fifth := give("fifth")
	if err := s.ResetPresence(ctx); err != nil {
		t.Fatal(err)
	}
	stands(fifth, true, true, 1)

	// The page shows the copies as one message, so an emoji on any of them counts.
	if _, err := s.Send(ctx, SendInput{ChannelID: room.ID, ClientID: "both", Text: "Both of you.", TargetMemberIDs: []string{workers[1], worker}}); err != nil {
		t.Fatal(err)
	}
	both := written(t, s, room)
	both = both[len(both)-2:]
	if err := s.TakenByWorker(ctx, both[1].ID); err != nil {
		t.Fatal(err)
	}
	post("", "👍", both[0].Seq)
	stands(both[0].ID, true, true, 0)
	stands(both[1].ID, false, false, 0)
	if _, _, err := s.Post(ctx, ChatPost{ProjectID: p.ID, From: workers[1], Text: "👍", On: both[1].Seq}); err != nil {
		t.Fatal(err)
	}

	// A press on the worker's question says all there is to say.
	asked, _, err := s.Post(ctx, ChatPost{ProjectID: p.ID, From: worker, Text: "Which colour?", Ask: []string{"Blue", "Green"}})
	if err != nil {
		t.Fatal(err)
	}
	press, err := s.QueueAnswer(ctx, asked.ID, "press", "", asked.Card.Options[0].ID)
	if err == nil {
		err = s.TakenByWorker(ctx, press.ID)
	}
	if err != nil {
		t.Fatal(err)
	}
	stands(press.ID, false, false, 0)
}
