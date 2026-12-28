package link

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/TKrisee/slop-machine/internal/credential"
	"github.com/TKrisee/slop-machine/internal/credential/credentialtest"
)

var quick = tempo{beat: 20 * time.Millisecond, silence: 500 * time.Millisecond, grace: 20 * time.Second,
	pause: 5 * time.Millisecond, longest: 20 * time.Millisecond, code: time.Minute}

func config(t *testing.T, name string, methods map[string]Handler) Config {
	t.Helper()
	identity, err := LoadIdentity(t.Context(), credential.New(credentialtest.New(), name))
	if err != nil {
		t.Fatal(err)
	}
	return Config{Identity: identity, Name: name, Version: "1.0.0", Methods: methods, tempo: quick}
}

func startMain(t *testing.T, cfg MainConfig) *Main {
	t.Helper()
	if cfg.Save == nil {
		cfg.Save = func([]Paired) error { return nil }
	}
	m, err := NewMain(cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = m.Close() })
	return m
}

// at is the main computer's address for a test on this one.
func (m *Main) at() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return (&net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: m.port}).String()
}

// talking waits for a conversation with a client.
func (m *Main) talking(t *testing.T, client Config, id string) (peer *Peer) {
	t.Helper()
	eventually(t, "they talk", func() bool {
		peer = m.Peer(client.Identity.Fingerprint)
		return peer != nil && peer.id == id
	})
	return peer
}

func eventually(t *testing.T, what string, done func() bool) {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); !done(); time.Sleep(time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("never happened: " + what)
		}
	}
}

// cable is the network between two computers, which can be cut.
type cable struct {
	net.Listener
	to    string
	mu    sync.Mutex
	cut   bool
	conns []net.Conn
}

func newCable(t *testing.T, to string) *cable {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { listener.Close() })
	c := &cable{Listener: listener, to: to}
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
				for _, way := range [][2]net.Conn{{near, far}, {far, near}} {
					go func() { _, _ = io.Copy(way[0], way[1]); way[0].Close() }()
				}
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

// connect pairs two computers and connects them over a cable.
func connect(t *testing.T, mainCfg MainConfig, helperCfg Config) (*Main, *Client, *cable) {
	t.Helper()
	m := startMain(t, mainCfg)
	shown, err := m.Pair()
	if err != nil {
		t.Fatal(err)
	}
	main, err := Join(t.Context(), helperCfg, m.at(), shown.Code)
	if err != nil {
		t.Fatal(err)
	}
	wire := newCable(t, main.Address)
	main.Address = wire.Addr().String()
	c := Connect(helperCfg, main)
	t.Cleanup(c.Close)
	eventually(t, "the client is connected", func() bool { return c.State().Connected && m.Peer(helperCfg.Identity.Fingerprint) != nil })
	return m, c, wire
}

func TestTheKeyIsMadeOnce(t *testing.T) {
	vault := credential.New(credentialtest.New(), "data")
	first, err := LoadIdentity(t.Context(), vault)
	again, againErr := LoadIdentity(t.Context(), vault)
	if err := errors.Join(err, againErr); err != nil || first.Fingerprint != again.Fingerprint {
		t.Fatal("the computer has another key after a restart", err)
	}
}

func TestPairing(t *testing.T) {
	var saved []Paired
	m := startMain(t, MainConfig{Config: config(t, "Mac", nil), Save: func(list []Paired) error { saved = list; return nil }})
	helper := config(t, "PC\x1b[31m", nil)
	join := func(code string) error {
		t.Helper()
		main, err := Join(t.Context(), helper, m.at(), code)
		if err == nil && (main.Name != "Mac" || main.Fingerprint != m.cfg.Identity.Fingerprint) {
			t.Fatalf("joined %+v", main)
		}
		return err
	}
	if m.server != nil {
		t.Fatal("it listens without a client or a code")
	}
	pair := func() string {
		t.Helper()
		shown, err := m.Pair()
		if err != nil || len(shown.Code) != 19 || len(shown.Addresses) == 0 {
			t.Fatal(shown, err)
		}
		return shown.Code
	}

	old := pair()
	code := pair()
	if err := join(old); !errors.Is(err, ErrCode) {
		t.Fatal("a code counts that a newer one replaced", err)
	}
	m.StopPairing()
	if err := join(code); err == nil {
		t.Fatal("a code counts after it was ended")
	}
	eventually(t, "it stops listening without a code", func() bool {
		m.mu.Lock()
		defer m.mu.Unlock()
		return m.server == nil
	})

	code = pair()
	m.code.until = time.Now()
	if err := join(code); !errors.Is(err, ErrCode) {
		t.Fatal("an old code counts", err)
	}
	code = pair()
	for range 6 { // nobody can end the code with wrong ones
		if err := join("AAAA-AAAA-AAAA-AAAA"); !errors.Is(err, ErrCode) {
			t.Fatal(err)
		}
	}
	if len(m.Clients()) != 0 || saved != nil {
		t.Fatal("somebody got in without the code")
	}
	if err := join(" " + strings.ToLower(strings.ReplaceAll(code, "-", " "))); err != nil {
		t.Fatal(err)
	}
	if err := join(code); !errors.Is(err, ErrCode) {
		t.Fatal("a code counts twice", err)
	}
	if conn, err := helper.ready().dial(t.Context(), m.at(), talkProtocol, ""); err == nil {
		conn.Close()
		t.Fatal("a main computer whose key isn't known counts")
	}
	if want := []Paired{{Fingerprint: helper.Identity.Fingerprint, Name: "PC[31m"}}; !slices.Equal(saved, want) {
		t.Fatalf("saved %+v", saved)
	}
}

