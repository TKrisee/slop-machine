package server

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/TKrisee/slop-machine/internal/credential"
	"github.com/TKrisee/slop-machine/internal/store"
)

// someComputers stands in for the connection to the other computers.
type someComputers struct {
	mu      sync.Mutex
	view    store.ComputersView
	changed chan struct{}
}

func (c *someComputers) View() store.ComputersView {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.view
}

func (c *someComputers) Changed() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.changed
}

func (c *someComputers) change(change func(*store.ComputersView)) {
	c.mu.Lock()
	defer c.mu.Unlock()
	change(&c.view)
	close(c.changed)
	c.changed = make(chan struct{})
}

func (c *someComputers) Add(context.Context) error {
	c.change(func(v *store.ComputersView) {
		v.Adding = &store.Invitation{Addresses: []string{"192.168.1.20"}, Code: "ABCD"}
	})
	return nil
}

func (c *someComputers) StopAdding() {
	c.change(func(v *store.ComputersView) { v.Adding = nil })
}

func (c *someComputers) Remove(_ context.Context, id string) error {
	if id != "pc" {
		return store.ErrNotFound
	}
	c.change(func(v *store.ComputersView) { v.Computers = v.Computers[:1] })
	return nil
}

func (c *someComputers) Limit(_ context.Context, id string, limits store.Limits) error {
	if id != store.MainComputer {
		return store.ErrNotThere
	}
	c.change(func(v *store.ComputersView) { v.Computers[0].Busy = &store.Busy{Limits: limits} })
	return nil
}

func (c *someComputers) Join(_ context.Context, address, code string) error {
	if address != "192.168.1.20" {
		return store.ErrNobodyThere
	}
	if code == "LOCKED" {
		return fmt.Errorf("load the key: %w", credential.ErrUnavailable)
	}
	if code != "ABCD" {
		return store.ErrWrongCode
	}
	c.change(func(v *store.ComputersView) {
		v.Main = &store.ComputerNow{Computer: store.Computer{ID: "mac", Name: "Studio Mac"}, State: store.ComputerConnecting}
	})
	return nil
}

func (c *someComputers) Leave(context.Context) error {
	c.change(func(v *store.ComputersView) { v.Main = nil })
	return nil
}

func (c *someComputers) ChangeDrive(want string) error {
	if want != "make" {
		return store.ErrNotNow
	}
	c.change(func(v *store.ComputersView) { v.Computers[0].Drive = &store.Drive{State: store.DriveAsking} })
	return nil
}

func withSomeComputers(t *testing.T) (*Server, *someComputers) {
	t.Helper()
	computers := &someComputers{changed: make(chan struct{}), view: store.ComputersView{Computers: []store.ComputerNow{
		{Computer: store.Computer{ID: store.MainComputer, Name: "Studio Mac"}, State: store.ComputerConnected},
		{Computer: store.Computer{ID: "pc", Name: "Studio PC"}, State: store.ComputerConnected},
	}}}
	config := testConfig(t, openStore(t, nil), "127.0.0.1:1234")
	config.Computers = computers
	return New(config), computers
}

func TestComputersThroughTheAPI(t *testing.T) {
	handler, computers := withSomeComputers(t)
	cookie := signIn(t, handler)
	call := func(path, body string) store.ComputersView {
		t.Helper()
		apiCall(t, handler, cookie, http.MethodPost, "/api/computers/"+path, body, http.StatusOK)
		return computers.View()
	}
	if view := call("add", "{}"); view.Adding == nil {
		t.Fatalf("no code after adding: %+v", view)
	}
	if view := call("stop", "{}"); view.Adding != nil {
		t.Fatalf("the code is still there: %+v", view)
	}
	if view := call("limit", `{"id":"main","cores":6,"memoryGB":32}`); view.Computers[0].Busy.Limits != (store.Limits{Cores: 6, MemoryGB: 32}) {
		t.Fatalf("no limit: %+v", view)
	}
	if away := apiCall(t, handler, cookie, http.MethodPost, "/api/computers/limit", `{"id":"pc","cores":6,"memoryGB":0}`, http.StatusBadRequest); !strings.Contains(away.Body.String(), "can't be reached now") {
		t.Fatalf("a limit for a computer that is away gave %s", away.Body.String())
	}
	if view := call("drive", `{"do":"make"}`); view.Computers[0].Drive.State != store.DriveAsking {
		t.Fatalf("no drive: %+v", view)
	}
	apiCall(t, handler, cookie, http.MethodPost, "/api/computers/drive", `{"do":"back"}`, http.StatusBadRequest)
	if view := call("remove", `{"id":"pc"}`); len(view.Computers) != 1 {
		t.Fatalf("the computer is still there: %+v", view)
	}
	wrong := apiCall(t, handler, cookie, http.MethodPost, "/api/computers/join", `{"address":"192.168.1.20","code":"X"}`, http.StatusBadRequest)
	if !strings.Contains(wrong.Body.String(), "This isn't the code that the main computer shows.") {
		t.Fatalf("a wrong code gave %s", wrong.Body.String())
	}
	locked := apiCall(t, handler, cookie, http.MethodPost, "/api/computers/join", `{"address":"192.168.1.20","code":"LOCKED"}`, http.StatusServiceUnavailable)
	if !strings.Contains(locked.Body.String(), "Unlock your system's credential store") {
		t.Fatalf("a locked credential store gave %s", locked.Body.String())
	}
	if view := call("join", `{"address":"192.168.1.20","code":"ABCD"}`); view.Main == nil {
		t.Fatalf("not joined: %+v", view)
	}
	if view := call("leave", "{}"); view.Main != nil {
		t.Fatalf("still joined: %+v", view)
	}
	out := apiCall(t, handler, cookie, http.MethodGet, "/api/snapshot", "", http.StatusOK)
	if !strings.Contains(out.Body.String(), `"computers":{"computers":[{"id":"main"`) {
		t.Fatalf("the snapshot has no computers: %s", out.Body.String())
	}
}

