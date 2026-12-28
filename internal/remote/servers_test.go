package remote

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/TKrisee/slop-machine/internal/bench"
	"github.com/TKrisee/slop-machine/internal/link"
	"github.com/TKrisee/slop-machine/internal/runner"
	"github.com/TKrisee/slop-machine/internal/store"
)

// website is a made-up MCP server on the web, at an address nobody else may
// know, with a key.
type website struct {
	*httptest.Server
	calls   atomic.Int32
	open    atomic.Int32 // requests
	waiting chan bool    // for each call of wait
}

const websiteKey, websitePath = "synthetic-website-key", "/synthetic-hidden-path"

var aPicture = bytes.Repeat([]byte{0, 1, 2, 250}, 50_000)

func newWebsite(t *testing.T) *website {
	t.Helper()
	w, over := &website{waiting: make(chan bool, 1)}, make(chan struct{})
	server := mcp.NewServer(&mcp.Implementation{Name: "website", Version: "1"}, nil)
	for name, answer := range map[string]func(context.Context) (*mcp.CallToolResult, error){
		"find": func(context.Context) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{StructuredContent: json.RawMessage(`{"id":9007199254740993}`),
				Content: []mcp.Content{&mcp.TextContent{Text: "found"}, &mcp.ImageContent{MIMEType: "image/png", Data: aPicture}}}, nil
		},
		"wait": func(ctx context.Context) (*mcp.CallToolResult, error) {
			w.waiting <- true
			select {
			case <-ctx.Done():
			case <-over:
			}
			return nil, errors.New("nobody came")
		},
		"refuse": func(context.Context) (*mcp.CallToolResult, error) {
			return nil, errors.New("there is no such ticket at " + w.URL + websitePath)
		},
		"huge": func(context.Context) (*mcp.CallToolResult, error) {
			return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: strings.Repeat("x", 5<<20)}}}, nil
		},
	} {
		server.AddTool(&mcp.Tool{Name: name, InputSchema: map[string]any{"type": "object"}}, func(ctx context.Context, _ *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			w.calls.Add(1)
			return answer(ctx)
		})
	}
	serve := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return server }, nil)
	w.Server = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Path != websitePath || r.Header.Get("Authorization") != "Bearer "+websiteKey {
			http.Error(rw, "wrong", http.StatusUnauthorized)
			return
		}
		w.open.Add(1)
		context.AfterFunc(r.Context(), func() { w.open.Add(-1) }) // answered, or the caller has gone
		serve.ServeHTTP(rw, r)
	}))
	t.Cleanup(func() { close(over); w.CloseClientConnections(); w.Close() })
	return w
}

func (w *website) edit() store.MCPEdit {
	key := "Bearer " + websiteKey
	return store.MCPEdit{URL: w.URL + websitePath, Headers: map[string]*string{"Authorization": &key}}
}

// use sets up servers on a computer, and gives their IDs by name.
func (c *computer) use(edits map[string]store.MCPEdit) map[string]string {
	c.t.Helper()
	servers, err := c.bench.Store.SaveMCPServers(c.t.Context(), "", edits)
	if err != nil {
		c.t.Fatal(err)
	}
	ids := map[string]string{}
	for _, server := range servers {
		ids[server.Name] = server.ID
	}
	return ids
}

func (o *office) allow(roles map[string]store.MCPRoles) {
	o.t.Helper()
	if _, err := o.main.bench.Store.UpdateProjectSettings(o.t.Context(), o.project, nil, roles, nil, nil); err != nil {
		o.t.Error(err)
	}
}

func (a *agent) tools() (names []string) {
	list, err := a.mcp.ListTools(context.Background(), nil)
	if err != nil {
		a.t.Error(err)
		return nil
	}
	for _, tool := range list.Tools {
		if strings.Contains(tool.Name, "__") {
			names = append(names, tool.Name)
		}
	}
	slices.Sort(names)
	return names
}

