package link

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"slices"
	"sync"
	"time"
)

// Handler answers a call of the other computer. Calls run side by side, in no
// certain order. send passes something on to the caller while the call runs. ctx
// ends when the caller gives up, and with ErrLost as its cause when the
// conversation is over.
type Handler func(ctx context.Context, from *Peer, in json.RawMessage, send func(event any) error) (any, error)

// RemoteError is what the other computer's handler returned as its error.
type RemoteError string

func (e RemoteError) Error() string { return string(e) }

// Peer is one conversation with another computer. It outlives a short break
// of the connection: messages are numbered, and each side keeps its own until
// the other has them. It is over after a long break, when either app starts
// again, and when the computer is removed. Then its calls end with ErrLost,
// and a new conversation begins with nothing left of this one.
type Peer struct {
	Paired
	id      string
	methods map[string]Handler
	tempo   tempo
	ctx     context.Context // ends with the conversation
	cancel  context.CancelCauseFunc

	order sync.Mutex // held while a message is taken, so that two connections can't mix them up

	mu        sync.Mutex
	wire      *wire       // the connection now
	since     time.Time   // when there was one last
	lost      *time.Timer // runs while there is none
	sent, got uint64      // the last number of each side
	out       []frame     // what the other side hasn't confirmed
	held      int         // its size
	room      chan struct{}
	calls     map[uint64]*waiting // this side's, until the other has ended them
	lastCall  uint64
	serving   map[uint64]serving // the other side's
	taken     int                // the size of what those came with
}

type serving struct {
	cancel context.CancelFunc
	size   int
}

// waiting is a call that waits for what comes back.
type waiting struct {
	back chan frame    // without a buffer: what is in it has been taken
	gone chan struct{} // closed when nobody waits any more
}

// wire is one connection of a conversation. It is closed when ctx ends.
type wire struct {
	ctx  context.Context
	stop context.CancelFunc
	wake chan struct{} // there is something to write
}

// frame is one message.
type frame struct {
	N      uint64          `json:"n,omitempty"` // its number; one without only confirms
	Got    uint64          `json:"got"`         // the last number that arrived
	Kind   string          `json:"kind,omitempty"`
	Call   uint64          `json:"call,omitempty"` // by the numbers of the side that calls
	Method string          `json:"method,omitempty"`
	Data   json.RawMessage `json:"data,omitempty"`
	Error  string          `json:"error,omitempty"`

	line int // its size as it came
}

const (
	kindCall   = "call"
	kindCancel = "cancel"
	kindEvent  = "event"
	kindResult = "result"
	kindFailed = "failed"
)

func (f frame) size() int { return len(f.Data) + len(f.Error) + len(f.Method) + 100 }

// maxCalls is how many calls of one side can be open, with those it has given
// up and the other hasn't ended yet. maxHeld is about how much of what came
// with calls, and of what isn't confirmed, a side keeps.
const maxCalls, maxHeld = 256, 32 << 20

var errTooMuch = errors.New("too much goes on between the computers at once")

var errTooLarge = fmt.Errorf("a message between computers can have %d MB", maxMessage>>20)

func (c Config) newPeer(with Paired, id string) *Peer {
	p := &Peer{Paired: with, id: id, methods: c.Methods, tempo: c.tempo, room: make(chan struct{}),
		calls: map[uint64]*waiting{}, serving: map[uint64]serving{}, since: time.Now()}
	p.ctx, p.cancel = context.WithCancelCause(context.Background())
	p.mu.Lock()
	defer p.mu.Unlock()
	p.lost = time.AfterFunc(p.tempo.grace, func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		if p.wire == nil && time.Since(p.since) >= p.tempo.grace { // or it is connected again since
			p.over()
		}
	})
	return p
}

// Done is closed when the conversation is over.
func (p *Peer) Done() <-chan struct{} { return p.ctx.Done() }

