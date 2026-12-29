// Package debug writes down what the app does, for whoever looks for a fault
// in it. It does so while the operator has the debug logs on, or for a whole
// run that was started with --debug.
package debug

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/TKrisee/slop-machine/internal/secret"
)

const (
	kept    = 3 * 24 * time.Hour
	longest = 256 << 10 // a longer line is mostly a picture
	stamp   = "20060102-150405.000"
	nothing = slog.Level(100) // no line is this important
)

// Codex answers the app with the operator's whole configuration, API keys
// included, and is told the token for the app's own tools. Keys and tokens are
// hidden everywhere, whoever wrote them, and so is the e-mail address of the
// operator's account.
var (
	settings = []byte(`"origins":{`)
	token    = regexp.MustCompile(`("(?:Authorization|email)": ?")[^"]*|((?:\\[nrt]|\b)(?i:bearer |authorization: basic ))[\w.~+/=-]{8,}`)
)

func hide(text []byte) []byte {
	return secret.Keys(token.ReplaceAll(text, []byte("${1}${2}[hidden]")))
}

var (
	folder, version string
	flagged         bool // started with --debug
	turning         sync.Mutex
	level           slog.LevelVar
	count           atomic.Int64
	// app is the log of the app itself while the logs are on. Each time they
	// go on, new files begin.
	app atomic.Pointer[os.File]
)

// Open gets the logs ready in the data folder's debug folder, and starts them
// when the app was started with --debug. What is older than three days goes.
func Open(data, appVersion string, flag bool) error {
	folder, version, flagged = filepath.Join(data, "debug"), appVersion, flag
	level.Set(nothing)
	slog.SetDefault(slog.New(slog.NewMultiHandler(slog.NewTextHandler(os.Stderr, nil),
		slog.NewTextHandler(appLog{}, &slog.HandlerOptions{Level: &level}))))
	tidy(folder)
	return Turn(false)
}

// Turn switches the logs on or off. A run started with --debug keeps them on.
func Turn(on bool) error {
	turning.Lock()
	defer turning.Unlock()
	on = on || flagged
	log := app.Load()
	switch {
	case on == (log != nil):
		return nil
	case !on:
		level.Set(nothing)
		app.Store(nil)
		return finish(log)
	}
	if err := os.MkdirAll(folder, 0o700); err != nil {
		return err
	}
	log, err := create("app.log")
	if err != nil {
		return err
	}
	app.Store(log)
	level.Set(slog.LevelDebug)
	slog.Debug("the debug logs are on", "version", version, "system", runtime.GOOS+"/"+runtime.GOARCH)
	return nil
}

// On says whether the logs are being written.
func On() bool { return app.Load() != nil }

// Flagged says whether this run was started with --debug.
func Flagged() bool { return flagged }

// Folder is where the logs are. It is there once they have been on.
func Folder() string { return folder }

type appLog struct{}

func (appLog) Write(p []byte) (int, error) {
	if log := app.Load(); log != nil {
		if _, err := log.Write(hide(p)); err != nil {
			return 0, err
		}
	}
	return len(p), nil
}

// inUse has the paths of the logs that are open. They stay however old they
// are: a computer can be asleep for days and then go on.
var inUse sync.Map

func create(name string) (*os.File, error) {
	path := filepath.Join(folder, time.Now().Format(stamp)+"-"+name)
	inUse.Store(path, true)
	return os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
}

func finish(log *os.File) error {
	inUse.Delete(log.Name())
	return log.Close()
}

func tidy(folder string) {
	files, _ := os.ReadDir(folder)
	for _, file := range files {
		path := filepath.Join(folder, file.Name())
		if file.IsDir() { // another computer's: it goes once it is empty
			tidy(path)
		}
		_, open := inUse.Load(path)
		if info, err := file.Info(); err == nil && !open && time.Since(info.ModTime()) > kept {
			_ = os.Remove(path)
		}
	}
}

// created is what create calls a log.
var created = regexp.MustCompile(`^\d{8}-\d{6}\.\d{3}-[a-z0-9-]+\.(log|jsonl)$`)

// Logs lists the logs that this computer wrote.
func Logs() (logs []os.FileInfo) {
	tidy(folder)
	files, _ := os.ReadDir(folder)
	for _, file := range files {
		if created.MatchString(file.Name()) {
			// What Windows lists of a file that is being written is old.
			if info, err := os.Stat(filepath.Join(folder, file.Name())); err == nil {
				logs = append(logs, info)
			}
		}
	}
	return logs
}

var collecting sync.Mutex

