package debug

import (
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func openIn(t *testing.T, flag bool) string {
	t.Helper()
	data := t.TempDir()
	if err := Open(data, "v0", flag); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if flagged = false; Turn(false) != nil { // Windows doesn't delete an open file
			t.Error("the log didn't close")
		}
	})
	return filepath.Join(data, "debug")
}

func logged(t *testing.T, pattern string) (lines []string) {
	t.Helper()
	files, _ := filepath.Glob(filepath.Join(folder, pattern))
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for line := range strings.Lines(string(data)) {
			var entry map[string]any
			if json.Unmarshal([]byte(line), &entry) == nil {
				delete(entry, "at")
				text, _ := json.Marshal(entry)
				line = string(text)
			}
			lines = append(lines, line[:min(len(line), 60)])
		}
	}
	return lines
}

func TestATranscriptHasBothSidesLineByLine(t *testing.T) {
	openIn(t, true)
	talk := NewTranscript("worker", map[string]string{"model": "sonnet"})
	talk.Sent([]byte(`{"headers":{"Authorization":"Bearer secret"}}`))
	talk.Sent([]byte(`{"out":"a\nghp_abcdefghijklmnop\nBearer abcdefgh1"}`))
	picture := `"` + strings.Repeat("x", longest) + `"`
	// The process writes in pieces that don't end where its lines do.
	read := talk.Tee(io.MultiReader(strings.NewReader(`{"ans`), strings.NewReader("wer\":1,\"email\":\"me@private.example\"}\nnot json\n"),
		strings.NewReader(`{"result":{"config":{"env":{"KEY":"secret"}},"origins":{}}}`+"\n"), strings.NewReader(picture+"\n")))
	if _, err := io.Copy(io.Discard, read); err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(&talk.out, `{"result":{"config":{"env":{"KEY":"half`)
	_, _ = io.WriteString(talk.Errors(), "authorization: Basic YWJjZGVmZ2g=") // its last words, without the end of a line
	talk.Close(nil)
	got := logged(t, "*-worker-*.jsonl")
	want := []string{`{"about":{"model":"sonnet"}}`, `{"to":{"headers":{"Authorization":"[hidden]"}}}`, `{"to":{"out":"a\n[hidden]\nBearer [hidden]"}}`, `{"from":{"answer":1,"email":"[hidden]"}}`, `{"from":"not json","length":8}`,
		`{"from":"the operator's Codex settings, left out"}`, `{"error":"authorization: Basic [hidden]","length":33}`}
	if len(got) != 8 || !slices.Equal(append(got[:6:6], got[7]), want) || !strings.HasPrefix(got[6], `{"from":"\"xxx`) {
		t.Fatalf("transcript:\n%s", strings.Join(got, "\n"))
	}
}

func TestTheLogsGoOnAndOffWhileAnAgentWorks(t *testing.T) {
	folder := openIn(t, false)
	talk := NewTranscript("worker", "it")
	say := func(text string) { _, _ = io.WriteString(&talk.out, text) }
	slog.Debug("before")
	say("{\"n\":1}\n{\"secret\":")
	if _, err := os.Stat(folder); err == nil {
		t.Fatal("the logs are off, and something was written")
	}
	if err := Turn(true); err != nil {
		t.Fatal(err)
	}
	say("2}\n{\"n\":3}\n")
	if got := logged(t, "*-worker-*.jsonl"); !slices.Equal(got, []string{`{"about":"it"}`, `{"from":{"n":3}}`}) {
		t.Fatalf("switched on within a line: %v", got)
	}
	if err := Turn(false); err != nil {
		t.Fatal(err)
	}
	slog.Debug("after")
	say("{\"n\":4}\n")
	talk.Close(errors.New("stopped"))
	if got := strings.Join(append(logged(t, "*-worker-*.jsonl"), logged(t, "*-app.log")...), "\n"); strings.Contains(got, `"n":4`) || strings.Contains(got, "before") || strings.Contains(got, "after") {
		t.Fatalf("written while the logs were off:\n%s", got)
	}
}

func TestTheFlagKeepsTheLogsOnAndOldOnesGo(t *testing.T) {
	folder := openIn(t, true)
	old := filepath.Join(folder, "old.jsonl")
	if err := errors.Join(Turn(false), os.WriteFile(old, nil, 0o600), os.Chtimes(old, time.Time{}, time.Now().Add(-kept-time.Hour))); err != nil {
		t.Fatal(err)
	}
	slog.Debug("still here", "command", "curl -H 'Authorization: Bearer abcdefgh12345' https://me:abcdefgh@host")
	NewTranscript("worker", nil).Close(nil)
	data, _ := os.ReadFile(app.Load().Name())
	if strings.Contains(string(data), "abcdefgh") {
		t.Fatalf("a token in a command is in the log:\n%s", data)
	}
	if _, err := os.Stat(old); err == nil || !strings.Contains(string(data), "still here") {
		t.Fatalf("an old log stayed (%v), or the switch beat the flag: %v", err, logged(t, "*-app.log"))
	}
}

func TestAnotherComputersLogsHaveTheirOwnFolder(t *testing.T) {
	folder := openIn(t, true)
	const name = "20261229-192452.170-worker-3.jsonl"
	collect := func(at int64, more string, want int64) {
		t.Helper()
		if end, err := Collect("Studio-0a1b2c", name, at, []byte(more)); err != nil || end != want {
			t.Fatalf("the copy ends at %d, not %d: %v", end, want, err)
		}
	}
	collect(0, "", 0)
	collect(0, "one\n", 4)
	collect(0, "one\ntwo\n", 4) // what is here doesn't come twice
	collect(4, "two\n", 8)
	copied := filepath.Join(folder, "Studio-0a1b2c", name)
	if data, err := os.ReadFile(copied); err != nil || string(data) != "one\ntwo\n" {
		t.Fatalf("the copy: %q, %v", data, err)
	}
	for _, name := range []string{"../" + name, name + "/../x", "x/" + name, `..\` + name, "notes.txt", ""} {
		if _, err := Collect("Studio-0a1b2c", name, 0, []byte("x")); err == nil {
			t.Errorf("%q was taken", name)
		}
	}
	if err := os.WriteFile(filepath.Join(folder, "notes.txt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	// The computer was asleep for days: the log goes on after that.
	if err := os.Chtimes(app.Load().Name(), time.Time{}, time.Now().Add(-kept-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if own := Logs(); len(own) != 1 || !strings.HasSuffix(own[0].Name(), "-app.log") {
		t.Fatalf("own logs: %v", own)
	}
	for _, old := range []string{copied, filepath.Dir(copied)} {
		if err := os.Chtimes(old, time.Time{}, time.Now().Add(-kept-time.Hour)); err != nil {
			t.Fatal(err)
		}
		Logs()
		if _, err := os.Stat(old); err == nil {
			t.Fatalf("%s stayed after three days", old)
		}
	}
}
