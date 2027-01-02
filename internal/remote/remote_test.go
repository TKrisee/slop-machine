package remote

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/TKrisee/slop-machine/internal/bench"
	"github.com/TKrisee/slop-machine/internal/checks"
	"github.com/TKrisee/slop-machine/internal/costprofile"
	"github.com/TKrisee/slop-machine/internal/credential"
	"github.com/TKrisee/slop-machine/internal/credential/credentialtest"
	"github.com/TKrisee/slop-machine/internal/debug"
	"github.com/TKrisee/slop-machine/internal/gittest"
	"github.com/TKrisee/slop-machine/internal/link"
	"github.com/TKrisee/slop-machine/internal/mcpproxy"
	"github.com/TKrisee/slop-machine/internal/platform"
	"github.com/TKrisee/slop-machine/internal/runner"
	"github.com/TKrisee/slop-machine/internal/skills"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

func TestMain(m *testing.M) {
	if asked, code := platform.DriveStep(os.Args[1:]); asked {
		os.Exit(code)
	}
	dropAgain, settled = time.Second, 0
	gittest.Main(m)
}

const grace = 3 * time.Second

// computer is a made-up one with the app on it. Its provider has agents do what
// the test says, and its checks run nothing.
type computer struct {
	*Computers
	t      *testing.T
	cfg    Config
	bench  *bench.Config
	agent  func(*agent) (answer any, outcome string)
	refuse error // what opening a session fails with
	check  func(checks.Request) checks.Result
	// install is what the app's installer does.
	install func(ctx context.Context, program string) error

	mu    sync.Mutex
	opens []runner.SessionOptions

	accounts atomic.Pointer[map[string]link.Account]
}

// uses has Codex work with this account there.
func (c *computer) uses(name string) {
	c.accounts.Store(&map[string]link.Account{"codex": {ID: name}})
}

func newComputer(t *testing.T) *computer {
	t.Helper()
	data := t.TempDir()
	if real, err := filepath.EvalSymlinks(data); err == nil {
		data = real
	}
	vault := credential.New(credentialtest.New(), data)
	db, err := store.Open(filepath.Join(data, "store.sqlite3"), vault)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	git, err := workspace.New(filepath.Join(data, "worktrees"))
	library, skillsErr := skills.Open(data, os.DirFS("testdata/skills"))
	if err := errors.Join(err, skillsErr); err != nil {
		t.Fatal(err)
	}
	proxy := mcpproxy.New(mcpproxy.Config{})
	served := httptest.NewServer(proxy)
	t.Cleanup(func() { served.Close(); _ = proxy.Close() })
	c := &computer{t: t}
	models := []store.ProviderStatus{{Provider: "codex", Models: []store.ProviderModel{{ID: "gpt-main", Efforts: []string{"low", "medium"}, IsDefault: true}}}}
	cost := func(ctx context.Context, projectID string) (costprofile.Policy, error) {
		choice, _ := costprofile.ChoiceOf(ctx)
		return costprofile.New(choice.Name, projectID, choice.Choices, models), nil
	}
	c.bench = &bench.Config{Store: db, Workspaces: git, Skills: library, Runner: provider{c}, Checks: c, Programs: programs{c: c}, CostPolicy: cost, MCPProxy: proxy, MCPProxyURL: served.URL, Places: bench.NewPlaces()}
	c.uses("owner@example.com")
	c.cfg = Config{Vault: vault, Version: "1.0.0", Data: data, Listen: "127.0.0.1:0", Bench: c.bench, Grace: grace,
		Accounts: func(bool) map[string]link.Account { return *c.accounts.Load() }, Disk: func(string) error { return nil }}
	c.start()
	t.Cleanup(func() { c.Close() })
	return c
}

func (c *computer) start() {
	c.t.Helper()
	var err error
	if c.Computers, err = New(context.Background(), c.cfg); err != nil {
		c.t.Fatal(err)
	}
}

// provider is the one that a made-up computer has.
type provider struct{ c *computer }

func (provider) Close() error { return nil }

func (p provider) Open(ctx context.Context, options runner.SessionOptions) (runner.Channel, error) {
	c := p.c
	if cost, _ := costprofile.ChoiceOf(ctx); cost.Name != "balanced" || !cost.SwitchWorkers || cost.Reserve["codex"] != 5 {
		c.t.Errorf("the main computer's choices didn't come: %+v", cost)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.opens = append(c.opens, options)
	return madeUp{c, options}, c.refuse
}

func (c *computer) Run(_ context.Context, request checks.Request) (checks.Result, error) {
	if c.check != nil {
		return c.check(request), nil
	}
	return checks.Result{Command: request.Command, Passed: true, Stdout: "all good"}, nil
}

func (c *computer) RunWorkerCommand(ctx context.Context, request checks.Request) (checks.Result, error) {
	return c.Run(ctx, request)
}

// programs is the installer of a made-up computer.
type programs struct {
	bench.Programs
	c *computer
}

func (programs) Allow(...string) {}

func (programs) Exact(_ context.Context, name string) (string, error) { return name + "@1.2", nil }

func (p programs) Install(ctx context.Context, name string) error { return p.c.install(ctx, name) }

const released = "a server for "

func (programs) Release(_ context.Context, from, key, system string) (string, error) {
	if key != commandKey {
		return "", errors.New("the server's key is missing")
	}
	return fmt.Sprintf("%x", sha256.Sum256([]byte(released+system+" from "+from))), nil
}

func (programs) Archive(context.Context, string) (io.ReadCloser, error) {
	return io.NopCloser(strings.NewReader(released + "a system from gitlab:customer/sketch")), nil
}

func (programs) Unpacked(ctx context.Context, _, key string, release func(ctx context.Context, from, system string) (string, error), fetch func(ctx context.Context, sum, file string) error) (string, error) {
	if key != "" {
		return "", errors.New("the key to the repository left the main computer")
	}
	file, err := os.CreateTemp("", "")
	if err != nil {
		return "", err
	}
	defer os.Remove(file.Name())
	sum, err := release(ctx, "", "a system")
	if err = errors.Join(err, file.Close()); err == nil {
		err = fetch(ctx, sum, file.Name())
	}
	return os.Args[0], err
}

// madeUp is a session of an agent that does what the test says.
type madeUp struct {
	c       *computer
	options runner.SessionOptions
}

type agent struct {
	t       *testing.T
	folder  string
	role    string
	input   string
	steered chan string
	stopped context.Context
	emit    func(runner.Event)
	tool    func(name string, args any) string
	mcp     *mcp.ClientSession // nil without tools
}

func (a *agent) write(name, text string) { gittest.Write(a.t, a.folder, name, text) }

func (s madeUp) Choice() (string, string, string) { return "codex", "made-up", "low" }

func (s madeUp) Close(context.Context) error { return nil }

func (s madeUp) Start(_ context.Context, options runner.TurnOptions) (*runner.Turn, error) {
	stopped, stop := context.WithCancel(context.Background())
	a := &agent{t: s.c.t, folder: s.options.CWD, role: s.options.As, input: options.Input, steered: make(chan string, 8), stopped: stopped}
	turn, send := runner.NewTurn(func(_ context.Context, input string) error {
		a.steered <- input
		return nil
	}, func(context.Context) error { stop(); return nil })
	a.emit = send
	done := func() {}
	if proxy := s.options.MCPProxy; proxy != nil { // the Reviewer has no tools at the lowest access level
		session, err := mcp.NewClient(&mcp.Implementation{Name: "agent", Version: "1"}, nil).Connect(context.Background(),
			&mcp.StreamableClientTransport{Endpoint: proxy.URL, HTTPClient: &http.Client{Transport: signed(proxy.Token)}}, nil)
		if err != nil {
			stop()
			return nil, err
		}
		done, a.mcp = func() { _ = session.Close() }, session
		a.tool = func(name string, args any) string {
			result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
			if err != nil {
				return "error: " + err.Error()
			}
			text := result.Content[0].(*mcp.TextContent).Text
			if result.IsError {
				return "error: " + text
			}
			return text
		}
	}
	go func() {
		defer stop()
		answer, outcome := s.c.agent(a)
		done()
		data, _ := json.Marshal(answer)
		send(runner.Event{Kind: runner.EventFinal, Data: data})
		send(runner.Event{Kind: runner.EventEnd, Outcome: outcome})
	}()
	return turn, nil
}

type signed string

func (s signed) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+string(s))
	return http.DefaultTransport.RoundTrip(r)
}

// office is a main computer with a project of two folders, and one that helps
// it over a cable.
type office struct {
	t             *testing.T
	main, helper  *computer
	cable         *cable
	project, chat string
	folders       []workspace.Checkout
}

func newOffice(t *testing.T) *office { return patientOffice(t, grace) }

// patientOffice has a main computer that bridges breaks of this length.
func patientOffice(t *testing.T, breaks time.Duration) *office {
	t.Helper()
	o := &office{t: t, main: newComputer(t), helper: newComputer(t)}
	o.main.Close()
	o.main.cfg.Grace = breaks
	o.main.start()
	root := t.TempDir()
	for name, files := range map[string]gittest.Files{"game": {"a.txt": "one\n", ".gitignore": "/Finished/\n/cache/\n/built/\n"}, "notes": {"n.txt": "first\n"}} {
		gittest.Repo(t, filepath.Join(root, name), files)
	}
	project, chat, err := o.main.bench.Store.CreateProject(t.Context(), "", store.ProjectInput{Name: "Tool", Folder: filepath.Join(root, "game")})
	if err != nil {
		t.Fatal(err)
	}
	o.project, o.chat = project.ID, chat.ID
	if err := o.main.bench.Store.SaveProjectState(t.Context(), project.ID, nil, []byte(`{}`), &[]store.WarmFolder{{Path: "cache"}}); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"game", "notes"} {
		repo, err := o.main.bench.Workspaces.Attach(t.Context(), filepath.Join(root, name), project.ID)
		if err != nil {
			t.Fatal(err)
		}
		o.folders = append(o.folders, workspace.Checkout{Project: repo, Commit: repo.InitialTip})
	}
	o.pair(o.helper)
	return o
}

