package server

import (
	"context"
	"strings"
	"testing"

	"github.com/TKrisee/slop-machine/internal/update"
)

type fakeUpdates struct{ status update.Status }

func (f *fakeUpdates) Status(context.Context) update.Status { return f.status }
func (f *fakeUpdates) Check(context.Context) update.Status {
	f.status.State, f.status.Latest = "available", "v1.2.0"
	return f.status
}
func (f *fakeUpdates) Install() {
	f.status.Install = &update.Install{Step: "waiting", WaitsFor: []string{"Mara"}}
}
func (f *fakeUpdates) Hurry()  { f.status.Install.Hurried = true }
func (f *fakeUpdates) Cancel() { f.status.Install = nil }

func TestThePageChecksInstallsAndCancels(t *testing.T) {
	handler := newHandler(t, openStore(t, nil), "127.0.0.1:8413")
	cookie := signIn(t, handler)
	call := func(method, path string, want string) {
		t.Helper()
		if out := apiCall(t, handler, cookie, method, path, "", 200); strings.TrimSpace(out.Body.String()) != want {
			t.Fatalf("%s %s: got %s, want %s", method, path, out.Body.String(), want)
		}
	}
	call("GET", "/api/update", `{"state":"off","current":"development build"}`)
	handler.Updates = &fakeUpdates{update.Status{State: "unchecked", Current: "v1.1.0"}}
	call("GET", "/api/update", `{"state":"unchecked","current":"v1.1.0"}`)
	call("POST", "/api/update/check", `{"state":"available","current":"v1.1.0","latest":"v1.2.0"}`)
	call("POST", "/api/update/install", `{"state":"available","current":"v1.1.0","latest":"v1.2.0","install":{"step":"waiting","waitsFor":["Mara"]}}`)
	call("POST", "/api/update/cancel", `{"state":"available","current":"v1.1.0","latest":"v1.2.0"}`)
}

func TestOnlyAStableStampedTagIsShownAsTheVersion(t *testing.T) {
	saved := Version
	t.Cleanup(func() { Version = saved })
	for stamped, want := range map[string]string{"v1.2.0": "v1.2.0", "": "development build", "v1.2.0-rc1": "development build", "1.2.0": "development build", "v01.2.0": "development build"} {
		Version = stamped
		if got, _ := AppVersion(); got != want {
			t.Errorf("Version %q shows %q, want %q", stamped, got, want)
		}
	}
}