// Somebody between the two sees the question and passes it on, but has
// other keys than the ones it is about.
func TestARelayGetsNowhere(t *testing.T) {
	m := startMain(t, MainConfig{Config: config(t, "Mac", nil)})
	shown, err := m.Pair()
	if err != nil {
		t.Fatal(err)
	}
	between := config(t, "Relay", nil)
	relay, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{Certificates: []tls.Certificate{between.Identity.certificate},
		NextProtos: []string{pairProtocol}, ClientAuth: tls.RequireAnyClientCert})
	if err != nil {
		t.Fatal(err)
	}
	defer relay.Close()
	passed := make(chan answer, 1)
	go func() {
		var asked question
		var said answer
		defer func() { passed <- said }()
		near, err := relay.Accept()
		if err != nil {
			t.Error(err)
			return
		}
		defer near.Close()
		far, err := between.dial(t.Context(), m.at(), pairProtocol, "")
		if err == nil {
			defer far.Close()
			err = errors.Join(readLine(lines(near, 4<<10), &asked), writeLine(far, asked), readLine(lines(far, 4<<10), &said), writeLine(near, said))
		}
		if err != nil {
			t.Error(err)
		}
	}()
	if _, err := Join(t.Context(), config(t, "PC", nil), relay.Addr().String(), shown.Code); !errors.Is(err, ErrCode) {
		t.Fatal("the helper trusts the relay", err)
	}
	if said := <-passed; said.Proof != nil || len(m.Clients()) != 0 {
		t.Fatal("the main computer trusts the relay")
	}
}

func TestOnlyPairedComputersGetIn(t *testing.T) {
	m, _, _ := connect(t, MainConfig{Config: config(t, "Mac", nil), Handler: http.NotFoundHandler()}, config(t, "PC", nil))
	stranger := config(t, "Stranger", nil)
	for _, shown := range []bool{false, true} {
		if shown {
			if _, err := m.Pair(); err != nil {
				t.Fatal(err)
			}
		}
		for _, protocol := range []string{talkProtocol, webProtocol, "", pairProtocol} {
			if shown && protocol == pairProtocol {
				continue
			}
			conn, err := stranger.dial(t.Context(), m.at(), protocol, "")
			if err != nil {
				continue // refused in the handshake
			}
			_, _ = conn.Write([]byte("GET / HTTP/1.1\r\nHost: main\r\n\r\n"))
			if n, err := conn.Read(make([]byte, 1)); n != 0 || err == nil {
				t.Fatalf("a stranger got an answer for %q", protocol)
			}
			conn.Close()
		}
	}
}

type arrivals struct {
	net.Listener
	from []string
}

type arrived struct {
	net.Conn
	from   net.Addr
	closed *bool
}

func (a arrived) RemoteAddr() net.Addr { return a.from }
func (a arrived) Close() error         { *a.closed = true; return nil }

func (a *arrivals) Accept() (net.Conn, error) {
	if len(a.from) == 0 {
		return nil, net.ErrClosed
	}
	from := net.TCPAddrFromAddrPort(netip.MustParseAddrPort(a.from[0]))
	a.from = a.from[1:]
	return arrived{from: from, closed: new(bool)}, nil
}

