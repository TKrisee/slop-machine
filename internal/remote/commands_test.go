package remote

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/TKrisee/slop-machine/internal/bench"
	"github.com/TKrisee/slop-machine/internal/checks"
	"github.com/TKrisee/slop-machine/internal/mcpproxy"
	"github.com/TKrisee/slop-machine/internal/platform"
	"github.com/TKrisee/slop-machine/internal/runner"
	"github.com/TKrisee/slop-machine/internal/store"
)

const commandKey = "synthetic-command-key"

// TestCommandServer is the made-up command server of the others. It says who
// started it, where it runs and what its key is.
func TestCommandServer(t *testing.T) {
	if os.Getenv("SLOP_TEST_KEY") != commandKey {
		return
	}
	server := mcp.NewServer(&mcp.Implementation{Name: "program", Version: "1"}, nil)
	for name, answer := range map[string]func() string{
		"where": func() string { folder, _ := os.Getwd(); return os.Getenv("SLOP_TEST_ON") + " in " + folder },
		"key":   func() string { return "the key is " + commandKey },
	} {
		server.AddTool(&mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: answer()}}}, nil
		})
	}
	_ = server.Run(context.Background(), &mcp.StdioTransport{})
	os.Exit(0)
}

func commandServer(command string) store.MCPEdit {
	key := commandKey
	return store.MCPEdit{Command: command, Args: []string{"-test.run=^TestCommandServer$"}, Env: map[string]*string{"SLOP_TEST_KEY": &key, "REPOSITORY_KEY": &key}}
}

// starts has a computer start command servers for agents of the main one's.
func (o *office) starts(name string) *[]checks.Request {
	c := o.helper
	var asked []checks.Request
	c.bench.Server = func(req checks.Request, argv, env []string) (*platform.Group, func(), error) {
		c.mu.Lock()
		defer c.mu.Unlock()
		asked = append(asked, req)
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Dir, cmd.Env = req.Worktree, append(os.Environ(), append(env, "SLOP_TEST_ON="+name)...)
		return platform.NewGroup(cmd), func() {}, nil
	}
	c.Close()
	eventually(o.t, "it is gone", func() bool { return !o.main.List()[1].Reachable })
	c.start()
	eventually(o.t, "it is back", func() bool { return o.main.List()[1].Reachable })
	return &asked
}

// A project's command server runs on the computer where its agent works. What
// the operator allows on the main one counts there at each call.
func TestAProjectsCommandServerRunsBesideTheAgent(t *testing.T) {
	t.Parallel()
	o, said := newOffice(t), make(chan string)
	asked := o.starts("helper")
	ids := o.main.use(map[string]store.MCPEdit{"program": commandServer(os.Args[0]), "Editor": commandServer("no-such-program"), "released": commandServer("gitlab:customer/sketch")})
	o.helper.use(map[string]store.MCPEdit{"editor": commandServer(os.Args[0])}) // set up there by hand, so without the main one's
	mode := func(program store.MCPMode) {
		o.allow(map[string]store.MCPRoles{ids["program"]: {Worker: program}, ids["Editor"]: {Worker: store.MCPAll}, ids["released"]: {Worker: store.MCPAll}})
	}
	mode(store.MCPAsk)
	if err := o.main.bench.Store.UpdateMember(t.Context(), store.Member{ID: "worker:3", ProjectID: o.project, Kind: "worker", Name: "Worker 3", State: "running"}); err != nil {
		t.Fatal(err)
	}
	there, tree := o.part()
	place := o.sit(there, tree)
	o.helper.agent = func(a *agent) (any, string) {
		if names := a.tools(); !slices.Equal(names, []string{"editor__key", "editor__where", "program__key", "program__where", "released__key", "released__where"}) {
			t.Errorf("the agent has %q", names)
		}
		said <- a.tool("program__where", nil)
		said <- a.tool("program__key", nil)
		mode(store.MCPOff)
		said <- a.tool("program__where", nil)
		said <- a.tool("editor__where", nil)
		return nil, runner.OutcomeCompleted
	}
	over := make(chan error, 1)
	go func() {
		_, err := o.ask(context.Background(), place, bench.Seat{Member: "worker:3", Needs: []string{"program", "Editor", "released"}}, "Begin", nil)
		over <- err
	}()
	card := o.card()
	if card.Text != "Worker 3 wants to use the tool `where` of the MCP server program." {
		t.Errorf("the card says %q", card.Text)
	}
	o.press(card, "always_allow")
	if text := <-said; text != "helper in "+tree.Path {
		t.Errorf("it runs %s", text)
	}
	o.press(o.card(), "always_allow")
	if text := <-said; strings.Contains(text, commandKey) || !strings.Contains(text, "secrets") {
		t.Errorf("the agent reads %q", text)
	}
	if text := <-said; !strings.Contains(text, "The customer switched program off") {
		t.Errorf("switched off in the middle of the work: %q", text)
	}
	if text := <-said; !strings.HasPrefix(text, " in ") {
		t.Errorf("the other computer's own server: %q", text)
	}
	if err := <-over; err != nil {
		t.Fatal(err)
	}
	if len(*asked) != 2 || slices.ContainsFunc(*asked, func(one checks.Request) bool { return one.Worktree != tree.Path || one.Unfenced || one.UseHomeFolder }) {
		t.Errorf("it was started with %+v", *asked)
	}
}

