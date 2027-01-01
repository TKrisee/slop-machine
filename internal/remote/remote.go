// Package remote has several computers share the work. The main one keeps the
// chat, the plan and the projects. For each of the others it has a bench
// (package bench), whose folders and agents are over there: main.go has the
// bench's end on the main computer, helper.go the one on the other, and
// messages.go what they can say to each other.
//
// An attempt is one part's folder on another computer. Its name is all that is
// needed to find it again after either app was started anew: the main computer
// has it in the part's workspace.Worktree, and the other one keeps a record
// beside the folder.
package remote

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/shirou/gopsutil/v4/cpu"
	"github.com/shirou/gopsutil/v4/mem"

	"github.com/TKrisee/slop-machine/internal/bench"
	"github.com/TKrisee/slop-machine/internal/credential"
	"github.com/TKrisee/slop-machine/internal/debug"
	"github.com/TKrisee/slop-machine/internal/link"
	"github.com/TKrisee/slop-machine/internal/platform"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/transfer"
)

type Config struct {
	Vault   *credential.Vault // has this computer's key, once it needs one
	Version string            // of the app: only computers with the same one work together
	Problem func() string     // why this computer couldn't get its main one's version, or ""
	Data    string            // the app's folder
	// Listen is where a main computer waits for the others: link.DefaultPort in
	// the whole local network, unless it is a host and a port. With 127.0.0.1
	// only copies of the app on this computer can join.
	Listen string
	Bench  *bench.Config // for the agents here, also when they work for another computer
	// Accounts are those of the providers that are signed in here. Only
	// computers with the same ones work together. now has it ask the CLIs first.
	Accounts func(now bool) map[string]link.Account
	Disk     func(string) error // refuses new work when the disk of a folder is too full
	Drives   Drives             // nil where the app has none of its own
	Grace    time.Duration      // link.Config's, for tests
}

// Computers is this computer's connection to the others, as their main one or
// as one that helps.
type Computers struct {
	cfg   Config
	store *store.Store
	ctx   context.Context
	stop  context.CancelFunc
	files transfer.Main
	// The computers that belonged to this one when the app started.
	paired []link.Paired

	changing sync.Mutex // the connection, one change at a time
	opening  sync.Mutex // an attempt from before a restart, or ending one

	mu       sync.Mutex
	mine     *store.Computer // the one this belongs to, if any
	main     *link.Main      // this computer's end while it is the main one, once it has or had others
	helper   *helper         // its end while it belongs to another
	others   map[string]*other
	attempts map[string]*attempt
	adding   *store.Invitation
	busy     store.Busy
	speed    float64 // of one core, the best that was measured
	room     float64
	share    float64       // of the processor that agents may use
	used     time.Duration // of it by the agents, until usedAt
	usedAt   time.Time
	disk     bool                             // there is enough space here
	drive    drive                            // for the copies, while this one helps
	work     map[string][]store.Work          // by computer
	trying   map[string]map[string]store.Work // that agents find out about, by computer and project
	broken   map[string]map[string]noServer   // by computer and revision
	current  []string                         // the revisions of the MCP servers as they are set up now
	unmade   map[string]map[string]time.Time  // programs that couldn't be installed, by computer and name
	view     store.ComputersView              // as the pages have it
	list     []bench.Computer                 // as the engine has it
	viewed   chan struct{}
	listed   chan struct{}
}

// other is a computer that helps this one.
type other struct {
	peer  *link.Peer // the conversation with it, nil while it can't take work
	about            // what it said last
	heard bool       // since this app runs
	told  doing      // what its own pages show
}

// here reports whether it can take work: from the moment a call is lost it
// can't.
func (o *other) here() bool { return goesOn(o.peer) }

// out reports whether it has no work to go on with until its drive is back.
func (o *other) out() bool { return o.Drive != nil && o.Drive.State == store.DriveMissing }

// goesOn reports whether a conversation, if any, isn't over.
func goesOn(peer *link.Peer) bool {
	if peer == nil {
		return false
	}
	select {
	case <-peer.Done():
		return false
	default:
		return true
	}
}