func TestOnlyTheLocalNetwork(t *testing.T) {
	arriving := &arrivals{from: []string{"8.8.8.8:1", "[2001:db8::1]:1", "[::ffff:9.9.9.9]:1", "100.64.0.1:1",
		"192.168.1.20:1", "10.1.2.3:1", "127.0.0.1:1", "[fe80::1]:1", "[::ffff:172.16.0.9]:1"}}
	g := newGuard(arriving)
	var in []string
	for {
		conn, err := g.Accept()
		if err != nil {
			break
		}
		in = append(in, conn.RemoteAddr().String())
	}
	if len(in) != 5 || in[0] != "192.168.1.20:1" {
		t.Fatal("let in:", in)
	}
	for range maxConnections + 1 {
		arriving.from = append(arriving.from, "192.168.0.7:1")
	}
	var held []net.Conn
	for conn, err := g.Accept(); err == nil; conn, err = g.Accept() {
		held = append(held, conn)
	}
	if len(held) != maxConnections {
		t.Fatal("one address holds connections:", len(held))
	}
	held[0].Close()
	held[0].Close()
	arriving.from = []string{"192.168.0.7:1", "192.168.0.7:1"}
	if _, err := g.Accept(); err != nil {
		t.Fatal("a closed connection still counts")
	}
	if _, err := g.Accept(); err == nil {
		t.Fatal("a connection closed twice counts twice")
	}
	if _, err := Join(t.Context(), config(t, "PC", nil), "8.8.8.8:47810", "AAAA"); !errors.Is(err, ErrPublic) {
		t.Fatal("it dials a public address:", err)
	}
}

// count is a method that sends numbers, and returns how many.
func count(ctx context.Context, _ *Peer, in json.RawMessage, send func(any) error) (any, error) {
	var to int
	if err := json.Unmarshal(in, &to); err != nil {
		return nil, err
	}
	for i := range to {
		if err := send(i); err != nil {
			return nil, err
		}
		if i%50 == 0 {
			time.Sleep(time.Millisecond)
		}
	}
	return to, nil
}

func TestAShortBreakLosesNothing(t *testing.T) {
	methods := map[string]Handler{"count": count}
	m, c, wire := connect(t, MainConfig{Config: config(t, "Mac", methods)}, config(t, "PC", methods))
	client := m.Peer(c.cfg.Identity.Fingerprint)
	const events = 2000
	var both sync.WaitGroup
	for _, peer := range []*Peer{client, c.Peer(), client, c.Peer()} {
		both.Go(func() {
			next, total := 0, 0
			err := peer.Call(t.Context(), "count", events, &total, func(event json.RawMessage) {
				var number int
				if json.Unmarshal(event, &number) != nil || number != next {
					t.Errorf("got %s instead of %d", event, next)
				}
				next++
			})
			if err != nil || next != events || total != events {
				t.Error("the call broke:", next, total, err)
			}
		})
	}
	for range 4 {
		time.Sleep(20 * time.Millisecond)
		wire.set(true)
		time.Sleep(30 * time.Millisecond)
		wire.set(false)
	}
	both.Wait()
	if m.Peer(c.cfg.Identity.Fingerprint) != client {
		t.Fatal("a short break began a new conversation")
	}
}

// hold is a method that runs until its caller gives up, and says why it ended.
func hold(ended chan error) Handler {
	return func(ctx context.Context, _ *Peer, _ json.RawMessage, send func(any) error) (any, error) {
		_ = send("runs")
		<-ctx.Done()
		ended <- context.Cause(ctx)
		return nil, ctx.Err()
	}
}

// held calls hold and returns once it runs.
func held(ctx context.Context, peer *Peer) <-chan error {
	runs, done := make(chan struct{}), make(chan error, 1)
	go func() {
		done <- peer.Call(ctx, "hold", nil, nil, func(json.RawMessage) { close(runs) })
	}()
	select {
	case <-runs:
		return done
	case err := <-done:
		panic(err) // it never ran
	}
}

func TestALongBreakEndsTheCalls(t *testing.T) {
	ended := make(chan error, 2)
	methods := map[string]Handler{"hold": hold(ended)}
	mainCfg, helperCfg := config(t, "Mac", methods), config(t, "PC", methods)
	mainCfg.tempo.grace, helperCfg.tempo.grace = 100*time.Millisecond, 100*time.Millisecond
	began := make(chan *Peer, 4)
	helperCfg.Began = func(p *Peer) { began <- p }
	m, c, wire := connect(t, MainConfig{Config: mainCfg}, helperCfg)
	first := <-began
	fingerprint := helperCfg.Identity.Fingerprint
	calls := []<-chan error{held(t.Context(), m.Peer(fingerprint)), held(t.Context(), c.Peer())}
	wire.set(true)
	for _, call := range calls {
		if err := <-call; !errors.Is(err, ErrLost) {
			t.Fatal("the caller got", err)
		}
		if err := <-ended; !errors.Is(err, ErrLost) {
			t.Fatal("the handler got", err)
		}
	}
	eventually(t, "both show the break", func() bool {
		state := c.State()
		return !state.Connected && !state.Since.IsZero() && state.Problem != nil && !m.Clients()[0].Connected
	})
	if m.Peer(fingerprint) != nil || c.Peer() != nil {
		t.Fatal("the conversation goes on after a long break")
	}
	if err := first.Call(t.Context(), "hold", nil, nil, nil); !errors.Is(err, ErrLost) {
		t.Fatal("a call of the old conversation got", err)
	}
	wire.set(false)
	if next := <-began; next == first {
		t.Fatal("the old conversation goes on")
	}
}

