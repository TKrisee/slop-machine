package link

import (
	"context"
	"net"
	"net/http"
	"sync"
	"time"
)

// Client is the helping computer's end. It stays connected to the main one,
// and tries again for as long as it isn't.
type Client struct {
	cfg  Config
	main Paired
	web  *http.Transport
	stop context.CancelFunc
	done chan struct{}

	mu    sync.Mutex
	peer  *Peer
	state State
}

// State is how the helping computer stands with the main one.
type State struct {
	Connected bool
	Since     time.Time // when it got connected, or lost the connection
	// Problem is why it isn't connected: a VersionError, ErrRefused, or what
	// the network said.
	Problem error
}

// Connect starts the helping computer's end with what Join returned.
func Connect(cfg Config, main Paired) *Client {
	ctx, stop := context.WithCancel(context.Background())
	c := &Client{cfg: cfg.ready(), main: main, stop: stop, done: make(chan struct{}), state: State{Since: time.Now()}}
	c.web = &http.Transport{
		DialTLSContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return c.cfg.dial(ctx, main.Address, webProtocol, main.Fingerprint)
		},
		MaxConnsPerHost: maxConnections / 4, IdleConnTimeout: 30 * time.Second, DisableCompression: true,
	}
	go c.stay(ctx)
	return c
}

// stay keeps the connection until ctx ends.
func (c *Client) stay(ctx context.Context) {
	defer close(c.done)
	defer c.over()
	pause := c.cfg.tempo.pause
	for {
		met, err := c.talk(ctx)
		if met {
			pause = c.cfg.tempo.pause
		}
		c.mu.Lock()
		if c.state.Connected {
			c.state = State{Since: time.Now()}
		}
		c.state.Problem = err
		c.mu.Unlock()
		c.cfg.Changed()
		select {
		case <-time.After(pause):
			pause = min(2*pause, c.cfg.tempo.longest)
		case <-ctx.Done():
			return
		}
	}
}

// talk connects once and talks until the connection breaks. met says that
// both sides came to talk.
func (c *Client) talk(ctx context.Context) (met bool, err error) {
	conn, err := c.cfg.dial(ctx, c.main.Address, talkProtocol, c.main.Fingerprint)
	if err != nil {
		return false, err
	}
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { conn.Close() })()
	line := newAlive(conn, c.cfg.tempo.silence)
	in := lines(line, maxMessage+64<<10)
	mine, old := hello{Version: c.cfg.Version, Problem: c.cfg.Problem()}, c.Peer()
	if old != nil {
		mine.Conversation, mine.Got = old.id, old.received()
	}
	var said hello
	if writeLine(line, mine) != nil || readLine(in, &said) != nil {
		return false, ErrRefused
	}
	if said.Version != c.cfg.Version || said.Conversation == "" {
		return false, &VersionError{plain(said.Version)}
	}
	p := old
	if old == nil || old.id != said.Conversation {
		if old != nil {
			old.end()
		}
		p, said.Got = c.cfg.newPeer(c.main, said.Conversation), 0
	}
	c.mu.Lock()
	c.peer = p
	c.state = State{Connected: true, Since: time.Now()}
	c.mu.Unlock()
	if p != old {
		go c.cfg.Began(p)
	}
	go c.cfg.Changed()
	line.met()
	p.run(line, in, said.Got)
	return true, nil
}

// Peer is the conversation with the main computer, or nil while there is none.
func (c *Client) Peer() *Peer {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.peer == nil || c.peer.ctx.Err() != nil {
		return nil
	}
	return c.peer
}

func (c *Client) State() State {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state
}

// RoundTrip sends a request to the main computer's handler, whatever host its
// URL names. It belongs to the conversation, but a break ends it: unlike a
// call, it doesn't go on afterwards.
func (c *Client) RoundTrip(r *http.Request) (*http.Response, error) {
	p := c.Peer()
	if p == nil {
		return nil, ErrLost
	}
	r = r.Clone(r.Context())
	r.Header.Set(conversationHeader, p.id)
	r.URL.Scheme, r.URL.Host, r.Host = "https", c.main.Address, ""
	return c.web.RoundTrip(r)
}

// Close ends the conversation and the tries to connect.
func (c *Client) Close() {
	c.stop()
	c.over() // it may be what the connection waits for
	<-c.done
	c.web.CloseIdleConnections()
}

func (c *Client) over() {
	if p := c.Peer(); p != nil {
		p.end()
	}
}
