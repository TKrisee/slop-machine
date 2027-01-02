package remote

import (
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TKrisee/slop-machine/internal/bench"
	"github.com/TKrisee/slop-machine/internal/gittest"
	"github.com/TKrisee/slop-machine/internal/platform"
	"github.com/TKrisee/slop-machine/internal/runner"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

// madeUpDrives has a folder for a drive. fails is what a step ends with.
type madeUpDrives struct {
	root  string
	mu    sync.Mutex
	fails error
	half  bool // a step that fails leaves something
}

func (m *madeUpDrives) Offer(string, *int) (string, int) { return m.root, 100 }

func (m *madeUpDrives) Full(platform.Drive) bool { return false }

func (m *madeUpDrives) Do(step string, d platform.Drive) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	file := filepath.Join(d.Folder, "drive.vhdx")
	if m.fails != nil {
		if m.half {
			return errors.Join(m.fails, os.WriteFile(file, nil, 0o600))
		}
		return m.fails
	}
	switch step {
	case "make":
		return errors.Join(os.WriteFile(file, nil, 0o600), os.MkdirAll(d.Copies(), 0o700), os.WriteFile(filepath.Join(d.Root, "Slop Machine.txt"), []byte(d.Mark), 0o600))
	case "attach":
		return os.Rename(m.root+"-lost", m.root)
	}
	return errors.Join(os.Remove(file), os.RemoveAll(m.root), os.RemoveAll(m.root+"-lost"))
}

func (m *madeUpDrives) fail(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.fails = err
}

func (m *madeUpDrives) lose(t *testing.T) {
	if err := os.Rename(m.root, m.root+"-lost"); err != nil {
		t.Error(err)
	}
}

// withDrives has an office whose helping computer can have a drive.
func withDrives(t *testing.T, drives Drives) *office {
	o := newOffice(t)
	o.helper.Close()
	o.helper.cfg.Drives = drives
	o.helper.start()
	o.reachable()
	return o
}

func (c *computer) driveIs(state string) *store.Drive {
	c.t.Helper()
	var now *store.Drive
	began := time.Now() // Windows makes a real one in two minutes at most, also on a busy computer
	within(c.t, 2*time.Minute, "the drive is "+state, func() bool {
		if now = c.View().Computers[0].Drive; now == nil {
			return state == ""
		}
		return now.State == state
	})
	if took := time.Since(began); took > 5*time.Second {
		c.t.Logf("it took %.0f s until the drive was %s", took.Seconds(), state)
	}
	return now
}

func (c *computer) press(want string) {
	c.t.Helper()
	if err := c.ChangeDrive(want); err != nil {
		c.t.Fatalf("%s: %v", want, err)
	}
}

// work has an agent write in an attempt's folder, which is then finished.
func (o *office) work(there bench.Bench, tree workspace.Worktree, files map[string]string) {
	o.t.Helper()
	o.helper.agent = func(a *agent) (any, string) {
		for name, text := range files {
			a.write(name, text)
		}
		return "done", runner.OutcomeCompleted
	}
	if _, err := o.ask(o.t.Context(), o.sit(there, tree), bench.Seat{}, "Begin", nil); err != nil {
		o.t.Fatal(err)
	}
	if err := there.Finish(o.t.Context(), tree); err != nil {
		o.t.Fatal(err)
	}
}