func TestItListensOnceThePortIsFree(t *testing.T) {
	mainCfg := MainConfig{Config: config(t, "Mac", nil)}
	helperCfg := config(t, "PC", nil)
	m, _, _ := connect(t, mainCfg, helperCfg)
	mainCfg.Port, mainCfg.Clients = m.port, []Paired{{Fingerprint: helperCfg.Identity.Fingerprint, Name: "PC"}}
	mainCfg.Save = func([]Paired) error { return nil }
	_ = m.Close()
	other, err := net.Listen("tcp4", fmt.Sprintf(":%d", mainCfg.Port))
	if err != nil {
		t.Fatal(err)
	}
	m, err = NewMain(mainCfg)
	if err == nil {
		t.Fatal("two programs listen on one port")
	}
	defer m.Close()
	other.Close()
	eventually(t, "the client is back", func() bool { return m.Peer(helperCfg.Identity.Fingerprint) != nil })
}

func TestARestartBeginsANewConversation(t *testing.T) {
	ended := make(chan error, 1)
	mainCfg := MainConfig{Config: config(t, "Mac", nil)}
	helperCfg := config(t, "PC", map[string]Handler{"hold": hold(ended)})
	m, c, _ := connect(t, mainCfg, helperCfg)
	old := m.Peer(helperCfg.Identity.Fingerprint)
	call := held(t.Context(), old)
	c.Close()
	<-ended
	again := Connect(helperCfg, c.main)
	defer again.Close()
	if err := <-call; !errors.Is(err, ErrLost) {
		t.Fatal(err)
	}
	eventually(t, "a new conversation", func() bool {
		p := m.Peer(helperCfg.Identity.Fingerprint)
		return p != nil && p != old
	})

	// The main computer's app starts again, with what it saved.
	call = held(t.Context(), m.Peer(helperCfg.Identity.Fingerprint))
	mainCfg.Port, mainCfg.Clients = m.port, []Paired{{Fingerprint: helperCfg.Identity.Fingerprint, Name: "PC"}}
	_ = m.Close()
	if err := <-call; !errors.Is(err, ErrLost) {
		t.Fatal(err)
	}
	m = startMain(t, mainCfg)
	if err := <-ended; !errors.Is(err, ErrLost) {
		t.Fatal("the handler got", err)
	}
	eventually(t, "the client is back", func() bool { return m.Peer(helperCfg.Identity.Fingerprint) != nil && m.Clients()[0].Connected })
}

func TestCancelAndErrorsArrive(t *testing.T) {
	ended := make(chan error, 1)
	m, c, wire := connect(t, MainConfig{Config: config(t, "Mac", nil)}, config(t, "PC", map[string]Handler{
		"hold": hold(ended),
		"fail": func(context.Context, *Peer, json.RawMessage, func(any) error) (any, error) {
			return nil, errors.New("no room")
		},
	}))
	peer := m.Peer(c.cfg.Identity.Fingerprint)
	ctx, cancel := context.WithCancel(t.Context())
	call := held(ctx, peer)
	wire.set(true)
	cancel() // it gets there after the break
	if err := <-call; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	wire.set(false)
	if err := <-ended; !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	sent := peer.sent
	if err := peer.Call(ctx, "fail", nil, nil, nil); !errors.Is(err, context.Canceled) || peer.sent != sent {
		t.Fatal("a call began that was given up before", err)
	}
	if err := peer.Call(t.Context(), "fail", nil, nil, nil); err != RemoteError("no room") {
		t.Fatal(err)
	}
	if err := peer.Call(t.Context(), "run", "rm -rf /", nil, nil); err == nil {
		t.Fatal("a method that nobody registered ran")
	}
	if err := peer.Call(t.Context(), "fail", strings.Repeat("x", maxMessage), nil, nil); !errors.Is(err, errTooLarge) {
		t.Fatal(err)
	}
}

