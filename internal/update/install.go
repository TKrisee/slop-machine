package update

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/TKrisee/slop-machine/internal/platform"
)

// madeBy is what the signature of a Mac app has to say.
var madeBy = `identifier "io.github.tkrisee.slop-machine" and anchor apple generic and certificate leaf[subject.OU] = VNY5B4JTN7`

// Install is how far the update is that the operator asked for.
type Install struct {
	// Step is downloading, waiting, restarting or failed.
	Step string `json:"step"`
	// WaitsFor names the agents that are still at work.
	WaitsFor []string `json:"waitsFor,omitempty"`
	// Hurried says that they have been told to end soon.
	Hurried bool `json:"hurried,omitempty"`
	// Problem says in plain words why it failed.
	Problem string `json:"problem,omitempty"`
}

// Installer puts the newest release in the running app's place and has the app
// end. Whoever started the app then starts the new version, and calls PutBack
// if that one doesn't come up.
type Installer struct {
	*Checker
	Context context.Context // of the app
	Program string          // the running one
	Gate    *Gate
	// Working is the agents at work, without those that wait at the gate, and
	// since when the one that has been at the same thing for longest is at it.
	Working func() (names []string, since time.Time)
	Calm    time.Duration // how long nobody may work before the app ends, so that all they did is saved
	Grace   time.Duration // how long the update still waits once they are hurried
	Hasten  func()        // has the agents at work end soon
	Quit    func()        // ends the app
	// Main says whether this computer helps another one, and that one's version
	// if it is there and newer: both need the same.
	Main func() (version string, helps bool)

	mu     sync.Mutex
	now    *Install
	late   time.Time // when the update stops waiting for the agents, once they are hurried
	cancel context.CancelFunc
}

// app is what an update replaces: the whole app on a Mac, elsewhere the program.
func (i *Installer) app() string {
	if runtime.GOOS == "darwin" { // from Slop Machine.app/Contents/MacOS/slop-machine
		return filepath.Dir(filepath.Dir(filepath.Dir(i.Program)))
	}
	return i.Program
}

// room is a folder beside the app, for the new version and then for the old
// one: from there both get to their place in one step.
func (i *Installer) room() string {
	return filepath.Join(filepath.Dir(i.app()), ".slop-machine-update")
}

// clear empties the room, unless the only copy of the app is in there.
func (i *Installer) clear() error {
	if _, err := os.Stat(i.app()); err != nil {
		return err
	}
	return os.RemoveAll(i.room())
}

func (i *Installer) Status(ctx context.Context) Status { return i.with(i.Checker.Status(ctx)) }

func (i *Installer) with(status Status) Status {
	i.mu.Lock()
	defer i.mu.Unlock()
	status.Install = i.now
	return status
}

// Install begins the update, unless it is under way.
func (i *Installer) Install() {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.now != nil && i.now.Step != "failed" {
		return
	}
	ctx, cancel := context.WithCancel(i.Context)
	i.now, i.late, i.cancel = &Install{Step: "downloading"}, time.Time{}, cancel
	go func() {
		defer cancel()
		if err := i.install(ctx); err == nil {
			i.Quit()
		} else {
			_ = i.clear()
			i.Failed(err.Error(), ctx.Err() != nil)
			i.Gate.Open() // last: Don't wait closes it as long as the update waits
		}
	}()
}

// Cancel stops the update as long as the new version isn't in place.
func (i *Installer) Cancel() {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.cancel != nil {
		i.cancel()
	}
}

// Hurry has the agents that the update waits for end soon.
func (i *Installer) Hurry() {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.now != nil && i.now.Step == "waiting" && i.late.IsZero() {
		i.now, i.late = &Install{Step: "waiting", WaitsFor: i.now.WaitsFor, Hurried: true}, time.Now().Add(i.Grace)
		i.Gate.Close() // one who began now wouldn't hear of it
		i.Hasten()
	}
}

// Failed says why there was no update, unless it was cancelled.
func (i *Installer) Failed(problem string, cancelled bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.now, i.cancel = nil, nil; !cancelled {
		i.now = &Install{Step: "failed", Problem: problem}
	}
}

// Problem is why the last update failed, or "".
func (i *Installer) Problem() string {
	if now := i.with(Status{}).Install; now != nil {
		return now.Problem
	}
	return ""
}

func (i *Installer) install(ctx context.Context) error {
	var status Status
	if main, helps := i.Main(); !helps {
		status = i.Check(ctx)
	} else if main != "" {
		status = i.fetch(ctx, "tags/"+main)
	} else {
		return errors.New("This computer needs the same version as its main computer, which isn’t connected now or has no newer one.")
	}
	if status.State != "available" {
		if status.Problem != "" {
			return errors.New(status.Problem)
		}
		return errors.New("GitHub has no newer version than this one yet.")
	}
	fresh, err := i.fresh(ctx, status)
	if err != nil {
		return err
	}
	_, helps := i.Main()
	if !helps {
		if err := i.moment(ctx); err != nil {
			return err
		}
	}
	i.Gate.Close()
	if !helps { // the agents on a computer that helps are the main one's, which has updated first
		i.Hurry()
	}
	if err := i.quiet(ctx); err != nil {
		return err
	}
	i.mu.Lock()
	defer i.mu.Unlock()
	if ctx.Err() != nil {
		return ctx.Err()
	}
	old := filepath.Join(i.room(), "old")
	if err = platform.Rename(context.Background(), i.app(), old); err == nil {
		if err = platform.Rename(context.Background(), fresh, i.app()); err != nil {
			err = errors.Join(err, platform.Rename(context.Background(), old, i.app()))
		}
	}
	if err != nil {
		return said("The app couldn’t be replaced. Try again.", err)
	}
	i.now, i.cancel = &Install{Step: "restarting"}, nil
	return nil
}

