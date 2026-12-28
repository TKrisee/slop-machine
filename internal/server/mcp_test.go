package server

import (
	"encoding/json"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/TKrisee/slop-machine/internal/credential"
	"github.com/TKrisee/slop-machine/internal/credential/credentialtest"
	"github.com/TKrisee/slop-machine/internal/store"
)

// The press on a call's card settles it without a message, and Settings changes
// what was decided for good.
func TestTheOperatorDecidesAboutATool(t *testing.T) {
	db := openStore(t, credential.New(credentialtest.New(), t.TempDir()))
	ctx := t.Context()
	project, chat, err := db.CreateProject(ctx, "", store.ProjectInput{Name: "Project", Folder: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveMCPServers(ctx, "", map[string]store.MCPEdit{"board": {URL: "https://board.example.test"}}); err != nil {
		t.Fatal(err)
	}
	handler := newHandler(t, db, "127.0.0.1:8412")
	cookie := signIn(t, handler)
	servers, err := db.MCPPermissionServers(ctx, project.ID)
	if err != nil {
		t.Fatal(err)
	}
	board := servers[0]
	apiCall(t, handler, cookie, "POST", "/api/project", `{"projectId":"`+project.ID+`","mcpServers":{"`+board.ID+`":{"lead":"ask"}}}`, 200)
	apiCall(t, handler, cookie, "POST", "/api/project", `{"projectId":"`+project.ID+`","mcpServers":{"`+board.ID+`":{"lead":true}}}`, 400)
	may := make(chan store.ToolAnswer, 1)
	go func() {
		answer, err := db.MayCall(ctx, store.ToolCall{ProjectID: project.ID, Role: "lead", ServerID: board.ID, Revision: board.Revision, Server: board.Name, Tool: "add"})
		if err != nil {
			t.Error(err)
		}
		may <- answer
	}()
	var card store.Message
	for card.ID == "" {
		cards, err := db.WaitingCalls(ctx, chat.ID)
		if err != nil {
			t.Fatal(err)
		} else if len(cards) == 1 {
			card = cards[0]
		}
	}
	apiCall(t, handler, cookie, "POST", "/api/answer", `{"messageId":"`+card.ID+`","clientId":"1","optionId":"always_allow"}`, 200)
	if answer := <-may; answer != store.ToolAllowed {
		t.Fatalf("the agent hears %q", answer)
	}
	decided := func(body string, status int, want ...store.ToolDecision) {
		t.Helper()
		if body != "" {
			apiCall(t, handler, cookie, "POST", "/api/project/tool", `{"projectId":"`+project.ID+`","server":"`+board.ID+`",`+body+`}`, status)
		}
		settings, err := db.Settings(ctx)
		if err != nil || !slices.Equal(settings.ProjectTools[project.ID], want) {
			t.Fatalf("after %s: %+v %v", body, settings.ProjectTools, err)
		}
	}
	add := store.ToolDecision{Server: board.ID, Role: "lead", Tool: "add", Allow: true}
	decided("", 0, add)
	decided(`"role":"reviewer","tool":"add","allow":true`, 400, add)
	never := add
	never.Allow = false
	decided(`"role":"lead","tool":"add","allow":false`, 200, never)
	decided(`"role":"lead","tool":"add","allow":null`, 200)
}

func TestMCPRegistryProjectSwitchesAndCredentialEdits(t *testing.T) {
	vault := credentialtest.New()
	db := openStore(t, credential.New(vault, t.TempDir()))
	ctx := t.Context()
	project, _, err := db.CreateProject(ctx, "", store.ProjectInput{Name: "Project", Folder: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	handler := newHandler(t, db, "127.0.0.1:8412")
	cookie := signIn(t, handler)
	call := func(method, path, body string, status int) *httptest.ResponseRecorder {
		t.Helper()
		out := apiCall(t, handler, cookie, method, path, body, status)
		if strings.Contains(out.Body.String(), "secret-example") {
			t.Fatalf("%s %s returned a secret", method, path)
		}
		return out
	}
	const registry = "/api/mcp/servers"
	vault.Before = func(string, string, []byte) error { return credential.ErrUnavailable }
	locked := call("POST", registry, `{"mcpServers":{"locked":{"url":"https://fixture.example.test","headers":{"Authorization":"secret-example"}}}}`, 503)
	if !strings.Contains(locked.Body.String(), "MCP credentials are locked") {
		t.Fatal("secret-bearing save did not explain the locked credential store")
	}
	call("POST", registry, `{"mcpServers":{"public":{"url":"https://fixture.example.test"}}}`, 200)
	public, err := db.MCPServers(ctx)
	if err != nil || len(public) != 1 || public[0].Name != "public" {
		t.Fatal("locked secret save persisted or secret-free server was blocked")
	}
	call("POST", registry+"/remove", `{"id":"`+public[0].ID+`"}`, 200)
	vault.Before = nil
	call("POST", registry, `{"mcpServers":{"bad":{"url":"https://user:secret-example@example.test"}}}`, 400)
	added := call("POST", registry, `{"mcpServers":{"toolbox":{"command":"helper","args":["run"],"env":{"TOKEN":"secret-example-1"}}}}`, 200)
	var view struct{ Servers []store.MCPDescriptor }
	if err := json.Unmarshal(added.Body.Bytes(), &view); err != nil || len(view.Servers) != 1 {
		t.Fatalf("registry view not returned: %v", err)
	}
	server := view.Servers[0]
	if server.ID == "" || server.Transport != "stdio" || strings.Join(server.EnvKeys, ",") != "TOKEN" {
		t.Fatal("missing sanitized registry fields")
	}
	config := func(role string) (map[string]store.MCPRuntimeServer, string) {
		t.Helper()
		catalog, rev, err := db.MCPRuntimeCatalog(ctx, project.ID, role)
		if err != nil {
			t.Fatal(err)
		}
		records := map[string]store.MCPRuntimeServer{}
		for name, def := range catalog {
			if records[name], err = db.ResolveMCPRuntime(ctx, project.ID, role, def.ID, def.Revision); err != nil {
				t.Fatal(err)
			}
		}
		return records, rev
	}
	if records, _ := config("lead"); len(records) != 0 {
		t.Fatal("new MCP server is enabled by default")
	}
	projectBody := `{"projectId":"` + project.ID + `"`
	call("POST", "/api/project", projectBody+`,"mcpServers":{"`+server.ID+`":{"lead":"all"}}}`, 200)
	if records, _ := config("worker"); len(records) != 0 {
		t.Fatal("lead switch also enabled workers")
	}
	if records, _ := config("lead"); records["toolbox"].Env["TOKEN"] != "secret-example-1" {
		t.Fatal("enabled runtime did not receive configured secret")
	}
	call("POST", "/api/project", projectBody+`,"profile":"balanced"}`, 200)
	if records, _ := config("lead"); len(records) != 1 {
		t.Fatal("unrelated override lost switch")
	}
	edit := `{"id":"` + server.ID + `","mcpServers":{"toolbox":{"command":"helper",`
	call("POST", registry, edit+`"args":["run"]}}}`, 200)
	if records, _ := config("lead"); records["toolbox"].Env["TOKEN"] != "secret-example-1" {
		t.Fatal("omitted secret was lost")
	}
	_, initialRev := config("lead")
	call("POST", registry, edit+`"args":["other"]}}}`, 400)
	if _, rev := config("lead"); rev != initialRev {
		t.Fatal("rejected destination changed live config")
	}
	call("POST", registry, edit+`"args":["run"],"env":{"TOKEN":"secret-example-rotation"}}}}`, 200)
	if records, _ := config("lead"); records["toolbox"].Env["TOKEN"] != "secret-example-rotation" {
		t.Fatal("same-target rotation lost the existing project grant")
	}
	seq, err := db.Sequence(ctx)
	if err != nil {
		t.Fatal(err)
	}
	wake := db.EventsChanged()
	call("POST", registry, edit+`"args":["other"],"env":{"TOKEN":"secret-example-2"}}}}`, 200)
	if records, _ := config("lead"); len(records) != 0 {
		t.Fatal("target edit kept the prior grant")
	}
	select {
	case <-wake:
	default:
		t.Fatal("target edit did not notify event readers")
	}
	events, err := db.Events(ctx, seq, 10)
	if err != nil || len(events) == 0 || events[0].Type != "project.updated" {
		t.Fatalf("target edit did not emit project change: %v", err)
	}
	var changed store.Project
	if err := json.Unmarshal(events[0].Data, &changed); err != nil || changed.ID != project.ID || len(changed.MCPServers) != 0 {
		t.Fatal("project event did not reflect cleared grants")
	}
	afterEdit := call("GET", "/api/snapshot", "", 200)
	if strings.Contains(afterEdit.Body.String(), server.ID) {
		t.Fatal("snapshot still shows a revoked grant")
	}
	call("POST", "/api/project", projectBody+`,"mcpServers":{"`+server.ID+`":{"lead":"all"}}}`, 200)
	if records, _ := config("lead"); records["toolbox"].Env["TOKEN"] != "secret-example-2" {
		t.Fatal("fresh credentials did not replace the old definition after explicit reapproval")
	}
	call("POST", registry, edit+`"args":["other"],"env":{"TOKEN":null}}}}`, 200)
	if records, _ := config("lead"); len(records["toolbox"].Env) != 0 {
		t.Fatal("explicit null did not remove the secret")
	}

	before := call("GET", "/api/snapshot", "", 200)
	if !strings.Contains(before.Body.String(), server.ID) {
		t.Fatal("project switch did not persist in snapshot")
	}
	call("POST", registry+"/remove", `{"id":"`+server.ID+`"}`, 200)
	if records, _ := config("lead"); len(records) != 0 {
		t.Fatal("deletion left an enabled definition")
	}
	after := call("GET", "/api/snapshot", "", 200)
	if strings.Contains(after.Body.String(), server.ID) {
		t.Fatal("deletion left a project switch")
	}
	call("POST", "/api/project", projectBody+`,"mcpServers":{"`+server.ID+`":{"lead":"all"}}}`, 400)
	for _, target := range []struct{ url, headers string }{
		{"http://mcp.example.test/mcp", ""},
		{"http://mcp.example.test/mcp", `,"headers":{"Authorization":"secret-example"}`},
		{"http://127.0.0.1:8413/mcp", `,"headers":{"Authorization":"secret-example"}`},
		{"http://[::1]:8413/mcp", `,"headers":{"Authorization":"secret-example"}`},
	} {
		call("POST", registry, `{"mcpServers":{"known":{"url":"`+target.url+`"`+target.headers+`}}}`, 200)
		servers, err := db.MCPServers(ctx)
		if err != nil || len(servers) != 1 {
			t.Fatalf("valid HTTP registration failed: %v", err)
		}
		call("POST", registry+"/remove", `{"id":"`+servers[0].ID+`"}`, 200)
	}

}