func TestRemoveCutsOff(t *testing.T) {
	ended := make(chan error, 1)
	inside, handled := make(chan struct{}), make(chan error, 1)
	fail, saves := false, 0
	m, c, _ := connect(t, MainConfig{Config: config(t, "Mac", nil), Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/who" {
			_, _ = io.WriteString(w, From(r).Name)
			return
		}
		close(inside)
		<-r.Context().Done()
		handled <- context.Cause(r.Context())
	}), Save: func([]Paired) error {
		if fail {
			return errors.New("disk full")
		}
		saves++
		return nil
	}}, config(t, "PC", map[string]Handler{"hold": hold(ended)}))
	web := &http.Client{Transport: c}
	reply, err := web.Get("http://main/who")
	if err != nil {
		t.Fatal(err)
	}
	if name, _ := io.ReadAll(reply.Body); string(name) != "PC" {
		t.Fatalf("the handler took it for %q", name)
	}
	reply.Body.Close()
	request := make(chan error, 1)
	body, more := io.Pipe()
	go func() {
		_, _ = more.Write([]byte("the handler doesn't read this"))
	}()
	go func() {
		reply, err := web.Post("http://main/files", "", body)
		if err == nil {
			_, err = io.ReadAll(reply.Body)
			reply.Body.Close()
		}
		request <- err
	}()
	<-inside
	call := held(t.Context(), m.Peer(c.cfg.Identity.Fingerprint))
	if _, err := m.Pair(); err != nil { // so that it goes on listening
		t.Fatal(err)
	}
	fail = true
	if m.Remove(c.cfg.Identity.Fingerprint) == nil {
		t.Fatal("nobody hears that the list couldn't be saved")
	}
	fail = false
	if err := m.Remove(c.cfg.Identity.Fingerprint); err != nil || saves != 2 {
		t.Fatal("the second time didn't save it", saves, err)
	}
	if err := <-call; !errors.Is(err, ErrLost) {
		t.Fatal(err)
	}
	if err := <-handled; !errors.Is(err, ErrLost) {
		t.Fatal("the handler of a removed computer's request got", err)
	}
	more.Close()
	if <-request == nil {
		t.Fatal("a removed computer got an answer")
	}
	eventually(t, "the client knows it is refused", func() bool { return errors.Is(c.State().Problem, ErrRefused) })
	if len(m.Clients()) != 0 {
		t.Fatal(m.Clients())
	}
}

func TestAnotherVersionOnlyLearnsThat(t *testing.T) {
	mainCfg, helperCfg := config(t, "Mac", nil), config(t, "PC", nil)
	m := startMain(t, MainConfig{Config: mainCfg, Handler: http.NotFoundHandler()})
	shown, err := m.Pair()
	if err != nil {
		t.Fatal(err)
	}
	newer := helperCfg
	newer.Version = "1.1.0"
	var version *VersionError
	if _, err := Join(t.Context(), newer, m.at(), shown.Code); !errors.As(err, &version) || version.Theirs != "1.0.0" {
		t.Fatal(err)
	}
	main, err := Join(t.Context(), helperCfg, m.at(), shown.Code)
	if err != nil {
		t.Fatal("asking with another version used up the code:", err)
	}
	before := Connect(helperCfg, main)
	eventually(t, "they talk", func() bool { return before.Peer() != nil && m.Peer(helperCfg.Identity.Fingerprint) != nil })
	before.Close() // for the update
	c := Connect(newer, main)
	defer c.Close()
	eventually(t, "both show it", func() bool {
		state := m.Clients()[0]
		return errors.As(c.State().Problem, &version) && state.Version == "1.1.0" && !state.Connected
	})
	if c.Peer() != nil || m.Peer(helperCfg.Identity.Fingerprint) != nil {
		t.Fatal("two versions talk")
	}
	// It tries again and again, which isn't being there for work.
	seen, asked := m.Clients()[0].Seen, func() int { m.mu.Lock(); defer m.mu.Unlock(); return m.clients[0].greeted }
	once := asked()
	eventually(t, "it asks again", func() bool { return asked() > once })
	if m.Clients()[0].Seen != seen {
		t.Fatal("a computer with another version counts as seen")
	}
	if _, err := (&http.Client{Transport: c}).Get("http://main/"); !errors.Is(err, ErrLost) {
		t.Fatal(err)
	}
	ask, err := http.NewRequest("GET", "https://"+main.Address, nil)
	if err != nil {
		t.Fatal(err)
	}
	if reply, err := c.web.RoundTrip(ask); err != nil || reply.StatusCode != http.StatusForbidden {
		t.Fatal(reply, err)
	}
}