// fresh downloads a release and returns the new app, which can be trusted and
// runs here.
func (i *Installer) fresh(ctx context.Context, release Status) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Minute)
	defer cancel()
	folder := filepath.Dir(i.app())
	if disk, err := platform.Disk(folder); err == nil && disk.Free < platform.GB/5 {
		return "", errors.New("There isn’t enough room on the disk. Free 200 MB and try again.")
	}
	if err := errors.Join(i.clear(), os.Mkdir(i.room(), 0o700)); err != nil || runtime.GOOS == "darwin" && filepath.Ext(i.app()) != ".app" {
		words := "Slop Machine may not change the folder it is in, " + folder + "."
		if runtime.GOOS == "darwin" {
			words = "Slop Machine can’t be replaced where it is now. Move it to your Applications folder, open it from there and try again."
		}
		return "", said(words, err)
	}
	digest, listed := strings.CutPrefix(release.digest, "sha256:")
	if !listed {
		return "", errors.New("The new version has no download for this computer.")
	}
	name := archive(release.Latest)
	packed, unpacked := filepath.Join(i.room(), name), filepath.Join(i.room(), "new")
	err := platform.Download(ctx, home+"/releases/download/"+release.Latest+"/"+name, digest, packed)
	if errors.Is(err, platform.ErrOtherFile) {
		return "", said("The download isn’t the file that GitHub lists, so it was thrown away. Try again later.", err)
	} else if err != nil {
		return "", said("The new version couldn’t be downloaded. Check the network and try again.", err)
	}
	if err := platform.Unpack(ctx, packed, unpacked); err != nil {
		return "", said("The new version couldn’t be unpacked. Try again.", err)
	}
	app := filepath.Join(unpacked, map[string]string{"darwin": "Slop Machine.app", "windows": "Slop Machine.exe", "linux": "slop-machine/slop-machine"}[runtime.GOOS])
	program := app
	if runtime.GOOS == "darwin" {
		program = filepath.Join(app, "Contents", "MacOS", "slop-machine")
		if out, err := exec.CommandContext(ctx, "/usr/bin/codesign", "--verify", "--strict", "--deep", "-R", "="+madeBy, app).CombinedOutput(); err != nil {
			return "", said("The download isn’t signed by the maker of Slop Machine, so it was thrown away.", fmt.Errorf("%w: %s", err, out))
		}
	}
	if out, err := exec.CommandContext(ctx, program, "--version").Output(); err != nil || strings.TrimSpace(string(out)) != release.Latest {
		return "", said("The new version doesn’t run on this computer.", fmt.Errorf("it says %q: %w", out, err))
	}
	return app, nil
}

// said logs why something failed and returns what the operator reads.
func said(words string, err error) error {
	slog.Warn("no update: "+words, "error", err)
	return errors.New(words)
}

// short is how long someone may have been at the same thing, such as a test,
// when the update has them stop: that much they may have to do again. The
// update waits for such a moment for patience, and then goes on without.
const (
	short    = 6 * time.Minute
	patience = 2 * time.Hour
)

// moment returns once nobody is in the middle of something long, or of what is
// only saved at its end, or the operator doesn't want to wait for that. The gate
// is still open: everybody else would stand still for an hour behind one long
// test.
func (i *Installer) moment(ctx context.Context) error {
	for began := time.Now(); ; {
		names, since := i.Working()
		i.mu.Lock()
		hurried := !i.late.IsZero()
		i.now = &Install{Step: "waiting", WaitsFor: names, Hurried: hurried}
		i.mu.Unlock()
		if hurried || (since.IsZero() || time.Since(since) < short) && !i.Gate.Holds() || time.Since(began) > patience {
			return nil
		}
		select {
		case <-time.After(i.Calm / 10):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// quiet returns once nobody has worked for a while, or their time is up. It
// counts how often it saw that: time also passes while the computer sleeps.
func (i *Installer) quiet(ctx context.Context) error {
	for calm := 0; calm < 10; {
		names, _ := i.Working()
		i.mu.Lock()
		hurried := !i.late.IsZero()
		if hurried && time.Now().After(i.late) {
			i.mu.Unlock()
			return nil
		}
		if calm++; len(names) != 0 || i.Gate.Busy() {
			calm = 0
		}
		i.now = &Install{Step: "waiting", WaitsFor: names, Hurried: hurried}
		i.mu.Unlock()
		select {
		case <-time.After(i.Calm / 10):
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return nil
}

// Replaced reports whether the new version is in place.
func (i *Installer) Replaced() bool {
	now := i.with(Status{}).Install
	return now != nil && now.Step == "restarting"
}

// PutBack brings the old version back to its place.
func (i *Installer) PutBack() error {
	return errors.Join(platform.Rename(context.Background(), i.app(), filepath.Join(i.room(), "broken")), platform.Rename(context.Background(), filepath.Join(i.room(), "old"), i.app()))
}

// Tidy removes what an earlier update left. On Windows the old version can't go
// while it still runs. On Linux the script beside the program, which opens the
// app, becomes the new version's too.
func (i *Installer) Tidy() {
	i.mu.Lock()
	defer i.mu.Unlock()
	if i.now == nil || i.now.Step == "failed" {
		_, replaced := os.Stat(filepath.Join(i.room(), "old"))
		script, fresh := filepath.Join(filepath.Dir(i.app()), "open"), filepath.Join(i.room(), "new", "slop-machine", "open")
		if ours, err := os.ReadFile(script); err == nil && replaced == nil && bytes.Contains(ours, []byte("Slop Machine")) {
			if err := os.Rename(fresh, script); err != nil {
				slog.Warn("the script that opens the app is still the old one", "error", err)
			}
		}
		_ = i.clear()
	}
}
