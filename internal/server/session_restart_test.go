package server

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/TKrisee/slop-machine/internal/store"
)

func TestBrowserSessionSurvivesRestartWithoutReusingBootstrap(t *testing.T) {
	file := filepath.Join(t.TempDir(), "restart.sqlite")
	open := func() (*store.Store, *Server) {
		t.Helper()
		database, err := store.Open(file, nil)
		if err != nil {
			t.Fatal(err)
		}
		return database, newHandler(t, database, "127.0.0.1:47800")
	}
	do := func(server *Server, method, endpoint, token string, cookie *http.Cookie, status int) *httptest.ResponseRecorder {
		t.Helper()
		req := httptest.NewRequest(method, "http://127.0.0.1:47800"+endpoint, nil)
		if method == http.MethodPost {
			req.Header.Set("Origin", "http://127.0.0.1:47800")
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if cookie != nil {
			req.AddCookie(cookie)
		}
		out := httptest.NewRecorder()
		server.ServeHTTP(out, req)
		if out.Code != status {
			t.Fatalf("%s %s => %d, want %d", method, endpoint, out.Code, status)
		}
		return out
	}
	db, server := open()
	token := strings.TrimPrefix(launchURL(t, server).Fragment, "t=")
	first := do(server, "POST", "/api/session", token, nil, 200).Result().Cookies()[0]
	db.Close()
	db, server = open()
	defer db.Close()
	do(server, "GET", "/api/snapshot", "", first, 200)
	do(server, "POST", "/api/session", token, nil, 401)
	next := strings.TrimPrefix(launchURL(t, server).Fragment, "t=")
	second := do(server, "POST", "/api/session", next, nil, 200).Result().Cookies()[0]
	if second.Value == first.Value {
		t.Fatal("independent exchanges shared a cookie")
	}
	do(server, "GET", "/api/snapshot", "", first, 200)
	// A page whose browser dropped the cookie gets the same one for its key.
	var page struct{ SessionKey string }
	if err := json.Unmarshal(do(server, "GET", "/api/snapshot", "", second, 200).Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	do(server, "GET", "/api/snapshot", "", nil, 401)
	if again := do(server, "POST", "/api/session", page.SessionKey, nil, 200).Result().Cookies()[0]; again.String() != second.String() {
		t.Fatalf("got %v back for %v", again, second)
	}
	expired := &http.Cookie{Name: "agentchat_session_47800", Value: strings.Repeat("a", 64)}
	if err := db.SaveBrowserSession(t.Context(), sha256.Sum256([]byte(expired.Value)), time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	do(server, "GET", "/api/snapshot", "", expired, 401)
	do(server, "POST", "/api/session", expired.Value, nil, 401)
}

// A sign-in ends after a time without use, never under a page that is open.
func TestUseKeepsTheBrowserSignedIn(t *testing.T) {
	for name, use := range map[string]func(*Server, *http.Request){
		"a request": func(server *Server, r *http.Request) { server.ServeHTTP(httptest.NewRecorder(), r) },
		"an open page": func(server *Server, r *http.Request) {
			ctx, leave := context.WithCancel(r.Context())
			heartbeat, left := make(chan time.Time), make(chan struct{})
			go func() {
				defer close(left)
				server.streamEvents(httptest.NewRecorder(), r.WithContext(ctx), heartbeat)
			}()
			heartbeat <- time.Now()
			heartbeat <- time.Now() // the first one is dealt with
			leave()
			<-left
		},
	} {
		database, err := store.Open(filepath.Join(t.TempDir(), "use.sqlite"), nil)
		if err != nil {
			t.Fatal(err)
		}
		defer database.Close()
		cookie := &http.Cookie{Name: "agentchat_session_47800", Value: name}
		verifier := sha256.Sum256([]byte(cookie.Value))
		if err := database.SaveBrowserSession(t.Context(), verifier, time.Now().Add(time.Minute)); err != nil {
			t.Fatal(err)
		}
		req := httptest.NewRequest("GET", "http://127.0.0.1:47800/api/snapshot", nil)
		req.AddCookie(cookie)
		use(newHandler(t, database, "127.0.0.1:47800"), req)
		for other := range byte(16) { // newer sign-ins, unused since
			if err := database.SaveBrowserSession(t.Context(), [32]byte{other}, time.Now().Add(sessionIdle-2*time.Hour)); err != nil {
				t.Fatal(err)
			}
		}
		later := time.Now().Add(sessionIdle - time.Hour)
		if valid, err := database.UseBrowserSession(t.Context(), verifier, later, later); err != nil || !valid {
			t.Errorf("signed out after %s: %v", name, err)
		}
	}
}
