package remote

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/TKrisee/slop-machine/internal/bench"
	"github.com/TKrisee/slop-machine/internal/checkscratch"
	"github.com/TKrisee/slop-machine/internal/costprofile"
	"github.com/TKrisee/slop-machine/internal/debug"
	"github.com/TKrisee/slop-machine/internal/link"
	"github.com/TKrisee/slop-machine/internal/mcpproxy"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/tools"
	"github.com/TKrisee/slop-machine/internal/transfer"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

// away is the bench on another computer, seen from the main one.
type away struct {
	c  *Computers
	id string
}

// attempt is a part's folder on another computer.
type attempt struct {
	c                 *Computers
	name, project, on string

	taking sync.Mutex // for files, whose methods take one caller at a time, and may take long
	giving sync.Mutex // while files that close would remove are copied to the operator
	files  *transfer.Attempt
	commit string // of the work that has come here

	mu       sync.Mutex
	tree     workspace.Worktree
	peer     *link.Peer    // the conversation in which its folder was made or taken up
	sessions map[int]*desk // that are open
	mirror   *mirror
	read     int64 // the size of the files that its agents gave the engine, or are giving it
	over     atomic.Bool
	numbers  atomic.Int64 // of sessions and turns
}

// mostRead is how much those may be: they are for the chat.
const mostRead = 2 << 30

// desk is what a session has here, whose calls end with it: the engine's tools,
// the project's web servers, nil without any, and what counts for its command
// servers, which run there. A call may wait in a turn until the operator allows it.
type desk struct {
	on       string // the computer
	tools    []mcpproxy.Internal
	web      *mcpproxy.Session
	commands mcpproxy.Scope
	waits    mcpproxy.Background
	open     context.Context
	close    context.CancelFunc
}

// begin is a conversation with a computer that has connected. Nobody works
// there before the greeting went well.
func (c *Computers) begin(peer *link.Peer) {
	for pause := time.Second; ; pause = min(2*pause, time.Minute) {
		said, err := c.greet(peer)
		if err == nil {
			c.note(peer, said, true)
			slog.Info("another computer has connected", "computer", peer.Fingerprint, "system", said.System)
			break
		}
		slog.Warn("could not begin with another computer", "error", err)
		select {
		case <-time.After(pause):
		case <-peer.Done():
			return
		}
	}
	<-peer.Done()
	slog.Info("the connection to another computer has ended", "computer", peer.Fingerprint)
	c.mu.Lock()
	if there := c.others[peer.Fingerprint]; there != nil && there.peer == peer {
		there.peer = nil
	}
	c.mu.Unlock()
	c.update()
}

// greet has the other computer remove what is over.
func (c *Computers) greet(peer *link.Peer) (about, error) {
	projects, err := c.store.ProjectStates(c.ctx)
	attempts, liveErr := c.live()
	if err := errors.Join(err, liveErr); err != nil {
		return about{}, err
	}
	return ask[about](c.ctx, peer, "begin", begin{Attempts: attempts, Projects: slices.Collect(maps.Keys(projects))}, nil)
}

