package server

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/TKrisee/slop-machine/internal/backup"
	"github.com/TKrisee/slop-machine/internal/store"
)

func TestTheWayFromABackupThroughTheAPI(t *testing.T) {
	database := openStore(t, nil)
	handler := newHandler(t, database, "127.0.0.1:8412")
	cookie := signIn(t, handler)
	const at = "/api/backup/begin"
	apiCall(t, handler, cookie, http.MethodGet, at, "", http.StatusUnprocessableEntity) // no agents run
	handler.Beginning = &backup.Beginning{App: backup.App{Store: database, Data: t.TempDir()}, Context: t.Context()}
	apiCall(t, handler, cookie, http.MethodPost, at, `{"folder":"backups"}`, http.StatusBadRequest)
	for body, want := range map[string]string{`{"folder":` + quoted(t.TempDir()) + `}`: "there are no backups in ", `{"id":"gone"}`: "isn't there any more"} {
		apiCall(t, handler, cookie, http.MethodPost, at, body, http.StatusOK)
		var now backup.Begun
		for now.Doing = "something"; now.Doing != ""; time.Sleep(time.Millisecond) {
			if err := json.Unmarshal(apiCall(t, handler, cookie, http.MethodGet, at, "", http.StatusOK).Body.Bytes(), &now); err != nil {
				t.Fatal(err)
			}
		}
		if !strings.Contains(now.Problem, want) || now.Found == nil {
			t.Errorf("%s: %+v", body, now)
		}
	}

	goesOn := false
	handler.SettingsChanged = func(_ context.Context, patch store.SettingsPatch, _ store.Settings) error {
		goesOn = patch.GoOn
		return nil
	}
	if apiCall(t, handler, cookie, http.MethodPost, "/api/settings", `{"goOn":true}`, http.StatusOK); !goesOn {
		t.Error("the app doesn't hear that it goes on here")
	}
}

func quoted(text string) string {
	data, _ := json.Marshal(text)
	return string(data)
}
