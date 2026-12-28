package link

import (
	"context"
	"crypto/rand"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net"
	"net/http"
	"net/netip"
	"slices"
	"sync"
	"time"
)

// MainConfig is what the main computer needs besides.
type MainConfig struct {
	Config
	Host    string // the one address to listen at, or "" for all; two copies on one computer use 127.0.0.1
	Port    int
	Clients []Paired // as they were saved
	// Save keeps the list whenever it changes. It must not call Main.
	Save func([]Paired) error
	// Handler answers the clients' requests. From says whose one is.
	Handler http.Handler
}

// Main is the main computer's end.
type Main struct {
	cfg      MainConfig
	saving   sync.Mutex
	settling sync.Mutex
	again    *time.Timer // after it couldn't listen

	mu       sync.Mutex
	accounts map[string]Account // that this computer's providers work with
	clients  []*client
	code     *code
	server   *http.Server // while there is a client or a code
	port     int
	closed   bool
}

type client struct {
	Paired
	peer     *Peer
	version  string // when it isn't this one's
	problem  string // why it couldn't get this one's
	accounts map[string]Account
	ours     map[string]Account // that they were compared with
	seen     time.Time
	greeted  int // its connections so far, and the one that talks
	talks    int
}

// ClientState is a paired computer as the owner sees it.
type ClientState struct {
	Paired
	Connected bool
	Seen      time.Time          // when it was last connected since the app started
	Version   string             // the one it has, when it needs this computer's
	Problem   string             // why it couldn't get that, as it says itself
	Accounts  map[string]Account // that its providers work with. While they Differ from the ones here it isn't connected
}

// NewMain starts the main computer's end. With an error it can't listen, and
// tries that again until it can.
func NewMain(cfg MainConfig) (*Main, error) {
	cfg.Config = cfg.ready()
	m := &Main{cfg: cfg, port: cfg.Port, accounts: cfg.Accounts()}
	for _, paired := range cfg.Clients {
		m.clients = append(m.clients, &client{Paired: paired})
	}
	return m, m.settle()
}

// settle listens while there is a client or a code, and only then.
func (m *Main) settle() error {
	m.settling.Lock()
	defer m.settling.Unlock()
	m.mu.Lock()
	server, port := m.server, m.port
	needed := !m.closed && (len(m.clients) != 0 || m.code != nil)
	if !needed {
		m.server = nil
	}
	m.mu.Unlock()
	switch {
	case needed == (server != nil):
		return nil
	case !needed:
		return server.Close() // it says goodbye to everybody, which can take a while
	}
	listener, err := net.Listen("tcp4", net.JoinHostPort(m.cfg.Host, fmt.Sprint(port)))
	if m.again != nil {
		m.again.Stop()
	}
	if err != nil { // another program has the port, or this app's last run still does
		m.again = time.AfterFunc(m.cfg.tempo.longest, func() { _ = m.settle() })
		return fmt.Errorf("listen for other computers: %w", err)
	}
	server = &http.Server{
		TLSConfig: &tls.Config{
			MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{m.cfg.Identity.certificate},
			NextProtos: []string{talkProtocol, pairProtocol, webProtocol},
			ClientAuth: tls.RequireAnyClientCert, VerifyConnection: m.admit, SessionTicketsDisabled: true,
		},
		TLSNextProto: map[string]func(*http.Server, *tls.Conn, http.Handler){talkProtocol: m.talk, pairProtocol: m.pair},
		Handler:      http.HandlerFunc(m.serve),
		ConnContext: func(ctx context.Context, conn net.Conn) context.Context {
			return context.WithValue(ctx, connKey{}, conn)
		},
		ReadHeaderTimeout: handshakeLimit, IdleTimeout: time.Minute, MaxHeaderBytes: 16 << 10,
		ErrorLog: log.New(io.Discard, "", 0), // anybody in the network can cause those
	}
	m.mu.Lock()
	m.server, m.port = server, listener.Addr().(*net.TCPAddr).Port
	m.mu.Unlock()
	go server.ServeTLS(newGuard(listener), "", "")
	return nil
}

// admit ends the handshake of everybody but the paired computers and, while a
// code is shown, those that come to pair.
func (m *Main) admit(state tls.ConnectionState) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if state.NegotiatedProtocol == pairProtocol && m.code != nil || state.NegotiatedProtocol != pairProtocol && m.client(theirs(state)) != nil {
		return nil
	}
	return ErrRefused
}

