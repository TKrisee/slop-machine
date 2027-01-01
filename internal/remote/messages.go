package remote

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"
	"unicode"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/TKrisee/slop-machine/internal/bench"
	"github.com/TKrisee/slop-machine/internal/checks"
	"github.com/TKrisee/slop-machine/internal/costprofile"
	"github.com/TKrisee/slop-machine/internal/link"
	"github.com/TKrisee/slop-machine/internal/mcpproxy"
	"github.com/TKrisee/slop-machine/internal/runner"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/transfer"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

// These are all the messages between the two computers. Two of them make the
// other one run something besides an agent. The one that names a program has the
// app there install it as it does here: from the installer's own list, into the
// app's own folder. And an agent's session comes with the names of the project's
// command servers, whose commands the other one then asks for. They can do no
// more there than an agent's command (bench.Local.prepare). A message about a part
// names its attempt, and counts only in the conversation in which the attempt's
// folder was made or taken up.

type attemptID struct{ Attempt string }

func (a attemptID) id() string { return a.Attempt }

// told is a text for an agent, with the files it names, or the whole answer of
// an MCP server.
type told struct {
	Text   string
	Files  []note              `json:",omitempty"`
	Answer *mcp.CallToolResult `json:",omitempty"`
}

// note is a file for agents, by its name in the project's folder of them there.
// Its stamp says whether the other computer has it as it is now.
type note struct{ Name, Stamp string }

// What the main computer asks.
type (
	// begin comes first in a conversation. What it doesn't name is removed.
	begin struct{ Attempts, Projects []string }
	// folderAt makes an attempt's folder ("folder"), or brings it up to date
	// ("update").
	folderAt struct {
		attemptID
		Assignment transfer.Assignment
		Subject    string // of the work's commit
	}
	// resume takes an attempt up again. What it may write in can have changed.
	resume struct {
		attemptID
		Writable []string // submodules
	}
	install struct {
		attemptID
		Program string
	}
	sit struct {
		attemptID
		Part      string
		Check     string // for the agent to read
		TimeLimit time.Duration
		Cost      costprofile.Choice
		Seeds     []string // folders that Git ignores, to take from an earlier part there
	}
	open struct {
		attemptID
		Session                    int
		Role, Model, Effort, Avoid string
		Tries                      string
		Image                      bool
		Chat                       told
		Skills                     []skill
		Tools                      []mcpproxy.Internal // calling one is a call to the main computer
		Servers                    []string            `json:",omitempty"` // names of the project's web servers, which the main computer calls
		Commands                   []string            `json:",omitempty"` // and of those that run beside the agent
		Needs                      []string            `json:",omitempty"` // of both, what the agent can't work without
	}
	// skill is one that comes with the files of Chat.
	skill struct{ Name, Path string }
	// turnOf is about a turn of a session. Its number is used once.
	turnOf struct {
		attemptID
		Session, Turn int
		Input         told
		Schema        []byte `json:",omitempty"`
	}
	// read asks for a file that an agent named in a call of a tool, or with Call
	// 0 in its answer. Only what the agent works with is given out.
	read struct {
		attemptID
		Call  int
		Path  string
		Limit int
	}
	takeUp struct {
		attemptID
		Last checks.Result
	}
	// doing is for the other computer's own pages, and says whether it writes
	// debug logs. A later one has a higher number.
	doing struct {
		Number int
		Work   []store.Work
		Logs   bool
	}
)

// What comes back.
type (
	made   struct{ Path string }
	seated struct{ Notes string } // the folder with the project's files for agents, with /
	opened struct {
		Provider, Model, Effort string
		Programs                bool
	}
	// said is what comes from a turn while it runs: an event of the provider's,
	// or a step of the app's that begins, or that ends when Doing is "". The
	// first one is empty and says that the turn runs.
	said struct {
		Event *runner.Event `json:",omitempty"`
		Step  int           `json:",omitempty"`
		Doing string        `json:",omitempty"`
	}
	updated struct {
		Files, Conflicts []string
		Commit           string // with them, and sent already
	}
)

// What the other computer says by itself.
type (
	// about is what it can do now.
	about struct {
		System  string
		Access  store.Access
		Servers []string
		Room    float64
		Disk    bool
		Busy    store.Busy
		Drive   *store.Drive `json:",omitempty"`
	}
	// work has arrived with the last push.
	work struct {
		attemptID
		Commit string
	}
	// log is what the other computer wrote in one of its debug logs, from At on.
	// The answer is where the copy here ends then.
	log struct {
		Name string
		At   int64
		More []byte
	}
	// call is an agent's of one of the engine's tools ("tool"), or of a web
	// server's. The session's turnOf asks which those are ("offers").
	call struct {
		attemptID
		Session, Call int
		Name          string
		Args          json.RawMessage
	}
	// server asks what counts now for a command server of the session's ("rules"),
	// how to start it ("server"), which only that answer says, with its keys,
	// what to install because its command isn't there ("program"), which file of a
	// repository's release has it for a system ("release"), or says that it didn't
	// start ("nostart").
	server struct {
		turnOf
		Name   string
		System string `json:",omitempty"`
	}
	// mayCall asks whether the agent may call a tool of one now.
	mayCall struct {
		turnOf
		Call store.ToolCall
		Args json.RawMessage
	}
)

