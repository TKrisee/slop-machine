package store

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The operator can write where a file is instead of sending it. It comes with
// the message like one they sent, and stays where it is.
func TestAWrittenPathBringsItsFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	st := openStore(t, filepath.Join(t.TempDir(), "app.sqlite"))
	project, channel := newProject(t, st, "Films")
	save := func(folder, name string) string {
		t.Helper()
		path := filepath.Join(folder, name)
		if err := os.WriteFile(path, []byte("what is in "+name), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	folder := t.TempDir()
	film, sound, dark := save(folder, "My film (v2).mov"), save(folder, "door.wav"), save(folder, "My film")
	notes, own := save(home, "notes.txt"), save(project.Folder, "index.php")
	many := []string{}
	for i := range MaxAttachments + 1 {
		many = append(many, save(folder, strings.Repeat("x", i+1)+".txt"))
	}
	for _, test := range []struct {
		name, text string
		want       []string
	}{
		{"with spaces", "Use the film at " + film + ", please.", []string{film}},
		{"the end of a sentence", "It's " + film + ".", []string{film}},
		{"a shorter name", "It's " + dark + " of mine", []string{dark}},
		{"in quotes, two of them, and one twice", "\"" + film + "\" (" + sound + ")\n" + film, []string{film, sound}},
		{"the home folder", "in ~/notes.txt", []string{notes}},
		{"no whole word", film + "ie", []string{dark}},
		{"no file, but one without the ending", dark + ".key", nil},
		{"no path", "see https://example.com" + filepath.ToSlash(sound) + " and/or /status", nil},
		{"a folder", "They are all in " + folder, nil},
		{"one of the project's", "Look at " + own, nil},
		{"as many as can be sent", strings.Join(many, "\n"), many[:MaxAttachments]},
	} {
		message, err := st.Send(t.Context(), SendInput{ClientID: test.name, ChannelID: channel.ID, Text: test.text, Typed: true})
		if err != nil {
			t.Fatal(err)
		}
		if read, err := st.Message(t.Context(), message.ID); err != nil || !slices.Equal(read.Attachments, message.Attachments) || read.Text != test.text {
			t.Errorf("%s: sent %+v, saved %+v, %v", test.name, message.Attachments, read.Attachments, err)
		}
		var got []string
		for _, file := range message.Attachments {
			got = append(got, file.Path)
			if file.Name != filepath.Base(file.Path) || file.Size != len("what is in "+file.Name) {
				t.Errorf("%s: %+v", test.name, file)
			}
		}
		if !slices.Equal(got, test.want) {
			t.Errorf("%s: %q, want %q", test.name, got, test.want)
		}
	}
}

// An agent's words can be in a message of the operator's too: a request that the
// Shop passes on, or a button that they press.
func TestOnlyWhatTheOperatorTypedBringsFiles(t *testing.T) {
	t.Parallel()
	ctx, st := t.Context(), openStore(t, filepath.Join(t.TempDir(), "app.sqlite"))
	_, channel := newProject(t, st, "Films")
	path := filepath.Join(t.TempDir(), "scene.psd")
	if err := os.WriteFile(path, []byte("one"), 0o600); err != nil {
		t.Fatal(err)
	}
	sent, err := st.Send(ctx, SendInput{ClientID: "one", ChannelID: channel.ID, Text: "Use " + path})
	if err != nil || len(sent.Attachments) != 0 {
		t.Fatalf("%+v, %v", sent.Attachments, err)
	}
	card, err := st.SaveQuestion(ctx, QuestionInput{ChannelID: channel.ID, ClientID: "card", Question: "Which one?", Options: []QuestionOption{{ID: "one", Label: "The one at " + path}}})
	if err != nil {
		t.Fatal(err)
	}
	if pressed, err := st.QueueAnswer(ctx, card.ID, "pressed", "", "one"); err != nil || len(pressed.Attachments) != 0 {
		t.Errorf("a button: %+v, %v", pressed.Attachments, err)
	}
}

func TestAWrittenFileStaysWhereItIs(t *testing.T) {
	t.Parallel()
	ctx, st := t.Context(), openStore(t, filepath.Join(t.TempDir(), "app.sqlite"))
	project, channel := newProject(t, st, "Films")
	path := filepath.Join(t.TempDir(), "scene.psd")
	if err := os.WriteFile(path, []byte("one"), 0o600); err != nil {
		t.Fatal(err)
	}
	message, err := st.Send(ctx, SendInput{ClientID: "one", ChannelID: ShopID, Text: "Use " + path, Typed: true})
	if err != nil {
		t.Fatal(err)
	}
	copied, err := st.CopyAttachment(ctx, channel.ID, message.Attachments[0])
	if err != nil {
		t.Fatal(err)
	}
	passed, err := st.Send(ctx, SendInput{ClientID: "two", ChannelID: channel.ID, Text: "Use " + path, AttachmentIDs: []string{copied.ID}, Typed: true})
	if err != nil || len(passed.Attachments) != 1 || passed.Attachments[0] != copied {
		t.Fatalf("the project got %+v, %v", passed.Attachments, err)
	}
	if page, err := st.ListAttachments(ctx, project.ID, false, 0, 10); err != nil || len(page.Attachments) != 1 || page.Attachments[0].Attachment != copied {
		t.Fatalf("the project's files are %+v, %v", page, err)
	}
	if err := st.GiveAttachment(ctx, project.ID, copied); err != nil || st.AttachmentPath(project.ID, copied) != path {
		t.Fatalf("an agent finds it at %s, %v", st.AttachmentPath(project.ID, copied), err)
	}
	if err := os.WriteFile(path, []byte("changed since"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, data, err := st.AttachmentContent(ctx, copied.ID); err != nil || !bytes.Equal(data, []byte("changed since")) {
		t.Fatalf("it reads %q, %v", data, err)
	}
	if paths, err := st.WrittenPaths(ctx, project.ID); err != nil || !slices.Equal(paths, []string{path}) {
		t.Fatalf("%q, %v", paths, err)
	}
	for _, sent := range []Message{message, passed} {
		if _, err := st.DeleteMessage(ctx, sent.ID); err != nil {
			t.Fatal(err)
		}
	}
	if paths, err := st.WrittenPaths(ctx, project.ID); err != nil || len(paths) != 0 {
		t.Fatalf("with its messages deleted: %q, %v", paths, err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	if message, err = st.Send(ctx, SendInput{ClientID: "three", ChannelID: channel.ID, Text: path, Typed: true}); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if file, _, err := st.OpenAttachment(ctx, message.Attachments[0].ID); !errors.Is(err, ErrNotFound) || file.Path != path {
		t.Fatalf("a file that was moved: %+v, %v", file, err)
	}
}