// client finds a paired computer. The caller holds mu.
func (m *Main) client(fingerprint string) *client {
	for _, c := range m.clients {
		if c.Fingerprint == fingerprint {
			return c
		}
	}
	return nil
}

// talk takes a client's connection: its conversation goes on, or a new one
// begins.
func (m *Main) talk(_ *http.Server, conn *tls.Conn, _ http.Handler) {
	defer conn.Close()
	line := newAlive(conn, m.cfg.tempo.silence)
	in := lines(line, maxMessage+64<<10)
	var asked hello
	if readLine(in, &asked) != nil {
		return
	}
	who := theirs(conn.ConnectionState())
	said := hello{Version: m.cfg.Version}
	p := m.Peer(who)
	m.mu.Lock()
	c := m.client(who)
	if c == nil {
		m.mu.Unlock()
		return
	}
	c.greeted++
	turn := c.greeted
	refused := asked.Version != m.cfg.Version // it isn't seen, as nobody can work there
	if refused {
		c.version, c.problem = plain(asked.Version), asked.Problem
	} else {
		if p != nil && left(c.ours, m.accounts) {
			p.end()
			p = nil
		}
		said.Accounts = m.accounts
		if refused = len(Differ(m.accounts, asked.Accounts)) != 0; refused {
			c.version, c.accounts = "", asked.Accounts
		}
	}
	m.mu.Unlock()
	if refused {
		if p != nil {
			p.end() // it is from before the update, or before somebody signed in with another account
		}
		_ = writeLine(line, said)
		m.cfg.Changed()
		return
	}
	fresh := p == nil || p.id != asked.Conversation
	if fresh {
		said.Conversation = rand.Text()
	} else {
		said.Conversation, said.Got = p.id, p.received()
	}
	var first frame
	if writeLine(line, said) != nil || readLine(in, &first) != nil {
		return
	}
	first.line = len(in.Bytes())
	line.met()
	m.mu.Lock()
	if m.client(who) != c || m.closed || turn < c.talks { // a newer connection was faster
		m.mu.Unlock()
		return
	}
	c.seen, c.version, c.talks = time.Now(), "", turn
	c.ours, c.accounts = said.Accounts, asked.Accounts
	if fresh {
		if c.peer != nil {
			c.peer.end()
		}
		p = m.cfg.newPeer(c.Paired, said.Conversation)
		c.peer, asked.Got = p, 0
		go m.cfg.Began(p)
	}
	m.mu.Unlock()
	m.cfg.Changed()
	p.run(line, in, asked.Got, first)
	m.mu.Lock()
	c.seen = time.Now()
	m.mu.Unlock()
	m.cfg.Changed()
}

type (
	connKey struct{}
	peerKey struct{}
)

// From is the client whose request this is.
func From(r *http.Request) *Peer {
	peer, _ := r.Context().Value(peerKey{}).(*Peer)
	return peer
}

// conversationHeader is the conversation a request belongs to.
const conversationHeader = "Slop-Machine-Conversation"

// serve passes a request of a client's conversation on. When that is over, so
// is the request.
func (m *Main) serve(w http.ResponseWriter, r *http.Request) {
	peer := m.Peer(theirs(*r.TLS))
	if peer == nil || peer.id != r.Header.Get(conversationHeader) || m.cfg.Handler == nil {
		w.Header().Set("Connection", "close")
		http.Error(w, ErrRefused.Error(), http.StatusForbidden)
		return
	}
	ctx, cancel := context.WithCancelCause(context.WithValue(r.Context(), peerKey{}, peer))
	defer cancel(nil)
	defer context.AfterFunc(peer.ctx, func() {
		cancel(ErrLost)
		r.Context().Value(connKey{}).(net.Conn).Close() // what the handler reads or writes ends too
	})()
	m.cfg.Handler.ServeHTTP(w, r.WithContext(ctx))
}

// Clients is every paired computer, in the order they were paired.
func (m *Main) Clients() []ClientState {
	m.mu.Lock()
	defer m.mu.Unlock()
	states := make([]ClientState, len(m.clients))
	for i, c := range m.clients {
		states[i] = ClientState{Paired: c.Paired, Seen: c.seen, Version: c.version, Problem: c.problem, Accounts: c.accounts, Connected: c.peer != nil && c.peer.connected()}
	}
	return states
}