// start is how a command server starts.
type start struct {
	Command string
	Args    []string
	Env     map[string]string

	repositoryKey string // stays on the main computer
}

func (t turnOf) of() turnOf { return t }

type none = struct{}

// reply is an answer or an error, of which the connection itself passes on only
// the text.
type reply struct {
	Out   any    `json:",omitempty"`
	Fault *fault `json:",omitempty"`
}

// fault is an error on its way, with what the engine goes by in it.
type fault struct {
	Text   string
	Is     []string           `json:",omitempty"`
	Limit  *runner.LimitError `json:",omitempty"`
	Server string             `json:",omitempty"` // which didn't start
}

var known = map[string]error{
	"gone": bench.ErrGone, "away": bench.ErrAway, "servers": bench.ErrServersRun, "ended": runner.ErrTurnEnded, "unsent": runner.ErrTurnNotDispatched,
	"unavailable": runner.ErrProviderUnavailable, "refused": workspace.ErrUnsafe, "cancelled": context.Canceled, "late": context.DeadlineExceeded,
}

const badFolder = "folder" // a bench.FolderError

func (f *fault) Error() string { return f.Text }

func (f *fault) Unwrap() (is []error) {
	for _, name := range f.Is {
		if name == badFolder {
			is = append(is, bench.FolderError{Err: errors.New(f.Text)})
		} else if err := known[name]; err != nil {
			is = append(is, err)
		}
	}
	if f.Limit != nil {
		is = append(is, f.Limit)
	}
	if f.Server != "" {
		is = append(is, &mcpproxy.StartError{Server: f.Server, Err: errors.New(f.Text)})
	}
	return is
}

func answer(out any, err error) (any, error) {
	if err == nil {
		return reply{Out: out}, nil
	}
	f := &fault{Text: err.Error()}
	for name, one := range known {
		if errors.Is(err, one) {
			f.Is = append(f.Is, name)
		}
	}
	if errors.As(err, new(bench.FolderError)) {
		f.Is = append(f.Is, badFolder)
	}
	errors.As(err, &f.Limit)
	if start := (*mcpproxy.StartError)(nil); errors.As(err, &start) {
		f.Server = start.Server
	}
	return reply{Fault: f}, nil
}

// handler is a call whose input is an In.
func handler[In, Out any](run func(ctx context.Context, from *link.Peer, in In) (Out, error)) link.Handler {
	return func(ctx context.Context, from *link.Peer, data json.RawMessage, _ func(any) error) (any, error) {
		var in In
		if err := json.Unmarshal(data, &in); err != nil {
			return nil, err
		}
		return answer(run(ctx, from, in))
	}
}

// ask calls the other computer and reads its reply. When the conversation is
// over the error is bench.ErrAway.
func ask[Out any](ctx context.Context, peer *link.Peer, method string, in any, each func(json.RawMessage)) (out Out, err error) {
	if peer == nil {
		return out, bench.ErrAway
	}
	back := struct {
		Out   *Out
		Fault *fault
	}{Out: &out}
	switch err = peer.Call(ctx, method, in, &back, each); {
	case errors.Is(err, link.ErrLost):
		return out, bench.ErrAway
	case errors.As(err, new(link.RemoteError)):
		return out, errors.New(plain(err.Error(), 4000))
	case err == nil && back.Fault != nil:
		back.Fault.Text = plain(back.Fault.Text, 4000)
		if limit := back.Fault.Limit; limit != nil {
			limit.Provider, limit.Reason, limit.Also = plain(limit.Provider, 40), plain(limit.Reason, 200), few(limit.Also, 8, 40)
		}
		return out, back.Fault
	}
	return out, err
}

// must asks for what has to happen also when the work is being stopped. A
// computer that then takes too long for it is away.
func must[Out any](ctx context.Context, peer *link.Peer, method string, in any) (Out, error) {
	ctx, cancel := lasting(ctx)
	defer cancel()
	out, err := ask[Out](ctx, peer, method, in, nil)
	if ctx.Err() != nil {
		err = bench.ErrAway
	}
	return out, err
}

// lasting ends a minute after ctx does.
func lasting(ctx context.Context) (context.Context, context.CancelFunc) {
	longer, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stop := context.AfterFunc(ctx, func() { time.AfterFunc(time.Minute, cancel) })
	return longer, func() { stop(); cancel() }
}

// plain makes a text from another computer fit to be shown and saved.
func plain(text string, limit int) string {
	text = strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) && r != '\n' && r != '\t' {
			return -1
		}
		return r
	}, text[:min(len(text), 4*limit)])
	if letters := []rune(text); len(letters) > limit {
		text = string(letters[:limit])
	}
	return text
}

// few does so with a list, of which it leaves out what is too much.
func few(texts []string, most, limit int) []string {
	texts = texts[:min(len(texts), most)]
	for i, text := range texts {
		texts[i] = plain(text, limit)
	}
	return texts
}