func TestAnotherAccountIsRefusedUntilItIsTheSame(t *testing.T) {
	type accounts = map[string]Account
	using := func(first accounts) (*atomic.Pointer[accounts], func() map[string]Account) {
		var now atomic.Pointer[accounts]
		now.Store(&first)
		return &now, func() map[string]Account { return *now.Load() }
	}
	company := accounts{"codex": {ID: "owner@company.example", Workspace: "w1"}, "claude": {ID: "owner@company.example"}}
	private := accounts{"codex": {ID: "me@private.example"}, "claude": {ID: "owner@company.example"}}
	ended := make(chan error, 1)
	mainCfg, helperCfg := config(t, "Mac", nil), config(t, "PC", map[string]Handler{"work": func(ctx context.Context, _ *Peer, _ json.RawMessage, _ func(any) error) (any, error) {
		<-ctx.Done()
		ended <- context.Cause(ctx)
		return nil, ctx.Err()
	}})
	ours, mine := using(company)
	theirs, its := using(accounts{"codex": {ID: company["codex"].ID}, "claude": {}})
	mainCfg.Accounts, helperCfg.Accounts = mine, its
	m, c, _ := connect(t, MainConfig{Config: mainCfg}, helperCfg)
	who := helperCfg.Identity.Fingerprint
	talks := func() bool { return !c.Renew() && c.State().Connected && m.Clients()[0].Connected }

	// What isn't known yet, or isn't on both, is no other account.
	eventually(t, "Codex has the same one", func() bool { return c.Agreed("codex") })
	if c.Agreed("claude") {
		t.Fatal("an account that isn't known counts as the same")
	}
	theirs.Store(&company)
	eventually(t, "Claude's is known", func() bool { return c.Agreed("claude") && talks() })
	first := m.Peer(who)
	theirs.Store(&accounts{"codex": {ID: company["codex"].ID}, "claude": company["claude"]})
	eventually(t, "nothing has changed", func() bool { return c.Agreed("codex") && talks() })
	if m.Peer(who) != first {
		t.Fatal("the conversation ended without a reason")
	}
	theirs.Store(&accounts{"claude": company["claude"]})
	eventually(t, "it goes on without Codex", talks)
	if m.Peer(who) == first {
		t.Fatal("what ran with the account that is gone goes on")
	}
	theirs.Store(&company)
	eventually(t, "it is taken with Codex again", talks)

	call := make(chan error, 1)
	go func() { call <- m.Peer(who).Call(t.Context(), "work", nil, nil, nil) }()
	eventually(t, "the call is there", func() bool { p := c.Peer(); p.mu.Lock(); defer p.mu.Unlock(); return len(p.serving) == 1 })
	refused := func(theirID, ourID string) {
		t.Helper()
		var other *AccountError
		eventually(t, "both show it", func() bool {
			state := m.Clients()[0]
			return errors.As(c.State().Problem, &other) && other.Theirs["codex"].ID == ourID && !state.Connected &&
				slices.Equal(Differ(*ours.Load(), state.Accounts), []string{"codex"}) && state.Accounts["codex"].ID == theirID
		})
		if c.Peer() != nil || m.Peer(who) != nil {
			t.Fatal("two accounts work together")
		}
	}
	theirs.Store(&private)
	c.Renew()
	refused("me@private.example", "owner@company.example")
	if err := <-call; !errors.Is(err, ErrLost) {
		t.Fatal(err)
	}
	if err := <-ended; !errors.Is(err, ErrLost) {
		t.Fatal("the work there didn't end:", err)
	}
	theirs.Store(&company)
	eventually(t, "it comes back by itself", talks)

	// The main computer's own can change too, also only the workspace.
	other := accounts{"codex": {ID: "owner@company.example", Workspace: "w2"}}
	ours.Store(&other)
	m.Renew()
	refused("owner@company.example", "owner@company.example")
	ours.Store(&company)
	m.Renew()
	eventually(t, "it comes back by itself", talks)
}