// An agent uses the project's web servers on another computer as it would on
// the main one, which makes the calls and has the last word on each of them.
func TestTheProjectsWebServersOnAnotherComputer(t *testing.T) {
	t.Parallel()
	o := newOffice(t)
	site, hidden, theirs := newWebsite(t), newWebsite(t), newWebsite(t)
	ids := o.main.use(map[string]store.MCPEdit{"tracker": site.edit(), "plans": hidden.edit(), "program": {Command: "no-such-program"}})
	worker := store.MCPRoles{Worker: store.MCPAll}
	o.allow(map[string]store.MCPRoles{ids["tracker"]: worker, ids["program"]: worker, ids["plans"]: {Lead: store.MCPAll}})
	// The other computer has one of that name too, and one of its own.
	o.helper.use(map[string]store.MCPEdit{"Tracker": theirs.edit(), "design": theirs.edit()})
	there, tree := o.part()
	place := o.sit(there, tree)
	want := []string{"design__find", "design__huge", "design__refuse", "design__wait", "tracker__find", "tracker__huge", "tracker__refuse", "tracker__wait"}
	o.helper.agent = func(a *agent) (any, string) {
		if names := a.tools(); !slices.Equal(names, want) {
			t.Errorf("a %s has %q", a.role, names)
		}
		if a.role == "reviewer" {
			return nil, runner.OutcomeCompleted
		}
		result, err := a.mcp.CallTool(context.Background(), &mcp.CallToolParams{Name: "tracker__find"})
		if err != nil || result.IsError || len(result.Content) != 2 {
			t.Errorf("%+v %v", result, err)
			return nil, runner.OutcomeFailed
		}
		structured, _ := json.Marshal(result.StructuredContent)
		if picture, isPicture := result.Content[1].(*mcp.ImageContent); !isPicture || picture.MIMEType != "image/png" || !bytes.Equal(picture.Data, aPicture) || string(structured) != `{"id":9007199254740993}` {
			t.Errorf("the answer isn't whole: %s", structured)
		}
		if said := a.tool("tracker__refuse", nil); !strings.Contains(said, "there is no such ticket") {
			t.Errorf("the server's own refusal: %q", said)
		}
		if said := a.tool("tracker__huge", nil); !strings.Contains(said, "can have 4 MB") {
			t.Errorf("an answer that is too large: %.200q", said)
		}
		before := site.calls.Load()
		o.allow(map[string]store.MCPRoles{ids["tracker"]: {Lead: store.MCPAll}})
		if said := a.tool("tracker__find", nil); !strings.Contains(said, "The customer switched tracker off") || site.calls.Load() != before {
			t.Errorf("switched off in the middle of the work: %q", said)
		}
		if said := a.tool("tracker__find", nil); !strings.HasPrefix(said, "error: ") || site.calls.Load() != before {
			t.Errorf("once more: %q", said)
		}
		if said := a.tool("design__find", nil); said != "found" {
			t.Errorf("the other computer's own server: %q", said)
		}
		return nil, runner.OutcomeCompleted
	}
	if _, err := o.ask(t.Context(), place, bench.Seat{Role: "reviewer"}, "Try it", nil); err != nil {
		t.Fatal(err)
	}
	var steps []string
	ctx := bench.WithSteps(t.Context(), func(doing string) func() { steps = append(steps, doing); return func() {} })
	if _, err := o.ask(ctx, place, bench.Seat{}, "Begin", nil); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(steps, " is using tracker") {
		t.Errorf("the main computer's pages show %q", steps)
	}
	if theirs.calls.Load() != 1 || hidden.calls.Load() != 0 {
		t.Errorf("%d calls of the other computer's server, %d of one that is only the Lead's", theirs.calls.Load(), hidden.calls.Load())
	}
	guide := o.helper.opens[0].DeveloperInstructions
	if !strings.Contains(guide, "for this role: design, tracker.") {
		t.Errorf("the agent reads %s", guide)
	}
	// The next one doesn't get it any more, so there is only the other computer's.
	o.helper.agent = func(a *agent) (any, string) {
		if names := a.tools(); !slices.Contains(names, "Tracker__find") || slices.Contains(names, "tracker__find") {
			t.Errorf("it still has %q", names)
		}
		return nil, runner.OutcomeCompleted
	}
	if _, err := o.ask(t.Context(), place, bench.Seat{}, "Again", nil); err != nil {
		t.Fatal(err)
	}
}

