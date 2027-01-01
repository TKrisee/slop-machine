package update

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestAnUpdateWaitsUntilNobodyWorks(t *testing.T) {
	gate := &Gate{Step: func(context.Context, string) func() { return func() {} }}
	i := &Installer{Checker: New("v1.0.0", nil), Gate: gate, Calm: 50 * time.Millisecond, Working: func() ([]string, time.Time) { return nil, time.Time{} }}
	leave, err := gate.Enter(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	timed := gate.Admit(t.Context())
	gate.Close()
	quiet := make(chan error, 1)
	go func() { quiet <- i.quiet(t.Context()) }()
	entered := make(chan func(), 1)
	go func() { next, _ := gate.Enter(t.Context()); entered <- next }()
	select {
	case <-quiet:
		t.Fatal("the update didn't wait for the turn that ran")
	case <-entered:
		t.Fatal("a turn began")
	case <-time.After(200 * time.Millisecond):
	}
	if status := i.Status(t.Context()); status.Install == nil || status.Install.Step != "waiting" {
		t.Fatalf("the page has %+v", status.Install)
	}
	// One whose time already runs isn't held back.
	last, err := gate.Enter(timed)
	if err != nil {
		t.Fatal(err)
	}
	leave()
	last()
	if err := <-quiet; err != nil {
		t.Fatal(err)
	}
	gate.Open()
	(<-entered)()
}

func TestCancelLetsTheWorkGoOn(t *testing.T) {
	gate := &Gate{}
	i := &Installer{Checker: New("v1.0.0", nil), Gate: gate, Calm: time.Minute, Working: func() ([]string, time.Time) { return []string{"Kiln"}, time.Now() }}
	ctx, cancel := context.WithCancel(t.Context())
	i.cancel = cancel
	quiet := make(chan error, 1)
	go func() { quiet <- i.quiet(ctx) }()
	for {
		if now := i.Status(ctx).Install; now != nil {
			if !slices.Equal(now.WaitsFor, []string{"Kiln"}) {
				t.Fatalf("waits for %q", now.WaitsFor)
			}
			break
		}
	}
	i.Cancel()
	if err := <-quiet; err == nil {
		t.Fatal("the update went on")
	}
}

// Nobody stands still while an update waits for the end of a long test.
func TestAnUpdateWaitsForAGoodMomentWhileTheWorkGoesOn(t *testing.T) {
	began, gate := make(chan time.Time, 1), &Gate{}
	since := time.Now().Add(-time.Hour)
	i := &Installer{Checker: New("v1.0.0", nil), Gate: gate, Calm: 10 * time.Millisecond, Hasten: func() {}, Working: func() ([]string, time.Time) {
		select {
		case since = <-began:
		default:
		}
		return []string{"Kiln"}, since
	}}
	moment := make(chan error, 1)
	go func() { moment <- i.moment(t.Context()) }()
	select {
	case <-moment:
		t.Fatal("the update cuts off a test that has run for an hour")
	case <-time.After(200 * time.Millisecond):
	}
	leave, err := gate.Enter(t.Context()) // somebody else begins
	if err != nil {
		t.Fatal(err)
	}
	leave()
	if now := i.Status(t.Context()).Install; now == nil || now.Step != "waiting" || now.Hurried {
		t.Fatalf("the page has %+v", now)
	}
	_, saved := gate.Hold(t.Context())
	began <- time.Now().Add(-time.Minute)
	select {
	case <-moment:
		t.Fatal("the update cuts off what is only saved at its end")
	case <-time.After(200 * time.Millisecond):
	}
	saved()
	if err := <-moment; err != nil {
		t.Fatal(err)
	}
	began <- time.Now().Add(-time.Hour)
	go func() { moment <- i.moment(t.Context()) }()
	i.Hurry()
	select {
	case err = <-moment:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the operator pressed Don't wait, and it waits")
	}
}

// asleep is the time of a computer that sleeps a moment after every look.
type asleep struct{ context.Context }

func (a asleep) Done() <-chan struct{} {
	time.Sleep(20 * time.Millisecond)
	return a.Context.Done()
}

func TestAHurriedUpdateWaitsNoLongerThanItsGrace(t *testing.T) {
	hastened := make(chan struct{}, 2)
	i := &Installer{Checker: New("v1.0.0", nil), Gate: &Gate{}, Calm: 10 * time.Millisecond, Grace: 200 * time.Millisecond,
		Working: func() ([]string, time.Time) { return []string{"Kiln"}, time.Now() }, Hasten: func() { hastened <- struct{}{} }}
	quiet := make(chan error, 1)
	go func() { quiet <- i.quiet(asleep{t.Context()}) }()
	for i.Status(t.Context()).Install == nil {
		time.Sleep(time.Millisecond)
	}
	select {
	case <-quiet:
		t.Fatal("the update didn't wait for Kiln")
	case <-time.After(300 * time.Millisecond):
	}
	pressed := time.Now()
	i.Hurry()
	i.Hurry() // the time isn't extended, and nobody is told twice
	if !i.Status(t.Context()).Install.Hurried {
		t.Fatal("the page doesn't say so")
	}
	if err := <-quiet; err != nil || time.Since(pressed) < i.Grace || len(hastened) != 1 {
		t.Fatalf("it waited %s and told them %d times: %v", time.Since(pressed), len(hastened), err)
	}
}

func TestCancelLeavesWhatIsKnownOfTheRelease(t *testing.T) {
	c := checker(t, "v1.0.0", http.StatusOK, `{"tag_name":"v1.1.0","html_url":"https://github.com/TKrisee/slop-machine/releases/tag/v1.1.0"}`)
	if status := c.Check(t.Context()); status.State != "available" {
		t.Fatalf("%+v", status)
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	c.Client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) { return nil, r.Context().Err() })}
	if status := c.Check(cancelled); status.State != "available" {
		t.Fatalf("the page says %+v", status)
	}
}