// onADrive is the whole life of one. lose takes it from the computer, and
// copying is told when an attempt gets its copies of the warm folders.
func onADrive(t *testing.T, o *office, warm string, lose func(), copying func(next string, run func())) {
	offer := o.helper.driveIs(store.DriveOffer)
	there, before := o.part()
	o.helper.press("make")
	on := o.helper.driveIs(store.DriveOn)
	if on.Root != offer.Root || on.Problem != "" {
		t.Fatalf("offered %+v, and then %+v", offer, on)
	}
	drive := o.helper.drive.Drive
	_, tree := o.part()
	if !platform.Inside(drive.Copies(), tree.Path) || !platform.Inside(o.helper.cfg.Data, before.Path) {
		t.Fatalf("the folders are %s and %s", before.Path, tree.Path)
	}
	o.work(there, before, map[string]string{"old.txt": "began before"}) // where it began
	if fileIn(t, before.Path, "old.txt") != "began before" {
		t.Error("the work that began before is somewhere else")
	}
	imported := map[string]string{"cache/import.bin": warm}
	for i := range 400 {
		imported["cache/"+strconv.Itoa(i)] = warm[:min(len(warm), 120<<10)]
	}
	o.work(there, tree, imported)
	_, next := o.part()
	copying(next.Path, func() { o.sit(there, next) })
	if fileIn(t, next.Path, "cache/import.bin") != warm {
		t.Error("the copy isn't whole")
	}
	for _, over := range []workspace.Worktree{before, tree} {
		if err := there.Drop(t.Context(), o.project, over); err != nil {
			t.Fatal(err)
		}
	}

	lose()
	if err := there.Resume(t.Context(), next); !errors.Is(err, bench.ErrAway) || errors.Is(err, bench.ErrGone) {
		t.Errorf("before anybody has noticed, the work goes on with %v", err)
	}
	eventually(t, "the main computer knows that the drive is missing", func() bool {
		o.helper.look()
		now := o.main.View().Computers[1]
		return now.State == store.ComputerNoDrive && now.Drive.State == store.DriveMissing && !o.main.List()[1].Reachable
	})
	if err := there.Resume(t.Context(), next); !errors.Is(err, bench.ErrAway) {
		t.Errorf("work there goes on with %v", err)
	}
	o.helper.Close() // also after a start without it
	o.helper.start()
	o.helper.driveIs(store.DriveMissing)
	o.helper.press("back")
	o.helper.driveIs(store.DriveOn)
	o.reachable()
	if err := there.Resume(t.Context(), next); err != nil {
		t.Fatalf("the work doesn't go on: %v", err)
	}
	if left, _ := os.ReadDir(filepath.Join(o.helper.cfg.Data, "helping", "worktrees")); len(left) != 0 {
		t.Errorf("the app's own folder still has %v", left)
	}

	working, finish, over := make(chan bool), make(chan bool), make(chan error, 1)
	o.helper.agent = func(*agent) (any, string) {
		close(working)
		<-finish
		return "done", runner.OutcomeCompleted
	}
	at := o.sit(there, next)
	go func() {
		_, err := o.ask(t.Context(), at, bench.Seat{}, "Begin", nil)
		over <- err
	}()
	select {
	case <-working:
	case err := <-over:
		t.Fatalf("nobody works there: %v", err)
	}
	o.helper.press("undo")
	o.helper.driveIs(store.DriveLeaving)
	_, last := o.part()
	if !platform.Inside(o.helper.cfg.Data, last.Path) {
		t.Errorf("new work still begins in %s", last.Path)
	}
	o.helper.press("undo")
	eventually(t, "it says that an agent is at work there", func() bool {
		now := o.helper.View().Computers[0].Drive
		return now.State == store.DriveLeaving && strings.Contains(now.Problem, "at work")
	})
	close(finish)
	if err := <-over; err != nil {
		t.Fatalf("the agent at work there: %v", err)
	}
	if err := there.Drop(t.Context(), o.project, next); err != nil {
		t.Fatal(err)
	}
	eventually(t, "nothing is on the drive", func() bool {
		o.helper.look()
		now := o.helper.View().Computers[0].Drive
		return now != nil && now.State == store.DriveUnused
	})
	mine := filepath.Join(drive.Root, "holiday.txt")
	if err := os.WriteFile(mine, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	o.helper.press("undo")
	eventually(t, "it says that something of the operator's is there", func() bool {
		now := o.helper.View().Computers[0].Drive
		return now.State == store.DriveUnused && strings.Contains(now.Problem, "holiday.txt")
	})
	if err := os.Remove(mine); err != nil {
		t.Fatal(err)
	}
	o.helper.press("undo")
	if now := o.helper.driveIs(store.DriveDeclined); now.Problem != "" || drive.Made() || drive.There() {
		t.Errorf("%+v is left", now)
	}
}

func TestWorkOnADriveOfItsOwn(t *testing.T) {
	t.Parallel()
	drives := &madeUpDrives{root: filepath.Join(newRoot(t), "drive")}
	onADrive(t, withDrives(t, drives), "imported", func() { drives.lose(t) }, func(_ string, run func()) { run() })
}

func newRoot(t *testing.T) string {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return root
}

func TestADriveThatCantBeMade(t *testing.T) {
	t.Parallel()
	drives := &madeUpDrives{root: filepath.Join(newRoot(t), "drive"), fails: platform.ErrNotAllowed}
	o := withDrives(t, drives)
	o.helper.driveIs(store.DriveOffer)
	o.helper.press("make")
	eventually(t, "it says what went wrong", func() bool {
		now := o.helper.View().Computers[0].Drive
		return now.State == store.DriveOffer && now.Problem == platform.ErrNotAllowed.Error()
	})
	if left, err := os.ReadDir(filepath.Join(o.helper.cfg.Data, "drive")); !os.IsNotExist(err) {
		t.Errorf("%v %v is left", left, err)
	}
	// Something that stops in the middle, such as a power cut, leaves a file.
	drives.half = true
	o.helper.press("make")
	o.helper.driveIs(store.DriveUnused)
	o.helper.Close()
	o.helper.start()
	o.helper.driveIs(store.DriveUnused)
	if _, tree := o.part(); !platform.Inside(o.helper.cfg.Data, tree.Path) {
		t.Errorf("work begins in %s", tree.Path)
	}
	drives.fail(nil)
	o.helper.press("undo")
	o.helper.driveIs(store.DriveDeclined)
	if err := o.helper.ChangeDrive("back"); !errors.Is(err, store.ErrNotNow) {
		t.Errorf("a drive that isn't there can be brought back: %v", err)
	}
	o.helper.press("make")
	o.helper.driveIs(store.DriveOn)
	drives.half = false
	drives.fail(platform.ErrNotAllowed)
	o.helper.press("undo") // no again, so it stays
	eventually(t, "it is used as before", func() bool {
		now := o.helper.View().Computers[0].Drive
		return now.State == store.DriveOn && now.Problem != ""
	})
	if _, tree := o.part(); !platform.Inside(drives.root, tree.Path) {
		t.Errorf("work begins in %s", tree.Path)
	}
}

func TestWorkGoesOnWithoutTheDrive(t *testing.T) {
	t.Parallel()
	drives := &madeUpDrives{root: filepath.Join(newRoot(t), "drive")}
	o := withDrives(t, drives)
	there, onC := o.part()
	o.helper.press("make")
	o.helper.driveIs(store.DriveOn)
	_, onDrive := o.part()
	// Whatever fails from now on is no failure of the work, and the main computer
	// doesn't try again and again.
	o.helper.agent = func(a *agent) (any, string) {
		a.write("half.txt", "half")
		drives.lose(t)
		return "done", runner.OutcomeCompleted
	}
	if _, err := o.ask(t.Context(), o.sit(there, onDrive), bench.Seat{}, "Begin", nil); !errors.Is(err, bench.ErrAway) {
		t.Errorf("the turn ended with %v", err)
	}
	if o.main.List()[1].Reachable {
		t.Error("the main computer doesn't know yet")
	}
	o.helper.driveIs(store.DriveMissing)
	if err := o.helper.ChangeDrive("undo"); !errors.Is(err, store.ErrNotNow) { // from a page that doesn't know yet
		t.Errorf("a missing drive is taken away by %v", err)
	}
	drives.fail(platform.ErrNotAllowed)
	o.helper.press("without")
	eventually(t, "it can still be brought back", func() bool {
		now := o.helper.View().Computers[0].Drive
		return now.State == store.DriveMissing && now.Problem != "" && len(o.helper.recordsOn(o.helper.drive.Drive)) == 1
	})
	drives.fail(nil)
	o.helper.press("without")
	o.helper.driveIs(store.DriveDeclined)
	o.reachable()
	if err := there.Resume(t.Context(), onDrive); !errors.Is(err, bench.ErrGone) {
		t.Errorf("what was on the drive goes on with %v", err)
	}
	if err := there.Resume(t.Context(), onC); err != nil {
		t.Errorf("what wasn't doesn't: %v", err)
	}
}

// A task can wait for days, such as for an answer.
func TestWorkThatWaitsLeavesTheDrive(t *testing.T) {
	t.Parallel()
	drives := &madeUpDrives{root: filepath.Join(newRoot(t), "drive")}
	o := withDrives(t, drives)
	o.helper.press("make")
	o.helper.driveIs(store.DriveOn)
	there, untouched := o.part()
	_, sent := o.part()
	_, unsent := o.part()
	for _, tree := range []workspace.Worktree{sent, unsent} {
		o.helper.agent = func(a *agent) (any, string) {
			a.write("new.txt", "first")
			return "done", runner.OutcomeCompleted
		}
		if _, err := o.ask(t.Context(), o.sit(there, tree), bench.Seat{}, "Begin", nil); err != nil {
			t.Fatal(err)
		}
	}
	gittest.Write(t, unsent.Path, "new.txt", "second") // as a turn that is cut off leaves it
	o.main.cfg.Listen = o.cable.to                     // both apps have been started again since
	o.main.Close()
	o.helper.Close()
	o.main.start()
	o.helper.start()
	o.helper.driveIs(store.DriveOn)
	there = o.reachable()[1].Bench
	o.helper.press("undo")
	o.helper.driveIs(store.DriveLeaving)
	gone := func(tree workspace.Worktree, want string) {
		t.Helper()
		commit := o.kept(tree)
		if want == "" && commit != "" || want != "" && (commit == "" || gittest.Git(t, o.folders[0].Project.Folder, "show", commit+":new.txt") != want) {
			t.Errorf("the main computer has %q, not %q", commit, want)
		}
		if err := there.Resume(t.Context(), tree); !errors.Is(err, bench.ErrGone) {
			t.Errorf("it goes on in the old folder: %v", err)
		}
	}
	gone(untouched, "")
	gone(sent, "first")
	o.helper.press("undo")
	eventually(t, "it says what keeps the drive", func() bool {
		now := o.helper.View().Computers[0].Drive
		return now.State == store.DriveLeaving && strings.Contains(now.Problem, "all of a task's work")
	})
	if _, err := there.Save(t.Context(), o.job(), unsent); err != nil { // the main computer takes it up again
		t.Fatalf("work that the main computer doesn't have is gone: %v", err)
	}
	o.helper.press("undo")
	o.helper.driveIs(store.DriveDeclined)
	gone(unsent, "second")
}

func TestTheDriveIsToldOfOnce(t *testing.T) {
	t.Parallel()
	o := withDrives(t, &madeUpDrives{root: filepath.Join(newRoot(t), "drive")})
	told := func() (n int) {
		messages, err := o.main.bench.Store.FilterMessages(t.Context(), store.ShopID, "", false, 0, 50)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range messages {
			if strings.Contains(m.Text, "on a drive of their own") {
				n++
			}
		}
		return n
	}
	if told() != 0 {
		t.Error("it is told of where the computer was added just now")
	}
	for range 2 {
		o.main.cfg.Listen = o.cable.to // where the other one looks for it
		o.main.Close()
		o.main.start()
		o.reachable()
		eventually(t, "it is told of once", func() bool { return told() == 1 })
	}
	o.helper.press("no")
	if now := o.helper.driveIs(store.DriveDeclined); now.Root == "" {
		t.Errorf("%+v", now)
	}
}