// New connects this computer as it was when the app ran last.
func New(ctx context.Context, cfg Config) (*Computers, error) {
	c := &Computers{cfg: cfg, store: cfg.Bench.Store, room: 1, share: 1, others: map[string]*other{}, attempts: map[string]*attempt{},
		work: map[string][]store.Work{}, trying: map[string]map[string]store.Work{}, broken: map[string]map[string]noServer{}, unmade: map[string]map[string]time.Time{}, viewed: make(chan struct{}), listed: make(chan struct{}),
		// 20 GB is more than a part should ever make, and less than would fill a disk.
		files: transfer.Main{Root: filepath.Join(cfg.Data, "away"), Workspaces: cfg.Bench.Workspaces, Limit: 20 << 30}}
	c.ctx, c.stop = context.WithCancel(ctx)
	// When the app ends, the engine closes its sessions before it has this
	// closed. Those on a computer that has just gone away end there by themselves.
	context.AfterFunc(c.ctx, func() { time.AfterFunc(5*time.Second, c.Close) })
	settings, err := c.store.Settings(ctx)
	if err != nil {
		return nil, err
	}
	c.mine = settings.MainComputer
	c.loadDrive()
	for _, computer := range settings.Computers {
		c.paired = append(c.paired, link.Paired{Fingerprint: computer.ID, Name: computer.Name})
		c.others[computer.ID] = &other{about: about{System: computer.System}}
	}
	// The app doesn't wait for this: after an update a Mac may ask the operator
	// first whether it can still read its key.
	c.changing.Lock()
	go func() {
		defer c.changing.Unlock()
		var err error
		switch {
		case c.mine != nil:
			err = c.connect(c.ctx, *c.mine)
		case len(c.paired) != 0:
			_, err = c.listening(c.ctx)
		}
		if err != nil { // work goes on here
			slog.Error("could not connect this computer with the others", "error", err)
		}
	}()
	c.measure()
	c.update()
	go c.watch()
	return c, nil
}

// Close ends the connection. Agents that work here for another computer stop.
func (c *Computers) Close() {
	c.stop()
	c.changing.Lock()
	defer c.changing.Unlock()
	main, helper := c.ends()
	if main != nil {
		_ = main.Close()
	}
	if helper != nil {
		helper.close()
	}
}

func (c *Computers) ends() (*link.Main, *helper) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.main, c.helper
}

func (c *Computers) link(ctx context.Context, methods map[string]link.Handler, began func(*link.Peer)) (link.Config, error) {
	identity, err := link.LoadIdentity(ctx, c.cfg.Vault)
	return link.Config{Identity: identity, Name: hostName(), Version: c.cfg.Version, Problem: c.cfg.Problem, Methods: methods, Began: began, Changed: c.update, Grace: c.cfg.Grace,
		Accounts: func() map[string]link.Account { return c.cfg.Accounts(false) }}, err
}

// hostName is what this computer is called while the app runs.
var hostName = sync.OnceValue(func() string {
	var given []byte
	if runtime.GOOS == "darwin" {
		given, _ = exec.Command("/usr/sbin/scutil", "--get", "ComputerName").Output()
	}
	host, _ := os.Hostname()
	return ownName(string(given), host)
})

// ownName prefers the name that the owner gave the computer in the system's
// settings. The host's can come from the network, which also adds such as
// .local or .lan.
func ownName(given, host string) string {
	host, _, _ = strings.Cut(host, ".")
	return cmp.Or(strings.TrimSpace(given), host, "This computer")
}

// listening is this one's end as a main computer, which begins here if it is
// none yet. The caller holds changing.
func (c *Computers) listening(ctx context.Context) (*link.Main, error) {
	if main, _ := c.ends(); main != nil {
		return main, nil
	}
	own, err := c.link(ctx, map[string]link.Handler{"about": handler(c.hear), "work": handler(c.arrived), "tool": handler(c.tool), "offers": onDesk(c, c.offers), "rules": onDesk(c, c.rules), "maycall": onDesk(c, c.mayCall), "server": onDesk(c, c.start), "program": onDesk(c, c.program), "release": onDesk(c, c.release), "nostart": onDesk(c, c.broke), "left": handler(c.left), "log": handler(c.collect)}, c.begin)
	if err != nil {
		return nil, err
	}
	cfg := link.MainConfig{Config: own, Port: link.DefaultPort, Clients: c.paired, Save: c.save, Handler: http.HandlerFunc(c.serve)}
	if c.cfg.Listen != "" {
		host, port, err := net.SplitHostPort(c.cfg.Listen)
		if err != nil {
			return nil, err
		}
		cfg.Host = host
		if cfg.Port, err = net.LookupPort("tcp", port); err != nil {
			return nil, err
		}
	}
	main, err := link.NewMain(cfg)
	c.mu.Lock()
	c.main = main // also when it can't listen now: it tries that again
	c.mu.Unlock()
	return main, err
}