// Call has the other computer run a method and reads its answer into out. each
// gets what the method sends while it runs, in order; until it returns, nothing
// else is read from that computer, so it must not wait for it. When ctx ends,
// the other computer is told and the call returns at once.
func (p *Peer) Call(ctx context.Context, method string, in, out any, each func(event json.RawMessage)) error {
	data, err := json.Marshal(in)
	if err != nil {
		return err
	}
	mine := &waiting{back: make(chan frame), gone: make(chan struct{})}
	defer close(mine.gone)
	p.mu.Lock()
	if len(p.calls) == maxCalls {
		p.mu.Unlock()
		return errTooMuch
	}
	p.lastCall++
	id := p.lastCall
	p.calls[id] = mine
	p.mu.Unlock()
	if err := p.say(ctx, frame{Kind: kindCall, Call: id, Method: method, Data: data}); err != nil {
		p.mu.Lock()
		delete(p.calls, id)
		p.mu.Unlock()
		return err
	}
	for {
		select {
		case f := <-mine.back:
			switch {
			case f.Kind == kindFailed:
				return RemoteError(f.Error)
			case f.Kind == kindResult && out != nil:
				return json.Unmarshal(f.Data, out)
			case f.Kind == kindResult:
				return nil
			case each != nil:
				each(f.Data)
			}
		case <-ctx.Done():
			_ = p.say(ctx, frame{Kind: kindCancel, Call: id})
			return ctx.Err()
		case <-p.ctx.Done():
			return ErrLost
		}
	}
}

// say puts a message in line. It waits while the other side has too much to
// confirm, but never with a cancel, which its caller can't wait for.
func (p *Peer) say(ctx context.Context, f frame) error {
	if f.size() > maxMessage {
		return errTooLarge
	}
	for {
		p.mu.Lock()
		switch {
		case p.ctx.Err() != nil:
			p.mu.Unlock()
			return ErrLost
		case f.Kind == kindCancel:
		case ctx.Err() != nil:
			p.mu.Unlock()
			return ctx.Err()
		}
		// A large message goes over the limit rather than being passed by
		// small ones for ever.
		if p.held < maxHeld || f.Kind == kindCancel {
			if f.Kind == kindResult || f.Kind == kindFailed {
				call := p.serving[f.Call]
				call.cancel()
				delete(p.serving, f.Call) // before the other side can know
				p.taken -= call.size
			}
			p.sent++
			f.N = p.sent
			p.out, p.held = append(p.out, f), p.held+f.size()
			p.wire.rouse()
			p.mu.Unlock()
			return nil
		}
		room := p.room
		p.mu.Unlock()
		select {
		case <-room:
		case <-ctx.Done():
			return ctx.Err()
		case <-p.ctx.Done():
			return ErrLost
		}
	}
}

// rouse tells the connection's writer that there is something to write.
func (w *wire) rouse() {
	if w != nil {
		select {
		case w.wake <- struct{}{}:
		default:
		}
	}
}

// confirm drops what the other side has. It reports false for a number that
// was never sent. The caller holds mu.
func (p *Peer) confirm(got uint64) bool {
	if got > p.sent {
		return false
	}
	have := 0
	for have < len(p.out) && p.out[have].N <= got {
		p.held -= p.out[have].size()
		have++
	}
	if have > 0 {
		p.out = slices.Delete(p.out, 0, have)
		close(p.room)
		p.room = make(chan struct{})
	}
	return true
}

// received is the number the other side goes on after.
func (p *Peer) received() uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.got
}

func (p *Peer) connected() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.wire != nil
}

// drop ends the connection, after which the client greets again.
func (p *Peer) drop() {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.wire != nil {
		p.wire.stop()
	}
}

// end ends the conversation, its calls on both sides and its connection.
func (p *Peer) end() {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.over()
}

// over is end for a caller that holds mu.
func (p *Peer) over() {
	p.cancel(ErrLost)
	p.lost.Stop()
	p.out, p.held = nil, 0
}