// A stolen client can say whatever it likes. It loses its conversation, and
// the main computer goes on.
func TestWhoBreaksTheRulesIsCutOff(t *testing.T) {
	cfg := config(t, "Mac", map[string]Handler{"hold": hold(make(chan error, 4*maxCalls))})
	cfg.tempo.silence = time.Minute
	m := startMain(t, MainConfig{Config: cfg})
	shown, err := m.Pair()
	if err != nil {
		t.Fatal(err)
	}
	helper := config(t, "PC", nil)
	main, err := Join(t.Context(), helper, m.at(), shown.Code)
	if err != nil {
		t.Fatal(err)
	}
	var many strings.Builder
	for i := range maxCalls + 1 {
		line, _ := json.Marshal(frame{N: uint64(i + 1), Kind: kindCall, Call: uint64(i + 1), Method: "hold"})
		many.Write(append(line, '\n'))
	}
	for name, said := range map[string]string{
		"no message":           "hello\n",
		"a number left out":    `{"n":2,"kind":"call","call":1,"method":"hold"}` + "\n",
		"a number never sent":  `{"got":7}` + "\n",
		"a kind nobody knows":  `{"n":1,"kind":"run"}` + "\n",
		"the same call twice":  `{"n":1,"kind":"call","call":1,"method":"hold"}` + "\n" + `{"n":2,"kind":"call","call":1,"method":"hold"}` + "\n",
		"a line without end":   strings.Repeat("x", maxMessage+100<<10),
		"more calls than fair": many.String(),
	} {
		conn, err := helper.dial(t.Context(), main.Address, talkProtocol, main.Fingerprint)
		if err != nil {
			t.Fatal(err)
		}
		in := lines(newAlive(conn, 5*time.Second), maxMessage)
		var greeting hello
		if err := errors.Join(writeLine(conn, hello{Version: "1.0.0", Conversation: "made up", Got: 99}), readLine(in, &greeting), writeLine(conn, frame{})); err != nil {
			t.Fatal(name, err)
		}
		peer := m.talking(t, helper, greeting.Conversation)
		go func() { _, _ = io.WriteString(conn, said) }()
		select {
		case <-peer.Done():
		case <-time.After(5 * time.Second):
			t.Error("it goes on after", name)
		}
		conn.Close()
	}

	// It confirms two messages, and then says that it has none.
	var going hello
	for _, got := range []uint64{2, 0} {
		conn, err := helper.dial(t.Context(), main.Address, talkProtocol, main.Fingerprint)
		if err != nil {
			t.Fatal(err)
		}
		in, asked := lines(newAlive(conn, 5*time.Second), maxMessage), hello{Version: "1.0.0", Conversation: going.Conversation}
		if err := errors.Join(writeLine(conn, asked), readLine(in, &going), writeLine(conn, frame{})); err != nil {
			t.Fatal(err)
		}
		peer := m.talking(t, helper, going.Conversation)
		go func() { _ = peer.Call(t.Context(), "a", nil, nil, nil) }()
		go func() { _ = peer.Call(t.Context(), "b", nil, nil, nil) }()
		var last frame
		for want := peer.received() + 2; last.N < want; {
			if err := readLine(in, &last); err != nil {
				t.Fatal(err)
			}
		}
		if got == 2 {
			_ = writeLine(conn, frame{Got: 2})
			eventually(t, "it is confirmed", func() bool { peer.mu.Lock(); defer peer.mu.Unlock(); return len(peer.out) == 0 })
		}
		conn.Close()
	}
}

// Too many calls at once fail, and so does too much in them. The conversation
// goes on, also when many were given up during a break.
func TestManyCallsAtOnce(t *testing.T) {
	free := make(chan struct{})
	m, c, wire := connect(t, MainConfig{Config: config(t, "Mac", nil)}, config(t, "PC", map[string]Handler{
		"keep": func(context.Context, *Peer, json.RawMessage, func(any) error) (any, error) { <-free; return nil, nil },
	}))
	peer := m.Peer(c.cfg.Identity.Fingerprint)
	wire.set(true)
	for range 3 {
		ctx, giveUp := context.WithCancel(t.Context())
		var all sync.WaitGroup
		for range maxCalls {
			all.Go(func() { _ = peer.Call(ctx, "nothing", nil, nil, nil) })
		}
		eventually(t, "all are open", func() bool { peer.mu.Lock(); defer peer.mu.Unlock(); return len(peer.calls) == maxCalls })
		if err := peer.Call(t.Context(), "nothing", nil, nil, nil); err != errTooMuch {
			t.Fatal(err)
		}
		giveUp()
		all.Wait()
	}
	wire.set(false)
	eventually(t, "the other side has ended them", func() bool { peer.mu.Lock(); defer peer.mu.Unlock(); return len(peer.calls) == 0 })
	refused := make(chan error, 40)
	for range 40 {
		go func() { refused <- peer.Call(t.Context(), "keep", strings.Repeat("x", 1<<20), nil, nil) }()
	}
	if err := <-refused; err != RemoteError(errTooMuch.Error()) {
		t.Fatal(err)
	}
	close(free)
	for range 39 {
		if err := <-refused; err != nil && err != RemoteError(errTooMuch.Error()) {
			t.Fatal(err)
		}
	}
	if m.Peer(c.cfg.Identity.Fingerprint) != peer {
		t.Fatal("too much at once ended the conversation")
	}
}