// A computer where a server doesn't start gets no work that needs it, until it
// may start there. What runs it is installed first.
func TestAServerThatDoesntStartOnAnotherComputer(t *testing.T) {
	t.Parallel()
	o := newOffice(t)
	started := o.starts("helper")
	var installed []string
	o.helper.install = func(_ context.Context, program string) error {
		installed = append(installed, program)
		return errors.New("there is none for this computer")
	}
	path := filepath.Join(t.TempDir(), "only-on-the-main-one")
	ids := o.main.use(map[string]store.MCPEdit{"packaged": commandServer("no-such-program"), "own": commandServer(path),
		"quits": {Command: os.Args[0], Args: []string{"-test.run=^TestCommandServer$"}}})
	o.allow(map[string]store.MCPRoles{ids["packaged"]: {Worker: store.MCPAll}, ids["own"]: {Worker: store.MCPAll}, ids["quits"]: {Worker: store.MCPAll}})
	there, tree := o.part()
	place := o.sit(there, tree)
	for server, why := range map[string]string{"packaged": "there is none for this computer", "own": "only-on-the-main-one"} {
		_, err := place.Open(t.Context(), bench.Seat{Role: "worker", Needs: []string{server}})
		if start := (*mcpproxy.StartError)(nil); !errors.As(err, &start) || start.Server != server || !strings.Contains(err.Error(), why) {
			t.Errorf("%s: %v", server, err)
		}
	}
	if !slices.Equal(installed, []string{"no-such-program@1.2"}) {
		t.Errorf("it installed %q", installed)
	}
	if now := o.main.View().Computers[1].NoServers; !slices.Equal(now, []string{"own", "packaged"}) || len(o.main.List()[1].Broken) != 2 || !slices.IsSorted(o.main.List()[1].Broken) {
		t.Errorf("the page says %q", now)
	}
	// An agent that can do without them doesn't try them again. One that didn't
	// start for the first of these agents isn't tried for the next.
	*started, installed = nil, nil
	o.helper.agent = func(a *agent) (any, string) {
		if names := a.tools(); len(names) != 0 {
			t.Errorf("the agent has %q", names)
		}
		return nil, runner.OutcomeCompleted
	}
	for range 2 {
		if _, err := o.ask(t.Context(), place, bench.Seat{Member: "worker:3"}, "Begin", nil); err != nil {
			t.Fatal(err)
		}
	}
	next, err := place.Open(t.Context(), bench.Seat{Role: "worker", Member: "worker:3"})
	if err != nil {
		t.Fatal(err)
	}
	if got := o.main.commands(next.(*channel).at, nil); len(got) != 0 {
		t.Errorf("the next agent's session tries %q again", got)
	}
	if err := bench.Close(next); err != nil {
		t.Fatal(err)
	}
	if len(*started) != 1 || installed != nil || !slices.Contains(o.main.View().Computers[1].NoServers, "quits") {
		t.Errorf("it started %+v and installed %q; the page says %q", *started, installed, o.main.View().Computers[1].NoServers)
	}
	if _, err := place.Open(t.Context(), bench.Seat{Role: "worker", Needs: []string{"own"}}); !errors.As(err, new(*mcpproxy.StartError)) || !strings.Contains(err.Error(), "a short while ago") {
		t.Errorf("an agent that can't do without it: %v", err)
	}
	// Once the customer has changed its command, nobody knows whether it starts.
	if _, err := o.main.bench.Store.SaveMCPServers(t.Context(), ids["own"], map[string]store.MCPEdit{"own": commandServer("another-program")}); err != nil {
		t.Fatal(err)
	}
	o.main.update()
	if now := o.main.View().Computers[1].NoServers; !slices.Equal(now, []string{"packaged", "quits"}) {
		t.Errorf("after the change the page says %q", now)
	}
	level := store.AccessHigh
	if _, err := o.helper.bench.Store.UpdateSettingsWithCatalog(t.Context(), store.SettingsPatch{WorkAccess: &level}, nil); err != nil {
		t.Fatal(err)
	}
	eventually(t, "they may start there now", func() bool {
		if _, helper := o.helper.ends(); helper != nil {
			helper.tellAbout()
		}
		return len(o.main.List()[1].Broken) == 0
	})
}