// pair has the owner add a computer, over a cable of its own.
func (o *office) pair(helper *computer) {
	o.t.Helper()
	if err := o.main.Add(o.t.Context()); err != nil {
		o.t.Fatal(err)
	}
	shown := o.main.View().Adding
	o.cable = newCable(o.t, shown.Addresses[0])
	role := store.RoleHelper
	if _, err := helper.bench.Store.UpdateSettingsWithCatalog(o.t.Context(), store.SettingsPatch{Role: &role}, nil); err != nil {
		o.t.Fatal(err)
	}
	if err := helper.Join(o.t.Context(), o.cable.Addr().String(), shown.Code); err != nil {
		o.t.Fatal(err)
	}
	o.reachable()
}

// kept is the last of the work in a folder there that is here, or "".
func (o *office) kept(tree workspace.Worktree) string {
	o.t.Helper()
	commit, err := o.main.bench.Workspaces.LastWork(o.t.Context(), o.project, "", &tree)
	if err != nil {
		o.t.Error(err)
	}
	return commit
}

// reachable waits until all of the other computers can take work.
func (o *office) reachable() []bench.Computer {
	o.t.Helper()
	var list []bench.Computer
	eventually(o.t, "the other computer can take work", func() bool {
		list = o.main.List()
		return len(list) > 1 && !slices.ContainsFunc(list, func(c bench.Computer) bool { return !c.Reachable })
	})
	return list
}

func eventually(t *testing.T, what string, done func() bool) {
	t.Helper()
	within(t, 20*time.Second, what, done)
}

func within(t *testing.T, limit time.Duration, what string, done func() bool) {
	t.Helper()
	for end := time.Now().Add(limit); !done(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("not yet: %s", what)
		}
	}
}

// cable is what the two computers are connected with.
type cable struct {
	net.Listener
	to    string
	mu    sync.Mutex
	cut   bool
	conns []net.Conn
}

func newCable(t *testing.T, to string) *cable {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	c := &cable{Listener: listener, to: to}
	t.Cleanup(func() { listener.Close(); c.set(true) })
	go func() {
		for {
			near, err := listener.Accept()
			if err != nil {
				return
			}
			far, err := net.Dial("tcp", to)
			c.mu.Lock()
			if c.cut || err != nil {
				near.Close()
				if far != nil {
					far.Close()
				}
			} else {
				c.conns = append(c.conns, near, far)
				go func() { _, _ = io.Copy(near, far); near.Close() }()
				go func() { _, _ = io.Copy(far, near); far.Close() }()
			}
			c.mu.Unlock()
		}
	}()
	return c
}

func (c *cable) set(cut bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.cut = cut
	for _, conn := range c.conns {
		conn.Close()
	}
	c.conns = nil
}

func (o *office) job() bench.Job {
	return bench.Job{Project: o.project, Part: "one", Folders: o.folders, Warm: true, Seeds: []string{"built"}, Subject: "Part one", Check: "test -s new.txt", TimeLimit: time.Minute}
}

// part makes a part's folder on the other computer.
func (o *office) part() (bench.Bench, workspace.Worktree) {
	o.t.Helper()
	there := o.reachable()[1].Bench
	tree, err := there.Folder(o.t.Context(), o.job())
	if err != nil {
		o.t.Fatal(err)
	}
	return there, tree
}

func (o *office) sit(there bench.Bench, tree workspace.Worktree) bench.Place {
	o.t.Helper()
	place, err := there.Sit(o.t.Context(), o.job(), tree)
	if err != nil {
		o.t.Fatal(err)
	}
	return place
}

// ask has an agent at the place take one turn.
func (o *office) ask(ctx context.Context, place bench.Place, seat bench.Seat, input string, began func(*runner.Turn)) (string, error) {
	o.t.Helper()
	if seat.Role == "" {
		seat.Role = "worker"
	}
	channel, err := place.Open(ctx, seat)
	if err != nil {
		return "", err
	}
	defer func() {
		if err := channel.Close(context.Background()); err != nil {
			o.t.Errorf("close: %v", err)
		}
	}()
	var said string
	err = bench.Turn(ctx, channel, runner.TurnOptions{Input: input}, &said, func(turn *runner.Turn) func() {
		if began != nil {
			began(turn)
		}
		return func() {}
	})
	return said, err
}

