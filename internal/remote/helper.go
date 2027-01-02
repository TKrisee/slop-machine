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
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/TKrisee/slop-machine/internal/bench"
	"github.com/TKrisee/slop-machine/internal/checks"
	"github.com/TKrisee/slop-machine/internal/costprofile"
	"github.com/TKrisee/slop-machine/internal/debug"
	"github.com/TKrisee/slop-machine/internal/link"
	"github.com/TKrisee/slop-machine/internal/mcpproxy"
	"github.com/TKrisee/slop-machine/internal/platform"
	"github.com/TKrisee/slop-machine/internal/runner"
	"github.com/TKrisee/slop-machine/internal/skills"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/transfer"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

// helper is this computer's end while it belongs to a main one. Its agents work
// at the same bench as a main computer's own. What they may do here comes from
// this computer's settings, their models and limits from the main one's. Its
// folders, repositories and records are in one folder of the app's.
type helper struct {
	c          *Computers
	to         store.Computer
	client     *link.Client
	ready      chan struct{} // closes once client is there
	own        *home
	drive      atomic.Pointer[home] // nil without one
	furnishing sync.Mutex
	out        bool         // the drive is missing, so nobody can work here
	jobs       string       // the folder of records
	making     sync.RWMutex // folders, which cleaning up must not take for leftovers
	noting     sync.Mutex   // files for agents, one after the other
	stamps     map[string]string
	shows      sync.Mutex // one change of shown after the other
	shown      doing      // as the pages have it, guarded by Computers.mu
	by         *link.Peer // the conversation that said it; so is this
	gone       bool       // the main computer has removed this one; and this

	mu     sync.Mutex
	open   map[string]*job
	said   *about // since the conversation began
	saying atomic.Bool
}

// record is an attempt as it is kept on disk, for when this app starts again.
type record struct {
	Assignment transfer.Assignment
	Tree       workspace.Worktree
	Subject    string
	Sent       string `json:",omitempty"` // the last commit that is on the main computer
}

// job is an attempt in one conversation. The next one takes it up as a new job.
type job struct {
	name string
	at   *home
	peer *link.Peer
	ctx  context.Context
	stop context.CancelFunc

	calls   sync.WaitGroup // of the main computer
	working int            // how many of them go on, guarded by helper.mu
	quiet   time.Time      // when the last one ended; so is this
	once    sync.Once      // for its end
	folder  sync.Mutex     // held while the app itself commits or moves the work
	sending sync.Mutex
	sent    string // the commit that the main computer has

	numbers atomic.Int64 // of steps, and of calls of the engine's tools

	mu       sync.Mutex
	record   record
	part     string
	place    bench.Place
	cost     costprofile.Choice // the project's
	sessions map[int]*session
	reads    map[int]func(string, int) ([]byte, error)
}

type session struct {
	runner.Channel
	writes bool // its agent changes the work
	turn   atomic.Pointer[numbered]
}

type numbered struct {
	*runner.Turn
	number int
	stop   func() // its end needn't wait for the work to be sent
}

// connect makes this computer one that helps main.
func (c *Computers) connect(ctx context.Context, main store.Computer) error {
	root := filepath.Join(c.cfg.Data, "helping")
	c.mu.Lock()
	out := c.drive.missing
	c.mu.Unlock()
	h := &helper{c: c, to: main, out: out, ready: make(chan struct{}), jobs: filepath.Join(root, "jobs"),
		stamps: map[string]string{}, open: map[string]*job{}}
	if err := os.MkdirAll(h.jobs, 0o700); err != nil {
		return err
	}
	var err error
	if h.own, err = h.newHome(root, nil); err == nil {
		err = h.furnish()
	}
	if err != nil {
		return err
	}
	own, err := c.link(ctx, map[string]link.Handler{
		"begin": handler(h.begin), "folder": handler(h.folder), "resume": handler(h.resume), "drop": handler(h.drop),
		"finish": handler(h.finish), "doing": handler(h.doing), "removed": handler(h.removed),
		"limit": handler(func(ctx context.Context, _ *link.Peer, in store.Limits) (none, error) {
			return none{}, c.Limit(ctx, store.MainComputer, in)
		}),
		"save": of(h, h.saveWork), "install": of(h, h.install), "sit": of(h, h.sit), "open": of(h, h.openSeat), "close": of(h, h.closeSeat),
		"turn": of(h, h.turn), "steer": of(h, h.steer), "interrupt": of(h, h.interrupt), "read": of(h, h.read),
		"checked": in(h, h.checked), "takeup": in(h, h.takeUp), "update": in(h, h.update),
		"look":     in(h, func(ctx context.Context, j *job, _ attemptID) (none, error) { return none{}, j.place.Look(ctx) }),
		"putback":  in(h, func(ctx context.Context, j *job, _ attemptID) (none, error) { return none{}, j.place.PutBack(ctx) }),
		"finished": in(h, func(_ context.Context, j *job, _ attemptID) ([]string, error) { return j.place.Finished() }),
		"changes": in(h, func(ctx context.Context, j *job, _ attemptID) (made, error) {
			file, err := j.place.Changes(ctx)
			return made{file}, err
		}),
	}, h.watch)
	if err != nil {
		return err
	}
	h.client = link.Connect(own, link.Paired{Fingerprint: main.ID, Name: main.Name, Address: main.Address})
	close(h.ready)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.helper = h
	return nil
}