// Collect adds what another computer wrote in one of its logs, from at on, to
// the copy in that computer's folder here, unless the copy ends elsewhere. It
// returns where the copy ends now.
func Collect(computer, name string, at int64, more []byte) (int64, error) {
	if !created.MatchString(name) {
		return 0, errors.New("that isn't the name of a log")
	}
	collecting.Lock()
	defer collecting.Unlock()
	path := filepath.Join(folder, computer, name)
	if _, err := os.Stat(path); err != nil {
		tidy(folder)
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return 0, err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
	if err != nil {
		return 0, err
	}
	defer file.Close()
	end, err := file.Seek(0, io.SeekEnd)
	if err != nil || end != at {
		return end, err
	}
	added, err := file.Write(more)
	return end + int64(added), err
}

// Took logs a step once it is over, with its error:
//
//	defer debug.Took("git", "args", args)(&err)
func Took(step string, about ...any) func(*error) {
	started := time.Now()
	return func(err *error) {
		about = append(about, "took", time.Since(started).Round(time.Millisecond))
		if *err != nil {
			about = append(about, "error", *err)
		}
		slog.Debug(step, about...)
	}
}

// Requests logs what the page and the agents' tools ask the server for.
func Requests(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		started, answer := time.Now(), &answer{ResponseWriter: w, status: http.StatusOK}
		next.ServeHTTP(answer, r)
		if r.URL.Path == "/api/debug" {
			return // the page's report is in the log itself
		}
		slog.Debug("request", "method", r.Method, "path", r.URL.Path, "status", answer.status, "took", time.Since(started).Round(time.Millisecond))
	})
}

type answer struct {
	http.ResponseWriter
	status int
}

func (a *answer) WriteHeader(status int) {
	a.status = status
	a.ResponseWriter.WriteHeader(status)
}

func (a *answer) Unwrap() http.ResponseWriter { return a.ResponseWriter }

// Transcript is everything an agent's process and the app say to each other
// while the logs are on, one JSON object per line: `to` the process or `from`
// it, and `error` for what the process writes to its error output.
type Transcript struct {
	name      string
	about     []byte
	mu        sync.Mutex
	log       *os.File // the app's log when file was opened: another one means the logs went off and on since
	file      *os.File
	out, errs side
}

// NewTranscript is the transcript of one process, with what it is about.
func NewTranscript(name string, about any) *Transcript {
	tidy(folder)
	t := &Transcript{name: fmt.Sprintf("%s-%d.jsonl", name, count.Add(1))}
	t.out, t.errs = side{t: t, name: "from"}, side{t: t, name: "error"}
	t.about, _ = json.Marshal(about)
	t.mu.Lock()
	defer t.mu.Unlock()
	t.open()
	return t
}

// open has the file match the switch, also for a process that was at work when
// the logs went on.
func (t *Transcript) open() {
	log := app.Load()
	if log == t.log {
		return
	}
	if t.log = log; t.file != nil {
		_ = finish(t.file)
		t.file = nil
	}
	if log == nil {
		return
	}
	var err error
	if t.file, err = create(t.name); err != nil {
		slog.Warn("No transcript of an agent", "error", err)
		return
	}
	slog.Debug("agent process", "transcript", t.file.Name())
	t.line("about", t.about)
}

// Sent notes a line the app sent.
func (t *Transcript) Sent(line []byte) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.line("to", line)
}

// Tee notes what is read from the process.
func (t *Transcript) Tee(r io.Reader) io.Reader { return io.TeeReader(r, &t.out) }

// Errors notes what the process writes to its error output.
func (t *Transcript) Errors() io.Writer { return &t.errs }

// side is one of the process's two outputs.
type side struct {
	t    *Transcript
	name string
	rest []byte // of a line that isn't complete yet
	torn bool   // the logs went on within a line, which is left out: what it is can't be told
}

func (s *side) Write(p []byte) (int, error) {
	s.t.mu.Lock()
	defer s.t.mu.Unlock()
	size, on := len(p), app.Load() != nil
	for len(p) != 0 {
		line, rest, complete := bytes.Cut(p, []byte{'\n'})
		switch {
		case !on || s.torn:
			s.rest, s.torn = nil, !complete
		case complete:
			s.t.line(s.name, append(s.rest, line...))
			s.rest = nil
		default:
			s.rest = append(s.rest, line...)
		}
		p = rest
	}
	if s == &s.t.errs && len(s.rest) > longest { // nobody else limits this one
		s.t.line(s.name, s.rest)
		s.rest = nil
	}
	return size, nil
}

func (t *Transcript) line(name string, line []byte) {
	if t.open(); t.file == nil {
		return
	}
	entry, size := map[string]any{"at": time.Now().Format("15:04:05.000")}, len(line)
	if size > longest && !bytes.Contains(line, settings) {
		line = line[:4<<10]
	}
	if shown := hide(line); bytes.Contains(line, settings) {
		entry[name] = "the operator's Codex settings, left out"
	} else if json.Valid(shown) {
		entry[name] = json.RawMessage(shown)
	} else {
		entry[name], entry["length"] = string(shown[:min(len(shown), 4<<10)]), size
	}
	data, _ := json.Marshal(entry)
	_, _ = t.file.Write(append(data, '\n'))
}

// Close notes how the process ended. Its last words count without the end of
// their line, but what is left of its answers could be half of its settings.
func (t *Transcript) Close(err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(t.errs.rest) != 0 {
		t.line(t.errs.name, t.errs.rest)
	}
	if t.file != nil {
		slog.Debug("agent process ended", "transcript", t.file.Name(), "error", err)
		_ = finish(t.file)
		t.file = nil
	}
}
