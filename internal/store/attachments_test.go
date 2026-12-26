package store

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestVideosAndSoundsAreKnownByTheirName(t *testing.T) {
	const binary = "\x00\x00\x00\x20ftypisom\x00\x00\x02\x00"
	for _, test := range []struct{ name, data, mime, kind string }{
		{"clip.mp4", binary, "video/mp4", "video"},
		{"Screen Recording.MOV", binary, "video/mp4", "video"},
		{"shot.wav", binary, "audio/wav", "audio"},
		{"notes.mp4", "not a video", "text/plain; charset=utf-8", "text"},
		{"clip.mp4.bin", binary, "application/octet-stream", "other"},
	} {
		if mime, kind := AttachmentType(test.name, []byte(test.data)); mime != test.mime || kind != test.kind {
			t.Errorf("%s is %s, %s; want %s, %s", test.name, mime, kind, test.mime, test.kind)
		}
	}
}

// A file is in the database until an agent gets it, and then only in its
// project's folder. Both ways the browser reads the same, and the database
// gives the room back at the next start.
func TestAFileOfTheChatIsStoredOnce(t *testing.T) {
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "app.sqlite")
	st, err := Open(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { st.Close() }()
	project, channel := newProject(t, st, "Films")
	film := bytes.Repeat([]byte("film"), 1<<20)
	size := func() int64 {
		t.Helper()
		if err := st.Close(); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if st, err = Open(path, nil); err != nil {
			t.Fatal(err)
		}
		return info.Size()
	}
	for name, data := range map[string][]byte{"walk.mp4": film, "empty.txt": {}} {
		saved, err := st.SaveAttachment(ctx, channel.ID, name, "video/mp4", "video", data)
		if err != nil {
			t.Fatal(err)
		}
		at := st.AttachmentPath(project.ID, saved)
		for _, moved := range []bool{false, true, true} {
			if moved {
				if err := st.MoveAttachment(ctx, project.ID, saved); err != nil {
					t.Fatal(err)
				}
			}
			if read, got, err := st.AttachmentContent(ctx, saved.ID); err != nil || read != saved || !bytes.Equal(got, data) {
				t.Fatalf("%s, moved %t: %+v with %d bytes, %v", name, moved, read, len(got), err)
			}
			if got, err := os.ReadFile(at); moved != (err == nil) || moved && !bytes.Equal(got, data) {
				t.Fatalf("%s, moved %t: %d bytes on disk, %v", name, moved, len(got), err)
			}
		}
	}
	size() // the start after this one gives the room back
	if got := size(); got > int64(len(film))/4 {
		t.Fatalf("the database still has %d bytes", got)
	}
}