// run talks over conn until it breaks or a newer one takes its place. The
// other side has everything up to confirmed. first is what it has said already.
func (p *Peer) run(conn net.Conn, in *bufio.Scanner, confirmed uint64, first ...frame) {
	w := &wire{wake: make(chan struct{}, 1)}
	w.ctx, w.stop = context.WithCancel(p.ctx)
	context.AfterFunc(w.ctx, func() { conn.Close() })
	p.mu.Lock()
	sane := p.confirm(confirmed)
	if p.wire != nil {
		p.wire.stop()
	}
	p.wire = w
	p.lost.Stop()
	p.mu.Unlock()
	written := make(chan struct{})
	go func() {
		defer close(written)
		defer w.stop()
		p.write(w, conn, confirmed)
	}()
	for _, f := range first {
		sane = sane && p.take(w, f)
	}
	for sane && w.ctx.Err() == nil && in.Scan() {
		f := frame{line: len(in.Bytes())}
		sane = json.Unmarshal(in.Bytes(), &f) == nil && p.take(w, f)
	}
	w.stop()
	<-written
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.wire == w {
		p.wire = nil
		if p.ctx.Err() == nil {
			p.since = time.Now()
			p.lost.Reset(p.tempo.grace)
		}
	}
	if !sane || errors.Is(in.Err(), bufio.ErrTooLong) {
		slog.Warn("Another computer sent something the app doesn't understand", "computer", p.Name)
		p.over()
	}
}

// write sends what is in line after a number, what has arrived, and a sign of
// life when there is nothing else to say.
func (p *Peer) write(w *wire, conn net.Conn, after uint64) {
	beat := time.NewTicker(p.tempo.beat)
	defer beat.Stop()
	var said uint64 // the last confirmation
	due := true
	for {
		p.mu.Lock()
		f, next := frame{}, false
		if len(p.out) != 0 && p.out[len(p.out)-1].N > after {
			first := p.out[0].N
			f, next = p.out[max(after+1, first)-first], true
			after = f.N
		}
		f.Got = p.got
		p.mu.Unlock()
		if next || due || f.Got != said {
			if writeLine(conn, f) != nil {
				return
			}
			said, due = f.Got, false
			continue
		}
		select {
		case <-w.wake:
		case <-beat.C:
			due = true
		case <-w.ctx.Done():
			return
		}
	}
}

// take handles one message, each number once. It reports false for one that
// breaks the rules. A message counts when it is where it belongs, so that one
// which a connection's end keeps from getting there comes again on the next.
func (p *Peer) take(w *wire, f frame) bool {
	p.order.Lock()
	defer p.order.Unlock()
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case w.ctx.Err() != nil:
		return true
	case !p.confirm(f.Got) || f.N > p.got+1:
		return false
	case f.N <= p.got:
		return true // only a confirmation, or here already
	}
	switch f.Kind {
	case kindCall:
		if _, twice := p.serving[f.Call]; twice || len(p.serving) == maxCalls {
			return false
		}
		var refused error
		if p.taken+f.line > maxHeld {
			f, refused = frame{N: f.N, Call: f.Call}, errTooMuch
		}
		ctx, cancel := context.WithCancel(p.ctx)
		p.serving[f.Call] = serving{cancel, f.line}
		p.taken += f.line
		go p.serve(ctx, f, refused)
	case kindCancel:
		if call, open := p.serving[f.Call]; open {
			call.cancel()
		}
	case kindEvent, kindResult, kindFailed:
		if call := p.calls[f.Call]; call != nil {
			p.mu.Unlock()
			select {
			case call.back <- f:
			case <-call.gone:
			case <-w.ctx.Done():
				p.mu.Lock()
				return true
			}
			p.mu.Lock()
			if f.Kind != kindEvent {
				delete(p.calls, f.Call)
			}
		}
	default:
		return false
	}
	p.got = f.N
	p.wire.rouse()
	return true
}

// serve runs a call of the other side, unless it is refused, and sends back
// what came of it. The other side has to know that the call has ended, also
// when it has given it up.
func (p *Peer) serve(ctx context.Context, f frame, refused error) {
	handler, known := p.methods[f.Method]
	var result any
	err := cmp.Or(refused, ctx.Err())
	switch {
	case err != nil:
	case !known:
		err = errors.New("the other computer doesn't know this method")
	default:
		result, err = handler(ctx, p, f.Data, func(event any) error {
			data, err := json.Marshal(event)
			if err == nil {
				err = p.say(ctx, frame{Kind: kindEvent, Call: f.Call, Data: data})
			}
			return err
		})
	}
	if err == nil {
		var data json.RawMessage
		if data, err = json.Marshal(result); err == nil {
			err = p.say(p.ctx, frame{Kind: kindResult, Call: f.Call, Data: data})
		}
	}
	if err != nil {
		text := err.Error()
		_ = p.say(p.ctx, frame{Kind: kindFailed, Call: f.Call, Error: text[:min(len(text), 4<<10)]})
	}
}