// save keeps the list of the other computers.
func (c *Computers) save(paired []link.Paired) error {
	settings, err := c.store.Settings(c.ctx)
	if err != nil {
		return err
	}
	for _, now := range paired {
		computer := store.Computer{ID: now.Fingerprint}
		if i := slices.IndexFunc(settings.Computers, func(c store.Computer) bool { return c.ID == now.Fingerprint }); i >= 0 {
			computer = settings.Computers[i]
		}
		if name := plain(now.Name, 80); name != "" && name != computer.Name {
			computer.Name = name
			if err := c.store.SaveComputer(c.ctx, computer); err != nil {
				return err
			}
		}
	}
	for _, computer := range settings.Computers {
		if !slices.ContainsFunc(paired, func(now link.Paired) bool { return now.Fingerprint == computer.ID }) {
			if err := c.store.RemoveComputer(c.ctx, computer.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

func (c *Computers) Add(ctx context.Context) error {
	c.changing.Lock()
	defer c.changing.Unlock()
	settings, err := c.store.Settings(ctx)
	switch {
	case err != nil:
		return err
	case settings.MainComputer != nil:
		return store.ErrBelongs
	case settings.Role == store.RoleHelper:
		return store.ErrInvalid
	}
	main, err := c.listening(ctx)
	if main == nil {
		return err
	}
	shown, err := main.Pair()
	if err != nil {
		return err
	}
	c.mu.Lock()
	c.adding = &store.Invitation{Addresses: shown.Addresses, Code: shown.Code, Until: shown.Until}
	c.mu.Unlock()
	c.update()
	return nil
}

func (c *Computers) StopAdding() {
	c.mu.Lock()
	main, was := c.main, c.adding
	c.adding = nil
	c.mu.Unlock()
	if main != nil && was != nil {
		go main.StopPairing() // which may have to stop listening first
		c.update()
	}
}

// Remove stops serving the computer before anything of its attempts goes.
func (c *Computers) Remove(ctx context.Context, id string) error {
	c.changing.Lock()
	defer c.changing.Unlock()
	if main, _ := c.ends(); main == nil && len(c.paired) == 0 {
		return store.ErrNotFound
	}
	main, err := c.listening(ctx)
	if main == nil {
		return err
	}
	if !slices.ContainsFunc(main.Clients(), func(client link.ClientState) bool { return client.Fingerprint == id }) {
		return store.ErrNotFound
	}
	// Once the last one is removed nobody listens here any more, so it is told.
	if peer := main.Peer(id); peer != nil {
		telling, cancel := context.WithTimeout(ctx, 3*time.Second)
		_, _ = ask[none](telling, peer, "removed", none{}, nil)
		cancel()
	}
	c.opening.Lock()
	defer c.opening.Unlock()
	return c.forget(main, id)
}

// forget removes a computer here only. The caller holds changing and opening.
func (c *Computers) forget(main *link.Main, id string) error {
	c.mu.Lock()
	delete(c.others, id)
	delete(c.work, id)
	delete(c.trying, id)
	var gone []*attempt
	maps.DeleteFunc(c.attempts, func(_ string, a *attempt) bool {
		if a.on == id {
			gone = append(gone, a)
		}
		return a.on == id
	})
	c.mu.Unlock()
	err := main.Remove(id)
	for _, a := range gone {
		err = errors.Join(err, a.close(context.WithoutCancel(c.ctx), false))
	}
	c.update()
	return err
}

// Limit says how much of a computer agents may use. That computer saves it.
func (c *Computers) Limit(ctx context.Context, id string, limits store.Limits) error {
	if id != store.MainComputer {
		main, _ := c.ends()
		if main == nil || main.Peer(id) == nil {
			return store.ErrNotThere
		}
		telling, cancel := context.WithTimeout(ctx, 10*time.Second)
		defer cancel()
		_, err := ask[none](telling, main.Peer(id), "limit", limits, nil)
		if errors.Is(err, bench.ErrAway) || telling.Err() != nil {
			return store.ErrNotThere
		}
		return err
	}
	_, err := c.store.UpdateSettingsWithCatalog(ctx, store.SettingsPatch{Limits: &limits}, nil)
	if err == nil {
		c.look()
	}
	return err
}

func (c *Computers) Join(ctx context.Context, address, code string) error {
	c.changing.Lock()
	defer c.changing.Unlock()
	settings, err := c.store.Settings(ctx)
	if err != nil {
		return err
	}
	if settings.MainComputer != nil {
		return store.ErrBelongs
	}
	if settings.Role != store.RoleHelper {
		return store.ErrInvalid
	}
	own, err := c.link(ctx, nil, nil)
	if err != nil {
		return err
	}
	paired, err := link.Join(ctx, own, address, code)
	switch {
	case errors.Is(err, link.ErrCode):
		return store.ErrWrongCode
	case errors.Is(err, link.ErrPublic):
		return store.ErrOtherNetwork
	case errors.As(err, new(*link.VersionError)):
		return store.ErrOtherVersion
	case err != nil:
		slog.Info("could not join the main computer", "error", err)
		return store.ErrNobodyThere
	}
	main := store.Computer{ID: paired.Fingerprint, Name: plain(paired.Name, 80), Address: paired.Address}
	if err := c.store.SetMainComputer(ctx, &main); err != nil {
		return err
	}
	c.mu.Lock()
	c.mine = &main
	c.mu.Unlock()
	defer c.update()
	return c.connect(ctx, main)
}

func (c *Computers) Leave(ctx context.Context) error {
	c.changing.Lock()
	defer c.changing.Unlock()
	if err := c.store.SetMainComputer(ctx, nil); err != nil {
		return err
	}
	c.mu.Lock()
	helper := c.helper
	c.helper, c.mine = nil, nil
	c.mu.Unlock()
	if helper != nil {
		// When it can't be told, this one only counts as away there.
		telling, cancel := context.WithTimeout(ctx, 3*time.Second)
		_, _ = ask[none](telling, helper.client.Peer(), "left", none{}, nil)
		cancel()
		helper.close()
		helper.clean(context.WithoutCancel(ctx), begin{})
	}
	c.update()
	return nil
}

// removed ends what a helper does and has here, as the main computer has
// removed it. Its pages still say so, until the operator there has it leave.
func (c *Computers) removed(h *helper) {
	c.changing.Lock()
	defer c.changing.Unlock()
	if _, now := c.ends(); now != h || c.ctx.Err() != nil {
		return // it has left, or the app ends
	}
	// The main computer cuts it off once it has the answer. Its agents end after
	// that, so that nothing there takes them for having failed.
	for end := time.Now().Add(3 * time.Second); h.client.State().Connected && time.Now().Before(end); {
		time.Sleep(10 * time.Millisecond)
	}
	h.close()
	h.clean(c.ctx, begin{})
}

// Trying shows that an agent finds out whether a computer can work on a
// project, until done is called.
func (c *Computers) Trying(project, computer string) (done func()) {
	names, err := c.store.ProjectNames(c.ctx)
	if err != nil {
		slog.Warn("could not read the projects' names", "error", err)
	}
	c.mu.Lock()
	if c.trying[computer] == nil {
		c.trying[computer] = map[string]store.Work{}
	}
	c.trying[computer][project] = store.Work{Project: names[project], Who: "Scout", Doing: "finding out if this project can be worked on here", Since: time.Now()}
	c.mu.Unlock()
	c.update()
	return func() {
		c.mu.Lock()
		delete(c.trying[computer], project)
		c.mu.Unlock()
		c.update()
	}
}

// workOn is all that agents do on a computer now. The caller holds mu.
func (c *Computers) workOn(id string) []store.Work {
	trying := slices.SortedFunc(maps.Values(c.trying[id]), func(a, b store.Work) int { return a.Since.Compare(b.Since) })
	return slices.Concat(c.work[id], trying)
}

func (c *Computers) View() store.ComputersView {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.view
}

func (c *Computers) List() []bench.Computer {
	c.mu.Lock()
	defer c.mu.Unlock()
	_, list := c.now() // as Room and Seen are new without a change
	return list
}

func (c *Computers) Listed() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.listed
}

func (c *Computers) Changed() <-chan struct{} {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.viewed
}

// update tells whoever waits when something is different.
func (c *Computers) update() {
	current, err := c.store.MCPRevisions(c.ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	if err == nil {
		c.current = current
	}
	view, list := c.now()
	same := slices.Clone(list)
	for i := range same {
		same[i].Room, same[i].Seen, same[i].Bench = 0, time.Time{}, nil
	}
	if !reflect.DeepEqual(view, c.view) {
		c.view = view
		close(c.viewed)
		c.viewed = make(chan struct{})
	}
	if !reflect.DeepEqual(same, c.list) {
		c.list = same
		close(c.listed)
		c.listed = make(chan struct{})
	}
	for id, there := range c.others {
		told := there.told
		told.Work, told.Logs = c.workOn(id), debug.On()
		if there.peer != nil && (told.Number == 0 || !reflect.DeepEqual(there.told, told)) {
			told.Number++
			there.told = told
			go func(peer *link.Peer, told doing) { _, _ = ask[none](c.ctx, peer, "doing", told, nil) }(there.peer, there.told)
		}
	}
}

// now is what is known of the computers. The caller holds mu.
func (c *Computers) now() (store.ComputersView, []bench.Computer) {
	busy, accounts := c.busy, c.cfg.Accounts(false)
	here := store.ComputerNow{Computer: store.Computer{ID: store.MainComputer, Name: hostName(), System: runtime.GOOS},
		State: store.ComputerConnected, Version: c.cfg.Version, Accounts: shown(accounts), Busy: &busy, Work: c.workOn(store.MainComputer)}
	if c.main == nil || !c.main.Pairing() {
		c.adding = nil // its code is used or too old
	}
	view := store.ComputersView{Adding: c.adding}
	here.Drive = c.drive.now
	if c.helper != nil {
		if goesOn(c.helper.by) { // after that its agents have stopped
			here.Work = c.helper.shown.Work
		}
		view.Main = c.helper.main()
	} else if c.mine != nil {
		view.Main = &store.ComputerNow{Computer: *c.mine, State: store.ComputerConnecting, Version: c.cfg.Version}
	}
	view.Computers = append(view.Computers, here)
	list := []bench.Computer{{ID: here.ID, Name: here.Name, System: here.System, Reachable: true, Seen: time.Now(), Providers: slices.Sorted(maps.Keys(accounts)), Room: c.room, Small: c.busy.Small, Disk: c.disk}}
	var clients []link.ClientState
	if c.main != nil {
		clients = c.main.Clients()
	} else {
		for _, paired := range c.paired {
			clients = append(clients, link.ClientState{Paired: paired})
		}
	}
	for _, client := range clients {
		id, there := client.Fingerprint, c.others[client.Fingerprint]
		if there == nil {
			there = &other{}
		}
		differ := link.Differ(accounts, client.Accounts)
		broken, names := c.lacks(id)
		computer := store.ComputerNow{Computer: store.Computer{ID: id, Name: plain(client.Name, 80), System: there.System},
			State: store.ComputerAway, Since: client.Seen, Version: c.cfg.Version, Accounts: shown(client.Accounts), Work: c.workOn(id), Trying: slices.Sorted(maps.Keys(c.trying[id])), NoServers: names, Drive: there.Drive}
		switch {
		case client.Version != "":
			computer.State, computer.Version, computer.Problem = store.ComputerOutdated, plain(client.Version, 40), plain(client.Problem, 300)
		case len(differ) != 0:
			computer.State, computer.Differ = store.ComputerOtherAccount, differ
		case client.Connected && there.here():
			busy := there.Busy
			client.Seen = time.Now()
			computer.State, computer.Since, computer.Busy = store.ComputerConnected, time.Time{}, &busy
		case client.Connected && there.out():
			computer.State = store.ComputerNoDrive
		case client.Connected:
			computer.State, computer.Since = store.ComputerConnecting, time.Time{}
		}
		view.Computers = append(view.Computers, computer)
		if !there.heard { // connected isn't enough to know what it can do
			client.Seen = time.Time{}
		}
		list = append(list, bench.Computer{ID: id, Name: computer.Name, System: there.System, Bench: &away{c, id},
			Reachable: computer.State == store.ComputerConnected, Seen: client.Seen,
			Access: there.Access, Servers: there.Servers, Broken: broken, NoPrograms: c.noPrograms(id), Room: there.Room, Small: there.Busy.Small, Disk: there.Disk,
			// Nobody works with an account that may turn out to be another one.
			Providers: slices.DeleteFunc(slices.Sorted(maps.Keys(computer.Accounts)), func(name string) bool {
				mine, both := accounts[name]
				return both && mine.ID == ""
			})})
	}
	return view, list
}

// shown is a computer's accounts as people know them, by provider.
func shown(accounts map[string]link.Account) map[string]string {
	names := map[string]string{}
	for _, provider := range []string{"codex", "claude"} {
		if name := plain(accounts[provider].ID, 200); name != "" {
			names[provider] = name
		}
	}
	return names
}

// measureEvery is how often a computer looks how much of it is free.
const measureEvery = 5 * time.Second

func (c *Computers) watch() {
	ticker := time.NewTicker(measureEvery)
	defer ticker.Stop()
	for {
		select {
		case <-c.ctx.Done():
			return
		case <-ticker.C:
			c.look()
		}
	}
}

// look is what the app does for its computers every few seconds, also when this
// is the only one: the page shows how busy it is.
func (c *Computers) look() {
	main, helper := c.ends()
	if main != nil {
		main.Renew()
	}
	c.measure()
	c.update()
	if helper != nil {
		helper.client.Renew()
		helper.tellAbout()
		go c.settleDrive()
	}
}

// measure looks how much this computer has to do, and who works on what. How
// fast it is takes a while to find out, and without others once is enough.
func (c *Computers) measure() {
	used, err := cpu.Percent(0, false) // since the last time
	byAgents, now := platform.AgentsUsed(), time.Now()
	memory, memoryErr := mem.VirtualMemory()
	work, workErr := c.store.AtWork(c.ctx)
	main, helper := c.ends()
	c.mu.Lock()
	speed := c.speed
	c.mu.Unlock()
	if speed == 0 || helper != nil || main != nil && len(main.Clients()) != 0 {
		speed = max(speed, bench.CoreSpeed())
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if workErr == nil {
		c.work = work
	}
	c.disk = c.cfg.Disk(c.cfg.Data) == nil && (!c.drive.Use || !c.cfg.Drives.Full(c.drive.Drive))
	settings, settingsErr := c.store.Settings(c.ctx) // under mu, so that a limit saved meanwhile isn't undone
	if err != nil || memoryErr != nil || settingsErr != nil || len(used) == 0 || memory.Total == 0 {
		return
	}
	free := float64(memory.Available) / float64(memory.Total)
	c.busy = store.Busy{Processor: int(used[0] + 0.5), Memory: int(100*(1-free) + 0.5), Small: bench.Small(memory.Total),
		Cores: runtime.NumCPU(), MemoryGB: int((memory.Total + 1<<29) >> 30), Limits: settings.Limits}
	if !c.usedAt.IsZero() {
		part := (byAgents - c.used).Seconds() / now.Sub(c.usedAt).Seconds() / float64(c.busy.Cores)
		c.busy.Agents = min(max(int(100*part+0.5), 0), c.busy.Processor) // the two aren't measured at quite the same moment
	}
	c.used, c.usedAt = byAgents, now
	c.speed = speed
	cores, _ := settings.Limits.Of(c.busy.Cores, memory.Total)
	if share := float64(cores) / float64(c.busy.Cores); share != c.share {
		c.share = share
		if err := platform.CapProcessor(share); err != nil {
			slog.Warn("the limit for the processor doesn't count for what runs", "error", err)
		}
	}
	c.room = bench.Room((1-used[0]/100)*float64(c.busy.Cores), c.speed, float64(memory.Available))
	if places := c.cfg.Bench.Places; places != nil {
		places.Set(settings.Limits, c.busy.Cores, memory.Total)
		c.room = max(0, min(c.room, places.Room()))
	}
}