// main is the main computer for this one's pages.
func (h *helper) main() *store.ComputerNow {
	state := h.client.State()
	now := &store.ComputerNow{Computer: h.to, State: store.ComputerConnecting, Version: h.c.cfg.Version}
	other, account := (*link.VersionError)(nil), (*link.AccountError)(nil)
	switch {
	case state.Connected && !h.gone:
		now.State = store.ComputerConnected
	case errors.As(state.Problem, &other):
		now.State, now.Version = store.ComputerOutdated, plain(other.Theirs, 40)
	case errors.As(state.Problem, &account):
		now.Accounts, now.Differ = shown(account.Theirs), link.Differ(h.c.cfg.Accounts(false), account.Theirs)
		if len(now.Differ) != 0 { // or it has been put right just now
			now.State = store.ComputerOtherAccount
		}
	case h.gone || errors.Is(state.Problem, link.ErrRefused):
		now.State = store.ComputerRemoved
	case !state.Since.IsZero():
		now.State, now.Since = store.ComputerAway, state.Since
	}
	return now
}

// about says what this computer can do now.
func (h *helper) about() about {
	settings, err := h.c.store.Settings(h.c.ctx)
	servers, _, serversErr := h.c.store.MCPRuntimeCatalog(h.c.ctx, store.AnyProject, "worker")
	if err := errors.Join(err, serversErr); err != nil {
		slog.Warn("could not read what agents may use here", "error", err)
	}
	h.c.mu.Lock()
	defer h.c.mu.Unlock()
	drive := h.c.drive.now
	if h.out { // also while it comes back: only a new conversation can use it
		drive = &store.Drive{State: store.DriveMissing, Root: h.c.drive.Root, GB: h.c.drive.GB}
	}
	return about{System: runtime.GOOS, Access: settings.WorkAccess, Servers: slices.Sorted(maps.Keys(servers)),
		Room: h.c.room, Disk: h.c.disk, Busy: h.c.busy, Drive: drive}
}

// tellAbout tells the main computer when that has changed, one call at a time
// so that the last one counts.
func (h *helper) tellAbout() {
	now, peer := h.about(), h.client.Peer()
	h.mu.Lock()
	fresh := peer != nil && h.said != nil && !reflect.DeepEqual(*h.said, now)
	h.mu.Unlock()
	if !fresh || !h.saying.CompareAndSwap(false, true) {
		return
	}
	go func() {
		defer h.saying.Store(false)
		if _, err := ask[none](h.c.ctx, peer, "about", now, nil); err == nil {
			h.mu.Lock()
			h.said = &now
			h.mu.Unlock()
		}
	}()
}

// watch ends the work of a conversation when that is over: the main computer
// takes it up again, or has it done elsewhere.
func (h *helper) watch(peer *link.Peer) {
	slog.Info("connected to the main computer")
	go h.sendLogs(peer)
	<-peer.Done()
	slog.Info("the connection to the main computer has ended")
	h.endAll(func(j *job) bool { return j.peer == peer })
	h.c.update()
}

func (h *helper) close() {
	h.client.Close()
	h.endAll(func(*job) bool { return true })
}

func (h *helper) endAll(which func(*job) bool) {
	h.mu.Lock()
	list := slices.DeleteFunc(slices.Collect(maps.Values(h.open)), func(j *job) bool { return !which(j) })
	h.mu.Unlock()
	var all sync.WaitGroup
	for _, j := range list {
		all.Go(func() { h.end(j) })
	}
	all.Wait()
}

// end stops a job's agents. The folder stays as it is. Whoever ends a job waits
// until that is done, so nobody else works in the folder then.
func (h *helper) end(j *job) {
	h.mu.Lock()
	j.stop() // no call begins from now on
	h.mu.Unlock()
	j.once.Do(func() {
		j.calls.Wait()
		for _, s := range j.sessions {
			if err := bench.Close(s); err != nil {
				slog.Warn("an agent's session did not close", "error", err)
			}
		}
		h.mu.Lock()
		defer h.mu.Unlock()
		delete(h.open, j.name)
	})
}

func (h *helper) endOf(attempt string) {
	h.mu.Lock()
	j := h.open[attempt]
	h.mu.Unlock()
	if j != nil {
		h.end(j)
	}
}

