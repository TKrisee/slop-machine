package store

import (
	"errors"
	"strings"
	"testing"
)

// The customer renames a project and picks its icon. The letters follow the
// name until an icon is chosen, and a picture that was replaced is gone.
func TestAProjectGetsAnotherNameAndIcon(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := openStore(t, t.TempDir()+"/look.sqlite")
	project, channel := newProject(t, st, "Week Grid")
	_, other := newProject(t, st, "Other")
	look := func(name string, icon *string) Project {
		t.Helper()
		changed, err := st.SetProjectLook(ctx, project.ID, name, icon)
		if err != nil {
			t.Fatal(err)
		}
		return changed
	}
	picture := func(channel, kind string) *string {
		t.Helper()
		file, err := st.SaveAttachment(ctx, channel, "icon.png", "image/png", kind, []byte("picture"))
		if err != nil {
			t.Fatal(err)
		}
		return &file.URL
	}
	if got := look(" Tidy Plan ", nil); got.Name != "Tidy Plan" || got.Icon != "TP" {
		t.Fatalf("the letters didn't follow the name: %q %q", got.Name, got.Icon)
	}
	if got := look("/work/plan", nil); got.Icon != "/" {
		t.Fatalf("wanted the first letter of a name like a path: %q", got.Icon)
	}
	look("Tidy Plan", nil)
	rocket, letters := "🚀", ""
	if got := look("", &rocket); got.Name != "Tidy Plan" || got.Icon != rocket {
		t.Fatalf("wanted only another icon: %q %q", got.Name, got.Icon)
	}
	if got := look("Moon Base", nil); got.Icon != rocket {
		t.Fatalf("the chosen icon went with the old name: %q", got.Icon)
	}
	first, second := picture(channel.ID, "image"), picture(channel.ID, "image")
	look("", first)
	if got := look("", second); got.Icon != *second {
		t.Fatalf("wanted the picture: %q", got.Icon)
	}
	if _, _, err := st.AttachmentContent(ctx, strings.TrimPrefix(*first, "/api/attachments/")); !errors.Is(err, ErrNotFound) {
		t.Fatalf("the picture that was replaced stayed: %v", err)
	}
	if _, _, err := st.AttachmentContent(ctx, strings.TrimPrefix(*second, "/api/attachments/")); err != nil {
		t.Fatalf("the picture is gone: %v", err)
	}
	for _, wrong := range []string{*picture(other.ID, "image"), *picture(channel.ID, "text"), "/etc/passwd", "a whole sentence"} {
		if _, err := st.SetProjectLook(ctx, project.ID, "", &wrong); err == nil {
			t.Fatalf("%q became an icon", wrong)
		}
	}
	if _, err := st.SetProjectLook(ctx, project.ID, strings.Repeat("n", 81), nil); !errors.Is(err, ErrInvalid) {
		t.Fatalf("a name without end was taken: %v", err)
	}
	look("", &letters)
	snapshot, err := st.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range snapshot.Projects {
		if p.ID == project.ID && (p.Name != "Moon Base" || p.Icon != "MB") {
			t.Fatalf("wanted the letters of the new name: %q %q", p.Name, p.Icon)
		}
	}
	for _, c := range snapshot.Channels {
		if c.ID == channel.ID && c.Title != "Moon Base" {
			t.Fatalf("the chat kept the old name: %q", c.Title)
		}
	}
}