func TestCheckAgainThroughTheAPI(t *testing.T) {
	handler, _ := withSomeComputers(t)
	cookie, ctx := signIn(t, handler), t.Context()
	made, _, err := handler.Store.CreateProject(ctx, "", store.ProjectInput{Name: "Project", Folder: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	project := made.ID
	if err := handler.Store.SaveComputer(ctx, store.Computer{ID: "pc", Name: "Studio PC"}); err != nil {
		t.Fatal(err)
	}
	if err := handler.Store.SaveReadiness(ctx, project, "pc", store.Readiness{Missing: "PHP isn't there."}); err != nil {
		t.Fatal(err)
	}
	apiCall(t, handler, cookie, http.MethodPost, "/api/computers/check", `{"computerId":"pc"}`, http.StatusNotFound)
	if found, err := handler.Store.ProjectReadiness(ctx, project); err != nil || len(found) != 1 {
		t.Fatalf("a request about no project left %v, %v", found, err)
	}
	apiCall(t, handler, cookie, http.MethodPost, "/api/computers/check", `{"projectId":"`+project+`","computerId":"pc"}`, http.StatusOK)
	if found, err := handler.Store.ProjectReadiness(ctx, project); err != nil || len(found) != 0 {
		t.Fatalf("still known: %v, %v", found, err)
	}
}

func TestComputersWithoutAConnection(t *testing.T) {
	handler := newHandler(t, openStore(t, nil), "127.0.0.1:1234")
	cookie := signIn(t, handler)
	apiCall(t, handler, cookie, http.MethodPost, "/api/computers/add", "{}", http.StatusUnprocessableEntity)
	var snapshot map[string]json.RawMessage
	out := apiCall(t, handler, cookie, http.MethodGet, "/api/snapshot", "", http.StatusOK)
	if err := json.Unmarshal(out.Body.Bytes(), &snapshot); err != nil || snapshot["computers"] != nil {
		t.Fatalf("the page is told of computers: %s, %v", snapshot["computers"], err)
	}
}

func TestStreamSendsTheComputersWhenTheyChange(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Second)
	handler, computers := withSomeComputers(t)
	since, err := handler.Store.Sequence(ctx)
	if err != nil {
		t.Fatal(err)
	}
	frames, finished := make(chan string, 20), make(chan struct{})
	go func() {
		defer close(finished)
		req := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/events?since=%d", since), nil).WithContext(ctx)
		handler.streamEvents(usageFrameRecorder{headers: make(http.Header), frames: frames}, req, nil)
	}()
	defer func() { cancel(); <-finished }()
	next := func() store.ComputersView {
		t.Helper()
		for {
			select {
			case frame := <-frames:
				if data, ok := strings.CutPrefix(frame, "event: computers\ndata: "); ok {
					var view store.ComputersView
					if err := json.Unmarshal([]byte(data), &view); err != nil {
						t.Fatal(err)
					}
					return view
				}
			case <-ctx.Done():
				t.Fatal("the computers were not sent")
			}
		}
	}
	if view := next(); len(view.Computers) != 2 {
		t.Fatalf("the stream started with %+v", view)
	}
	computers.change(func(v *store.ComputersView) { v.Computers = v.Computers[:1] })
	if view := next(); len(view.Computers) != 1 {
		t.Fatalf("after the change came %+v", view)
	}
}
