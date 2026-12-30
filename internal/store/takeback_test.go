package store

import (
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
)

// An agent that has a message hears of a deletion or an edit by it waiting once more.
// Nobody hears of what no agent had read, or of a deletion that nothing can come of.
func TestAChangedMessageWaitsForWhoHasIt(t *testing.T) {
	ctx := t.Context()
	s, _, room, workers := severalFixture(t)
	send := func(input SendInput) []Message {
		t.Helper()
		input.ClientID = fmt.Sprint(len(written(t, s, room)), input.ChannelID)
		if input.ChannelID == "" {
			input.ChannelID = room.ID
		}
		first, err := s.Send(ctx, input)
		if err != nil {
			t.Fatal(err)
		}
		rows, err := sentRows(ctx, s.db, first)
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	check := func(what string, err error, want ...string) {
		t.Helper()
		got := waitingIDs(t, s)
		if err != nil || !slices.Equal(got, append([]string{}, want...)) {
			t.Errorf("%s: %v wait instead of %v, %v", what, got, want, err)
		}
		if err := s.MarkProjectInput(ctx, got...); err != nil {
			t.Fatal(err)
		}
	}
	now := func(message Message) Message {
		t.Helper()
		message, err := s.Message(ctx, message.ID)
		if err != nil {
			t.Fatal(err)
		}
		return message
	}

	// Of the rows of one message, only one was read.
	rows := send(SendInput{Text: "Stop using red.", TargetMemberIDs: workers[:2]})
	if err := s.TakenByWorker(ctx, rows[0].HeardAs()); err != nil {
		t.Fatal(err)
	}
	_, err := s.DeleteMessage(ctx, rows[1].ID)
	check("one of two agents had it", err, rows[0].ID)
	gone := now(rows[0])
	if raw, err := json.Marshal(gone); err != nil || strings.Contains(string(raw), "red") || gone.Was != "Stop using red." || gone.Waiting {
		t.Errorf("the page gets %s, %v, and the agent %q", raw, err, gone.Was)
	}
	if !gone.Edited.ConsumedBefore || now(rows[1]).Edited.ConsumedBefore {
		t.Error("the note about who had read it is wrong")
	}

	// The Lead has it, but its turn goes on.
	wish := send(SendInput{Text: "Make it blue."})[0]
	if now, err := s.Heard(ctx, wish.HeardAs()); err != nil || !now {
		t.Fatal(now, err)
	}
	if _, err = s.EditMessage(ctx, wish.ID, "Make it green."); err != nil {
		t.Fatal(err)
	}
	if now, err := s.Heard(ctx, wish.HeardAs()); err != nil || now {
		t.Errorf("what was heard counts as the new text: %v", err)
	}
	err = s.MarkProjectInput(ctx, wish.HeardAs())
	if wish = now(wish); !wish.Waiting || !wish.Edited.ConsumedBefore {
		t.Errorf("the new text counts as read: %+v", wish)
	}
	check("an edit during the turn", err, wish.ID)
	if _, err = s.EditMessage(ctx, wish.ID, "Make it yellow."); err != nil {
		t.Fatal(err)
	}
	_, err = s.DeleteMessage(ctx, wish.ID)
	check("an edit and a deletion after it", err, wish.ID)
	_, err = s.DeleteMessage(ctx, wish.ID)
	check("deleted once more", err)

	// A worker that answered owes an answer to the new text.
	sign := send(SendInput{Text: "Paint the sign.", TargetMemberIDs: workers[:1]})[0]
	for range 2 {
		if err := s.TakenByWorker(ctx, sign.HeardAs()); err != nil {
			t.Fatal(err)
		}
	}
	_, err = s.EditMessage(ctx, sign.ID, "Paint the sign red.")
	if sign = now(sign); !sign.For(workers[0]) || !sign.Waiting {
		t.Errorf("its worker doesn't get the edit: %+v", sign)
	}
	check("an edit for a worker", err, sign.ID)

	// Commands that are answered beside the work, and requests in the Shop.
	status := send(SendInput{Text: "All of it.", Skill: "status"})[0]
	if err := s.MarkProjectInput(ctx, status.ID); err != nil {
		t.Fatal(err)
	}
	_, err = s.EditMessage(ctx, status.ID, "Only the door.")
	check("an edited command", err, status.ID)
	_, err = s.DeleteMessage(ctx, status.ID)
	check("a deleted command", err)
	order := send(SendInput{Text: "A shop for lamps.", ChannelID: ShopID})[0]
	if err := s.MarkProjectInput(ctx, order.ID); err != nil {
		t.Fatal(err)
	}
	_, err = s.EditMessage(ctx, order.ID, "A shop for chairs.")
	check("an edit in the Shop", err)
	_, err = s.DeleteMessage(ctx, order.ID)
	check("a deletion in the Shop", err)
	order = send(SendInput{Text: "A shop for tables.", ChannelID: ShopID})[0]
	if _, err := s.Heard(ctx, order.HeardAs()); err != nil {
		t.Fatal(err)
	}
	_, err = s.DeleteMessage(ctx, order.ID)
	if gone := now(order); !gone.Edited.ConsumedBefore {
		t.Error("the page says that nobody had read the request")
	}
	check("a deletion while the Shop reads", errors.Join(err, s.MarkProjectInput(ctx, order.HeardAs())))

	// What was delivered since stays, and so does what a worker has finished.
	read := func(text string, to ...string) Message {
		t.Helper()
		message := send(SendInput{Text: text, TargetMemberIDs: to})[0]
		if err := s.MarkProjectInput(ctx, message.ID); err != nil {
			t.Fatal(err)
		}
		return message
	}
	old, roof := read("Make it round."), read("Paint the roof.", workers[1])
	if err := s.write(ctx, func(tx *sql.Tx) error {
		_, err := insertMessage(ctx, tx, Message{ChannelID: room.ID, Author: appAuthor, Kind: "delivery", Text: "Done."})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	_, err = s.DeleteMessage(ctx, old.ID)
	check("a deletion after the delivery", err)
	if err := s.UpdateMember(ctx, Member{ID: workers[1], ProjectID: room.ProjectID, Kind: "worker", State: "offline"}); err != nil {
		t.Fatal(err)
	}
	_, err = s.DeleteMessage(ctx, roof.ID)
	check("a deletion after its worker has finished", err)
	if _, err := s.EditMessage(ctx, old.ID, "Make it round and red."); err == nil {
		t.Error("a deleted message can be edited")
	}
	more := read("Make it oval.")
	if _, err := s.EditMessage(ctx, more.ID, "Make it oval and red."); err != nil {
		t.Fatal(err)
	}
	more = now(more)
	if err := s.MarkProjectInput(ctx, more.ID); err != nil {
		t.Fatal(err)
	}
	_, err = s.DeleteMessage(ctx, more.ID)
	check("a deletion of what was edited after the delivery", err, more.ID)
	last := read("Is it done?")
	for _, at := range []ProjectProgress{{Status: "done", StatusText: "Ready"}, {Status: "done", StatusText: "Delivered", Milestone: &MilestoneSummary{Index: 1, Total: 1}}} {
		if err := s.SetProjectProgress(ctx, room.ProjectID, at); err != nil {
			t.Fatal(err)
		}
		_, err = s.DeleteMessage(ctx, last.ID)
		if at.StatusText == "Ready" {
			check("a deletion while the start card waits", err, last.ID)
			last = read("Is all of it done?")
		} else {
			check("a deletion once all is delivered", err)
		}
	}
}

// Who has a message stays right when it goes to somebody else, when the app starts again
// and when an agent reads it in the chat before the one it is for.
func TestADeletedMessageIsForWhoeverHasIt(t *testing.T) {
	ctx := t.Context()
	s, p, room, workers := severalFixture(t)
	why := map[string]string{}
	queue := func(what string, want ...Message) {
		t.Helper()
		pending, err := s.InputsFor(ctx, func(m Message) string { return why[m.TargetMemberID] })
		if err != nil {
			t.Fatal(err)
		}
		var got, ids []string
		for _, message := range pending {
			got = append(got, message.ID)
		}
		for _, message := range want {
			ids = append(ids, message.ID)
		}
		if !slices.Equal(got, ids) {
			t.Errorf("%s: %v wait instead of %v", what, got, ids)
		}
	}
	send := func(text string, to ...string) []Message {
		t.Helper()
		first, err := s.Send(ctx, SendInput{ClientID: text, ChannelID: room.ID, Text: text, TargetMemberIDs: to})
		if err != nil {
			t.Fatal(err)
		}
		rows, err := sentRows(ctx, s.db, first)
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	do := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	remove := func(message Message) {
		t.Helper()
		_, err := s.DeleteMessage(ctx, message.ID)
		do(err)
	}

	// The worker had it, and the Lead was to answer the new text for it.
	both := send("Make it blue.", "lead:"+p.ID, workers[0])
	do(s.TakenByWorker(ctx, both[1].HeardAs()))
	_, err := s.EditMessage(ctx, both[0].ID, "Make it green.")
	do(err)
	why[workers[0]] = "is paused"
	queue("the Lead answers for the worker", both[0])
	remove(both[0])
	queue("only the worker had read it", both[1])
	if row, err := s.Message(ctx, both[1].ID); err != nil || row.With != "" {
		t.Errorf("the deletion is with a row that nobody reads: %+v, %v", row, err)
	}

	// Its worker finishes before it hears of the deletion.
	why[workers[0]] = "has finished"
	queue("the Lead hears of it instead", both[1])
	if row, err := s.Message(ctx, both[1].ID); err != nil || row.Instead != "has finished" {
		t.Errorf("the chat says %q, %v", row.Instead, err)
	}
	do(s.MarkProjectInput(ctx, both[1].ID))

	// The app starts again before a worker has answered.
	sign := send("Paint the sign.", workers[1])[0]
	do(s.TakenByWorker(ctx, sign.HeardAs()))
	do(s.UpdateMember(ctx, Member{ID: workers[1], ProjectID: p.ID, Kind: "worker", State: "running"}))
	do(s.ResetPresence(ctx))
	remove(sign)
	queue("a worker had it before the app ended", sign)
	do(s.MarkProjectInput(ctx, sign.ID))

	// The worker reads the chat too, and the Lead was to answer for it but hasn't read it.
	why[workers[1]] = ""
	both = send("Make it round.", "lead:"+p.ID, workers[1])
	if _, err := s.ChatLog(ctx, p.ID, workers[1], "", 40); err != nil {
		t.Fatal(err)
	}
	why[workers[1]] = "is paused"
	queue("the Lead is to answer for both", both[0])
	remove(both[0])
	queue("only the worker had read the chat", both[1])
	do(s.MarkProjectInput(ctx, both[1].ID))

	// Another agent reads it in the chat before its worker does.
	roof := send("Paint the roof.", workers[2])[0]
	if log, err := s.ChatLog(ctx, p.ID, "", "", 40); err != nil || !slices.ContainsFunc(log, func(m Message) bool { return m.ID == roof.ID }) {
		t.Fatalf("the chat has no such message: %v", err)
	}
	remove(roof)
	queue("somebody has read it", roof)
	if row, err := s.Message(ctx, roof.ID); err != nil || !row.Edited.ConsumedBefore {
		t.Errorf("the page says that nobody had read it: %v", err)
	}
}

// An edited answer to an agent's question is the answer. Without its answer the question
// is open again.
func TestAnAnswerGoesWithItsMessage(t *testing.T) {
	ctx := t.Context()
	s, p, room, workers := severalFixture(t)
	asked, _, err := s.Post(ctx, ChatPost{ProjectID: p.ID, From: workers[0], Text: "Which colour?", Ask: []string{"Blue", "Green"}})
	if err != nil {
		t.Fatal(err)
	}
	card := func() (string, bool) {
		t.Helper()
		asked, err := s.Message(ctx, asked.ID)
		if err != nil {
			t.Fatal(err)
		}
		open, err := s.OpenQuestions(ctx, room.ID)
		if err != nil {
			t.Fatal(err)
		}
		if item, err := inboxItem(ctx, s.db, asked.ID); err != nil || item.Answer != asked.Card.Answered || item.Resolved == (len(open) == 1) {
			t.Errorf("the Inbox has %+v, %v", item, err)
		}
		return asked.Card.Answered, len(open) == 1
	}
	// The Lead has seen that this answers the question, although it isn't a reply to it.
	answer, err := s.Send(ctx, SendInput{ClientID: "1", ChannelID: room.ID, Text: "Red"})
	if err == nil {
		err = s.AnswerQuestion(ctx, asked.ID, []Message{answer})
	}
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.EditMessage(ctx, answer.ID, "Dark red"); err != nil {
		t.Fatal(err)
	}
	if said, open := card(); said != "Dark red" || open {
		t.Errorf("the question's answer is %q, and it is open: %t", said, open)
	}
	// Also when the project rests, and nobody has to hear of it.
	if err := errors.Join(s.MarkProjectInput(ctx, answer.ID), s.SetProjectProgress(ctx, p.ID, ProjectProgress{Status: "done", StatusText: "Delivered", Milestone: &MilestoneSummary{Index: 1, Total: 1}})); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeleteMessage(ctx, answer.ID); err != nil {
		t.Fatal(err)
	}
	if left := waitingIDs(t, s); len(left) != 0 {
		t.Errorf("these wait: %v", left)
	}
	if said, open := card(); said != "" || !open {
		t.Errorf("without its answer, the card says %q, and it is open: %t", said, open)
	}
	if answer, err = s.Send(ctx, SendInput{ClientID: "2", ChannelID: room.ID, Text: "Black", ReplyTo: asked.ID}); err != nil {
		t.Fatal(err)
	}
	if said, open := card(); said != "Black" || open {
		t.Errorf("the next answer is %q, and the question is open: %t", said, open)
	}
	if err := errors.Join(s.TakenByWorker(ctx, answer.HeardAs()), s.UpdateMember(ctx, Member{ID: workers[0], ProjectID: p.ID, Kind: "worker", State: "offline"})); err != nil {
		t.Fatal(err)
	}
	if _, err := s.DeleteMessage(ctx, answer.ID); err != nil {
		t.Fatal(err)
	}
	if said, open := card(); said != "Black" || open {
		t.Errorf("a finished worker's question says %q, and it is open: %t", said, open)
	}
}
