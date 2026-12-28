// Package link connects the main computer with the ones that help it.
//
// Both ends are this app. Each has a key of its own and knows the other's by
// its fingerprint, which they exchange once, with a code that the owner reads
// on the main computer and types into the other. The helping computer always
// dials, so only the main one listens: for private addresses, and only while
// it has a helper or shows a code.
//
// Over the connection each side calls methods that the other has registered,
// and requests of the helper's reach a handler of the main one's. There is
// nothing else a message can ask for.
package link

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"net"
	"net/netip"
	"slices"
	"strings"
	"syscall"
	"time"
	"unicode"

	"github.com/TKrisee/slop-machine/internal/credential"
)

var (
	// ErrLost ends every open call when the computers had no contact for too
	// long, when either app was started again, and when one was removed.
	ErrLost = errors.New("the other computer is out of reach")
	// ErrCode is a code that is wrong, used, or too old.
	ErrCode = errors.New("the code is wrong or no longer valid")
	// ErrRefused is a main computer that doesn't know this one any more.
	ErrRefused = errors.New("the main computer doesn't accept this one; it may have been removed there")
	// ErrPublic is an address outside the local network.
	ErrPublic = errors.New("that address isn't in the local network")
)

// VersionError is a computer with another version of the app.
type VersionError struct{ Theirs string }

func (e *VersionError) Error() string {
	return "the other computer has version " + e.Theirs + " of the app; both need the same"
}

// Account is the one that a provider's CLI works with on a computer.
type Account struct {
	ID        string `json:"id"`                  // for people too, such as an e-mail address; "" while the CLI hasn't said
	Workspace string `json:"workspace,omitempty"` // which one of the account's, when that is known
}

// Same reports whether two are one account, as far as the CLIs have said.
func (a Account) Same(b Account) bool {
	return a.ID == b.ID && (a.Workspace == b.Workspace || a.Workspace == "" || b.Workspace == "")
}