// Renew has every client greet again that was compared with other accounts than
// are here now.
func (m *Main) Renew() {
	now := m.cfg.Accounts()
	m.mu.Lock()
	defer m.mu.Unlock()
	m.accounts = now
	for _, c := range m.clients {
		if c.peer != nil && !maps.Equal(c.ours, now) {
			c.peer.drop()
		}
	}
}

// Peer is the conversation with a client, or nil while there is none.
func (m *Main) Peer(fingerprint string) *Peer {
	m.mu.Lock()
	defer m.mu.Unlock()
	if c := m.client(fingerprint); c != nil && c.peer != nil && c.peer.ctx.Err() == nil {
		return c.peer
	}
	return nil
}

// Remove forgets a client and cuts it off. After an error it can be called
// again, to save that.
func (m *Main) Remove(fingerprint string) error {
	m.mu.Lock()
	c := m.client(fingerprint)
	m.clients = slices.DeleteFunc(m.clients, func(other *client) bool { return other == c })
	if c != nil && c.peer != nil {
		c.peer.end()
	}
	m.mu.Unlock()
	err := errors.Join(m.save(), m.settle())
	m.cfg.Changed()
	return err
}

func (m *Main) save() error {
	m.saving.Lock()
	defer m.saving.Unlock()
	m.mu.Lock()
	list := make([]Paired, len(m.clients))
	for i, c := range m.clients {
		list[i] = c.Paired
	}
	m.mu.Unlock()
	return m.cfg.Save(list)
}

// Close ends every conversation and stops listening.
func (m *Main) Close() error {
	m.mu.Lock()
	m.closed = true
	for _, c := range m.clients {
		if c.peer != nil {
			c.peer.end()
		}
	}
	m.mu.Unlock()
	return m.settle()
}

// guard accepts connections from the local network only, and not too many
// from one address: several clients can be behind the same one.
type guard struct {
	net.Listener
	mu   sync.Mutex
	open map[netip.Addr]int
	all  int
}

const maxConnections = 64 // from one address, and four times that together

func newGuard(listener net.Listener) *guard {
	return &guard{Listener: listener, open: map[netip.Addr]int{}}
}

func (g *guard) Accept() (net.Conn, error) {
	for {
		conn, err := g.Listener.Accept()
		if err != nil {
			return nil, err
		}
		from, _ := netip.ParseAddrPort(conn.RemoteAddr().String())
		g.mu.Lock()
		if private(conn.RemoteAddr().String()) && g.open[from.Addr()] < maxConnections && g.all < 4*maxConnections {
			g.open[from.Addr()]++
			g.all++
			g.mu.Unlock()
			return &guarded{Conn: conn, leave: sync.OnceFunc(func() {
				g.mu.Lock()
				defer g.mu.Unlock()
				g.all--
				if g.open[from.Addr()]--; g.open[from.Addr()] == 0 {
					delete(g.open, from.Addr())
				}
			})}, nil
		}
		g.mu.Unlock()
		conn.Close()
	}
}

type guarded struct {
	net.Conn
	leave func()
}

func (c *guarded) Close() error {
	c.leave()
	return c.Conn.Close()
}

// addresses is where other computers find this one, the most likely first.
func (m *Main) addresses() []string {
	m.mu.Lock()
	port := fmt.Sprint(m.port)
	m.mu.Unlock()
	if m.cfg.Host != "" {
		return []string{net.JoinHostPort(m.cfg.Host, port)}
	}
	var found []string
	// Asks the system which address it uses to go out. Nothing is sent.
	if conn, err := net.Dial("udp4", "192.0.2.1:9"); err == nil {
		host, _, _ := net.SplitHostPort(conn.LocalAddr().String())
		found = append(found, host)
		conn.Close()
	}
	all, _ := net.InterfaceAddrs()
	for _, address := range all {
		if network, ok := address.(*net.IPNet); ok && network.IP.To4() != nil && !network.IP.IsLoopback() {
			found = append(found, network.IP.String())
		}
	}
	var addresses []string
	for _, host := range found {
		if address := net.JoinHostPort(host, port); private(address) && !slices.Contains(addresses, address) {
			addresses = append(addresses, address)
		}
	}
	if len(addresses) == 0 {
		addresses = append(addresses, net.JoinHostPort("127.0.0.1", port))
	}
	return addresses
}