// name is what an attempt, a project or a part can be called: they are parts of
// file names here.
var name = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,200}$`)

func (h *helper) recordFile(attempt string) string { return filepath.Join(h.jobs, attempt+".json") }

func (h *helper) recordOf(attempt string) (r record, err error) {
	if !name.MatchString(attempt) {
		return r, bench.ErrGone
	}
	data, err := os.ReadFile(h.recordFile(attempt))
	if errors.Is(err, fs.ErrNotExist) {
		return r, bench.ErrGone
	}
	if err == nil {
		err = json.Unmarshal(data, &r)
	}
	return r, err
}

func (h *helper) save(attempt string, r record) error {
	data, err := json.Marshal(r)
	if err != nil {
		return err
	}
	return platform.Replace(h.recordFile(attempt), data)
}

// begin answers a main computer that has connected. What it doesn't work on any
// more goes.
func (h *helper) begin(ctx context.Context, _ *link.Peer, live begin) (about, error) {
	<-h.ready
	if h.out {
		return h.about(), nil
	}
	h.clean(ctx, live)
	now := h.about()
	h.mu.Lock()
	h.said = &now
	h.mu.Unlock()
	return now, nil
}

func (h *helper) clean(ctx context.Context, live begin) {
	h.making.Lock()
	defer h.making.Unlock()
	var err error
	records, _ := os.ReadDir(h.jobs)
	var kept []string
	next, _ := h.next()
	used, stuck := map[*home]bool{next: true}, map[string]bool{} // by what can't be removed yet
	for _, entry := range records {
		attempt, isRecord := strings.CutSuffix(entry.Name(), ".json")
		if !isRecord {
			continue
		}
		if !slices.Contains(live.Attempts, attempt) {
			err = errors.Join(err, h.remove(ctx, attempt))
		}
		if r, readErr := h.recordOf(attempt); readErr == nil {
			at, _ := h.home(r.Tree)
			if used[at] = true; slices.Contains(live.Attempts, attempt) {
				kept = append(kept, r.Tree.Path)
			} else {
				stuck[r.Assignment.Project] = true // it needs the repositories for that
			}
		}
	}
	for _, at := range []*home{h.own, h.drive.Load()} {
		if at == nil {
			continue
		}
		projects, _ := os.ReadDir(at.files.Root)
		var ids []string
		for _, entry := range projects {
			project := entry.Name()
			live := slices.Contains(live.Projects, project)
			if live && used[at] || stuck[project] {
				ids = append(ids, project)
				continue
			}
			err = errors.Join(err, at.files.Remove(ctx, project))
			if live {
				continue
			}
			err = errors.Join(err, os.RemoveAll(h.c.store.ProjectDir(project)))
			h.noting.Lock()
			h.stamps = map[string]string{}
			h.noting.Unlock()
		}
		err = errors.Join(err, at.git.CleanLeftovers(ctx, ids, kept))
	}
	if err != nil {
		slog.Warn("Slop Machine kept some of what the main computer doesn't need any more", "error", err)
	}
}

// remove deletes an attempt's folder. What matters of its work is on the main
// computer, or was given up there.
func (h *helper) remove(ctx context.Context, attempt string) error {
	h.endOf(attempt)
	r, err := h.recordOf(attempt)
	if errors.Is(err, bench.ErrGone) {
		return nil
	}
	if at, away := h.home(r.Tree); err == nil && away == nil { // or it goes when the drive is back
		if _, gone := os.Stat(r.Tree.Path); gone == nil {
			err = errors.Join(at.git.Finish(r.Tree), at.bench.Drop(ctx, r.Assignment.Project, r.Tree)) // nobody needs it saved here
		}
		if err == nil {
			err = at.files.Forget(ctx, r.Assignment)
		}
	}
	if err == nil {
		err = os.Remove(h.recordFile(attempt))
	}
	return err
}

// dropAgain is the pause before the second try to remove a folder.
var dropAgain = time.Minute

// drop removes a folder whose work is over. On Windows a program of the agent's
// may be in it for minutes after its last turn, Codex itself for one, so it is
// tried again later.
func (h *helper) drop(ctx context.Context, _ *link.Peer, in attemptID) (none, error) {
	ctx = context.WithoutCancel(ctx)
	err := h.remove(ctx, in.Attempt)
	if err != nil {
		slog.Debug("a folder whose work is over is still in use", "attempt", in.Attempt, "error", err)
		go func() {
			for wait := dropAgain; ; wait *= 2 {
				select {
				case <-h.c.ctx.Done():
					return
				case <-time.After(wait):
				}
				err := h.remove(ctx, in.Attempt)
				if err == nil {
					return
				}
				slog.Warn("a folder whose work is over stays for now", "attempt", in.Attempt, "error", err)
			}
		}()
	}
	return none{}, err
}

// finish has work that ended well leave its warm folders for the next.
func (h *helper) finish(ctx context.Context, _ *link.Peer, in attemptID) (none, error) {
	h.endOf(in.Attempt)
	r, err := h.recordOf(in.Attempt)
	if at, away := h.home(r.Tree); err == nil {
		if err = away; err == nil {
			err = at.bench.Finish(ctx, r.Tree)
		}
	}
	return none{}, err
}

func (h *helper) doing(ctx context.Context, from *link.Peer, now doing) (none, error) {
	h.shows.Lock()
	defer h.shows.Unlock()
	h.c.mu.Lock()
	fresh := from != h.by || now.Number > h.shown.Number
	if fresh {
		h.shown, h.by = now, from
	}
	h.c.mu.Unlock()
	h.c.update()
	if fresh {
		if err := h.writeLogs(ctx, now.Logs); err != nil {
			slog.Warn("could not turn the debug logs on or off", "error", err)
		}
	}
	return none{}, nil
}

// writeLogs has this computer write debug logs while its main one does. That is
// saved, so that they also have what the app does here before it is connected.
func (h *helper) writeLogs(ctx context.Context, on bool) error {
	settings, err := h.c.store.Settings(ctx)
	if err == nil && settings.DebugLogs != on {
		_, err = h.c.store.UpdateSettingsWithCatalog(ctx, store.SettingsPatch{DebugLogs: &on}, nil)
	}
	return errors.Join(err, debug.Turn(on))
}

// sendLogs keeps the main computer's copies of the debug logs here up to date
// during a conversation, also of those from before it. Only one piece is on its
// way at a time, so that what the agents say never waits long.
func (h *helper) sendLogs(peer *link.Peer) {
	sent := map[string]int64{} // where the copies end
	for {
		wait := measureEvery
		if err := h.sendNew(peer, sent); err != nil && !errors.Is(err, bench.ErrAway) {
			slog.Warn("could not send the debug logs to the main computer", "error", err)
			wait = time.Minute
		}
		select {
		case <-peer.Done():
			return
		case <-time.After(wait):
		}
	}
}

func (h *helper) sendNew(peer *link.Peer, sent map[string]int64) error {
	for _, one := range debug.Logs() {
		name := one.Name()
		at, known := sent[name]
		for !known || at < one.Size() {
			var more []byte
			if known { // or it asks first
				var err error
				if more, err = part(filepath.Join(debug.Folder(), name), at); err != nil {
					return err
				}
			}
			// It ends with the conversation, which is after the app begins to end.
			end, err := ask[int64](context.Background(), peer, "log", log{name, at, more}, nil)
			if err != nil {
				return err
			}
			at, known, sent[name] = end, true, end
		}
	}
	return nil
}

// part reads a piece of a file.
func part(path string, at int64) ([]byte, error) {
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return io.ReadAll(io.NewSectionReader(file, at, 256<<10))
}

func (h *helper) removed(context.Context, *link.Peer, none) (none, error) {
	h.c.mu.Lock()
	h.gone = true
	h.c.mu.Unlock()
	h.c.update()
	go h.c.removed(h) // which ends this conversation
	return none{}, nil
}

// at is where an attempt's files are on the main computer.
func (h *helper) at(attempt string) transfer.Peer {
	return transfer.Peer{URL: "https://main/attempt/" + attempt, Transport: h.client}
}

// released gets the file of a release from the main computer.
func (h *helper) released(ctx context.Context, attempt, sum, file string) error {
	return h.repeat(ctx, func() error {
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://main/release/"+attempt+"/"+sum, nil)
		if err != nil {
			return err
		}
		return platform.Fetch(&http.Client{Transport: h.client}, request, sum, file)
	})
}

// repeat runs a transfer again that a short break has ended: only calls outlast
// one.
func (h *helper) repeat(ctx context.Context, run func() error) error {
	for try := 1; ; try++ {
		began := time.Now()
		err := run()
		state := h.client.State()
		if err == nil || ctx.Err() != nil || try >= 3 && state.Connected && state.Since.Before(began) {
			return err
		}
		for wait := true; wait; wait = !h.client.State().Connected {
			select {
			case <-ctx.Done():
				return err
			case <-time.After(time.Second):
			}
		}
	}
}

func (h *helper) folder(ctx context.Context, from *link.Peer, in folderAt) (made, error) {
	h.making.RLock()
	defer h.making.RUnlock()
	if !name.MatchString(in.Attempt) || !name.MatchString(in.Assignment.Project) || in.Assignment.Attempt != in.Attempt || len(in.Assignment.Folders) == 0 {
		return made{}, errors.New("this isn't how a folder is asked for")
	}
	if _, err := h.recordOf(in.Attempt); !errors.Is(err, bench.ErrGone) {
		return made{}, errors.Join(errors.New("the attempt has a folder already"), err)
	}
	first := in.Assignment.Folders[0]
	r := record{Assignment: in.Assignment, Subject: in.Subject, Sent: cmp.Or(first.Begun, first.Commit)}
	at, err := h.next()
	if err != nil {
		return made{}, err
	}
	err = h.repeat(ctx, func() (err error) {
		if r.Tree.Path != "" {
			_ = at.bench.Drop(ctx, in.Assignment.Project, r.Tree)
		}
		r.Tree, err = at.files.Prepare(ctx, h.at(in.Attempt), in.Assignment)
		return err
	})
	if err == nil {
		err = h.save(in.Attempt, r)
	}
	if err == nil {
		err = h.take(from, in.Attempt, r)
	}
	if err = errors.Join(err, ctx.Err()); err != nil { // the main computer may have given up meanwhile
		clean := context.WithoutCancel(ctx)
		if r.Tree.Path != "" {
			if left := errors.Join(h.save(in.Attempt, r), h.remove(clean, in.Attempt)); left != nil {
				slog.Warn("a folder that isn't needed stays for now", "attempt", in.Attempt, "error", left)
			}
		}
		return made{}, err
	}
	return made{r.Tree.Path}, nil
}

// resume takes up an attempt from an earlier conversation, once its agents have
// stopped.
func (h *helper) resume(ctx context.Context, from *link.Peer, in resume) (none, error) {
	h.making.RLock()
	defer h.making.RUnlock()
	h.endOf(in.Attempt)
	r, err := h.recordOf(in.Attempt)
	if err == nil {
		r.Assignment.Allow(in.Writable)
		r.Tree = r.Tree.Allow(in.Writable)
		err = h.save(in.Attempt, r)
	}
	if at, away := h.home(r.Tree); err == nil {
		if err = away; err == nil {
			err = at.bench.Resume(ctx, r.Tree)
		}
	}
	if err == nil {
		err = h.take(from, in.Attempt, r)
	}
	return none{}, err
}

// saveWork sends what a turn that was stopped, or a crash, kept back.
func (h *helper) saveWork(ctx context.Context, j *job, _ attemptID, _ func(any) error) (none, error) {
	j.folder.Lock()
	defer j.folder.Unlock()
	commit, err := j.at.git.Commit(ctx, j.tree(), j.record.Subject)
	if err == nil {
		err = h.send(ctx, j, commit)
	}
	return none{}, err
}

func (h *helper) install(ctx context.Context, j *job, in install, _ func(any) error) (none, error) {
	return none{}, j.at.bench.Install(ctx, j.tree(), in.Program)
}

// take begins a job.
func (h *helper) take(from *link.Peer, attempt string, r record) error {
	at, err := h.home(r.Tree)
	if err != nil {
		return err
	}
	j := &job{name: attempt, peer: from, record: r, at: at, sessions: map[int]*session{}, reads: map[int]func(string, int) ([]byte, error){}, quiet: time.Now()}
	j.ctx, j.stop = context.WithCancel(h.c.ctx)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.open[attempt] != nil {
		return errors.New("the attempt has begun already")
	}
	h.open[attempt] = j
	select {
	case <-from.Done(): // watch may have gone through the list already
		go h.end(j)
	default:
	}
	return nil
}

// of is a call about a job, which ends with the job.
func of[In interface{ id() string }, Out any](h *helper, run func(ctx context.Context, j *job, in In, send func(any) error) (Out, error)) link.Handler {
	return func(ctx context.Context, from *link.Peer, data json.RawMessage, send func(any) error) (any, error) {
		var in In
		if err := json.Unmarshal(data, &in); err != nil {
			return nil, err
		}
		h.mu.Lock()
		j := h.open[in.id()]
		if j == nil || j.peer != from || j.ctx.Err() != nil {
			h.mu.Unlock()
			return answer(nil, bench.ErrGone)
		}
		j.calls.Add(1)
		j.working++
		h.mu.Unlock()
		defer func() {
			h.mu.Lock()
			j.working, j.quiet = j.working-1, time.Now()
			h.mu.Unlock()
			j.calls.Done()
		}()
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		defer context.AfterFunc(j.ctx, cancel)()
		j.mu.Lock()
		ctx = costprofile.WithChoice(ctx, j.cost)
		j.mu.Unlock()
		out, err := run(ctx, j, in, send)
		if err != nil { // without its folder, nothing about the work itself went wrong
			err = cmp.Or(h.lost(j.at), err)
		}
		return answer(out, err)
	}
}

// in is a call about the job's folder, once "sit" has set that up. One of them
// at a time.
func in[In interface{ id() string }, Out any](h *helper, run func(ctx context.Context, j *job, in In) (Out, error)) link.Handler {
	return of(h, func(ctx context.Context, j *job, in In, _ func(any) error) (out Out, err error) {
		j.folder.Lock()
		defer j.folder.Unlock()
		if _, err := j.seated(); err != nil {
			return out, err
		}
		return run(ctx, j, in)
	})
}

func (j *job) tree() workspace.Worktree {
	j.mu.Lock()
	defer j.mu.Unlock()
	return j.record.Tree
}

// seat is a session that is open.
func (j *job) seat(number int) (*session, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if s := j.sessions[number]; s != nil {
		return s, nil
	}
	return nil, errors.New("the session isn't open")
}

func (j *job) seated() (bench.Place, error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if j.place == nil {
		return nil, errors.New("the folder isn't set up")
	}
	return j.place, nil
}

func (h *helper) sit(ctx context.Context, j *job, in sit, _ func(any) error) (seated, error) {
	if in.Part != "" && !name.MatchString(in.Part) {
		return seated{}, errors.New("the part has no proper name")
	}
	if slices.ContainsFunc(in.Seeds, func(path string) bool { return !store.RepoPath(path) }) {
		return seated{}, errors.New("a folder to begin with isn't one of the project")
	}
	project := j.record.Assignment.Project
	var beside []workspace.Worktree
	h.mu.Lock()
	for _, other := range h.open {
		if other != j && other.record.Assignment.Project == project {
			beside = append(beside, other.tree())
		}
	}
	h.mu.Unlock()
	if err := h.repeat(ctx, func() error { return j.at.files.Receive(ctx, h.at(j.name), project, j.tree(), beside) }); err != nil {
		return seated{}, err
	}
	place, err := j.at.bench.Sit(ctx, bench.Job{Project: project, Part: in.Part, Subject: j.record.Subject, Check: in.Check, TimeLimit: in.TimeLimit, Seeds: in.Seeds,
		Checked: func(ctx context.Context, commit string) error { return h.send(ctx, j, commit) }}, j.tree())
	if err != nil {
		return seated{}, err
	}
	j.mu.Lock()
	defer j.mu.Unlock()
	j.place, j.part, j.cost = place, in.Part, in.Cost
	return seated{filepath.ToSlash(h.c.store.ProjectDir(project))}, nil
}

func (h *helper) openSeat(ctx context.Context, j *job, in open, _ func(any) error) (opened, error) {
	place, err := j.seated()
	if err != nil {
		return opened{}, err
	}
	if !slices.Contains([]string{"worker", "narrow", "reviewer", "tester", "ready"}, in.Role) {
		return opened{}, errors.New("there is no such agent here")
	}
	chat, err := h.tell(ctx, j, in.Chat)
	if err != nil {
		return opened{}, err
	}
	seat := bench.Seat{Role: in.Role, Model: in.Model, Effort: in.Effort, Avoid: in.Avoid, Tries: in.Tries, Image: in.Image, Chat: chat, Tools: in.Tools, Needs: in.Needs}
	for _, one := range in.Skills {
		seat.Given = append(seat.Given, skills.Skill{Name: one.Name, Path: one.Path})
	}
	for i, one := range in.Tools {
		seat.Tools[i].Handle = func(ctx context.Context, args json.RawMessage) (string, error) {
			return h.callTool(ctx, j, call{attemptID{j.name}, in.Session, int(j.numbers.Add(1)), one.Name, args})
		}
	}
	if len(in.Servers)+len(in.Commands) != 0 {
		this := turnOf{attemptID: attemptID{j.name}, Session: in.Session}
		seat.Main = &mcpproxy.Main{Servers: in.Servers, Commands: map[string]mcpproxy.Upstream{},
			Offers: func(ctx context.Context) ([]mcpproxy.Offer, error) {
				return ask[[]mcpproxy.Offer](ctx, j.peer, "offers", this, nil)
			},
			Rules: func(ctx context.Context, name string) (store.MCPRules, error) {
				return ask[store.MCPRules](ctx, j.peer, "rules", server{turnOf: this, Name: name}, nil)
			},
			MayCall: func(ctx context.Context, wanted store.ToolCall, args json.RawMessage) (store.ToolAnswer, error) {
				return ask[store.ToolAnswer](ctx, j.peer, "maycall", mayCall{this, wanted, args}, nil)
			},
			Call: func(ctx context.Context, tool string, args json.RawMessage) (*mcp.CallToolResult, error) {
				said, err := ask[told](ctx, j.peer, "tool", call{attemptID{j.name}, in.Session, int(j.numbers.Add(1)), tool, args}, nil)
				return said.Answer, err
			}}
		for _, name := range in.Commands {
			seat.Main.Commands[name] = mcpproxy.Upstream{
				Resolve: func(ctx context.Context) (mcpproxy.Upstream, error) {
					how, err := ask[start](ctx, j.peer, "server", server{turnOf: this, Name: name}, nil)
					return mcpproxy.Upstream{Command: how.Command, Args: how.Args, Env: how.Env}, err
				},
				Program: func(ctx context.Context, _ string) (string, error) {
					return ask[string](ctx, j.peer, "program", server{turnOf: this, Name: name}, nil)
				},
				Release: func(ctx context.Context, _, system string) (string, error) {
					return ask[string](ctx, j.peer, "release", server{turnOf: this, Name: name, System: system}, nil)
				},
				Fetch: func(ctx context.Context, sum, file string) error { return h.released(ctx, j.name, sum, file) },
				Failed: func(ctx context.Context) {
					_, _ = ask[none](ctx, j.peer, "nostart", server{turnOf: this, Name: name}, nil)
				},
			}
		}
	}
	// The session goes on after this call, for as long as the job does.
	cost, _ := costprofile.ChoiceOf(ctx)
	opening, giveUp := context.WithCancel(costprofile.WithChoice(j.ctx, cost))
	keep := context.AfterFunc(ctx, giveUp)
	channel, err := place.Open(opening, seat)
	if err != nil {
		giveUp()
		return opened{}, err
	}
	if !keep() {
		return opened{}, errors.Join(ctx.Err(), bench.Close(channel))
	}
	j.mu.Lock()
	twice := j.sessions[in.Session] != nil
	if !twice {
		j.sessions[in.Session] = &session{Channel: channel, writes: j.part != "" && (in.Role == "worker" || in.Role == "narrow")}
	}
	j.mu.Unlock()
	if twice {
		return opened{}, errors.Join(errors.New("the session is open already"), bench.Close(channel))
	}
	provider, model, effort := bench.Choice(channel, in.Model)
	return opened{provider, model, effort, place.Programs()}, nil
}

// callTool has the main computer run one of the engine's tools. It can read
// the files that the agent names in the call until that is over, and no others:
// the agent could read more, such as this computer's own skills.
func (h *helper) callTool(ctx context.Context, j *job, asked call) (string, error) {
	var args any
	if err := json.Unmarshal(asked.Args, &args); err != nil {
		return "", err
	}
	read := bench.Reader(ctx)
	j.mu.Lock()
	j.reads[asked.Call] = func(path string, limit int) ([]byte, error) {
		if !says(args, path) {
			return nil, errors.New("the agent didn't name this file")
		}
		return read(path, limit)
	}
	j.mu.Unlock()
	defer func() {
		j.mu.Lock()
		defer j.mu.Unlock()
		delete(j.reads, asked.Call)
	}()
	said, err := ask[told](ctx, j.peer, "tool", asked, nil)
	if err != nil {
		return "", err
	}
	return h.tell(ctx, j, said)
}

// says reports whether one of the texts in a tool's arguments is this one.
func says(args any, text string) bool {
	switch in := args.(type) {
	case string:
		return in == text
	case []any:
		return slices.ContainsFunc(in, func(one any) bool { return says(one, text) })
	case map[string]any:
		for _, one := range in {
			if says(one, text) {
				return true
			}
		}
	}
	return false
}

func (h *helper) closeSeat(_ context.Context, j *job, in turnOf, _ func(any) error) (none, error) {
	s, err := j.seat(in.Session)
	if err != nil {
		return none{}, nil
	}
	j.mu.Lock()
	delete(j.sessions, in.Session)
	j.mu.Unlock()
	return none{}, bench.Close(s)
}

// tell gets the files that a text names, those that are new, and returns the
// text.
func (h *helper) tell(ctx context.Context, j *job, said told) (string, error) {
	dir := h.c.store.ProjectDir(j.record.Assignment.Project)
	h.noting.Lock()
	defer h.noting.Unlock()
	for _, file := range said.Files {
		at := filepath.Join(dir, filepath.FromSlash(file.Name))
		if h.stamps[at] == file.Stamp {
			continue
		}
		if err := h.repeat(ctx, func() error { return h.fetch(ctx, j.name, dir, file.Name) }); err != nil {
			return "", fmt.Errorf("could not get %q from the main computer: %w", file.Name, err)
		}
		h.stamps[at] = file.Stamp
	}
	return said.Text, nil
}

func (h *helper) fetch(ctx context.Context, attempt, dir, name string) error {
	address := url.URL{Scheme: "https", Host: "main", Path: "/notes/" + attempt + "/" + name}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, address.String(), nil)
	if err != nil {
		return err
	}
	response, err := h.client.RoundTrip(request)
	if err != nil {
		return err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return errors.New(response.Status)
	}
	root, err := os.OpenRoot(dir) // which the name can't lead out of
	if err != nil {
		return err
	}
	defer root.Close()
	name = filepath.FromSlash(name)
	if err := root.MkdirAll(filepath.Dir(name), 0o700); err != nil {
		return err
	}
	half := name + "." + rand.Text() // so that an agent never reads it
	file, err := root.OpenFile(half, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(file, response.Body)
	if err = errors.Join(err, file.Close()); err == nil {
		err = root.Rename(half, name)
	}
	if err != nil {
		_ = root.Remove(half)
	}
	return err
}

// agree returns once the provider has the main computer's account here too, as
// far as the CLIs say so at this moment. A refusal ends the conversation, and
// ctx with it.
func (h *helper) agree(ctx context.Context, provider string) error {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	for {
		h.c.cfg.Accounts(true)
		switch {
		case ctx.Err() != nil:
			return fmt.Errorf("it isn't known whether %s has the main computer's account here: %w", provider, ctx.Err())
		case h.client.Agreed(provider):
			return nil
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func (h *helper) turn(ctx context.Context, j *job, in turnOf, send func(any) error) (none, error) {
	s, err := j.seat(in.Session)
	if err != nil {
		return none{}, err
	}
	text, err := h.tell(ctx, j, in.Input)
	if err != nil {
		return none{}, err
	}
	j.folder.Lock() // until the last turn's work is committed
	j.folder.Unlock()
	steps := func(doing string) func() {
		step := int(j.numbers.Add(1))
		_ = send(said{Step: step, Doing: doing})
		return func() { _ = send(said{Step: step}) }
	}
	turn, err := s.Start(bench.WithSteps(ctx, steps), runner.TurnOptions{Input: text, Schema: in.Schema})
	if err != nil {
		return none{}, err
	}
	unstopped, stop := context.WithCancel(ctx)
	defer stop()
	s.turn.Store(&numbered{turn, in.Turn, stop})
	_ = send(said{}) // it runs
	defer context.AfterFunc(ctx, func() {
		drain, cancel := context.WithTimeout(context.Background(), 7*time.Second)
		defer cancel()
		_ = turn.Interrupt(drain)
	})()
	for event := range turn.Events {
		if event.Kind != runner.EventEnd {
			_ = send(said{Event: &event})
			continue
		}
		// The main computer hears of the end when it has the work: the part may
		// go on elsewhere from there. Only a stop can't wait for that. What is
		// asked after one waits for the commit.
		over := sync.OnceFunc(func() {
			s.turn.Store(nil)
			_ = send(said{Event: &event})
		})
		j.folder.Lock()
		if event.Outcome == runner.OutcomeInterrupted {
			stop()
			over()
		}
		commit := ""
		if s.writes {
			commit, err = j.at.git.Commit(context.WithoutCancel(ctx), j.tree(), j.record.Subject)
		}
		j.folder.Unlock()
		if commit != "" && unstopped.Err() == nil {
			err = h.send(unstopped, j, commit)
		}
		if away := j.at.away(); away != nil { // then it isn't the agent that failed
			s.turn.Store(nil)
			return none{}, away
		}
		if err != nil && unstopped.Err() == nil && event.Outcome == runner.OutcomeCompleted {
			// Nobody may go on without its work.
			event = runner.Event{Kind: runner.EventEnd, Outcome: runner.OutcomeFailed, Text: err.Error()}
		}
		over()
		if commit != "" && unstopped.Err() != nil {
			err = h.send(ctx, j, commit)
		}
		if err != nil && ctx.Err() == nil { // the part's end says so if it matters then
			slog.Warn("a turn's work was not sent to the main computer", "error", err)
		}
		break
	}
	return none{}, nil
}

func (h *helper) steer(ctx context.Context, j *job, in turnOf, _ func(any) error) (none, error) {
	s, err := j.seat(in.Session)
	if err != nil {
		return none{}, errors.Join(runner.ErrTurnEnded, err)
	}
	text, err := h.tell(ctx, j, in.Input)
	if err != nil {
		return none{}, err
	}
	turn := s.turn.Load()
	if turn == nil || turn.number != in.Turn {
		return none{}, runner.ErrTurnEnded
	}
	return none{}, turn.Steer(ctx, text)
}

func (h *helper) interrupt(ctx context.Context, j *job, in turnOf, _ func(any) error) (none, error) {
	s, err := j.seat(in.Session)
	if err != nil {
		return none{}, err
	}
	if turn := s.turn.Load(); turn != nil && turn.number == in.Turn {
		turn.stop()
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second) // less than the main computer waits
		defer cancel()
		return none{}, turn.Interrupt(ctx)
	}
	return none{}, nil
}

// read gives out a file that an agent named, in pieces.
func (h *helper) read(_ context.Context, j *job, in read, send func(any) error) (none, error) {
	reader := bench.ReadIn(j.tree().Path)
	if in.Call != 0 {
		j.mu.Lock()
		reader = j.reads[in.Call]
		j.mu.Unlock()
		if reader == nil {
			return none{}, errors.New("the call is over")
		}
	}
	data, err := reader(in.Path, min(in.Limit, store.MaxAttachmentBytes))
	for piece := range slices.Chunk(data, 1<<20) {
		if err == nil {
			err = send(piece)
		}
	}
	return none{}, err
}

// send has the main computer take the work at commit, the folder's last.
func (h *helper) send(ctx context.Context, j *job, commit string) error {
	j.sending.Lock()
	defer j.sending.Unlock()
	if j.sent == commit {
		return nil
	}
	err := h.repeat(ctx, func() error {
		return j.at.files.Send(ctx, h.at(j.name), j.record.Assignment, j.tree(), commit)
	})
	if err == nil {
		_, err = ask[none](ctx, j.peer, "work", work{attemptID{j.name}, commit}, nil)
	}
	if err != nil {
		return fmt.Errorf("could not send the work to the main computer: %w", err)
	}
	j.sent = commit
	j.mu.Lock()
	defer j.mu.Unlock()
	j.record.Sent = commit
	if err := h.save(j.name, j.record); err != nil { // it only keeps the folder where it is for longer (letGo)
		slog.Warn("could not note what the main computer has", "attempt", j.name, "error", err)
	}
	return nil
}

func (h *helper) checked(ctx context.Context, j *job, _ attemptID) (checks.Result, error) {
	result, err := j.place.Checked(ctx)
	if err == nil {
		err = h.sendAll(ctx, j, result.TreeID)
	}
	return result, err
}

// sendAll sends finished work, with what was packed for the customer. That can
// be large, and nothing waits for this part yet but itself.
func (h *helper) sendAll(ctx context.Context, j *job, commit string) error {
	if err := h.send(ctx, j, commit); err != nil {
		return err
	}
	return h.repeat(ctx, func() error { return j.at.files.SendFinished(ctx, h.at(j.name), j.tree()) })
}

func (h *helper) takeUp(ctx context.Context, j *job, in takeUp) (bool, error) {
	same, err := j.place.TakeUp(ctx, in.Last)
	if err == nil && same {
		err = h.sendAll(ctx, j, in.Last.TreeID)
	}
	return same, err
}

func (h *helper) update(ctx context.Context, j *job, in folderAt) (done updated, err error) {
	if in.Assignment.Attempt != j.name || in.Assignment.Project != j.record.Assignment.Project {
		return done, errors.New("this is about another attempt")
	}
	err = h.repeat(ctx, func() error {
		_, err := j.at.files.Fetch(ctx, h.at(j.name), in.Assignment)
		return err
	})
	if err == nil {
		done.Files, done.Conflicts, err = j.place.Update(ctx)
	}
	if err != nil || len(done.Files) == 0 {
		return done, err
	}
	j.mu.Lock()
	j.record.Tree = j.place.Tree()
	r := j.record
	j.mu.Unlock()
	if err = h.save(j.name, r); err == nil {
		done.Commit, err = j.at.git.Commit(ctx, r.Tree, r.Subject)
	}
	if err == nil {
		err = h.send(ctx, j, done.Commit)
	}
	return done, err
}