// Differ names the providers that work with another account on each of two
// computers. One that is signed in on only one of them isn't among them.
func Differ(a, b map[string]Account) (names []string) {
	for name, one := range a {
		if other := b[name]; one.ID != "" && other.ID != "" && !one.Same(other) {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	return names
}

// left reports whether a provider doesn't work with the account any more that it
// had, or that wasn't known. What was begun with that one has to end.
func left(had, has map[string]Account) bool {
	for name, one := range had {
		if !one.Same(has[name]) {
			return true
		}
	}
	return false
}

// AccountError is a main computer whose agents work with another account. It
// takes this one again once both have the same. Its text can be in a log, so
// it doesn't name them.
type AccountError struct{ Theirs map[string]Account }

func (e *AccountError) Error() string {
	return "the main computer works with another account; both need the same"
}

// Paired is a computer the owner has paired this one with. The app saves it.
type Paired struct {
	Fingerprint string `json:"fingerprint"`
	Name        string `json:"name"`
	Address     string `json:"address,omitempty"` // of a main computer
}

// Config is what both ends need.
type Config struct {
	Identity      *Identity
	Name, Version string
	Methods       map[string]Handler // all that the other computer can call
	// Began gets each new conversation, in a goroutine of its own. One that
	// goes on after a short break is the same.
	Began func(*Peer)
	// Problem says why this computer couldn't get the main one's version, or "".
	Problem func() string
	// Accounts are those that the providers here work with, by provider.
	Accounts func() map[string]Account
	// Changed says that what Clients or State returns is different now. It can
	// come from several goroutines at once.
	Changed func()
	// Grace is how long a break may last before the calls end. Tests are in a
	// hurry; 0 is what everybody else needs.
	Grace time.Duration

	tempo tempo
}

// tempo is how long things take. Tests are in a hurry.
type tempo struct {
	beat    time.Duration // between two signs of life
	silence time.Duration // without any, a connection counts as broken
	grace   time.Duration // without a connection, before the calls end
	pause   time.Duration // before the first new try; then twice as long each time
	longest time.Duration // between two tries
	code    time.Duration // how long a code can be used
}

// A break of two minutes does no harm, so grace has room for the try after it.
var normal = tempo{beat: 10 * time.Second, silence: 25 * time.Second, grace: 150 * time.Second,
	pause: 500 * time.Millisecond, longest: 15 * time.Second, code: 10 * time.Minute}

func (c Config) ready() Config {
	c.tempo = cmp.Or(c.tempo, normal)
	if c.Grace != 0 {
		c.tempo.grace, c.tempo.pause, c.tempo.longest = c.Grace, c.Grace/100, c.Grace/20
	}
	if c.Began == nil {
		c.Began = func(*Peer) {}
	}
	if c.Problem == nil {
		c.Problem = func() string { return "" }
	}
	if c.Accounts == nil {
		c.Accounts = func() map[string]Account { return nil }
	}
	// Whoever is told may want to close what tells it.
	changed := c.Changed
	c.Changed = func() {
		if changed != nil {
			go changed()
		}
	}
	return c
}

// Identity is this computer's key. The other end knows it by its fingerprint.
type Identity struct {
	Fingerprint string
	certificate tls.Certificate
}

// LoadIdentity reads the key from the credential store, or makes it at first.
func LoadIdentity(ctx context.Context, vault *credential.Vault) (*Identity, error) {
	const name = "computer-key"
	seed, err := vault.Load(ctx, name)
	if errors.Is(err, credential.ErrNotFound) {
		seed = make([]byte, ed25519.SeedSize)
		_, _ = rand.Read(seed) // never fails
		err = vault.Save(ctx, name, seed)
	}
	if err != nil {
		return nil, err
	}
	if len(seed) != ed25519.SeedSize {
		return nil, errors.New("this computer's saved key is damaged")
	}
	// The key is what counts, so the certificate around it is made anew at
	// each start. TLS wants one, and nothing reads what it says.
	key := ed25519.NewKeyFromSeed(seed)
	template := &x509.Certificate{SerialNumber: big.NewInt(1), NotBefore: time.Unix(0, 0), NotAfter: time.Unix(1<<33, 0)}
	der, err := x509.CreateCertificate(rand.Reader, template, template, key.Public(), key)
	if err != nil {
		return nil, err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return &Identity{Fingerprint: fingerprint(leaf), certificate: tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}}, nil
}

func fingerprint(certificate *x509.Certificate) string {
	sum := sha256.Sum256(certificate.RawSubjectPublicKeyInfo)
	return hex.EncodeToString(sum[:])
}

// theirs is the other end's fingerprint. TLS has checked that it holds the key.
func theirs(state tls.ConnectionState) string {
	if len(state.PeerCertificates) == 0 {
		return ""
	}
	return fingerprint(state.PeerCertificates[0])
}

// What a connection is for, agreed on in the TLS handshake. Any other carries
// HTTP requests.
const talkProtocol, pairProtocol, webProtocol = "slop-machine-talk", "slop-machine-pair", "http/1.1"

const handshakeLimit = 10 * time.Second

// DefaultPort is where a main computer listens.
const DefaultPort = 47810

// dial connects to a main computer. pinned is the fingerprint it must have.
// Only while pairing there is none, when the code proves who it is.
func (c Config) dial(ctx context.Context, address, protocol, pinned string) (*tls.Conn, error) {
	dialer := tls.Dialer{
		NetDialer: &net.Dialer{Timeout: handshakeLimit, Control: func(_, address string, _ syscall.RawConn) error {
			if !private(address) {
				return ErrPublic
			}
			return nil
		}},
		Config: &tls.Config{
			MinVersion: tls.VersionTLS13, NextProtos: []string{protocol}, Certificates: []tls.Certificate{c.Identity.certificate},
			InsecureSkipVerify: true, // no authority vouches for these keys; VerifyConnection compares them
			VerifyConnection: func(state tls.ConnectionState) error {
				if protocol != pairProtocol && theirs(state) != pinned {
					return errors.New("another computer answers at the main computer's address")
				}
				return nil
			},
		},
	}
	ctx, cancel := context.WithTimeout(ctx, handshakeLimit)
	defer cancel()
	conn, err := dialer.DialContext(ctx, "tcp", address)
	if err != nil {
		return nil, err
	}
	return conn.(*tls.Conn), nil
}

// private reports an address of this computer or of its local network.
func private(address string) bool {
	at, err := netip.ParseAddrPort(address)
	ip := at.Addr().Unmap()
	return err == nil && (ip.IsPrivate() || ip.IsLoopback() || ip.IsLinkLocalUnicast())
}

// hello is the first line of each side. A conversation that goes on has its
// ID and the number of the last message received. What the client says next
// shows that it got the answer. A hello that a bad network delivers late, after
// the client has connected again, has nobody behind it who could. A main
// computer that doesn't take the client answers without a conversation.
type hello struct {
	Version      string             `json:"version"`
	Conversation string             `json:"conversation,omitempty"`
	Got          uint64             `json:"got,omitempty"`
	Problem      string             `json:"problem,omitempty"` // Config.Problem
	Accounts     map[string]Account `json:"accounts,omitempty"`
}

// maxMessage is the longest message. Files go as requests.
const maxMessage = 4 << 20

// lines reads messages, one to a line. One that is cut off isn't returned.
func lines(conn net.Conn, longest int) *bufio.Scanner {
	in := bufio.NewScanner(conn)
	in.Buffer(nil, longest)
	in.Split(func(data []byte, _ bool) (int, []byte, error) {
		end := bytes.IndexByte(data, '\n')
		if end < 0 {
			return 0, nil, nil
		}
		return end + 1, data[:end], nil
	})
	return in
}

func readLine(in *bufio.Scanner, message any) error {
	if !in.Scan() {
		return cmp.Or(in.Err(), net.ErrClosed)
	}
	return json.Unmarshal(in.Bytes(), message)
}

func writeLine(conn net.Conn, message any) error {
	line, err := json.Marshal(message)
	if err == nil {
		_, err = conn.Write(append(line, '\n'))
	}
	return err
}

// alive gives up on a connection over which nothing moves for silence. The
// first lines have to be through within handshakeLimit, until met is called.
type alive struct {
	net.Conn
	silence time.Duration
	until   time.Time
}

func newAlive(conn net.Conn, silence time.Duration) *alive {
	return &alive{Conn: conn, silence: silence, until: time.Now().Add(handshakeLimit)}
}

func (a *alive) met() { a.until = time.Time{} }

func (a *alive) deadline() time.Time {
	if !a.until.IsZero() {
		return a.until
	}
	return time.Now().Add(a.silence)
}

func (a *alive) Read(p []byte) (int, error) {
	if err := a.SetReadDeadline(a.deadline()); err != nil {
		return 0, err
	}
	return a.Conn.Read(p)
}

func (a *alive) Write(p []byte) (written int, err error) {
	for len(p) > 0 && err == nil {
		var n int
		if err = a.SetWriteDeadline(a.deadline()); err == nil {
			n, err = a.Conn.Write(p[:min(len(p), 64<<10)])
		}
		written, p = written+n, p[n:]
	}
	return written, err
}

// plain makes a name from another computer fit to show.
func plain(name string) string {
	name = strings.TrimSpace(strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return -1
		}
		return r
	}, name))
	if letters := []rune(name); len(letters) > 60 {
		name = string(letters[:60])
	}
	return cmp.Or(name, "Computer")
}

// withPort adds the usual port to an address without one.
func withPort(address string) string {
	address = strings.TrimSpace(address)
	if _, _, err := net.SplitHostPort(address); err != nil {
		return net.JoinHostPort(strings.Trim(address, "[]"), fmt.Sprint(DefaultPort))
	}
	return address
}
