package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/TKrisee/slop-machine/internal/store"
)

func TestProjectInteractionHTTP(t *testing.T) {
	database := openStore(t, nil)
	project, channel, err := database.CreateProject(t.Context(), "", store.ProjectInput{Name: "Project", Folder: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	handler := newHandler(t, database, "127.0.0.1:8412")
	cookie := signIn(t, handler)
	get := func(path string, status int) *httptest.ResponseRecorder {
		t.Helper()
		return apiCall(t, handler, cookie, http.MethodGet, path, "", status)
	}
	post := func(path string, data any, status int) *httptest.ResponseRecorder {
		t.Helper()
		raw, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		return apiCall(t, handler, cookie, http.MethodPost, path, string(raw), status)
	}
	output := func(out *httptest.ResponseRecorder, key string, dst any) {
		t.Helper()
		var envelope map[string]json.RawMessage
		if err := json.Unmarshal(out.Body.Bytes(), &envelope); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(envelope[key], dst); err != nil {
			t.Fatal(err)
		}
	}
	question, err := database.SaveQuestion(t.Context(), store.QuestionInput{
		ChannelID: channel.ID, ClientID: "ask-1", Question: "Choose an aisle?", Blocking: true,
		Options: []store.QuestionOption{{ID: "aisle", Label: "Group by aisle"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	var item store.InboxItem
	output(post("/api/inbox", map[string]any{"id": question.ID}, 200), "item", &item)
	if item.Unread || item.Resolved {
		t.Fatalf("opening a question resolved it: %+v", item)
	}
	post("/api/answer", map[string]any{"messageId": question.ID, "clientId": "answer", "optionId": "wrong"}, 400)
	var answer store.Message
	output(post("/api/answer", map[string]any{"messageId": question.ID, "clientId": "answer", "optionId": "aisle"}, 200), "message", &answer)
	if answer.Action == nil || answer.Action.Kind != store.ChoiceAction || answer.Text != "Group by aisle" {
		t.Fatalf("the press isn't a message to the Lead: %+v", answer)
	}
	output(post("/api/inbox", map[string]any{"id": question.ID}, 200), "item", &item)
	if !item.Resolved {
		t.Fatal("the answer did not clear Inbox")
	}
	var upload bytes.Buffer
	form := multipart.NewWriter(&upload)
	if err := form.WriteField("channelId", channel.ID); err != nil {
		t.Fatal(err)
	}
	file, err := form.CreateFormFile("file", "inventory.csv")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := io.WriteString(file, "item,aisle\napple,1\n"); err != nil {
		t.Fatal(err)
	}
	if err := form.Close(); err != nil {
		t.Fatal(err)
	}
	uploadRequest := httptest.NewRequest(http.MethodPost, "http://"+handler.Host+"/api/attachments", &upload)
	uploadRequest.Header.Set("Origin", "http://"+handler.Host)
	uploadRequest.Header.Set("Content-Type", form.FormDataContentType())
	uploadRequest.AddCookie(cookie)
	uploaded := httptest.NewRecorder()
	handler.ServeHTTP(uploaded, uploadRequest)
	var attachment store.Attachment
	output(uploaded, "attachment", &attachment)
	if attachment.Kind != "csv" {
		t.Fatalf("incorrect attachment kind: %+v", attachment)
	}
	var message store.Message
	output(post("/api/send", store.SendInput{ClientID: "file", ChannelID: channel.ID, Text: "Inventory", AttachmentIDs: []string{attachment.ID}}, 200), "message", &message)
	if len(message.Attachments) != 1 {
		t.Fatal("attachment was not linked atomically")
	}
	post("/api/send", store.SendInput{ClientID: "reuse", ChannelID: channel.ID, AttachmentIDs: []string{attachment.ID}}, 404)
	if got := get(attachment.URL, 200); got.Body.String() != "item,aisle\napple,1\n" || !strings.Contains(got.Header().Get("Content-Disposition"), "inventory.csv") {
		t.Fatalf("wrong attachment payload %q %v", got.Body, got.Header())
	}
	var hits []store.SearchHit
	output(get("/api/search?q=inventory.csv", 200), "hits", &hits)
	if len(hits) != 1 || hits[0].File != "inventory.csv" || hits[0].MessageID != message.ID {
		t.Fatalf("wrong file search hits: %+v", hits)
	}
	post("/api/pin", map[string]any{"messageId": message.ID, "on": true}, 200)
	var pins []store.Message
	output(get("/api/messages?channel="+channel.ID+"&pinned=1", 200), "messages", &pins)
	if len(pins) != 1 || !pins[0].Pinned {
		t.Fatalf("wrong pins: %+v", pins)
	}
	post("/api/react", map[string]any{"messageId": message.ID, "emoji": "👍", "on": true}, 200)
	woken := 0 // an agent may have the message
	handler.WakeProjects = func() { woken++ }
	output(post("/api/edit", map[string]any{"messageId": message.ID, "text": "Edited inventory"}, 200), "message", &message)
	if message.Edited == nil || !slices.Equal(message.Reactions, []store.Reaction{{Emoji: "👍"}}) {
		t.Fatalf("edit/reaction not projected: %+v", message)
	}
	post("/api/read", map[string]any{"channelId": channel.ID, "seq": message.Seq}, 200)
	var unread store.Channel
	output(post("/api/unread", map[string]any{"messageId": message.ID}, 200), "channel", &unread)
	if unread.LastReadSeq != message.Seq-1 || unread.Unread != 1 {
		t.Fatalf("wrong unread cursor: %+v", unread)
	}
	if post("/api/delete", map[string]any{"messageId": message.ID}, 200); woken != 2 {
		t.Fatalf("an edit and a deletion wake the engine %d times", woken)
	}
	get(attachment.URL, 404)
	post("/api/settings", map[string]any{"storage": map[string]any{"freeGB": 100}}, 400)
	projects := filepath.Join(t.TempDir(), "synthetic-projects-choice")
	post("/api/settings", map[string]any{"workerLimit": 2, "projectsDir": projects}, 200)
	post("/api/project", map[string]any{"projectId": project.ID, "modelOverrides": map[string]any{"worker": map[string]any{"provider": "claude", "model": "", "effort": "medium"}}}, 400)
	persisted, err := database.Snapshot(t.Context())
	if err != nil || persisted.Settings.WorkerLimit != 2 || persisted.Settings.ProjectsDir != projects {
		t.Fatalf("settings were not persisted: %+v %v", persisted.Settings, err)
	}
	// A login entry the system refuses is saved but reported.
	handler.SettingsChanged = func(context.Context, store.SettingsPatch, store.Settings) error {
		return errors.New("the system refused the login entry")
	}
	if refused := post("/api/settings", map[string]any{"startOnLogin": false}, 503); !strings.Contains(refused.Body.String(), "Preference saved. The system change could not be applied.") {
		t.Fatalf("a refused system change was not reported: %s", refused.Body.String())
	}
	if saved, err := database.Settings(t.Context()); err != nil || saved.StartOnLogin {
		t.Fatalf("the refused preference was not saved: %+v %v", saved.StartOnLogin, err)
	}
	if handler.SettingsChanged = nil; persisted.Settings.DebugLogs {
		t.Fatal("the debug logs are on without anyone asking")
	}
	handler.SettingsChanged = func(_ context.Context, patch store.SettingsPatch, settings store.Settings) error {
		if patch.DebugLogs == nil || !settings.DebugLogs {
			t.Errorf("the app hears of %+v", patch)
		}
		handler.SettingsChanged = nil
		return nil
	}
	if post("/api/settings", map[string]any{"debugLogs": true}, 200); handler.SettingsChanged != nil {
		t.Fatal("the app never heard that the debug logs go on")
	}
	handler.RuntimeView = func(context.Context) store.RuntimeView {
		return store.RuntimeView{LoginFails: true, Providers: []store.ProviderStatus{
			{Provider: "codex", Installed: true, Models: []store.ProviderModel{{ID: "gpt-6.1-terra", Efforts: []string{"low", "medium"}}, {ID: "catalog-default", IsDefault: true, Efforts: []string{"low", "medium", "high"}}}},
		}}
	}
	var configured store.Settings
	output(post("/api/settings", map[string]any{"profile": "budget", "profiles": map[string]any{
		"budget": map[string]any{"models": []string{"codex:gpt-6.1-terra"}, "leadEffort": "low", "leadModel": "codex:gpt-6.1-terra", "cheapModel": "codex:gpt-6.1-terra"},
	}}, 200), "settings", &configured)
	if !configured.LoginFails {
		t.Error("the page is not told that the app can't start by itself")
	}
	if configured.Profile != "budget" || configured.Profiles["budget"].CheapModel != "codex:gpt-6.1-terra" ||
		configured.Profiles["budget"].LeadModel != "codex:gpt-6.1-terra" || configured.Profiles["budget"].LeadModelAuto ||
		configured.Profiles["balanced"].LeadModel != "codex:catalog-default" || !configured.Profiles["balanced"].LeadModelAuto {
		t.Fatalf("missing effective profiles: %+v", configured.Profiles)
	}
	post("/api/settings", map[string]any{"profiles": map[string]any{"budget": map[string]any{"models": []string{"codex:invented"}}}}, 400)
	output(post("/api/settings", map[string]any{"profiles": map[string]any{"budget": map[string]any{"cheapModel": ""}}}, 200), "settings", &configured)
	if configured.Profiles["budget"].CheapModel != "codex:gpt-6.1-terra" || !configured.Profiles["budget"].CheapModelAuto || configured.Profiles["budget"].LeadModelAuto || configured.Profiles["budget"].LeadEffort != "low" {
		t.Fatalf("partial patch lost prior fields: %+v", configured.Profiles)
	}
	post("/api/settings", map[string]any{"profiles": map[string]any{"budget": map[string]any{"leadModel": "codex:catalog-default"}}}, 400)
	if rejected := post("/api/settings", map[string]any{"profiles": map[string]any{"budget": map[string]any{"models": []string{"codex:catalog-default"}}}}, 400); !strings.Contains(rejected.Body.String(), "Switch the Lead model") {
		t.Fatal("missing lead-switch guidance")
	}
	output(post("/api/settings", map[string]any{"profiles": map[string]any{"budget": map[string]any{"leadModel": "", "models": []string{"codex:catalog-default"}}}}, 200), "settings", &configured)
	budget := configured.Profiles["budget"]
	if budget.LeadModel != "codex:catalog-default" || !budget.LeadModelAuto || len(budget.Models) != 1 || budget.Models[0] != "codex:catalog-default" {
		t.Fatalf("explicit reset failed: %+v", budget)
	}
	var workspace store.Project
	req := map[string]any{"projectId": project.ID, "access": "high"}
	output(post("/api/project", req, 200), "project", &workspace)
	if workspace.Access != store.AccessHigh {
		t.Fatal("operator workspace switch was not applied")
	}
	post("/api/project", map[string]any{"projectId": project.ID, "warmFolders": []any{}}, 400)
	saved, err := database.ProjectWorkspace(t.Context(), project.ID)
	if err != nil || saved.Access != store.AccessHigh {
		t.Fatalf("invalid update affected workspace: %+v %v", saved, err)
	}
	var access store.Project
	for _, level := range []string{"full", "medium", "low"} {
		output(post("/api/project", map[string]any{"projectId": project.ID, "access": level}, 200), "project", &access)
		if name, _ := access.Access.MarshalText(); string(name) != level {
			t.Fatalf("wanted access %s: %s", level, name)
		}
	}
	post("/api/project", map[string]any{"projectId": project.ID, "access": "everything"}, 400)

	var changed store.Project
	output(post("/api/project", map[string]any{"projectId": project.ID, "profile": "all_in"}, 200), "project", &changed)
	if changed.Profile != "all_in" {
		t.Fatalf("project profile was not applied: %+v", changed)
	}
	changed = store.Project{}
	output(post("/api/project", map[string]any{"projectId": project.ID, "profile": nil}, 200), "project", &changed)
	if changed.Profile != "" {
		t.Fatalf("project profile did not clear: %+v", changed)
	}
	effective, err := database.ProjectProfile(t.Context(), project.ID)
	if err != nil || effective != "budget" {
		t.Fatalf("project did not inherit budget: %s %v", effective, err)
	}

	handler.StartPort = store.DefaultPort
	var ports store.Settings
	output(get("/api/snapshot", 200), "settings", &ports)
	if ports.Port != store.DefaultPort || ports.ActivePort != 8412 || ports.StartPort != store.DefaultPort {
		t.Fatalf("default/actual port: %+v", ports)
	}
	post("/api/settings", map[string]any{"activePort": 49000}, 400)
	post("/api/settings", map[string]any{"startPort": 49000}, 400)
	for _, bad := range []any{1023, 65536, 1024.5} {
		post("/api/settings", map[string]any{"port": bad}, 400)
	}
	output(post("/api/settings", map[string]any{"port": 49000}, 200), "settings", &ports)
	if ports.Port != 49000 || ports.ActivePort != 8412 || ports.StartPort != store.DefaultPort {
		t.Fatalf("preference changed actual listener: %+v", ports)
	}
	output(post("/api/settings", map[string]any{"workerLimit": 3}, 200), "settings", &ports)
	if ports.Port != 49000 || ports.ActivePort != 8412 || ports.StartPort != store.DefaultPort {
		t.Fatalf("unrelated save changed ports: %+v", ports)
	}
	stored, err := database.Settings(t.Context())
	if err != nil || stored.Port != 49000 || stored.ActivePort != 0 || stored.StartPort != 0 {
		t.Fatalf("runtime port leaked to storage: %+v %v", stored, err)
	}

	// No project engine is connected. A button or a manual switch must
	// settle the question before the HTTP request returns.
	if err := database.SetProjectProgress(t.Context(), project.ID, store.ProjectProgress{Status: "running", StatusText: "Working", Rev: 1}); err != nil {
		t.Fatal(err)
	}
	ask := func(kind string) store.Message {
		t.Helper()
		card, err := database.SaveQuestion(t.Context(), store.QuestionInput{
			ChannelID: channel.ID, ClientID: "ask-" + kind, Question: "Allow project setting?",
			Permission: &store.PermissionRequest{Kind: kind, ProjectID: project.ID},
			Options:    []store.QuestionOption{{ID: "allow_permission", Label: "Allow"}, {ID: "decline_permission", Label: "Not now"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return card
	}
	home, full := ask("useHomeFolder"), ask("fullAccess")
	press := map[string]any{"messageId": home.ID, "clientId": "allow-home", "optionId": "allow_permission"}
	output(post("/api/answer", press, 200), "message", &answer)
	if answer.Action == nil || answer.Action.SourceMessageID != home.ID || !ask("useHomeFolder").Card.PermissionGranted {
		t.Fatal("button did not immediately settle its card")
	}
	if current, err := database.ProjectWorkspace(t.Context(), project.ID); err != nil || current.Access != store.AccessHigh {
		t.Fatal("button did not immediately set exactly the chosen project setting")
	}
	select {
	case <-database.ProjectAccessChanges(): // earlier manual settings are coalesced
	default:
	}
	post("/api/project", map[string]any{"projectId": project.ID, "access": "full"}, 200)
	select {
	case <-database.ProjectAccessChanges():
	default:
		t.Fatal("manual settings grant did not wake the project scheduler")
	}
	if !ask("fullAccess").Card.PermissionGranted {
		t.Fatal("manual settings grant did not settle the matching card")
	}
	post("/api/project", map[string]any{"projectId": project.ID, "access": "low"}, 200)
	post("/api/answer", map[string]any{"messageId": full.ID, "clientId": "late-full", "optionId": "allow_permission"}, 400)
}

// The operator connects two projects in the settings or on the card, and what waited on
// it reaches the other project at once.
func TestTheOperatorConnectsProjects(t *testing.T) {
	database := openStore(t, nil)
	var ids []string
	for _, name := range []string{"Flower shop", "Sign maker"} {
		project, _, err := database.CreateProject(t.Context(), "", store.ProjectInput{Name: name, Folder: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, project.ID)
	}
	handler, woken := newHandler(t, database, "127.0.0.1:8413"), 0
	handler.WakeProjects = func() { woken++ }
	cookie := signIn(t, handler)
	settings := func(pairs string, status int) string {
		t.Helper()
		return apiCall(t, handler, cookie, http.MethodPost, "/api/settings", `{"connectedProjects":`+pairs+`}`, status).Body.String()
	}
	pair := fmt.Sprintf("[%q,%q]", ids[0], ids[1])
	if out := settings("["+pair+","+pair+"]", http.StatusOK); !strings.Contains(out, `"connectedProjects":[`+pair+`]`) {
		t.Fatalf("connected: %s", out)
	}
	settings(fmt.Sprintf("[[%q,%q]]", ids[0], ids[0]), http.StatusBadRequest)
	settings(fmt.Sprintf("[[%q,%q]]", ids[0], "gone"), http.StatusNotFound)
	if out := settings("[]", http.StatusOK); !strings.Contains(out, `"connectedProjects":[]`) {
		t.Fatalf("not connected: %s", out)
	}

	asked, _, err := database.Post(t.Context(), store.ChatPost{ProjectID: ids[0], From: "lead:" + ids[0], To: "Lead of Sign maker", Text: "How wide is the sign?"})
	if err != nil {
		t.Fatal(err)
	}
	messages, err := database.FilterMessages(t.Context(), asked.ChannelID, "", false, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	card := messages[len(messages)-1].ID
	apiCall(t, handler, cookie, http.MethodPost, "/api/answer", fmt.Sprintf(`{"messageId":%q,"clientId":"yes","optionId":"allow_permission"}`, card), http.StatusOK)
	if pending, err := database.PendingProjectInputs(t.Context()); err != nil || len(pending) != 1 || woken != 1 {
		t.Fatalf("waiting: %+v %v, the engine was woken %d times", pending, err, woken)
	}
}