// While nobody takes an event, connections come and go. Nothing of them
// stays, and the event comes once.
func TestBreaksWhileTheReaderIsBusy(t *testing.T) {
	m, c, wire := connect(t, MainConfig{Config: config(t, "Mac", nil)}, config(t, "PC", map[string]Handler{"count": count}))
	peer := m.Peer(c.cfg.Identity.Fingerprint)
	busy, waits, next := make(chan struct{}), make(chan struct{}), 0
	done := make(chan error, 1)
	go func() {
		done <- peer.Call(t.Context(), "count", 20, nil, func(event json.RawMessage) {
			if string(event) != fmt.Sprint(next) {
				t.Errorf("got %s instead of %d", event, next)
			}
			if next == 3 {
				close(waits)
				<-busy
			}
			next++
		})
	}()
	<-waits
	before := runtime.NumGoroutine()
	for range 30 {
		wire.set(true)
		eventually(t, "both notice", func() bool { return !c.State().Connected && !peer.connected() })
		wire.set(false)
		eventually(t, "it is connected", func() bool { return c.State().Connected && peer.connected() })
	}
	eventually(t, "the old readers are gone", func() bool { return runtime.NumGoroutine() < before+20 })
	close(busy)
	if err := <-done; err != nil || next != 20 {
		t.Fatal(next, err)
	}
}

// A hello that arrives after the client has connected again changes nothing.
func TestALateHello(t *testing.T) {
	m, c, _ := connect(t, MainConfig{Config: config(t, "Mac", nil)}, config(t, "PC", nil))
	peer := m.Peer(c.cfg.Identity.Fingerprint)
	eventually(t, "it is connected", peer.connected)
	for _, conversation := range []string{"", "an old one", peer.id} {
		conn, err := c.cfg.dial(t.Context(), m.at(), talkProtocol, c.main.Fingerprint)
		if err != nil {
			t.Fatal(err)
		}
		var said hello
		if err := errors.Join(writeLine(conn, hello{Version: "1.0.0", Conversation: conversation}), readLine(lines(conn, 4<<10), &said)); err != nil {
			t.Fatal(err)
		}
		_ = conn.CloseWrite()
		if _, err := conn.Read(make([]byte, 1)); err != io.EOF { // the main computer is done with it
			t.Fatal(err)
		}
		conn.Close()
	}
	if m.Peer(c.cfg.Identity.Fingerprint) != peer || !peer.connected() || c.Peer() == nil {
		t.Fatal("a late hello ended a conversation")
	}
}

// Of two connections that were greeted, the newer one counts, also when the
// older one's next line is read last.
func TestTheNewerConnectionCounts(t *testing.T) {
	helper := config(t, "PC", nil)
	m := startMain(t, MainConfig{Config: config(t, "Mac", nil), Clients: []Paired{{Fingerprint: helper.Identity.Fingerprint, Name: "PC"}}})
	greet := func() (*tls.Conn, string) {
		conn, err := helper.dial(t.Context(), m.at(), talkProtocol, m.cfg.Identity.Fingerprint)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { conn.Close() })
		var said hello
		if err := errors.Join(writeLine(conn, hello{Version: "1.0.0"}), readLine(lines(conn, 4<<10), &said)); err != nil {
			t.Fatal(err)
		}
		return conn, said.Conversation
	}
	older, _ := greet()
	newer, id := greet()
	if err := writeLine(newer, frame{}); err != nil {
		t.Fatal(err)
	}
	peer := m.talking(t, helper, id)
	if err := writeLine(older, frame{}); err != nil {
		t.Fatal(err)
	}
	if _, err := older.Read(make([]byte, 1)); err != io.EOF {
		t.Fatal("the older one goes on", err)
	}
	if m.Peer(helper.Identity.Fingerprint) != peer {
		t.Fatal("the older one ended the newer one's conversation")
	}
}

// Somebody who reads slowly slows the sender down, and nothing piles up.
func TestTheSenderWaitsForTheReader(t *testing.T) {
	block := strings.Repeat("x", 1<<20)
	var most atomic.Int64
	full := make(chan struct{})
	m, c, _ := connect(t, MainConfig{Config: config(t, "Mac", nil)}, config(t, "PC", map[string]Handler{
		"flood": func(_ context.Context, to *Peer, _ json.RawMessage, send func(any) error) (any, error) {
			for range 48 {
				if err := send(block); err != nil {
					return nil, err
				}
				to.mu.Lock()
				held := to.held
				to.mu.Unlock()
				if most.Swap(max(most.Load(), int64(held))) < maxHeld/2 && held >= maxHeld/2 {
					close(full)
				}
			}
			return nil, nil
		},
	}))
	got := 0
	err := m.Peer(c.cfg.Identity.Fingerprint).Call(t.Context(), "flood", nil, nil, func(json.RawMessage) {
		if got++; got == 1 {
			<-full
		}
	})
	if err != nil || got != 48 || most.Load() > maxHeld+maxMessage {
		t.Fatal(got, most.Load(), err)
	}
}
