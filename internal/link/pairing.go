package link

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"net/http"
	"strings"
	"time"
	"unicode"
)

// Pairing is one question and one answer over TLS, before either side knows
// the other's key. Each proves that it knows the code, over the two keys it
// sees at the ends of this very connection. Somebody in between has other keys,
// so what they pass on proves nothing, and with 80 random bits the code can't
// be found from it either.

// Invitation is what the main computer shows.
type Invitation struct {
	Addresses []string
	Code      string
	Until     time.Time
}

// code is the one that can be used now.
type code struct {
	text  string
	until time.Time
}

type question struct {
	Version string `json:"version"`
	Name    string `json:"name"`
	Proof   []byte `json:"proof"`
}

// answer has no proof when the code was wrong or the versions differ.
type answer question

// proof is what only somebody with the code can say about these two keys.
func proof(code, role, client, main string) []byte {
	mac := hmac.New(sha256.New, []byte(code))
	mac.Write([]byte("slop-machine " + role + " " + client + " " + main))
	return mac.Sum(nil)
}

// Pair shows a new code, which ends the one before.
func (m *Main) Pair() (Invitation, error) {
	mine := &code{text: rand.Text()[:16], until: time.Now().Add(m.cfg.tempo.code)} // 5 random bits each
	m.mu.Lock()
	m.code = mine
	m.mu.Unlock()
	if err := m.settle(); err != nil {
		m.endCode(mine)
		return Invitation{}, err
	}
	time.AfterFunc(m.cfg.tempo.code, func() { m.endCode(mine) })
	t := mine.text
	return Invitation{Addresses: m.addresses(), Code: t[:4] + "-" + t[4:8] + "-" + t[8:12] + "-" + t[12:], Until: mine.until}, nil
}

// Pairing reports whether the code that is shown can still be used.
func (m *Main) Pairing() bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.code != nil
}

// StopPairing ends the code that is shown.
func (m *Main) StopPairing() {
	m.mu.Lock()
	mine := m.code
	m.mu.Unlock()
	m.endCode(mine)
}

func (m *Main) endCode(mine *code) {
	m.mu.Lock()
	ended := mine != nil && m.code == mine
	if ended {
		m.code = nil
	}
	m.mu.Unlock()
	if ended {
		_ = m.settle()
		m.cfg.Changed()
	}
}

// pair answers a computer that wants to be paired.
func (m *Main) pair(_ *http.Server, conn *tls.Conn, _ http.Handler) {
	defer conn.Close()
	line := newAlive(conn, 0)
	var asked question
	if readLine(lines(line, 4<<10), &asked) != nil {
		return
	}
	said, used := answer{Version: m.cfg.Version}, false
	if asked.Version == m.cfg.Version {
		used, said.Proof = m.try(theirs(conn.ConnectionState()), asked)
	}
	if said.Proof != nil {
		said.Name = m.cfg.Name
	}
	_ = writeLine(line, said)
	if used {
		_ = m.settle()
		m.cfg.Changed()
	}
}

// try pairs with a computer that has the code, and returns the proof for it.
// used says that nobody can use the code any more.
func (m *Main) try(fingerprint string, asked question) (used bool, mine []byte) {
	m.mu.Lock()
	shown := m.code
	if shown == nil || time.Now().After(shown.until) {
		m.mu.Unlock()
		return false, nil
	}
	main := m.cfg.Identity.Fingerprint
	if !hmac.Equal(asked.Proof, proof(shown.text, "client", fingerprint, main)) {
		m.mu.Unlock()
		return false, nil // nobody guesses 80 random bits in time, so tries aren't counted
	}
	m.code = nil // it counts once
	known := m.client(fingerprint)
	if known == nil {
		m.clients = append(m.clients, &client{Paired: Paired{Fingerprint: fingerprint, Name: plain(asked.Name)}})
	} else {
		known.Name = plain(asked.Name)
	}
	m.mu.Unlock()
	if m.save() != nil {
		_ = m.Remove(fingerprint)
		return true, nil
	}
	return true, proof(shown.text, "main", fingerprint, main)
}

// Join pairs this computer with the main one, which shows the code. The app
// saves what it returns and gives it to Connect.
func Join(ctx context.Context, cfg Config, address, code string) (Paired, error) {
	cfg = cfg.ready()
	address = withPort(address)
	code = strings.Map(func(r rune) rune {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			return -1
		}
		return unicode.ToUpper(r)
	}, code)
	conn, err := cfg.dial(ctx, address, pairProtocol, "")
	if err != nil {
		return Paired{}, err
	}
	defer conn.Close()
	defer context.AfterFunc(ctx, func() { conn.Close() })()
	mine, main := cfg.Identity.Fingerprint, theirs(conn.ConnectionState())
	line := newAlive(conn, 0)
	var said answer
	err = writeLine(line, question{Version: cfg.Version, Name: cfg.Name, Proof: proof(code, "client", mine, main)})
	if err == nil {
		err = readLine(lines(line, 4<<10), &said)
	}
	switch {
	case ctx.Err() != nil:
		return Paired{}, ctx.Err()
	case err != nil:
		return Paired{}, ErrCode // the main computer shows none
	case said.Version != cfg.Version:
		return Paired{}, &VersionError{plain(said.Version)}
	case !hmac.Equal(said.Proof, proof(code, "main", mine, main)):
		return Paired{}, ErrCode
	}
	return Paired{Fingerprint: main, Name: plain(said.Name), Address: address}, nil
}