// live names the attempts that aren't over: each has a folder here.
func (c *Computers) live() (names []string, err error) {
	entries, err := os.ReadDir(c.files.Root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	return names, err
}

// Clean ends the attempts from before a restart that no project works on any
// more. live are the folders they do, here or for one on another computer.
func (c *Computers) Clean(live []string) {
	var names []string
	for _, folder := range live {
		names = append(names, filepath.Base(folder))
	}
	c.mu.Lock()
	names = append(names, slices.Collect(maps.Keys(c.attempts))...)
	c.mu.Unlock()
	if err := c.files.Clean(names); err != nil {
		slog.Warn("Slop Machine kept some of what came from other computers", "error", err)
	}
}

func (c *Computers) hear(_ context.Context, from *link.Peer, said about) (none, error) {
	c.note(from, said, false)
	return none{}, nil
}

var unnamable = regexp.MustCompile(`[^\pL\pN]+`)

// collect adds to the copy of another computer's debug log, in a folder with
// that computer's name. While the disk here is too full, nothing is added.
func (c *Computers) collect(_ context.Context, from *link.Peer, said log) (int64, error) {
	c.mu.Lock()
	room := c.disk
	c.mu.Unlock()
	if !room {
		return 0, errors.New("the disk is too full")
	}
	return debug.Collect(unnamable.ReplaceAllString(plain(from.Name, 80), "-")+"-"+from.Fingerprint[:6], said.Name, said.At, said.More)
}

// left takes a computer out of the list that has disconnected itself: it comes
// back only with a new code.
func (c *Computers) left(_ context.Context, from *link.Peer, _ none) (none, error) {
	go func() { // it ends this conversation
		c.changing.Lock()
		defer c.changing.Unlock()
		c.opening.Lock()
		defer c.opening.Unlock()
		main, _ := c.ends()
		if main == nil {
			return
		}
		if now := main.Peer(from.Fingerprint); now != nil && now != from {
			return // it has connected again with a new code
		}
		if err := c.forget(main, from.Fingerprint); err != nil {
			slog.Warn("a computer that disconnected itself is still listed", "error", err)
		}
	}()
	return none{}, nil
}

// note takes over what another computer says of itself.
func (c *Computers) note(peer *link.Peer, said about, first bool) {
	if !slices.Contains([]string{"darwin", "windows", "linux"}, said.System) {
		said.System = ""
	}
	said.Servers = few(said.Servers, 100, 100)
	slices.Sort(said.Servers)
	said.Room = min(max(said.Room, 0), 100)
	said.Busy.Processor, said.Busy.Memory = min(max(said.Busy.Processor, 0), 100), min(max(said.Busy.Memory, 0), 100)
	said.Busy.Agents = min(max(said.Busy.Agents, 0), said.Busy.Processor)
	said.Busy.Cores, said.Busy.MemoryGB = max(said.Busy.Cores, 0), max(said.Busy.MemoryGB, 0)
	if d := said.Drive; d != nil {
		said.Drive = &store.Drive{State: plain(d.State, 20), Root: plain(d.Root, 10), GB: d.GB}
	}
	id := peer.Fingerprint
	c.mu.Lock()
	was := c.others[id]
	if !first && (was == nil || was.peer != peer) {
		c.mu.Unlock()
		return // from a conversation that is over
	}
	begins := first
	first = was == nil || was.System == ""
	if !first { // a computer keeps its system
		said.System = was.System
	}
	now := &other{peer: peer, about: said, heard: true}
	if begins || was.Access != said.Access { // a server may start there by now
		delete(c.broken, id)
	}
	if was != nil && was.peer == peer {
		now.told = was.told
	}
	if now.out() {
		now.peer = nil
	}
	c.others[id] = now
	c.mu.Unlock()
	// What an agent there found out may be wrong now.
	if was != nil && was.heard && (was.Access != said.Access || !slices.Equal(was.Servers, said.Servers)) {
		if err := c.store.AskAllAgain(c.ctx, id); err != nil {
			slog.Warn("could not ask another computer again", "error", err)
		}
	}
	if d := said.Drive; d != nil && d.State == store.DriveOffer && slices.ContainsFunc(c.paired, func(p link.Paired) bool { return p.Fingerprint == id }) {
		c.tellOfDrive(id, plain(peer.Name, 80))
	}
	if first && said.System != "" {
		if err := c.store.SaveSystem(c.ctx, id, said.System); err != nil {
			slog.Warn("could not save another computer's system", "error", err)
		}
	}
	c.update()
}

// serve answers a helping computer's requests: for the files of its own
// attempts, for those that texts for its agents named, and for a server's release.
func (c *Computers) serve(w http.ResponseWriter, r *http.Request) {
	parts := strings.SplitN(r.URL.Path, "/", 4) // "", what, the attempt, the rest
	if len(parts) == 4 {
		if a := c.given(link.From(r), parts[2]); a != nil {
			a.mu.Lock()
			files, mirror := a.files, a.mirror
			a.mu.Unlock()
			switch {
			case parts[1] == "attempt":
				http.StripPrefix("/attempt/"+parts[2], files).ServeHTTP(w, r)
				return
			case parts[1] == "notes" && mirror != nil && r.Method == http.MethodGet:
				mirror.serve(w, r, parts[3])
				return
			case parts[1] == "release" && r.Method == http.MethodGet:
				file, err := c.cfg.Bench.Programs.Archive(r.Context(), parts[3])
				if err != nil {
					slog.Warn("a release couldn't be downloaded for another computer", "error", err)
					http.Error(w, "the release couldn't be downloaded", http.StatusBadGateway)
					return
				}
				defer file.Close()
				if _, err := io.Copy(w, file); err != nil {
					panic(http.ErrAbortHandler) // so that the other end doesn't take it for the whole file
				}
				return
			}
		}
	}
	http.NotFound(w, r)
}

// given is an attempt that the computer at the other end was given, or nil.
func (c *Computers) given(from *link.Peer, name string) *attempt {
	c.mu.Lock()
	defer c.mu.Unlock()
	if a := c.attempts[name]; a != nil && from != nil && a.on == from.Fingerprint {
		return a
	}
	return nil
}

// arrived takes the work that the other computer has sent.
func (c *Computers) arrived(ctx context.Context, from *link.Peer, sent work) (none, error) {
	a := c.given(from, sent.Attempt)
	if a == nil {
		return none{}, bench.ErrGone
	}
	return none{}, a.take(ctx, sent.Commit)
}

// session finds what an open session of the other computer's has here.
func (c *Computers) session(from *link.Peer, attempt string, number int) (*attempt, *desk, error) {
	a := c.given(from, attempt)
	if a == nil {
		return nil, nil, bench.ErrGone
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if at := a.sessions[number]; at != nil && a.peer == from { // agents there end with the connection
		return a, at, nil
	}
	return nil, nil, errors.New("the session is closed")
}

// onDesk is a call about the servers of an open session, with which it ends.
func onDesk[In interface{ of() turnOf }, Out any](c *Computers, run func(ctx context.Context, at *desk, in In) (Out, error)) link.Handler {
	return handler(func(ctx context.Context, from *link.Peer, in In) (out Out, err error) {
		_, at, err := c.session(from, in.of().Attempt, in.of().Session)
		if err != nil {
			return out, err
		}
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		defer context.AfterFunc(at.open, cancel)()
		return run(ctx, at, in)
	})
}

// offers lists the tools of the session's web servers.
func (c *Computers) offers(ctx context.Context, at *desk, _ turnOf) ([]mcpproxy.Offer, error) {
	if at.web == nil {
		return nil, nil
	}
	return at.web.Offers(ctx), nil
}

var errNoServer = errors.New("the session has no such server")

func (c *Computers) rules(ctx context.Context, at *desk, asked server) (store.MCPRules, error) {
	if _, its := at.commands.Servers[asked.Name]; !its {
		return store.MCPRules{}, errNoServer
	}
	return at.commands.Rules(ctx, asked.Name)
}

func (c *Computers) mayCall(ctx context.Context, at *desk, asked mayCall) (store.ToolAnswer, error) {
	if _, its := at.commands.Servers[asked.Call.Server]; !its {
		return store.ToolOff, errNoServer
	}
	return at.commands.MayCall(ctx, asked.Call, asked.Args)
}

// commands are the session's command servers for the other computer, without
// those that don't start there: every session would try them again and again. One
// that it can't do without stays, so that it hears why.
func (c *Computers) commands(at *desk, needs []string) []string {
	c.mu.Lock()
	broken, _ := c.lacks(at.on)
	c.mu.Unlock()
	names := slices.Sorted(maps.Keys(at.commands.Servers))
	return slices.DeleteFunc(names, func(name string) bool {
		return slices.Contains(broken, at.commands.Servers[name].Revision) && !slices.ContainsFunc(needs, func(need string) bool { return strings.EqualFold(need, name) })
	})
}

// start gives the other computer a server's command with its keys, unless it
// didn't start there a short while ago.
func (c *Computers) start(ctx context.Context, at *desk, asked server) (start, error) {
	one, its := at.commands.Servers[asked.Name]
	if !its {
		return start{}, errNoServer
	}
	c.mu.Lock()
	broken, _ := c.lacks(at.on)
	c.mu.Unlock()
	if slices.Contains(broken, one.Revision) {
		return start{}, errors.New("it didn't start on this computer a short while ago")
	}
	how, err := one.Resolve(ctx)
	key := ""
	if tools.FromRepository(how.Command) {
		key = how.Env[tools.RepositoryKey]
		delete(how.Env, tools.RepositoryKey)
	}
	return start{how.Command, how.Args, how.Env, key}, err
}

// program is what the other computer installs for a server's command.
func (c *Computers) program(ctx context.Context, at *desk, asked server) (string, error) {
	how, err := c.start(ctx, at, asked)
	if err != nil {
		return "", err
	}
	return c.cfg.Bench.ProgramFor(ctx, how.Command)
}

// release finds the file with a server for the other computer's system.
func (c *Computers) release(ctx context.Context, at *desk, asked server) (string, error) {
	how, err := c.start(ctx, at, asked)
	if err != nil {
		return "", err
	}
	return c.cfg.Bench.Programs.Release(ctx, how.Command, how.repositoryKey, asked.System)
}

// noStart is how long a server that didn't start on a computer, or a program
// that couldn't be installed there, isn't tried there again.
const noStart = time.Hour

// broke notes that a server doesn't start on the other computer.
func (c *Computers) broke(_ context.Context, at *desk, asked server) (none, error) {
	one, its := at.commands.Servers[asked.Name]
	if !its {
		return none{}, errNoServer
	}
	c.mu.Lock()
	known, _ := c.lacks(at.on)
	if slices.Contains(known, one.Revision) {
		c.mu.Unlock()
		return none{}, nil
	}
	if c.broken[at.on] == nil {
		c.broken[at.on] = map[string]noServer{}
	}
	c.broken[at.on][one.Revision] = noServer{asked.Name, time.Now()}
	c.mu.Unlock()
	slog.Info("an MCP server doesn't start on another computer", "server", asked.Name, "computer", at.on)
	c.update()
	return none{}, nil
}

// noServer is one that didn't start.
type noServer struct {
	name string
	at   time.Time
}

// lacks are the servers that don't start on a computer, by revision, and the
// names of those that are still set up like that. The caller holds mu.
func (c *Computers) lacks(computer string) (revisions, names []string) {
	for revision, one := range c.broken[computer] {
		if time.Since(one.at) < noStart {
			revisions = append(revisions, revision)
			if slices.Contains(c.current, revision) {
				names = append(names, one.name)
			}
		}
	}
	slices.Sort(revisions) // the list must not look new each time
	slices.Sort(names)
	return revisions, slices.Compact(names)
}

// tool runs one of the engine's tools, or one of a web server, for an agent on
// the other computer, which can call those its open session has.
func (c *Computers) tool(ctx context.Context, from *link.Peer, asked call) (told, error) {
	a, at, err := c.session(from, asked.Attempt, asked.Session)
	if err != nil {
		return told{}, err
	}
	a.mu.Lock()
	mirror := a.mirror
	a.mu.Unlock()
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	defer context.AfterFunc(at.open, cancel)()
	for _, tool := range at.tools {
		if tool.Name == asked.Name {
			text, err := tool.Handle(bench.WithFiles(ctx, a.reader(ctx, asked.Call)), asked.Args)
			if err != nil {
				return told{}, err
			}
			return mirror.tell(text)
		}
	}
	if at.web == nil {
		return told{}, errors.New("there is no such tool")
	}
	result, err := at.web.Call(ctx, asked.Name, asked.Args)
	return told{Answer: result}, err
}

// reader reads what an agent there named in a call of a tool, or in its answer
// when call is 0.
func (a *attempt) reader(ctx context.Context, call int) func(string, int) ([]byte, error) {
	// Each piece counts as it comes, because it is in memory from then on.
	count := func(size int) error {
		a.mu.Lock()
		defer a.mu.Unlock()
		if a.read+int64(size) > mostRead {
			return errors.New("this part has given the chat too many files")
		}
		a.read += int64(size)
		return nil
	}
	return func(path string, limit int) ([]byte, error) {
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		var data []byte
		var wrong error
		_, err := ask[none](ctx, a.talk(), "read", read{attemptID{a.name}, call, path, limit}, func(piece json.RawMessage) {
			var more []byte
			if wrong == nil {
				wrong = json.Unmarshal(piece, &more)
			}
			if wrong == nil && len(data)+len(more) > limit {
				wrong = errors.New("the file is larger than it was said to be")
			}
			if wrong == nil {
				wrong = count(len(more))
			}
			if wrong != nil {
				cancel()
				return
			}
			data = append(data, more...)
		})
		if err = errors.Join(wrong, err); err != nil {
			return nil, errors.Join(err, count(-len(data)))
		}
		return data, nil
	}
}

// take brings the work at commit, the last that was sent, into the project's
// repository here. A ref keeps it there. Nothing counts of an attempt that is
// over.
func (a *attempt) take(ctx context.Context, commit string) error {
	a.taking.Lock()
	defer a.taking.Unlock()
	if commit == "" || commit != a.commit {
		tree, err := a.files.Take(ctx, commit)
		if err != nil {
			return err
		}
		a.commit = commit
		a.mu.Lock()
		a.tree.Base = tree.Base
		a.mu.Unlock()
	}
	if a.over.Load() {
		return bench.ErrGone
	}
	return nil
}

// close ends the attempt, which gets no requests any more by now. It doesn't
// wait for taking: who holds that may wait for a request, which this ends.
func (a *attempt) close(ctx context.Context, combined bool) error {
	a.over.Store(true)
	a.mu.Lock()
	a.leave()
	a.mu.Unlock()
	a.giving.Lock()
	defer a.giving.Unlock()
	return a.files.Close(ctx, combined)
}

// leave ends what is left of its sessions. The caller holds mu.
func (a *attempt) leave() {
	for _, at := range a.sessions {
		at.close()
	}
	a.sessions = map[int]*desk{}
}

// talk is the conversation that the attempt belongs to.
func (a *attempt) talk() *link.Peer {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.peer
}

func (b *away) peer() *link.Peer {
	b.c.mu.Lock()
	defer b.c.mu.Unlock()
	if there := b.c.others[b.id]; there != nil {
		return there.peer
	}
	return nil
}

func (b *away) Folder(ctx context.Context, job bench.Job) (workspace.Worktree, error) {
	peer := b.peer()
	if peer == nil {
		return workspace.Worktree{}, bench.ErrAway
	}
	name := job.Project + "." + rand.Text()[:12]
	first := job.Folders[0]
	tree := workspace.Worktree{On: b.id, GitDir: filepath.Join(b.c.files.Root, name), Base: first.Commit, Project: first.Project}
	for _, path := range first.Submodules {
		tree.Submodules = append(tree.Submodules, workspace.SubmoduleCheckout{Path: path})
	}
	tree = tree.Allow(job.Writable)
	for _, folder := range job.Folders[1:] {
		sibling := workspace.Worktree{On: b.id, Base: folder.Commit, Project: folder.Project}
		for _, path := range folder.Submodules {
			sibling.Submodules = append(sibling.Submodules, workspace.SubmoduleCheckout{Path: path, ReadOnly: true})
		}
		tree.Siblings = append(tree.Siblings, sibling)
	}
	a, err := b.open(ctx, peer, tree, job.Commit)
	if err != nil {
		return workspace.Worktree{}, errors.Join(err, checkscratch.RemoveAll(tree.GitDir))
	}
	folder, err := ask[made](ctx, peer, "folder", folderAt{attemptID{name}, a.files.Assignment, job.Subject}, nil)
	if err != nil {
		return workspace.Worktree{}, errors.Join(err, b.end(ctx, tree, false))
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.tree.Path = plain(folder.Path, 1000)
	return a.tree, nil
}

// open begins to serve an attempt. Everything that takes is in its tree, so
// that it can be taken up again after a restart.
func (b *away) open(ctx context.Context, peer *link.Peer, tree workspace.Worktree, begun string) (*attempt, error) {
	name := filepath.Base(tree.GitDir)
	project := strings.TrimSuffix(name, filepath.Ext(name))
	files, err := b.c.files.Open(ctx, project, name, tree, begun)
	if err != nil {
		return nil, err
	}
	a := &attempt{c: b.c, name: name, on: b.id, project: project, peer: peer, files: files, tree: tree, sessions: map[int]*desk{}}
	b.c.mu.Lock()
	defer b.c.mu.Unlock()
	b.c.attempts[name] = a
	return a, nil
}

// attempt finds the attempt of a folder, also one from before a restart.
func (b *away) attempt(ctx context.Context, tree workspace.Worktree) (*attempt, error) {
	b.c.opening.Lock()
	defer b.c.opening.Unlock()
	b.c.mu.Lock()
	a := b.c.attempts[filepath.Base(tree.GitDir)]
	b.c.mu.Unlock()
	if a != nil {
		return a, nil
	}
	if _, err := os.Stat(tree.GitDir); errors.Is(err, fs.ErrNotExist) {
		return nil, bench.ErrGone
	} else if err != nil {
		return nil, err
	}
	return b.open(ctx, nil, tree, "")
}

func (b *away) Resume(ctx context.Context, tree workspace.Worktree) error {
	peer := b.peer()
	if peer == nil {
		return bench.ErrAway
	}
	a, err := b.attempt(ctx, tree)
	if err != nil {
		return err
	}
	if _, err := ask[none](ctx, peer, "resume", resume{attemptID{a.name}, tree.Writable()}, nil); err != nil {
		if errors.Is(err, bench.ErrGone) {
			err = errors.Join(err, b.end(ctx, tree, false))
		}
		return err
	}
	a.taking.Lock()
	a.files.Allow(tree.Writable()) // nothing comes any more from the agents that were there
	a.taking.Unlock()
	a.mu.Lock()
	defer a.mu.Unlock()
	a.leave()
	a.peer, a.tree.Submodules = peer, tree.Submodules
	return nil
}

func (b *away) Install(ctx context.Context, tree workspace.Worktree, program string) error {
	a, err := b.attempt(ctx, tree)
	if err != nil {
		return err
	}
	exact, err := b.c.cfg.Bench.Programs.Exact(ctx, program)
	if err != nil {
		return err
	}
	_, err = ask[none](ctx, a.talk(), "install", install{attemptID{a.name}, exact}, nil)
	if ctx.Err() == nil && !errors.Is(err, bench.ErrAway) && !errors.Is(err, bench.ErrGone) && !errors.Is(err, context.Canceled) {
		b.c.installed(b.id, program, err == nil)
	}
	return err
}

// installed notes whether a program could be installed on another computer: some
// aren't made for every kind of computer.
func (c *Computers) installed(computer, program string, is bool) {
	c.mu.Lock()
	if is {
		delete(c.unmade[computer], program)
	} else {
		if c.unmade[computer] == nil {
			c.unmade[computer] = map[string]time.Time{}
		}
		c.unmade[computer][program] = time.Now()
	}
	c.mu.Unlock()
	c.update()
}

// noPrograms are those that couldn't be installed on a computer in the last
// hour. The caller holds mu.
func (c *Computers) noPrograms(computer string) (names []string) {
	for name, at := range c.unmade[computer] {
		if time.Since(at) < noStart {
			names = append(names, name)
		}
	}
	slices.Sort(names) // the list must not look new each time
	return names
}

// Save returns the folder with the base that its work has now: the connection
// may have broken before the engine heard of an Update.
func (b *away) Save(ctx context.Context, _ bench.Job, tree workspace.Worktree) (workspace.Worktree, error) {
	if err := b.Resume(ctx, tree); err != nil {
		return tree, err
	}
	a, err := b.attempt(ctx, tree)
	if err != nil {
		return tree, err
	}
	if _, err := ask[none](ctx, a.talk(), "save", attemptID{a.name}, nil); err != nil {
		return tree, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.tree, nil
}

func (b *away) Sit(ctx context.Context, job bench.Job, tree workspace.Worktree) (bench.Place, error) {
	a, err := b.attempt(ctx, tree)
	if err != nil {
		return nil, err
	}
	settings, err := b.c.store.Settings(ctx)
	profile, profileErr := b.c.store.ProjectProfile(ctx, job.Project)
	own, ownErr := b.c.store.ProjectWorkspace(ctx, job.Project)
	if err := errors.Join(err, profileErr, ownErr); err != nil {
		return nil, err
	}
	if err := a.files.Offer(ctx, job.Received); err != nil {
		return nil, fmt.Errorf("the finished files of the parts before: %w", err)
	}
	seeds := slices.Clone(job.Seeds)
	for _, folder := range own.WarmFolders {
		if job.Warm {
			seeds = append(seeds, folder.Path)
		}
	}
	cost := costprofile.Choice{Name: profile, Choices: settings.Profiles[profile], SwitchWorkers: settings.SwitchWorkersOnLimit, Reserve: settings.ReservePct}
	there, err := ask[seated](ctx, a.talk(), "sit", sit{attemptID{a.name}, job.Part, job.Check, job.TimeLimit, cost, seeds}, nil)
	if err != nil {
		return nil, err
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	a.mirror = &mirror{here: b.c.store.ProjectDir(job.Project), there: plain(there.Notes, 1000)}
	return &place{attempt: a, work: ctx}, nil
}

// HandOver puts what was packed into the project folder. It came with the check.
func (b *away) HandOver(ctx context.Context, tree workspace.Worktree, title string) (workspace.Handed, error) {
	a, err := b.attempt(ctx, tree)
	if err != nil {
		return workspace.Handed{}, err
	}
	a.taking.Lock()
	defer a.taking.Unlock() // the next Take would exchange the files
	sent, err := a.files.Take(ctx, cmp.Or(a.commit, a.files.Last(ctx)))
	if err != nil {
		return workspace.Handed{}, err
	}
	a.giving.Lock()
	defer a.giving.Unlock()
	if a.over.Load() {
		return workspace.Handed{}, bench.ErrGone
	}
	return b.c.files.Workspaces.HandOver(ctx, sent, title)
}

// Finish waits for the other computer: the next work there begins with what
// this one built, so that has to count before any starts.
func (b *away) Finish(ctx context.Context, tree workspace.Worktree) error {
	ctx = context.WithoutCancel(ctx)
	if peer := b.peer(); peer != nil {
		waiting, cancel := context.WithTimeout(ctx, 30*time.Second)
		if _, err := ask[none](waiting, peer, "finish", attemptID{filepath.Base(tree.GitDir)}, nil); err != nil {
			slog.Info("the next work on another computer begins without what this one built", "error", err)
		}
		cancel()
	}
	return b.end(ctx, tree, true)
}

func (b *away) Drop(ctx context.Context, _ string, tree workspace.Worktree) error {
	return b.end(ctx, tree, false)
}

// end lets go of an attempt. What has come here of its work stays, unless it is
// combined. The other computer removes the folder, or does so when it is back.
func (b *away) end(ctx context.Context, tree workspace.Worktree, combined bool) error {
	ctx = context.WithoutCancel(ctx)
	b.c.opening.Lock() // so that nobody opens it again meanwhile
	defer b.c.opening.Unlock()
	name := filepath.Base(tree.GitDir)
	b.c.mu.Lock()
	a := b.c.attempts[name]
	delete(b.c.attempts, name)
	b.c.mu.Unlock()
	var err error
	if a != nil {
		err = a.close(ctx, combined)
	} else if _, gone := os.Stat(tree.GitDir); gone != nil {
		return nil // it is over already
	} else {
		if combined {
			err = b.c.files.Workspaces.Release(ctx, tree.Project, workspace.ArchiveRef(strings.TrimSuffix(name, filepath.Ext(name)), name))
		}
		err = errors.Join(err, checkscratch.RemoveAll(tree.GitDir))
	}
	if peer := b.peer(); peer != nil {
		go func() { _, _ = ask[none](b.c.ctx, peer, "drop", attemptID{name}, nil) }()
	}
	return err
}