func fileIn(t *testing.T, path ...string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(path...))
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestAPartOnAnotherComputer(t *testing.T) {
	t.Parallel()
	o := newOffice(t)
	there, tree := o.part()
	if tree.On != o.main.List()[1].ID || !strings.HasPrefix(tree.Path, o.helper.cfg.Data) || !tree.Project.Equal(o.folders[0].Project) {
		t.Fatalf("%+v", tree)
	}
	place := o.sit(there, tree)
	// The texts name files by their paths on the main computer.
	files := o.main.bench.Store.ProjectDir(o.project)
	plan := "files/7/my plan: v2.txt"
	if runtime.GOOS == "windows" { // no file there has a name that Windows doesn't take
		plan = "files/7/my plan v2.txt"
	}
	gittest.Write(t, files, plan, "the plan")
	packet, _ := json.Marshal(map[string]string{"plan": filepath.Join(files, plan)})
	gittest.Write(t, files, "context.json", string(packet))
	var posted []store.WorkerAttachment
	post := mcpproxy.Internal{Name: "post", Doing: " is writing", InputSchema: map[string]any{"type": "object"}, Timeout: time.Minute, Handle: func(ctx context.Context, args json.RawMessage) (string, error) {
		var in struct{ Files []string }
		err := json.Unmarshal(args, &in)
		read, filesErr := bench.Files(ctx, in.Files)
		if err = errors.Join(err, filesErr); err == nil {
			posted = read
		}
		if _, err := bench.Reader(ctx)("a.txt", 1000); err == nil {
			t.Error("the main computer can read a file that the agent didn't name")
		}
		return "Read " + filepath.Join(files, "files/8/answer.txt"), err
	}}
	gittest.Write(t, files, "files/8/answer.txt", "an answer")
	o.helper.agent = func(a *agent) (any, string) {
		if a.role == "reviewer" {
			a.write("tried.txt", "leftovers")
			return fileIn(t, a.input), runner.OutcomeCompleted
		}
		if strings.HasPrefix(a.input, "Make this picture") {
			return nil, runner.OutcomeFailed
		}
		if strings.Contains(a.input, o.main.cfg.Data) || !strings.HasPrefix(a.input, "Read ") {
			t.Errorf("the text has paths of the main computer: %q", a.input)
		}
		a.write("cache/import.txt", "imported")
		a.write("built/program.txt", "built")
		var packet struct{ Plan string }
		if err := json.Unmarshal([]byte(fileIn(t, strings.TrimPrefix(a.input, "Read "))), &packet); err != nil || fileIn(t, packet.Plan) != "the plan" {
			t.Errorf("%+v %v", packet, err)
		}
		a.write("new.txt", "new")
		a.write("Finished/tool.zip", "packed")
		if said := a.tool("post", map[string]any{"files": []string{"new.txt"}}); fileIn(t, strings.TrimPrefix(said, "Read ")) != "an answer" {
			t.Errorf("the tool said %q", said)
		}
		if said := a.tool("post", map[string]any{"files": []string{filepath.Join(o.main.cfg.Data, "store.sqlite3")}}); !strings.Contains(said, "no such file") {
			t.Errorf("a file of the main computer: %q", said)
		}
		if said := a.tool("make_picture", map[string]any{"prompt": "A cat", "save_as": "cat.png"}); !strings.Contains(said, "then ask again") {
			t.Errorf("the picture's worker didn't begin: %q", said)
		}
		if said := a.tool("run_check", map[string]any{"command": "check it"}); !strings.Contains(said, "Check passed.") {
			t.Errorf("the check said %q", said)
		}
		o.main.mu.Lock()
		here := o.main.attempts[filepath.Base(tree.GitDir)]
		o.main.mu.Unlock()
		here.taking.Lock()
		defer here.taking.Unlock()
		if here.commit == "" {
			t.Error("the agent read how its check went before the main computer had the work")
		}
		return "done", runner.OutcomeCompleted
	}
	var steps []string
	ctx := bench.WithSteps(t.Context(), func(doing string) func() {
		steps = append(steps, doing)
		return func() { steps = append(steps, "") }
	})
	said, err := o.ask(ctx, place, bench.Seat{Tools: []mcpproxy.Internal{post}, Skills: []string{"drawing"}}, "Read "+filepath.Join(files, "context.json"), nil)
	if err != nil || said != "done" {
		t.Fatalf("%q %v", said, err)
	}
	if want := []string{" is writing", "", " is writing", "", " is having a picture made", "", " is trying out the finished work", ""}; !slices.Equal(steps, want) {
		t.Errorf("steps %q", steps)
	}
	if len(posted) != 1 {
		t.Fatalf("%d files came with the message", len(posted))
	}
	if name, data := posted[0].File(); name != "new.txt" || string(data) != "new" {
		t.Errorf("%s: %s", name, data)
	}
	opened := o.helper.opens[0]
	if _, after, found := strings.Cut(opened.DeveloperInstructions, "- drawing: "); !found || !strings.Contains(fileIn(t, strings.SplitN(after, "\n", 2)[0]), "Draw") {
		t.Errorf("the skill isn't there: %s", opened.DeveloperInstructions)
	}

	checked, err := place.Checked(t.Context())
	if err != nil || !checked.Passed || checked.Command != "check it" {
		t.Fatalf("%+v %v", checked, err)
	}
	tree = place.Tree()
	repo := o.folders[0].Project.Folder
	if kept := o.kept(tree); kept != checked.TreeID || gittest.Git(t, repo, "show", kept+":new.txt") != "new" {
		t.Errorf("%q is kept of the work, not %q", kept, checked.TreeID)
	}
	if err := place.Look(t.Context()); err != nil {
		t.Fatal(err)
	}
	changes, err := place.Changes(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if said, err := o.ask(t.Context(), place, bench.Seat{Role: "reviewer"}, changes, nil); err != nil || !strings.Contains(said, "+new") {
		t.Errorf("%q %v", said, err)
	}
	if err := place.PutBack(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(tree.Path, "tried.txt")); !os.IsNotExist(err) {
		t.Errorf("what the reviewer left is still there: %v", err)
	}
	if finished, err := place.Finished(); err != nil || len(finished) != 1 {
		t.Errorf("%q %v", finished, err)
	}
	handed, err := there.HandOver(t.Context(), tree, "Tool")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(handed.Folder, repo) || fileIn(t, handed.Folder, "tool.zip") != "packed" {
		t.Error("the packed file is another one")
	}
	if err := there.Finish(t.Context(), tree); err != nil {
		t.Fatal(err)
	}
	if kept := o.kept(tree); kept != "" {
		t.Error("combined work is still kept")
	}
	// The next one there begins with what it built, also when it comes at once.
	_, next := o.part()
	o.sit(there, next)
	if fileIn(t, next.Path, "cache/import.txt") != "imported" || fileIn(t, next.Path, "built/program.txt") != "built" {
		t.Error("the next work begins with other warm folders")
	}
	if err := there.Drop(t.Context(), o.project, next); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(tree.GitDir); !os.IsNotExist(err) {
		t.Errorf("the attempt is still here: %v", err)
	}
	eventually(t, "the folder there is gone", func() bool {
		_, err := os.Stat(tree.Path)
		records, _ := os.ReadDir(filepath.Join(o.helper.cfg.Data, "helping", "jobs"))
		return os.IsNotExist(err) && len(records) == 0
	})
	if err := there.Drop(t.Context(), o.project, tree); err != nil {
		t.Error(err)
	}
}

func TestAMessageIntoARunningTurn(t *testing.T) {
	t.Parallel()
	o := newOffice(t)
	there, tree := o.part()
	place := o.sit(there, tree)
	running, finish := make(chan bool), make(chan bool)
	o.helper.check = func(request checks.Request) checks.Result {
		running <- true
		<-finish
		return checks.Result{Command: request.Command, Passed: true}
	}
	o.helper.agent = func(a *agent) (any, string) {
		a.write("new.txt", "new")
		if said := a.tool("run_check", map[string]any{"command": "long"}); !strings.Contains(said, "It still runs") {
			t.Errorf("the message didn't set the check aside: %q", said)
		}
		heard := <-a.steered
		finish <- true
		said := a.tool("run_check", map[string]any{})
		for strings.Contains(said, "It still runs") { // the message is still on its way in
			said = a.tool("run_check", map[string]any{})
		}
		if !strings.Contains(said, "Check passed.") {
			t.Errorf("the check said %q", said)
		}
		return heard, runner.OutcomeCompleted
	}
	var late *runner.Turn
	said, err := o.ask(t.Context(), place, bench.Seat{}, "Begin", func(turn *runner.Turn) {
		late = turn
		go func() {
			<-running
			if err := turn.Steer(t.Context(), "Look at this"); err != nil {
				t.Errorf("steer: %v", err)
			}
		}()
	})
	if err != nil || said != "Look at this" {
		t.Fatalf("%q %v", said, err)
	}
	if err := late.Steer(t.Context(), "Too late"); !errors.Is(err, runner.ErrTurnEnded) {
		t.Errorf("a message after the end: %v", err)
	}
	if _, err := place.Checked(t.Context()); err != nil {
		t.Error(err)
	}
}

func TestStopAndLimitsArrive(t *testing.T) {
	t.Parallel()
	o := newOffice(t)
	there, tree := o.part()
	place := o.sit(there, tree)
	o.helper.agent = func(a *agent) (any, string) {
		if a.input == "Begin" {
			a.write("new.txt", "half")
			<-a.stopped.Done()
			return nil, runner.OutcomeInterrupted
		}
		return nil, runner.OutcomeLimited
	}
	ctx, stop := context.WithCancel(t.Context())
	began := time.Now()
	if _, err := o.ask(ctx, place, bench.Seat{}, "Begin", func(*runner.Turn) { stop() }); !errors.Is(err, context.Canceled) {
		t.Errorf("stopped with %v", err)
	}
	if took := time.Since(began); took > 5*time.Second {
		t.Errorf("a stop took %s", took)
	}
	eventually(t, "the half work is here", func() bool { return o.kept(tree) != "" })
	_, err := o.ask(t.Context(), place, bench.Seat{}, "Again", nil)
	limited := (*bench.OutcomeError)(nil)
	if !errors.As(err, &limited) || limited.Outcome != runner.OutcomeLimited || limited.Provider != "codex" {
		t.Errorf("%+v", err)
	}
	o.helper.refuse = &runner.LimitError{Provider: "codex", Reason: "reached its usage limit", Also: []string{"claude"}}
	_, err = o.ask(t.Context(), place, bench.Seat{}, "Again", nil)
	if limit := (*runner.LimitError)(nil); !errors.As(err, &limit) || limit.Provider != "codex" || len(limit.Also) != 1 {
		t.Errorf("%+v", err)
	}
	// Work that can't be sent isn't done, as the part could go on without it.
	o.helper.refuse = nil
	o.helper.agent = func(a *agent) (any, string) {
		a.write("new.txt", "whole")
		if err := os.Rename(tree.GitDir, tree.GitDir+"-broken"); err != nil {
			t.Error(err)
		}
		return "done", runner.OutcomeCompleted
	}
	if _, err := o.ask(t.Context(), place, bench.Seat{}, "Begin", nil); !errors.As(err, &limited) || limited.Outcome != runner.OutcomeFailed {
		t.Errorf("%v", err)
	}
	if err := os.Rename(tree.GitDir+"-broken", tree.GitDir); err != nil {
		t.Fatal(err)
	}
	// A call of the engine's tools ends with the session.
	called, ended := make(chan bool), make(chan bool)
	wait := mcpproxy.Internal{Name: "wait", InputSchema: map[string]any{"type": "object"}, Timeout: time.Minute, Handle: func(ctx context.Context, _ json.RawMessage) (string, error) {
		close(called)
		<-ctx.Done()
		close(ended)
		return "", ctx.Err()
	}}
	waiting, err := place.Open(t.Context(), bench.Seat{Role: "worker", Tools: []mcpproxy.Internal{wait}})
	if err != nil {
		t.Fatal(err)
	}
	main, session := there.(*away).c.attempts[filepath.Base(tree.GitDir)], waiting.(*channel).session
	go func() {
		_, _ = main.c.tool(context.Background(), main.talk(), call{attemptID: attemptID{main.name}, Session: session, Name: "wait", Args: json.RawMessage(`{}`)})
	}()
	<-called
	if err := waiting.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	<-ended
	// What a command or a crash did to the folder isn't the turn's failure.
	channel, err := place.Open(t.Context(), bench.Seat{Role: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tree.Path, tree.Path+"-away"); err != nil {
		t.Fatal(err)
	}
	var out string
	if err := bench.Turn(t.Context(), channel, runner.TurnOptions{Input: "Begin"}, &out, nil); err == nil || errors.As(err, new(*bench.OutcomeError)) {
		t.Errorf("a turn in a folder that isn't there: %v", err)
	}
}

func TestTheWorkOfTheOthersComesIn(t *testing.T) {
	t.Parallel()
	o := newOffice(t)
	there, tree := o.part()
	place := o.sit(there, tree)
	repo, git := o.folders[0].Project, o.main.bench.Workspaces
	combine := func(files gittest.Files) string {
		t.Helper()
		tip, err := git.InternalTip(t.Context(), repo)
		if err != nil {
			t.Fatal(err)
		}
		gittest.Git(t, repo.Folder, "checkout", "--quiet", "--detach", tip)
		next := gittest.Commit(t, repo.Folder, files)
		if err := git.Advance(t.Context(), repo, tip, next); err != nil {
			t.Fatal(err)
		}
		return next
	}
	if files, conflicts, err := place.Update(t.Context()); err != nil || len(files)+len(conflicts) != 0 {
		t.Fatalf("%q %q %v", files, conflicts, err)
	}
	next := combine(gittest.Files{"others.txt": "theirs"})
	get := mcpproxy.Internal{Name: "get_finished_work", InputSchema: map[string]any{"type": "object"}, Timeout: time.Minute, Handle: func(ctx context.Context, _ json.RawMessage) (string, error) {
		files, _, err := place.Update(ctx)
		return strings.Join(files, " "), err
	}}
	o.helper.agent = func(a *agent) (any, string) {
		if a.input == "Begin" {
			a.write("new.txt", "new")
			if said := a.tool("get_finished_work", map[string]any{}); said != "others.txt" || fileIn(t, a.folder, "others.txt") != "theirs" {
				t.Errorf("%q", said)
			}
			if said := a.tool("run_check", map[string]any{"command": "check it"}); !strings.Contains(said, "Check passed.") {
				t.Errorf("the check said %q", said)
			}
		} else {
			a.write("a.txt", "mine")
		}
		return "done", runner.OutcomeCompleted
	}
	if _, err := o.ask(t.Context(), place, bench.Seat{Tools: []mcpproxy.Internal{get}}, "Begin", nil); err != nil {
		t.Fatal(err)
	}
	if place.Tree().Base != next {
		t.Errorf("the work builds on %s, not %s", place.Tree().Base, next)
	}
	checked, err := place.Checked(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if combined, err := git.Combine(t.Context(), repo, next, place.Tree().Base, checked.TreeID, "Part one"); err != nil || gittest.Git(t, repo.Folder, "show", combined.Commit+":new.txt") != "new" {
		t.Errorf("%+v %v", combined, err)
	}
	if now, err := there.Save(t.Context(), o.job(), tree); err != nil || now.Base != next {
		t.Errorf("a new folder would begin on %s: %v", now.Base, err)
	}
	// The newer commit counts after a restart, too.
	tree = saved(t, place.Tree())
	o.main.cfg.Listen = o.cable.to
	o.main.Close()
	o.main.start()
	there = o.reachable()[1].Bench
	if err := there.Resume(t.Context(), tree); err != nil {
		t.Fatal(err)
	}
	place = o.sit(there, tree)
	if _, err := o.ask(t.Context(), place, bench.Seat{}, "Again", nil); err != nil {
		t.Fatal(err)
	}
	eventually(t, "what was done since has been sent", func() bool { return o.kept(tree) != checked.TreeID })
	combine(gittest.Files{"a.txt": "theirs too\n"})
	if files, conflicts, err := place.Update(t.Context()); err != nil || len(files) != 0 || !slices.Equal(conflicts, []string{"a.txt"}) || place.Tree().Base != next {
		t.Errorf("%q %q %v", files, conflicts, err)
	}
}

// The Lead opens a submodule to a part that has begun: the part goes on in its
// folder and changes that too, also after both apps were started again. Until
// then what a program leaves there keeps none of the work back. A folder that
// has one more submodule goes on with all of it.
func TestASubmoduleIsOpenedToTheWork(t *testing.T) {
	t.Parallel()
	o := newOffice(t)
	folder := filepath.Join(t.TempDir(), "engine")
	gittest.SubmoduleParent(t, folder, "lib", "art")
	repo, err := o.main.bench.Workspaces.Attach(t.Context(), folder, o.project)
	if err != nil {
		t.Fatal(err)
	}
	o.folders = []workspace.Checkout{{Project: repo, Commit: repo.InitialTip, Submodules: []string{"lib"}}}
	there, tree := o.part()
	o.helper.agent = func(a *agent) (any, string) {
		a.write(a.input, "mine\n")
		a.write("lib/cache.bin", "left by a program")
		return "done", runner.OutcomeCompleted
	}
	turn := func(writes string) {
		t.Helper()
		if _, err := o.ask(t.Context(), o.sit(there, tree), bench.Seat{}, writes, nil); err != nil {
			t.Fatal(err)
		}
	}
	turn("new.txt")
	if _, err := os.Stat(filepath.Join(tree.Path, "lib/cache.bin")); len(tree.Writable()) != 0 || !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%+v, %v", tree.Submodules, err)
	}
	tree = saved(t, tree.Allow([]string{"lib"}))
	if err := there.Resume(t.Context(), tree); err != nil {
		t.Fatal(err)
	}
	turn("lib/asset.txt")
	if !slices.Equal(o.sit(there, tree).Tree().Writable(), []string{"lib"}) {
		t.Error("the main computer's own record still has it closed")
	}
	o.helper.Close()
	o.helper.start()
	o.main.cfg.Listen = o.cable.to
	o.main.Close()
	o.main.start()
	there = o.reachable()[1].Bench
	if err := there.Resume(t.Context(), tree); err != nil {
		t.Fatal(err)
	}
	turn("lib/more.txt")
	changed, err := o.main.bench.Workspaces.ChangedFiles(t.Context(), repo, tree.Base, o.kept(tree))
	if want := []string{"lib", "lib/asset.txt", "lib/cache.bin", "lib/more.txt", "new.txt"}; err != nil || !slices.Equal(slices.Sorted(slices.Values(changed)), want) {
		t.Fatalf("the work has %q, not %q: %v", changed, want, err)
	}
	job := o.job()
	gittest.Write(t, tree.Path, ".env", "KEY=1\n")
	if _, err := there.Save(t.Context(), job, tree); !errors.Is(err, workspace.ErrUnsafe) || !strings.Contains(err.Error(), ".env") {
		t.Fatalf("what can't come along: %v", err)
	}
	if err := os.Remove(filepath.Join(tree.Path, ".env")); err != nil {
		t.Fatal(err)
	}
	job.Folders[0].Submodules, job.Writable, job.Commit = []string{"lib", "art"}, []string{"lib"}, o.kept(tree)
	if tree, err = there.Folder(t.Context(), job); err != nil {
		t.Fatal(err)
	}
	for file, want := range map[string]string{"new.txt": "mine\n", "lib/more.txt": "mine\n", "art/asset.txt": "original\n"} {
		if got := fileIn(t, tree.Path, file); got != want {
			t.Errorf("%s in the new folder: %q", file, got)
		}
	}
}

// A plan can cancel a part in the middle of a turn there. What its worker did
// until then comes here before its folder goes, for a later plan that lists it
// again, also when the computer is away at that moment.
func TestWorkOfACancelledTurnComesBeforeItsFolderGoes(t *testing.T) {
	t.Parallel()
	o := newOffice(t)
	working := make(chan bool, 1)
	o.helper.agent = func(a *agent) (any, string) {
		a.write("new.txt", a.input)
		working <- true
		<-a.stopped.Done()
		return nil, runner.OutcomeInterrupted
	}
	var drops bench.Drops
	dropped := func(part, did string, stop func(cancel func()), want error) workspace.Worktree {
		t.Helper()
		there, tree := o.part()
		turn, cancel := context.WithCancel(t.Context())
		defer cancel()
		if _, err := o.ask(turn, o.sit(there, tree), bench.Seat{}, did, func(*runner.Turn) { <-working; stop(cancel) }); !errors.Is(err, want) {
			t.Fatal(err)
		}
		drops.Drop(t.Context(), o.main, there, o.project, part, tree)
		if err := drops.Of(t.Context(), o.main, part); err != nil {
			t.Fatal(err)
		}
		return tree
	}
	gone := func(tree workspace.Worktree) {
		t.Helper()
		eventually(t, "the folder there is gone", func() bool { _, err := os.Stat(tree.Path); return os.IsNotExist(err) })
	}
	comes := func(tree workspace.Worktree, did string) {
		t.Helper()
		if commit := o.kept(tree); commit == "" || gittest.Git(t, tree.Project.Folder, "show", commit+":new.txt") != did {
			t.Fatalf("what the worker did is lost: %q", commit)
		}
	}
	stopped := dropped("p-one", "half", func(cancel func()) { cancel() }, context.Canceled)
	comes(stopped, "half")
	gone(stopped)

	away := dropped("p-two", "more", func(func()) { o.cable.set(true) }, bench.ErrAway) // nobody waits for it
	drops.Leave("p-two")
	o.cable.set(false)
	gone(away)
	if o.kept(away) != "" {
		t.Fatal("it was sent though the part has gone on without it")
	}
	there, tree := o.part()
	if _, err := o.ask(t.Context(), o.sit(there, tree), bench.Seat{}, "later", func(*runner.Turn) { <-working; o.cable.set(true) }); !errors.Is(err, bench.ErrAway) {
		t.Fatal(err)
	}
	drops.Drop(t.Context(), o.main, there, o.project, "p-three", tree)
	o.cable.set(false)
	gone(tree)
	comes(tree, "later")
}

// saved is a tree as the project's state has it after a restart.
func saved(t *testing.T, tree workspace.Worktree) (after workspace.Worktree) {
	t.Helper()
	data, err := json.Marshal(tree)
	if err == nil {
		err = json.Unmarshal(data, &after)
	}
	if err != nil {
		t.Fatal(err)
	}
	return after
}

// The app there installs what the main computer names, in the main one's
// version. That ends with a stop, and with a break that is too long.
func TestAProgramIsInstalledThere(t *testing.T) {
	t.Parallel()
	o := newOffice(t)
	there, tree := o.part()
	o.helper.install = func(_ context.Context, name string) error {
		if name != "engine@1.2" {
			t.Errorf("installs %s", name)
		}
		return nil
	}
	works := o.helper.install
	if err := there.Install(t.Context(), tree, "engine"); err != nil {
		t.Fatal(err)
	}
	// The choice of a computer goes by what it couldn't install.
	not := func(want ...string) {
		t.Helper()
		if now := o.main.List()[1].NoPrograms; !slices.Equal(now, want) {
			t.Errorf("it can't install %q", now)
		}
	}
	o.helper.install = func(context.Context, string) error { return errors.New("not made for this computer") }
	if err := there.Install(t.Context(), tree, "engine"); err == nil || err.Error() != "not made for this computer" {
		t.Fatalf("it fails with %v", err)
	}
	not("engine")
	o.helper.install = works
	if err := there.Install(t.Context(), tree, "engine"); err != nil {
		t.Fatal(err)
	}
	not()
	loads, ended := make(chan bool), make(chan bool)
	o.helper.install = func(ctx context.Context, _ string) error {
		loads <- true
		<-ctx.Done()
		ended <- true
		return ctx.Err()
	}
	fails := func(ctx context.Context, end func(), want error) {
		t.Helper()
		go func() { <-loads; end() }()
		if err := there.Install(ctx, tree, "engine"); !errors.Is(err, want) {
			t.Errorf("%v instead of %v", err, want)
		}
		<-ended
	}
	ctx, stop := context.WithCancel(t.Context())
	fails(ctx, stop, context.Canceled)
	fails(t.Context(), func() { o.cable.set(true) }, bench.ErrAway)
	not() // that says nothing about the program
}

func TestBreaksAndRestarts(t *testing.T) {
	t.Parallel()
	o := newOffice(t)
	there, tree := o.part()
	running := make(chan *agent)
	o.helper.agent = func(a *agent) (any, string) {
		if a.input != "Wait" {
			return fileIn(t, a.folder, "new.txt"), runner.OutcomeCompleted
		}
		running <- a
		select {
		case said := <-a.steered:
			return said, runner.OutcomeCompleted
		case <-a.stopped.Done():
			return nil, runner.OutcomeInterrupted
		}
	}
	// wait has an agent work until it is told to end, or has to.
	wait := func(place bench.Place, meanwhile func(*runner.Turn, *agent)) error {
		_, err := o.ask(t.Context(), place, bench.Seat{}, "Wait", func(turn *runner.Turn) { go func() { meanwhile(turn, <-running) }() })
		return err
	}
	if err := wait(o.sit(there, tree), func(turn *runner.Turn, a *agent) {
		a.write("new.txt", "first")
		o.cable.set(true)
		time.Sleep(grace / 5)
		o.cable.set(false)
		if err := turn.Steer(t.Context(), "Go on"); err != nil {
			t.Errorf("steer: %v", err)
		}
	}); err != nil {
		t.Fatalf("after a short break: %v", err)
	}
	last := o.kept(saved(t, tree))
	if last == "" {
		t.Fatal("the turn ended before its work was here")
	}

	// The next one is too long.
	if err := wait(o.sit(there, tree), func(_ *runner.Turn, a *agent) {
		a.write("new.txt", "second")
		o.cable.set(true)
	}); !errors.Is(err, bench.ErrAway) {
		t.Fatalf("after a long break: %v", err)
	}
	if err := there.Resume(t.Context(), tree); !errors.Is(err, bench.ErrAway) {
		t.Fatalf("taken up while the computer is away: %v", err)
	}
	if list := o.main.List(); list[1].Reachable || time.Since(list[1].Seen) > time.Minute {
		t.Errorf("%+v", list[1])
	}
	// Another computer, here this one, goes on from what has been sent.
	job := o.job()
	job.Commit = last
	here, err := bench.New(o.main.bench).Folder(t.Context(), job)
	if err != nil || fileIn(t, here.Path, "new.txt") != "first" || here.Base != tree.Base {
		t.Fatalf("%+v %v", here, err)
	}
	o.cable.set(false)

	// The same one goes on from what is in its folder.
	again := func(want string) bench.Place {
		t.Helper()
		there := o.reachable()[1].Bench
		if err := there.Resume(t.Context(), saved(t, tree)); err != nil {
			t.Fatal(err)
		}
		if _, err := there.Save(t.Context(), o.job(), saved(t, tree)); err != nil {
			t.Fatal(err)
		}
		if last := o.kept(tree); gittest.Git(t, o.folders[0].Project.Folder, "show", last+":new.txt") != want {
			t.Fatal("a new folder would go on without what the last turn did")
		}
		place := o.sit(there, tree)
		if said, err := o.ask(t.Context(), place, bench.Seat{}, "Read", nil); err != nil || said != want {
			t.Fatalf("%q %v", said, err)
		}
		return place
	}
	if err := wait(again("second"), func(_ *runner.Turn, a *agent) {
		a.write("new.txt", "third")
		go o.helper.Close()
	}); !errors.Is(err, bench.ErrAway) {
		t.Fatalf("while the other app is closed: %v", err)
	}
	o.helper.Close()
	o.helper.start()
	place := again("third")
	shown := o.main.List()[1]

	// Now the main one is started again.
	stopped := make(chan bool)
	channel, err := place.Open(t.Context(), bench.Seat{Role: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := channel.Start(t.Context(), runner.TurnOptions{Input: "Wait"}); err != nil {
		t.Fatal(err)
	}
	a := <-running
	a.write("new.txt", "fourth")
	go func() { <-a.stopped.Done(); stopped <- true }()
	o.main.cfg.Listen = o.cable.to
	o.main.Close()
	<-stopped
	o.main.start()
	if list := o.main.List(); len(list) != 2 || list[1].Name != shown.Name || list[1].System != shown.System {
		t.Fatalf("%+v", list)
	}
	stop, cancel := context.WithCancel(t.Context())
	cancel()
	if err := o.reachable()[1].Bench.Resume(stop, saved(t, tree)); err == nil || errors.Is(err, bench.ErrGone) {
		t.Fatalf("stopped while it was taken up again: %v", err)
	}
	again("fourth")
	last = o.kept(tree)

	// A folder that is gone is started anew, there too.
	if err := os.RemoveAll(tree.Path); err != nil {
		t.Fatal(err)
	}
	there = o.main.List()[1].Bench
	if err := there.Resume(t.Context(), tree); !errors.Is(err, bench.ErrGone) {
		t.Fatalf("%v", err)
	}
	job.Commit = last
	next, err := there.Folder(t.Context(), job)
	if err != nil || fileIn(t, next.Path, "new.txt") != "fourth" || next.Base != tree.Base {
		t.Fatalf("%+v %v", next, err)
	}
}

// A program of the agent's can hold its folder for minutes after the work, and
// the conversation with the main computer may go on for days.
func TestAFolderThatIsStillInUseGoesLater(t *testing.T) {
	t.Parallel()
	o := newOffice(t)
	there, tree := o.part()
	inUse, first := filepath.Dir(filepath.Dir(tree.Path)), dropAgain/2
	if runtime.GOOS == "windows" {
		inUse, first = filepath.Join(tree.Path, "a.txt"), 4*time.Second // the first try goes on for 3 s there
	}
	file, err := os.Open(inUse)
	if err = errors.Join(err, os.Chmod(inUse, 0o500)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(inUse, 0o700) })
	if err := there.Drop(t.Context(), o.project, tree); err != nil {
		t.Fatal(err)
	}
	time.Sleep(first)
	if _, err := os.Stat(tree.Path); err != nil {
		t.Fatalf("this doesn't try a folder in use: %v", err)
	}
	if err := file.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(inUse, 0o700); err != nil && !os.IsNotExist(err) { // it can be gone the moment it is closed
		t.Fatal(err)
	}
	eventually(t, "the folder is gone, and what was noted about it", func() bool {
		_, err := os.Stat(tree.Path)
		noted, _ := filepath.Glob(filepath.Join(o.helper.cfg.Data, "helping", "jobs", "*.json"))
		return os.IsNotExist(err) && len(noted) == 0
	})
}

func TestTheOwnerRemovesAComputer(t *testing.T) {
	t.Parallel()
	o := newOffice(t)
	o.helper.Close()
	o.helper.cfg.Grace = time.Hour // nothing may wait for the end of that
	eventually(t, "it is away", func() bool { return !o.main.List()[1].Reachable })
	o.helper.start()
	there, tree := o.part()
	stopped := make(chan bool)
	o.helper.agent = func(a *agent) (any, string) {
		a.write("new.txt", "new")
		<-a.stopped.Done()
		close(stopped)
		return nil, runner.OutcomeInterrupted
	}
	removed := make(chan error)
	_, err := o.ask(t.Context(), o.sit(there, tree), bench.Seat{}, "Begin", func(*runner.Turn) {
		go func() { removed <- o.main.Remove(t.Context(), tree.On) }()
	})
	if err := <-removed; err != nil {
		t.Errorf("remove: %v", err)
	}
	if !errors.Is(err, bench.ErrAway) {
		t.Errorf("the agent's turn ended with %v", err)
	}
	settings, err := o.main.bench.Store.Settings(t.Context())
	if err != nil || len(settings.Computers) != 0 || len(o.main.List()) != 1 {
		t.Errorf("%+v %v", settings.Computers, err)
	}
	if _, err := os.Stat(tree.GitDir); !os.IsNotExist(err) {
		t.Errorf("the attempt is still here: %v", err)
	}
	eventually(t, "the agent has stopped", func() bool {
		select {
		case <-stopped:
			return true
		default:
			return false
		}
	})
	eventually(t, "nothing of the project is there", func() bool {
		_, err := os.Stat(tree.Path)
		projects, _ := os.ReadDir(o.helper.helper.own.files.Root)
		return os.IsNotExist(err) && len(projects) == 0
	})
	if view := o.helper.View(); view.Main == nil || view.Main.State != store.ComputerRemoved {
		t.Errorf("%+v", view.Main)
	}
	if err := o.helper.Leave(t.Context()); err != nil || o.helper.View().Main != nil {
		t.Errorf("%+v %v", o.helper.View().Main, err)
	}
	if err := there.Drop(t.Context(), o.project, tree); err != nil {
		t.Error(err)
	}
}

// What is being copied into the project folder stays until all of it is there.
func TestAHandOverOutlastsTheRemovalOfItsComputer(t *testing.T) {
	t.Parallel()
	o := newOffice(t)
	there, tree := o.part()
	o.sit(there, tree)
	o.main.mu.Lock()
	a := o.main.attempts[filepath.Base(tree.GitDir)]
	o.main.mu.Unlock()
	a.giving.Lock()
	removed := make(chan error, 1)
	go func() { removed <- o.main.Remove(t.Context(), tree.On) }()
	eventually(t, "the attempt is over", a.over.Load)
	select {
	case err := <-removed:
		t.Errorf("it didn't wait: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	if _, err := os.Stat(tree.GitDir); err != nil {
		t.Error(err)
	}
	a.giving.Unlock()
	if err := <-removed; err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(tree.GitDir); !os.IsNotExist(err) {
		t.Errorf("the attempt is still here: %v", err)
	}
}

// The app ends only once the sessions are closed, and one on a computer that
// has just gone away can't be.
func TestTheAppEndsWhileAComputerIsAway(t *testing.T) {
	t.Parallel()
	o := patientOffice(t, time.Hour) // it may come back at any time
	there, tree := o.part()
	o.helper.agent = func(a *agent) (any, string) {
		<-a.stopped.Done()
		return nil, runner.OutcomeInterrupted
	}
	ctx, end := context.WithCancel(t.Context())
	var ended time.Time
	_, err := o.ask(ctx, o.sit(there, tree), bench.Seat{}, "Begin", func(*runner.Turn) {
		o.cable.set(true)
		ended = time.Now()
		o.main.stop()
		end()
	})
	if took := time.Since(ended); err == nil || took > 30*time.Second {
		t.Errorf("the app waits %v for it: %v", took, err)
	}
}

// One that disconnects itself comes back only with a new code, so the main
// computer doesn't wait for it.
func TestAComputerThatLeavesIsNoLongerListed(t *testing.T) {
	t.Parallel()
	o := newOffice(t)
	there, tree := o.part()
	left := make(chan error)
	o.helper.agent = func(a *agent) (any, string) {
		<-a.stopped.Done()
		return nil, runner.OutcomeInterrupted
	}
	_, err := o.ask(t.Context(), o.sit(there, tree), bench.Seat{}, "Begin", func(*runner.Turn) {
		go func() { left <- o.helper.Leave(t.Context()) }()
	})
	if err := <-left; err != nil {
		t.Errorf("leave: %v", err)
	}
	if !errors.Is(err, bench.ErrAway) {
		t.Errorf("the agent's turn ended with %v", err)
	}
	eventually(t, "it is no longer listed", func() bool {
		settings, err := o.main.bench.Store.Settings(t.Context())
		return err == nil && len(settings.Computers) == 0 && len(o.main.List()) == 1
	})
	if view := o.helper.View(); view.Main != nil {
		t.Errorf("%+v", view.Main)
	}
}

func TestWhatThePagesShow(t *testing.T) {
	t.Parallel()
	o := newOffice(t)
	other := o.main.List()[1]
	if other.System == "" || !slices.Equal(other.Providers, []string{"codex"}) || other.Access != store.AccessLow || !other.Disk {
		t.Errorf("%+v", other)
	}
	eventually(t, "the page shows both", func() bool {
		view := o.main.View()
		return view.Adding == nil && len(view.Computers) == 2 && view.Computers[0].ID == store.MainComputer && view.Computers[1].State == store.ComputerConnected
	})
	changed := o.helper.Changed()
	mia := o.main.bench.Store.BeginActivity("Mia is reading files", o.chat)
	defer mia.Clear()
	mia.By("Mia")
	mia.On(other.ID)
	o.main.measure()
	o.main.update()
	<-changed
	if view := o.helper.View(); view.Main.State != store.ComputerConnected || len(view.Computers) != 1 || len(view.Computers[0].Work) != 1 || view.Computers[0].Work[0].Who != "Mia" || view.Computers[0].Work[0].Doing != "reading files" {
		t.Errorf("%+v", view)
	}

	// A computer that is listed already can pair again, which uses the code up.
	if err := o.main.Add(t.Context()); err != nil {
		t.Fatal(err)
	}
	shown := o.main.View().Adding
	own, err := o.helper.link(t.Context(), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := link.Join(t.Context(), own, shown.Addresses[0], shown.Code); err != nil {
		t.Fatal(err)
	}
	eventually(t, "the page shows the used code no longer", func() bool { return o.main.View().Adding == nil })
	mia.Clear()
	o.main.measure()
	done := o.main.Trying(o.project, other.ID)
	if there := o.main.View().Computers[1]; !slices.Equal(there.Trying, []string{o.project}) || len(there.Work) != 1 {
		t.Errorf("%+v", there)
	}
	eventually(t, "the other computer shows it too", func() bool {
		work := o.helper.View().Computers[0].Work
		return len(work) == 1 && work[0].Who == "Scout" && work[0].Project != ""
	})
	done()
	if there := o.main.View().Computers[1]; len(there.Trying)+len(there.Work) != 0 {
		t.Errorf("%+v", there)
	}
	// What agents may use there is its owner's. What was found out before is void.
	if err := o.main.bench.Store.SaveReadiness(t.Context(), o.project, other.ID, store.Readiness{Ready: true, At: time.Now()}); err != nil {
		t.Fatal(err)
	}
	moved, access := o.main.Listed(), store.AccessMedium
	if _, err := o.helper.bench.Store.UpdateSettingsWithCatalog(t.Context(), store.SettingsPatch{WorkAccess: &access}, nil); err != nil {
		t.Fatal(err)
	}
	_, helper := o.helper.ends()
	helper.tellAbout()
	<-moved
	if found := o.main.List()[1]; found.Access != access {
		t.Errorf("%+v", found)
	}
	eventually(t, "it is asked again", func() bool {
		found, err := o.main.bench.Store.ProjectReadiness(t.Context(), o.project)
		return err == nil && len(found) == 0
	})
	// Its agents stop when the main computer is away for long.
	o.cable.set(true)
	eventually(t, "nothing is done there any more", func() bool { return len(o.helper.View().Computers[0].Work) == 0 })
}

// It doesn't run beside others, as there is one log in a process: here it is
// the helping computer's, with the copies of the main one below it.
func TestTheDebugLogsComeToTheMainComputer(t *testing.T) {
	usual := slog.Default()
	if err := debug.Open(t.TempDir(), "v0", false); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		slog.SetDefault(usual)
		if err := debug.Turn(false); err != nil {
			t.Error(err)
		}
	})
	write := func(name, text string) {
		t.Helper()
		file, err := os.OpenFile(filepath.Join(debug.Folder(), name), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		_, err = file.WriteString(text)
		if err := errors.Join(err, file.Close()); err != nil {
			t.Fatal(err)
		}
	}
	const before = "20261229-010101.001-worker-1.jsonl"
	if err := os.Mkdir(debug.Folder(), 0o700); err != nil {
		t.Fatal(err)
	}
	write(before, strings.Repeat("what it did\n", 250_000)) // more than goes at once
	write("notes.txt", "the owner's")
	o := newOffice(t)
	_, helper := o.helper.ends()
	arrived := func(what string) {
		t.Helper()
		eventually(t, what, func() bool {
			for _, own := range debug.Logs() {
				copies, _ := filepath.Glob(filepath.Join(debug.Folder(), "*", own.Name()))
				if len(copies) != 1 || fileIn(t, copies[0]) != fileIn(t, debug.Folder(), own.Name()) {
					return false
				}
			}
			return true
		})
	}
	arrived("what was written before the conversation is there")
	saved := func(on bool) {
		t.Helper()
		eventually(t, "the other computer has the main one's switch", func() bool {
			settings, err := o.helper.bench.Store.Settings(t.Context())
			return err == nil && settings.DebugLogs == on && debug.On() == on
		})
	}
	if err := debug.Turn(true); err != nil {
		t.Fatal(err)
	}
	o.main.update()
	saved(true)
	slog.Debug("into an open file")
	if err := helper.sendNew(helper.client.Peer(), map[string]int64{}); err != nil {
		t.Fatal(err)
	}
	arrived("the new line is there")
	o.cable.set(true)
	eventually(t, "the conversation is over", func() bool { return helper.client.Peer() == nil })
	write(before, "while it was away\n")
	if err := debug.Turn(false); err != nil {
		t.Fatal(err)
	}
	o.cable.set(false)
	arrived("the rest follows")
	saved(false)
	if _, err := helper.doing(t.Context(), helper.client.Peer(), doing{Number: 1000, Logs: true}); err != nil {
		t.Fatal(err)
	}
	saved(true)
	if copies, _ := filepath.Glob(filepath.Join(debug.Folder(), "*", "notes.txt")); len(copies) != 0 {
		t.Errorf("a file that is no log went over: %v", copies)
	}
	from := &link.Peer{Paired: link.Paired{Name: "../The Studio's PC", Fingerprint: "0a1b2c3d4e"}}
	for _, room := range []bool{false, true} {
		end, err := (&Computers{disk: room}).collect(t.Context(), from, log{before, 0, []byte("x")})
		if _, missing := os.Stat(filepath.Join(debug.Folder(), "-The-Studio-s-PC-0a1b2c", before)); (err == nil) != room || (end == 1) != room || (missing == nil) != room {
			t.Errorf("room %v: ends at %d, %v, %v", room, end, err, missing)
		}
	}
}

func TestNobodyWorksWithAnotherAccount(t *testing.T) {
	t.Parallel()
	o := newOffice(t)
	there, tree := o.part()
	place := o.sit(there, tree)
	turns := atomic.Int32{}
	o.helper.agent = func(*agent) (any, string) {
		if (*o.helper.accounts.Load())["codex"].ID == "" {
			t.Error("a turn began with an account that isn't known")
		}
		turns.Add(1)
		return "done", runner.OutcomeCompleted
	}
	if said, err := o.ask(t.Context(), place, bench.Seat{}, "Work", nil); err != nil || said != "done" {
		t.Fatalf("%q %v", said, err)
	}
	// Somebody signs in with their own account there, just before the next turn.
	o.helper.uses("private@example.com")
	if _, err := o.ask(t.Context(), place, bench.Seat{}, "Work", nil); !errors.Is(err, bench.ErrAway) {
		t.Fatalf("%v", err)
	}
	if turns.Load() != 1 {
		t.Fatal("an agent worked with the wrong account")
	}
	want := map[string]string{"codex": "private@example.com"}
	shows := func(c store.ComputerNow, accounts map[string]string) bool {
		return c.State == store.ComputerOtherAccount && maps.Equal(c.Accounts, accounts) && slices.Equal(c.Differ, []string{"codex"})
	}
	eventually(t, "both pages say so", func() bool {
		view := o.helper.View()
		return shows(o.main.View().Computers[1], want) && shows(*view.Main, map[string]string{"codex": "owner@example.com"}) && maps.Equal(view.Computers[0].Accounts, want)
	})
	if list := o.main.List(); list[1].Reachable {
		t.Errorf("%+v", list[1])
	}
	if err := there.Resume(t.Context(), tree); !errors.Is(err, bench.ErrAway) {
		t.Fatalf("taken up with the wrong account: %v", err)
	}
	o.helper.uses("owner@example.com")
	there = o.reachable()[1].Bench
	if err := there.Resume(t.Context(), saved(t, tree)); err != nil {
		t.Fatal(err)
	}
	if said, err := o.ask(t.Context(), o.sit(there, tree), bench.Seat{}, "Work", nil); err != nil || said != "done" {
		t.Fatalf("%q %v", said, err)
	}
	// A session doesn't outlive its account, also when both computers have the new one.
	place = o.sit(o.reachable()[1].Bench, saved(t, tree))
	channel, err := place.Open(t.Context(), bench.Seat{Role: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	o.cable.set(true)
	o.main.uses("new@example.com")
	o.helper.uses("new@example.com")
	main, _ := o.main.ends()
	main.Renew()
	o.cable.set(false)
	if _, err := channel.Start(t.Context(), runner.TurnOptions{Input: "Work"}); !errors.Is(err, bench.ErrAway) {
		t.Fatalf("it goes on with the old account: %v", err)
	}
	// Until a CLI has said whose account it has, no agent of it begins.
	o.helper.uses("")
	eventually(t, "Codex isn't used there", func() bool {
		_, h := o.helper.ends()
		return !h.client.Renew() && o.main.List()[1].Reachable && len(o.main.List()[1].Providers) == 0
	})
	there = o.reachable()[1].Bench
	if err := there.Resume(t.Context(), saved(t, tree)); err != nil {
		t.Fatal(err)
	}
	if channel, err = o.sit(there, saved(t, tree)).Open(t.Context(), bench.Seat{Role: "reviewer"}); err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(grace/5, func() { o.helper.uses("new@example.com") })
	if _, err := channel.Start(t.Context(), runner.TurnOptions{Input: "Work"}); !errors.Is(err, bench.ErrAway) {
		t.Fatalf("it didn't begin anew with the account: %v", err)
	}
	eventually(t, "Codex is used there again", func() bool { return len(o.main.List()[1].Providers) == 1 })
}

// asking is a credential store that waits for the operator's answer.
type asking struct{ credential.Backend }

func (asking) Get(ctx context.Context, _ string) ([]byte, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

// refusing is one after the operator said no.
type refusing struct{ credential.Backend }

func (refusing) Get(context.Context, string) ([]byte, error) { return nil, credential.ErrUnavailable }

func TestTheAppStartsWhileTheSystemAsksForTheKey(t *testing.T) {
	t.Parallel()
	c := newComputer(t)
	if err := c.store.SaveComputer(t.Context(), store.Computer{ID: "pc", Name: "PC", System: "windows"}); err != nil {
		t.Fatal(err)
	}
	c.Close()
	vault := c.cfg.Vault
	c.cfg.Vault = credential.New(asking{}, c.cfg.Data)
	c.start()
	if list := c.List(); len(list) != 2 || list[1].Name != "PC" || list[1].Reachable {
		t.Errorf("%+v", list)
	}
	c.Close()

	// Nor does anything forget the other computers when there was no answer.
	c.cfg.Vault = credential.New(refusing{}, c.cfg.Data)
	c.start()
	if err := c.Add(t.Context()); err == nil {
		t.Error("a computer can be added without the key")
	}
	c.Computers.cfg.Vault = vault
	if err := c.Add(t.Context()); err != nil {
		t.Fatal(err)
	}
	if _, helper := c.ends(); helper != nil || len(c.List()) != 2 || len(c.main.Clients()) != 1 {
		t.Errorf("%+v", c.List())
	}
}

// stranger adds a computer that answers with these methods.
func (o *office) stranger(methods map[string]link.Handler) (*link.Client, *link.Peer) {
	o.t.Helper()
	if err := o.main.Add(o.t.Context()); err != nil {
		o.t.Fatal(err)
	}
	shown := o.main.View().Adding
	conversation := make(chan *link.Peer, 1)
	own, err := newComputer(o.t).link(o.t.Context(), methods, func(peer *link.Peer) { conversation <- peer })
	if err != nil {
		o.t.Fatal(err)
	}
	own.Accounts = func() map[string]link.Account { // as many as it likes
		accounts := map[string]link.Account{}
		for i := range 10 {
			accounts[fmt.Sprint(i+1)] = link.Account{ID: "\x1b[31m" + strings.Repeat("x", 1000)}
		}
		return accounts
	}
	paired, err := link.Join(o.t.Context(), own, shown.Addresses[0], shown.Code)
	if err != nil {
		o.t.Fatal(err)
	}
	client := link.Connect(own, paired)
	o.t.Cleanup(client.Close)
	return client, <-conversation
}

// The page of a computer that works alone doesn't go on showing how busy it was
// when the app started.
func TestAComputerWorkingAloneShowsHowBusyItIs(t *testing.T) {
	c := newComputer(t)
	c.mu.Lock()
	c.busy = store.Busy{Processor: 1000, Memory: 1000}
	c.mu.Unlock()
	changed := c.Changed()
	c.look()
	<-changed
	if busy := c.View().Computers[0].Busy; busy.Processor > 100 || busy.Memory > 100 {
		t.Errorf("%+v", busy)
	}
}

// The main computer says how much of another one agents may use. That one
// saves it, keeps to it and says so.
func TestALimitIsSavedWhereItCounts(t *testing.T) {
	t.Parallel()
	o := newOffice(t)
	other, limits := o.main.List()[1].ID, store.Limits{Cores: 1, MemoryGB: 4}
	if err := o.main.Limit(t.Context(), other, limits); err != nil {
		t.Fatal(err)
	}
	here, err := o.main.bench.Store.Settings(t.Context())
	there, thereErr := o.helper.bench.Store.Settings(t.Context())
	if err := errors.Join(err, thereErr); err != nil || here.Limits != (store.Limits{}) || there.Limits != limits {
		t.Fatalf("saved %+v here and %+v there, %v", here.Limits, there.Limits, err)
	}
	if room := o.helper.bench.Places.Room(); room != 1 {
		t.Errorf("room for %v workers", room)
	}
	eventually(t, "both pages show it", func() bool {
		return o.main.View().Computers[1].Busy.Limits == limits && o.helper.View().Computers[0].Busy.Limits == limits
	})
	// Now one worker's turn runs there after the other.
	bench2, tree := o.part()
	place := o.sit(bench2, tree)
	turns, next, over := make(chan bool, 2), make(chan bool), make(chan error, 2)
	o.helper.agent = func(*agent) (any, string) {
		turns <- true
		<-next
		return "done", runner.OutcomeCompleted
	}
	paused, waits := make(chan struct{}), make(chan string, 2)
	turn := func(ctx context.Context) {
		_, err := o.ask(bench.WithSteps(ctx, func(doing string) func() { waits <- doing; return func() {} }), place, bench.Seat{}, "Begin", nil)
		over <- err
	}
	go turn(t.Context())
	<-turns
	go turn(bench.WithPause(t.Context(), paused))
	if doing := <-waits; !strings.Contains(doing, "may not use more") {
		t.Errorf("the second one shows %q", doing)
	}
	close(paused)
	if err := <-over; !errors.Is(err, bench.ErrPaused) {
		t.Errorf("a pause while it waited gave %v", err)
	}
	go turn(t.Context())
	<-waits
	next <- true
	next <- true // only now the other one can begin
	if err := errors.Join(<-over, <-over); err != nil || len(turns) != 1 {
		t.Errorf("%v, %d turns", err, len(turns))
	}
	if err := o.main.Limit(t.Context(), other, store.Limits{Cores: -1}); err == nil {
		t.Error("a limit that makes no sense was taken")
	}
	if err := o.main.Limit(t.Context(), store.MainComputer, limits); err != nil || o.main.View().Computers[0].Busy.Limits != limits {
		t.Errorf("%+v, %v", o.main.View().Computers[0].Busy, err)
	}
	if err := o.main.Limit(t.Context(), "nobody", limits); !errors.Is(err, store.ErrNotThere) {
		t.Error(err)
	}
}

func TestAComputerThatCantBegin(t *testing.T) {
	t.Parallel()
	o := newOffice(t)
	tries := make(chan bool, 2)
	o.stranger(map[string]link.Handler{"begin": func(ctx context.Context, _ *link.Peer, _ json.RawMessage, _ func(any) error) (any, error) {
		tries <- true
		if len(tries) == 1 {
			return nil, errors.New("not now")
		}
		<-ctx.Done()
		return nil, ctx.Err()
	}})
	eventually(t, "it is asked again", func() bool { return len(tries) == 2 })
	view := o.main.View().Computers
	if len(view) != 3 || view[2].State != store.ComputerConnecting {
		t.Fatalf("%+v", view)
	}
	if list := o.main.List(); !list[2].Seen.IsZero() { // work that only it may be able to do waits
		t.Errorf("%+v counts as heard of", list[2])
	}
	// Its owner can remove it all the same.
	if err := o.main.Remove(t.Context(), view[2].ID); err != nil || len(o.main.View().Computers) != 2 {
		t.Errorf("%+v %v", o.main.View().Computers, err)
	}
	if err := o.main.Remove(t.Context(), view[2].ID); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("removed again: %v", err)
	}
}

func TestAComputerThatIsToHelpHasNoOthers(t *testing.T) {
	t.Parallel()
	c, role := newComputer(t), store.RoleHelper
	if _, err := c.store.UpdateSettingsWithCatalog(t.Context(), store.SettingsPatch{Role: &role}, nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Add(t.Context()); !errors.Is(err, store.ErrInvalid) || c.View().Adding != nil {
		t.Errorf("%+v %v", c.View().Adding, err)
	}
	if err := c.Remove(t.Context(), "pc"); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("remove: %v", err)
	}
	if main, _ := c.ends(); main != nil {
		t.Error("it listens for others")
	}
}

func TestWhatHasToHappenGetsAMinuteAfterAStop(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, stop := context.WithCancel(t.Context())
		asking, over := lasting(ctx)
		defer over()
		time.Sleep(time.Hour)
		stop()
		time.Sleep(59 * time.Second)
		if synctest.Wait(); asking.Err() != nil {
			t.Error("the other computer had no time")
		}
		time.Sleep(time.Second)
		if synctest.Wait(); asking.Err() == nil {
			t.Error("a stop waits for ever")
		}
	})
}

// A computer that somebody else has taken over can say what it wants.
func TestAHostileComputer(t *testing.T) {
	t.Parallel()
	o := newOffice(t)
	_, others := o.part()
	nonsense := func(_ context.Context, _ *link.Peer, _ json.RawMessage, send func(any) error) (any, error) {
		for _, event := range []string{`7`, `{"Event":{}}`, `{"Event":{"Kind":"activity"}}`, `{"Event":{"Kind":"activity","Activity":{"Kind":"<b>","Active":true}}}`,
			`{"Event":{"Kind":"end","Outcome":"paid","Text":"\u001b[31mred"}}`, `{"Event":{"Kind":"end","Outcome":"completed"}}`, `{"Step":-1,"Doing":"\n\n"}`} {
			_ = send(json.RawMessage(event))
		}
		for step := range 200 {
			_ = send(said{Step: step, Doing: strings.Repeat("x", 1000)})
		}
		return nil, nil
	}
	answers := func(out string) link.Handler {
		return func(context.Context, *link.Peer, json.RawMessage, func(any) error) (any, error) {
			return json.RawMessage(out), nil
		}
	}
	client, peer := o.stranger(map[string]link.Handler{
		"begin":  answers(`{"Out":{"System":"beos","Room":1e9,"Busy":{"processor":-5,"memory":900},"Servers":["a\u0000b"]}}`),
		"folder": answers(`{"Out":{"Path":"/there"}}`), "sit": answers(`{"Out":{"Notes":"/notes"}}`), "open": answers(`{"Out":{"Provider":"codex"}}`),
		"turn": nonsense, "close": answers(`{}`), "drop": answers(`{}`), "doing": answers(`{}`), "checked": answers(`{"Out":{"Passed":true,"TreeID":"HEAD"}}`),
		"finished": answers(`{"Out":["../../x"]}`),
		"read": func(ctx context.Context, _ *link.Peer, in json.RawMessage, send func(any) error) (any, error) {
			_ = send(make([]byte, 1000))
			if strings.Contains(string(in), "endless") {
				<-ctx.Done()
			}
			_ = send(make([]byte, 1000))
			_ = send(make([]byte, 1000))
			return reply{}, nil
		},
	})
	list := o.reachable()
	i := slices.IndexFunc(list, func(c bench.Computer) bool { return c.Bench != nil && c.ID != others.On })
	if there := list[i]; there.System != "" || there.Room != 100 || there.Servers[0] != "ab" || len(there.Providers) != 0 {
		t.Errorf("%+v", there)
	}
	tree, err := list[i].Bench.Folder(t.Context(), o.job())
	if err != nil {
		t.Fatal(err)
	}
	there := o.sit(list[i].Bench, tree).(*place)
	steps := 0
	ctx := bench.WithSteps(t.Context(), func(string) func() { steps++; return func() { steps-- } })
	_, err = o.ask(ctx, there, bench.Seat{}, "Begin", nil)
	if ended := (*bench.OutcomeError)(nil); !errors.As(err, &ended) || ended.Outcome != runner.OutcomeFailed || ended.Detail != "[31mred" {
		t.Errorf("%+v", err)
	}
	if steps != 0 {
		t.Errorf("%d steps are still shown", steps)
	}
	if data, err := there.reader(t.Context(), 0)("huge.bin", 2500); err == nil || len(data) != 0 {
		t.Errorf("a file that is larger than what was asked for: %d %v", len(data), err)
	}
	if result, err := there.Checked(t.Context()); err == nil {
		t.Errorf("work that never came: %+v", result)
	}
	// What it holds back of a file fills this computer's memory as well.
	count := func(want int64) func() bool {
		return func() bool { there.mu.Lock(); defer there.mu.Unlock(); return there.read == want }
	}
	if !count(0)() {
		t.Error("a file that didn't come counts")
	}
	there.read = mostRead - 1500
	reading, giveUp := context.WithCancel(t.Context())
	defer giveUp()
	go func() { _, _ = there.reader(reading, 0)("endless.bin", 5000) }()
	eventually(t, "the first of it counts", count(mostRead-500))
	if _, err := there.reader(t.Context(), 0)("one more.bin", 5000); err == nil || !strings.Contains(err.Error(), "too many files") {
		t.Errorf("a file on top of what is on its way: %v", err)
	}
	giveUp()
	eventually(t, "it doesn't count any more", count(mostRead-1500))

	// It gets at nothing of another computer's, and at nothing that no text named.
	mine, theirs := filepath.Base(tree.GitDir), filepath.Base(others.GitDir)
	files := o.main.bench.Store.ProjectDir(o.project)
	gittest.Write(t, files, "secret.txt", "secret")
	// Nor does it by saying a name itself: its words come back to it in what a
	// tool says, and in texts for its next agent.
	words, _ := json.Marshal([]string{filepath.Join(files, "secret.txt"), filepath.Join(o.main.bench.Skills.Root(), "drawing", "SKILL.md")})
	echo := mcpproxy.Internal{Name: "echo", Handle: func(_ context.Context, args json.RawMessage) (string, error) { return string(args), nil }}
	session, err := there.Open(t.Context(), bench.Seat{Role: "worker", Tools: []mcpproxy.Internal{echo}})
	if err != nil {
		t.Fatal(err)
	}
	if said, err := ask[told](t.Context(), peer, "tool", call{attemptID{mine}, session.(*channel).session, 1, "echo", words}, nil); err != nil || len(said.Files) != 0 {
		t.Errorf("%+v %v", said, err)
	}
	if said, err := there.mirror.tell(string(words)); err != nil || len(said.Files) != 0 {
		t.Errorf("%+v %v", said, err)
	}
	for _, path := range []string{"notes/" + mine + "/picked-skills/drawing/SKILL.md", "attempt/" + theirs + "/finished", "notes/" + theirs + "/context.json", "notes/" + mine + "/secret.txt", "notes/" + mine + "/../../store.sqlite3", "", "attempt", "attempt/" + mine + "/git/../../x"} {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "https://main/"+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := client.RoundTrip(request)
		if err != nil {
			t.Fatal(err)
		}
		if response.Body.Close(); response.StatusCode < 300 || path != "attempt/"+mine+"/git/../../x" && response.StatusCode != http.StatusNotFound {
			t.Errorf("%s: %s", path, response.Status)
		}
	}
	for method, in := range map[string]any{"work": work{attemptID{theirs}, others.Base}, "tool": call{attemptID: attemptID{theirs}, Session: 1, Name: "post"}} {
		if _, err := ask[any](t.Context(), peer, method, in, nil); !errors.Is(err, bench.ErrGone) {
			t.Errorf("%s on another computer's: %v", method, err)
		}
	}
	for method, in := range map[string]any{"work": work{attemptID{mine}, o.folders[1].Commit}, "tool": call{attemptID: attemptID{mine}, Session: 99, Name: "post"}, "about": []int{1}, "begin": begin{}, "run": "ls"} {
		if _, err := ask[any](t.Context(), peer, method, in, nil); err == nil {
			t.Errorf("%s was fine", method)
		}
	}
	if repo := o.folders[0].Project.Folder; gittest.Git(t, repo, "for-each-ref", "refs/agentchat") != "" {
		t.Error("something of it came into the project")
	}

	// An upload that never ends holds up nobody.
	body, never := io.Pipe()
	defer never.Close()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPut, "https://main/attempt/"+mine+"/sent/"+strings.Repeat("a", 64), body)
	if err != nil {
		t.Fatal(err)
	}
	uploaded := make(chan bool)
	go func() {
		if response, err := client.RoundTrip(request); err == nil {
			response.Body.Close()
		}
		close(uploaded)
	}()
	if _, err := never.Write([]byte("a")); err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = ask[any](t.Context(), peer, "work", work{attemptID{mine}, tree.Base}, nil) }()
	dropped := make(chan error)
	go func() { dropped <- list[i].Bench.Drop(t.Context(), o.project, tree) }()
	select {
	case err := <-dropped:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the attempt can't be given up")
	}
	body.Close()
	<-uploaded
}

func TestAComputersNameIsItsOwn(t *testing.T) {
	for host, want := range map[string]string{"Studio.local": "Studio", "studio.fritz.box": "studio", "DESKTOP-4": "DESKTOP-4", "": "This computer"} {
		if got := ownName("", host); got != want {
			t.Errorf("%q is called %q", host, got)
		}
	}
	// A Mac's host is called something else in another network.
	if got := ownName("Mia's Mac\n", "macbook.lan"); got != "Mia's Mac" {
		t.Errorf("it is called %q", got)
	}
}

// A part on another computer has the finished files of those it builds on, for
// its agents and its check, and gives none of them back.
func TestFinishedFilesOfOtherPartsAreThere(t *testing.T) {
	t.Parallel()
	o := newOffice(t)
	there, first := o.part()
	o.sit(there, first)
	gittest.Write(t, first.Path, "Finished/tool.zip", "packed")
	o.helper.agent = func(a *agent) (any, string) {
		if said := a.tool("run_check", map[string]any{"command": "try it"}); !strings.Contains(said, "Check passed.") {
			t.Errorf("the check said %q", said)
		}
		return "done", runner.OutcomeCompleted
	}
	finish := func(tree workspace.Worktree, place bench.Place) workspace.Handed {
		t.Helper()
		if _, err := o.ask(t.Context(), place, bench.Seat{}, "Go on", nil); err != nil {
			t.Fatal(err)
		}
		if _, err := place.Checked(t.Context()); err != nil {
			t.Fatal(err)
		}
		handed, err := there.HandOver(t.Context(), tree, "Tool")
		if err != nil {
			t.Fatal(err)
		}
		return handed
	}
	job := o.job()
	job.Received = finish(first, o.sit(there, first)).Paths()
	tree, err := there.Folder(t.Context(), job)
	if err != nil {
		t.Fatal(err)
	}
	o.helper.check = func(request checks.Request) checks.Result {
		data, err := os.ReadFile(filepath.Join(request.Worktree, ".received/tool.zip"))
		return checks.Result{Command: request.Command, Passed: err == nil && string(data) == "packed"}
	}
	for range 2 { // again after a pause, or when the app has started anew
		if err := there.Resume(t.Context(), tree); err != nil {
			t.Fatal(err)
		}
		place, err := there.Sit(t.Context(), job, tree)
		if err != nil {
			t.Fatal(err)
		}
		if handed := finish(tree, place); handed.Folder != "" {
			t.Errorf("the other part's files were given again: %+v", handed)
		}
		gittest.Write(t, tree.Path, ".received/tool.zip", "changed")
	}
	if work := o.kept(tree); work != "" && work != tree.Base {
		t.Errorf("Git took them in as %s", work)
	}
}