// When a move went wrong, and the way back too, the old version is still there.
func TestTheOnlyCopyOfTheAppIsNotTidiedAway(t *testing.T) {
	i := &Installer{Program: filepath.Join(t.TempDir(), "Slop Machine.app", "Contents", "MacOS", "slop-machine")}
	old := filepath.Join(i.room(), "old")
	if err := os.MkdirAll(old, 0o700); err != nil {
		t.Fatal(err)
	}
	i.Tidy()
	if _, err := os.Stat(old); err != nil {
		t.Fatal("the app is gone")
	}
	if err := os.MkdirAll(i.app(), 0o700); err != nil {
		t.Fatal(err)
	}
	i.Tidy()
	if _, err := os.Stat(i.room()); err == nil {
		t.Fatal("what the update left is still there")
	}
}

// On Linux the download has a script beside the program. An update replaces the
// program, and the new version brings its script.
func TestTheScriptBesideTheAppIsUpdatedToo(t *testing.T) {
	folder := t.TempDir()
	i := &Installer{Program: filepath.Join(folder, "Slop Machine.app", "Contents", "MacOS", "slop-machine")}
	script, download := filepath.Join(filepath.Dir(i.app()), "open"), filepath.Join(i.room(), "new", "slop-machine")
	files := map[string]string{i.Program: "", script: "# Opens Slop Machine", filepath.Join(download, "open"): "# Opens Slop Machine in a new way"}
	for _, replaced := range []bool{false, true} { // the first download was never put in place
		if replaced {
			files[filepath.Join(i.room(), "old")] = ""
		}
		for name, text := range files {
			if err := errors.Join(os.MkdirAll(filepath.Dir(name), 0o700), os.WriteFile(name, []byte(text), 0o700)); err != nil {
				t.Fatal(err)
			}
		}
		i.Tidy()
		if got, err := os.ReadFile(script); err != nil || strings.HasSuffix(string(got), "new way") != replaced {
			t.Errorf("replaced %v: the script says %q, %v", replaced, got, err)
		}
	}
}

func TestNewerNeedsTwoReleases(t *testing.T) {
	for _, tc := range []struct {
		tag, than string
		want      bool
	}{{"v0.10.0", "v0.9.0", true}, {"v0.9.0", "v0.9.0", false}, {"v0.8.0", "v0.9.0", false}, {"development build x", "v0.9.0", false}, {"v0.9.0", "", false}} {
		if Newer(tc.tag, tc.than) != tc.want {
			t.Errorf("%q than %q: want %t", tc.tag, tc.than, tc.want)
		}
	}
}

// Two computers work together only with the same version, so one that helps
// doesn't take a newer one than its main computer has.
func TestAHelpingComputerGetsItsMainOnesVersion(t *testing.T) {
	c := checker(t, "v1.0.0", http.StatusOK, "")
	var asked []string
	c.Client = &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		asked = append(asked, filepath.Base(r.URL.Path))
		return nil, http.ErrHandlerTimeout
	})}
	i := &Installer{Checker: c}
	for _, main := range []string{"v1.1.0", ""} { // off at the second try
		i.Main = func() (string, bool) { return main, true }
		if err := i.install(t.Context()); err == nil {
			t.Fatal("it installed something")
		}
	}
	if !slices.Equal(asked, []string{"v1.1.0"}) {
		t.Fatalf("asked for %q", asked)
	}
}