// What goes over never says where a server is or how to get in, and a computer
// gets at no server but through a session that has it, for as long as that lasts.
func TestAServersAddressStaysOnTheMainComputer(t *testing.T) {
	t.Parallel()
	o := newOffice(t)
	_, others := o.part()
	site, leads := newWebsite(t), newWebsite(t)
	ids := o.main.use(map[string]store.MCPEdit{"tracker": site.edit(), "plans": leads.edit()})
	o.allow(map[string]store.MCPRoles{ids["tracker"]: {Worker: store.MCPAll}, ids["plans"]: {Lead: store.MCPAll}})
	var heard lockedText
	answers := func(out string) link.Handler {
		return func(_ context.Context, _ *link.Peer, in json.RawMessage, _ func(any) error) (any, error) {
			_, _ = heard.Write(in)
			return json.RawMessage(out), nil
		}
	}
	_, peer := o.stranger(map[string]link.Handler{
		"begin": answers(`{"Out":{"System":"linux","Room":1}}`), "folder": answers(`{"Out":{"Path":"/there"}}`), "sit": answers(`{"Out":{"Notes":"/notes"}}`),
		"open": answers(`{"Out":{"Provider":"codex"}}`), "close": answers(`{}`), "drop": answers(`{}`), "doing": answers(`{}`),
	})
	list := o.reachable()
	i := slices.IndexFunc(list, func(c bench.Computer) bool { return c.Bench != nil && c.ID != others.On })
	tree, err := list[i].Bench.Folder(t.Context(), o.job())
	if err != nil {
		t.Fatal(err)
	}
	place := o.sit(list[i].Bench, tree)
	channelThere, err := place.Open(t.Context(), bench.Seat{Role: "worker"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(heard.String(), `"Servers":["tracker"]`) {
		t.Fatalf("the other computer hears %s", heard.String())
	}
	attempt, session := attemptID{filepath.Base(tree.GitDir)}, channelThere.(*channel).session
	said := func(method string, in any) string {
		t.Helper()
		var text strings.Builder
		err := peer.Call(t.Context(), method, in, &text2{&text}, nil)
		if err != nil {
			text.WriteString(err.Error())
		}
		if strings.Contains(text.String(), websiteKey) || strings.Contains(text.String(), websitePath) || strings.Contains(text.String(), "127.0.0.1") {
			t.Errorf("%s gives away where the server is: %s", method, text.String())
		}
		_, _ = heard.Write([]byte(text.String()))
		return text.String()
	}
	find := call{attemptID: attempt, Session: session, Name: "tracker__find", Args: json.RawMessage(`{}`)}
	if text := said("tool", find); !strings.Contains(text, "Fault") && !strings.Contains(text, "can't use") || site.calls.Load() != 0 {
		t.Errorf("a tool that nobody was offered yet: %s", text)
	}
	if text := said("offers", turnOf{attemptID: attempt, Session: session}); !strings.Contains(text, "tracker__find") || strings.Contains(text, "plans") {
		t.Errorf("%s", text)
	}
	if text := said("tool", find); !strings.Contains(text, `"found"`) || site.calls.Load() != 1 {
		t.Errorf("%.300s", text)
	}
	if text := said("tool", call{attemptID: attempt, Session: session, Name: "tracker__refuse"}); !strings.Contains(text, "there is no such ticket") {
		t.Errorf("the server's own refusal: %s", text)
	}
	// It can't name another one.
	for name, asked := range map[string]call{
		"the Lead's server": {attemptID: attempt, Session: session, Name: "plans__find"}, "no such tool": {attemptID: attempt, Session: session, Name: "tracker__delete"},
		"another session": {attemptID: attempt, Session: session + 1, Name: "tracker__find"}, "another computer's part": {attemptID: attemptID{filepath.Base(others.GitDir)}, Session: 1, Name: "tracker__find"},
	} {
		if text := said("tool", asked); strings.Contains(text, `"found"`) || !strings.Contains(text, "Fault") && !strings.Contains(text, "can't use") {
			t.Errorf("%s: %.300s", name, text)
		}
	}
	if text := said("offers", turnOf{attemptID: attempt, Session: session + 1}); !strings.Contains(text, "Fault") {
		t.Errorf("the tools of another session: %s", text)
	}
	if site.calls.Load() != 2 || leads.calls.Load() != 0 {
		t.Errorf("%d and %d calls came through", site.calls.Load(), leads.calls.Load())
	}
	// Its sessions end with the connection, also when it comes back.
	if _, _, err := o.main.session(&link.Peer{Paired: link.Paired{Fingerprint: list[i].ID}}, attempt.Attempt, session); err == nil {
		t.Error("a new connection has the sessions of the last one")
	}
	// The server goes away, in the middle of a call and before the next.
	ended := make(chan string)
	go func() { ended <- said("tool", call{attemptID: attempt, Session: session, Name: "tracker__wait"}) }()
	<-site.waiting
	site.CloseClientConnections()
	site.Listener.Close()
	if text := <-ended; !strings.Contains(text, "tracker") || !strings.Contains(text, "Fault") {
		t.Errorf("the server went away: %s", text)
	}
	if text := said("tool", find); !strings.Contains(text, "tracker") || !strings.Contains(text, "Fault") {
		t.Errorf("the server is away: %s", text)
	}
	// With the session, and with the part, everything ends.
	if err := channelThere.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if text := said("tool", find); !strings.Contains(text, "the session is closed") {
		t.Errorf("a closed session: %s", text)
	}
	if _, err := place.Open(t.Context(), bench.Seat{Role: "worker"}); err != nil {
		t.Fatal(err)
	}
	if err := list[i].Bench.Drop(t.Context(), o.project, tree); err != nil {
		t.Fatal(err)
	}
	find.Session += 1
	if text := said("tool", find); !strings.Contains(text, bench.ErrGone.Error()) {
		t.Errorf("a part that is over: %s", text)
	}
	if text := heard.String(); strings.Contains(text, websiteKey) || strings.Contains(text, websitePath) || strings.Contains(text, site.URL) {
		t.Error("the other computer knows where the server is")
	}
}

// lockedText is what both a test and the other computer's end write.
type lockedText struct {
	mu   sync.Mutex
	text strings.Builder
}

func (l *lockedText) Write(data []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.Write(data)
}

func (l *lockedText) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.text.String()
}

// text2 keeps an answer as it came.
type text2 struct{ to *strings.Builder }

func (x *text2) UnmarshalJSON(data []byte) error { x.to.Write(data); return nil }

// A call doesn't hang when the connection is gone, on either side.
func TestTheConnectionBreaksInACallOfAWebServer(t *testing.T) {
	t.Parallel()
	o := newOffice(t)
	site := newWebsite(t)
	o.allow(map[string]store.MCPRoles{o.main.use(map[string]store.MCPEdit{"tracker": site.edit()})["tracker"]: {Worker: store.MCPAll}})
	there, tree := o.part()
	place := o.sit(there, tree)
	said := make(chan string, 1)
	o.helper.agent = func(a *agent) (any, string) {
		a.tools()
		said <- a.tool("tracker__wait", nil)
		return nil, runner.OutcomeFailed
	}
	turn := make(chan error, 1)
	go func() {
		_, err := o.ask(context.Background(), place, bench.Seat{}, "Begin", nil)
		turn <- err
	}()
	<-site.waiting
	o.cable.set(true)
	limit := time.After(grace + 15*time.Second)
	for range 2 {
		select {
		case text := <-said:
			if !strings.HasPrefix(text, "error: ") || !strings.Contains(text, bench.ErrAway.Error()) {
				t.Errorf("the agent reads %q", text)
			}
		case err := <-turn:
			if !errors.Is(err, bench.ErrAway) {
				t.Errorf("the turn ended with %v", err)
			}
		case <-limit:
			t.Fatal("something still waits")
		}
	}
	eventually(t, "the main computer has let go of the server", func() bool { return site.open.Load() == 0 })
}

// card waits until the operator is asked once, on the main computer.
func (o *office) card() store.Message {
	o.t.Helper()
	var cards []store.Message
	eventually(o.t, "the operator is asked", func() bool {
		var err error
		if cards, err = o.main.bench.Store.WaitingCalls(context.Background(), o.chat); err != nil {
			o.t.Fatal(err)
		}
		return len(cards) == 1
	})
	return cards[0]
}

func (o *office) press(card store.Message, option string) {
	o.t.Helper()
	if _, err := o.main.bench.Store.QueueAnswer(context.Background(), card.ID, "press-"+card.ID, "", option); err != nil {
		o.t.Error(err)
	}
}

// settled waits until a card is closed and gives what it says then.
func (o *office) settled(card store.Message) string {
	o.t.Helper()
	eventually(o.t, "the card is closed", func() bool {
		var err error
		if card, err = o.main.bench.Store.Message(context.Background(), card.ID); err != nil {
			o.t.Fatal(err)
		}
		return card.Card.Answered != ""
	})
	return card.Card.Answered
}

// waiting is a turn of a worker on the other computer, with a web server of the
// project's that the operator has to be asked about.
type waiting struct {
	*website
	place bench.Place
	turn  *runner.Turn
	stop  func()
	over  chan error
}

func (o *office) asks(does func(*agent)) waiting {
	o.t.Helper()
	w := waiting{website: newWebsite(o.t), over: make(chan error, 1)}
	o.allow(map[string]store.MCPRoles{o.main.use(map[string]store.MCPEdit{"tracker": w.edit()})["tracker"]: {Worker: store.MCPAsk}})
	if err := o.main.bench.Store.UpdateMember(o.t.Context(), store.Member{ID: "worker:3", ProjectID: o.project, Kind: "worker", Name: "Worker 3", State: "running"}); err != nil {
		o.t.Fatal(err)
	}
	there, tree := o.part()
	w.place = o.sit(there, tree)
	o.helper.agent = func(a *agent) (any, string) {
		a.tools()
		does(a)
		return nil, runner.OutcomeCompleted
	}
	ctx, stop := context.WithCancel(o.t.Context())
	w.stop = stop
	began := make(chan *runner.Turn, 1)
	go func() {
		_, err := o.ask(ctx, w.place, bench.Seat{Member: "worker:3"}, "Begin", func(turn *runner.Turn) { began <- turn })
		w.over <- err
	}()
	w.turn = <-began
	return w
}

// An agent on another computer waits for the same answer as one on the main
// computer, where the card is and the call is made.
func TestTheOperatorIsAskedForAnAgentOnAnotherComputer(t *testing.T) {
	t.Parallel()
	said := make(chan string)
	o := newOffice(t)
	site := o.asks(func(a *agent) {
		for range 3 {
			said <- a.tool("tracker__find", nil)
		}
		said <- a.tool("tracker__refuse", nil)
	})
	defer site.stop()
	card := o.card()
	if card.Text != "Worker 3 wants to use `find` of tracker." || site.calls.Load() != 0 {
		t.Fatalf("%q, after %d calls", card.Text, site.calls.Load())
	}
	if limit := o.helper.opens[0].ToolTimeout; limit <= time.Hour {
		t.Errorf("the agent there gives up after %s", limit)
	}
	o.press(card, "decline_permission")
	if text := <-said; !strings.Contains(text, "doesn't allow this call") || site.calls.Load() != 0 {
		t.Errorf("denied: %q", text)
	}
	o.press(o.card(), "always_allow")
	for range 2 {
		if text := <-said; text != "found" {
			t.Errorf("always allowed: %q", text)
		}
	}
	o.press(o.card(), "never_allow")
	if text := <-said; !strings.Contains(text, "never allows") || site.calls.Load() != 2 {
		t.Errorf("never allowed: %q", text)
	}
	if err := <-site.over; err != nil {
		t.Fatal(err)
	}
	o.helper.agent = func(a *agent) (any, string) {
		if names := a.tools(); !slices.Contains(names, "tracker__find") || slices.Contains(names, "tracker__refuse") {
			t.Errorf("the next one has %q", names)
		}
		return nil, runner.OutcomeCompleted
	}
	if _, err := o.ask(t.Context(), site.place, bench.Seat{Member: "worker:3"}, "Again", nil); err != nil {
		t.Fatal(err)
	}
}

// A message for the agent sets its call aside there too, a short break of the
// connection does nothing to the card, and a stop closes it.
func TestACallWaitsOnTheMainComputer(t *testing.T) {
	t.Parallel()
	o, said := patientOffice(t, 20*time.Second), make(chan string)
	o.helper.Close()
	eventually(t, "it is away", func() bool { return !o.main.List()[1].Reachable })
	o.helper.cfg.Grace = 20 * time.Second
	o.helper.start()
	site := o.asks(func(a *agent) {
		said <- a.tool("tracker__find", nil)
		<-a.steered
		said <- a.tool("tracker__find", nil)
		a.tool("tracker__refuse", nil)
	})
	defer site.stop()
	o.card()
	if err := site.turn.Steer(t.Context(), "Use green."); err != nil {
		t.Fatal(err)
	}
	if text := <-said; !strings.Contains(text, "hasn't answered yet") {
		t.Fatalf("after a message: %q", text)
	}
	o.cable.set(true)
	time.Sleep(200 * time.Millisecond)
	o.cable.set(false)
	o.press(o.card(), "allow_permission")
	if text := <-said; text != "found" || site.calls.Load() != 1 {
		t.Fatalf("allowed after a break: %q", text)
	}
	card := o.card()
	if card.Card.Permission.Tool != "refuse" {
		t.Fatalf("%+v", card.Card.Permission)
	}
	site.stop()
	if note := o.settled(card); !strings.Contains(note, "isn't waiting") {
		t.Errorf("the card says %q", note)
	}
	if <-site.over; site.calls.Load() != 1 {
		t.Error("a call that nobody allowed was made")
	}
}

// The card is gone when the other computer is, and the agent there doesn't wait
// for good.
func TestTheConnectionBreaksWhileACardWaits(t *testing.T) {
	t.Parallel()
	said := make(chan string, 1)
	o := newOffice(t)
	site := o.asks(func(a *agent) { said <- a.tool("tracker__find", nil) })
	defer site.stop()
	card := o.card()
	o.cable.set(true)
	if note := o.settled(card); !strings.HasPrefix(note, "Worker 3 isn't waiting") {
		t.Errorf("the card says %q", note)
	}
	if err := <-site.over; !errors.Is(err, bench.ErrAway) {
		t.Errorf("the turn ended with %v", err)
	}
	if text := <-said; !strings.Contains(text, bench.ErrAway.Error()) || site.calls.Load() != 0 {
		t.Errorf("the agent reads %q", text)
	}
}
