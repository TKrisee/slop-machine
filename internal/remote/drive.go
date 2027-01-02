package remote

import (
	"cmp"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/TKrisee/slop-machine/internal/bench"
	"github.com/TKrisee/slop-machine/internal/checkscratch"
	"github.com/TKrisee/slop-machine/internal/platform"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/transfer"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

// A computer that helps can have a drive of the app's own (platform.Drive) for
// the folders of its work. Nothing ever moves there or back: an attempt stays
// where it began, and new ones begin where the drive's notes say. The records
// are always in the app's own folder, so they tell when something is missing.
// Once the drive is to go, work on it that only waits begins again (letGo).

// Drives is what the system does for such a drive (platform.SystemDrives).
type Drives interface {
	Offer(folder string, floorGB *int) (root string, gb int)
	Full(platform.Drive) bool
	Do(step string, d platform.Drive) error
}

// drive is this computer's. Its notes are kept in a file, and the rest is
// guarded by Computers.mu.
type drive struct {
	platform.Drive
	Use      bool `json:"use,omitempty"`
	Declined bool `json:"declined,omitempty"`

	busy    string       // the state while a change is under way
	problem string       // of the last change
	now     *store.Drive // for the pages
	missing bool
}

func (c *Computers) driveFolder() string { return filepath.Join(c.cfg.Data, "drive") }

func (c *Computers) loadDrive() {
	data, err := os.ReadFile(filepath.Join(c.driveFolder(), "drive.json"))
	if err == nil {
		err = json.Unmarshal(data, &c.drive)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) { // what is there can then only be taken away
		slog.Warn("could not read the notes on the drive", "error", err)
	}
	c.drive.Folder = c.driveFolder()
	c.lookAtDrive()
}

// keepDrive saves what change does. Without a drive and an answer nothing stays.
func (c *Computers) keepDrive(change func(*drive)) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	kept, err := c.drive, error(nil)
	if change(&kept); kept.Mark == "" && !kept.Declined && !kept.Made() {
		err = os.RemoveAll(c.driveFolder())
	} else {
		var data []byte
		if data, err = json.Marshal(kept); err == nil {
			err = os.MkdirAll(c.driveFolder(), 0o700)
		}
		if err == nil {
			err = platform.Replace(filepath.Join(c.driveFolder(), "drive.json"), data)
		}
	}
	if err == nil {
		c.drive = kept
	}
	return err
}

// recordsOn names the attempts with their folder on the drive.
func (c *Computers) recordsOn(d platform.Drive) (names []string) {
	jobs := filepath.Join(c.cfg.Data, "helping", "jobs")
	files, _ := os.ReadDir(jobs)
	for _, file := range files {
		var r record
		name := filepath.Join(jobs, file.Name())
		if data, err := os.ReadFile(name); filepath.Ext(name) == ".json" && err == nil && json.Unmarshal(data, &r) == nil && platform.Inside(d.Copies(), r.Tree.Path) {
			names = append(names, name)
		}
	}
	return names
}

// needed reports whether work is on it, or is to begin there.
func (c *Computers) needed(d drive) bool {
	return d.Mark != "" && (d.Use || len(c.recordsOn(d.Drive)) != 0)
}

// lookAtDrive finds out how it stands. Without a drive, or one to offer, there
// is nothing to show.
func (c *Computers) lookAtDrive() {
	c.mu.Lock()
	d, helps := c.drive, c.mine != nil
	c.mu.Unlock()
	now := &store.Drive{Root: d.Root, GB: d.GB, Problem: d.problem}
	needed := c.needed(d)
	missing := needed && !d.There()
	switch {
	case d.busy != "":
		now.State = d.busy
	case missing:
		now.State = store.DriveMissing
	case d.Use:
		now.State = store.DriveOn
	case needed:
		now.State = store.DriveLeaving
	case d.Made():
		now.State = store.DriveUnused
	default:
		now.State = store.DriveOffer
		if d.Declined {
			now.State = store.DriveDeclined
		}
		settings, err := c.store.Settings(c.ctx)
		if c.cfg.Drives != nil && helps && err == nil {
			now.Root, now.GB = c.cfg.Drives.Offer(c.cfg.Data, settings.FreeFloorGB)
		}
		if now.Root == "" {
			now = nil
		}
	}
	c.mu.Lock()
	c.drive.now, c.drive.missing = now, missing
	c.mu.Unlock()
}

// ChangeDrive does what the operator wants: "make" it, "no", bring it "back",
// "undo" it, or go on "without" one that is missing. The system asks them first,
// so this goes on after it returns.
func (c *Computers) ChangeDrive(want string) error {
	c.lookAtDrive()
	c.mu.Lock()
	defer c.mu.Unlock()
	from := map[string][]string{"make": {store.DriveOffer, store.DriveDeclined}, "no": {store.DriveOffer}, "back": {store.DriveMissing}, "without": {store.DriveMissing}, "undo": {store.DriveOn, store.DriveLeaving, store.DriveUnused}}
	if c.drive.now == nil || c.drive.busy != "" || !slices.Contains(from[want], c.drive.now.State) {
		return store.ErrNotNow
	}
	now := *c.drive.now
	c.drive.busy, c.drive.problem = store.DriveAsking, ""
	go func() {
		err := c.changeDrive(want, now)
		c.mu.Lock()
		if c.drive.busy = ""; err != nil {
			slog.Warn("the drive could not be changed", "wanted", want, "error", err)
			c.drive.problem = err.Error()
		}
		c.mu.Unlock()
		c.settleDrive()
	}()
	return nil
}

func (c *Computers) changeDrive(want string, now store.Drive) error {
	d := platform.Drive{Folder: c.driveFolder(), Root: now.Root, GB: now.GB, Mark: rand.Text()}
	do := func(step string) error {
		c.lookAtDrive()
		c.update()
		err := c.cfg.Drives.Do(step, d)
		if err == nil && step != "remove" && !d.There() {
			err = errors.New("the drive doesn't answer")
		}
		return err
	}
	if want == "make" {
		// It is noted first, so what is left when this is cut off can be taken away.
		if err := c.keepDrive(func(kept *drive) { kept.Drive, kept.Declined = d, false }); err != nil {
			return err
		}
		err := do("make")
		return errors.Join(err, c.keepDrive(func(kept *drive) {
			if kept.Use = err == nil; err != nil && !d.Made() {
				kept.Drive = platform.Drive{Folder: d.Folder}
			}
		}))
	}
	if want == "no" {
		return c.keepDrive(func(kept *drive) { kept.Declined = true })
	}
	c.mu.Lock()
	d = c.drive.Drive
	c.mu.Unlock()
	if want == "back" {
		return do("attach")
	}
	if want == "undo" {
		if others := d.Others(); len(others) != 0 {
			return fmt.Errorf("there is something of yours on it, %s. Move that somewhere else first", others[0])
		}
		stays, err := c.stopUsing()
		if now.State == store.DriveLeaving {
			err = cmp.Or(err, stays)
		}
		if err != nil || stays != nil {
			return err // it can go once that is over
		}
	}
	if err := do("remove"); err != nil {
		if errors.Is(err, platform.ErrNotAllowed) && now.State == store.DriveOn {
			err = errors.Join(err, c.keepDrive(func(kept *drive) { kept.Use = true }))
		}
		return err
	}
	var err error
	for _, file := range c.recordsOn(d) { // the main computer has this work begun again
		err = errors.Join(err, os.Remove(file))
	}
	return errors.Join(err, c.keepDrive(func(kept *drive) { kept.Drive, kept.Use, kept.Declined = platform.Drive{Folder: d.Folder}, false, true }))
}

// stopUsing has new work begin in the app's own folder, lets go of what can go,
// and returns why some stays on the drive.
func (c *Computers) stopUsing() (stays, err error) {
	_, h := c.ends()
	if h != nil {
		h.making.Lock() // so nobody is just setting up a folder there, or takes one up again
		defer h.making.Unlock()
	}
	var now drive
	if err = c.keepDrive(func(kept *drive) { kept.Use = false; now = *kept }); err != nil {
		return nil, err
	}
	for _, file := range c.recordsOn(now.Drive) {
		attempt, why := strings.TrimSuffix(filepath.Base(file), ".json"), errors.New("a task has its folder there")
		if h != nil {
			why = h.letGo(attempt)
		}
		if why != nil {
			slog.Info("a task keeps its folder on the drive", "attempt", attempt, "reason", why)
			stays = cmp.Or(stays, why)
		}
	}
	return stays, nil
}

// settled is how long the main computer calls nothing for work that only waits.
// Work that begins has shorter breaks between its calls.
var settled = 10 * time.Second

// letGo removes an attempt that only waits. The main computer has its commits,
// finds the folder gone when it is to go on, and begins it again from them. What
// Git doesn't keep is made again then, such as files packed for the customer, so
// its check has to pass again too. The caller holds making.
func (h *helper) letGo(attempt string) error {
	waits := func(end bool) bool {
		h.mu.Lock()
		defer h.mu.Unlock()
		j := h.open[attempt]
		if j == nil {
			return true
		}
		j.mu.Lock()
		defer j.mu.Unlock()
		if j.working+len(j.sessions) != 0 || time.Since(j.quiet) < settled {
			return false
		}
		if end {
			j.stop() // no call begins from now on
		}
		return true
	}
	atWork := errors.New("an agent is still at work there")
	if !waits(false) {
		return atWork
	}
	r, err := h.recordOf(attempt)
	if errors.Is(err, bench.ErrGone) {
		return nil // it was over just now
	}
	at, away := h.home(r.Tree)
	if err = cmp.Or(err, away); err != nil {
		return err
	}
	err = at.bench.Resume(h.c.ctx, r.Tree) // what a check that was cut short changed isn't the work
	if err == nil {
		var commit string
		if commit, err = at.git.Commit(h.c.ctx, r.Tree, r.Subject); err == nil && commit != r.Sent { // a turn was cut off
			err = errors.New("the main computer doesn't have all of a task's work yet")
		}
	} else if errors.Is(err, bench.ErrGone) {
		err = at.away() // else only the rest of its folder is left to remove
	}
	if err == nil && !waits(true) {
		err = atWork
	}
	if err == nil {
		err = h.remove(h.c.ctx, attempt)
	}
	return err
}

// tellOfDrive is for a computer that belonged to this one before. Where one is
// added, the operator sees the offer. It is said once, ever.
func (c *Computers) tellOfDrive(id, name string) {
	_, err := c.store.SendAppMessage(c.ctx, store.AppMessageInput{ChannelID: store.ShopID, ClientID: "drive:" + id, MentionOperator: true,
		Title: "Less writing to the SSD of " + name,
		Text:  name + " can write far less to its SSD. The agents’ copies of your projects then go on a drive of their own, where they share much of what is the same. To set it up, open Slop Machine on " + name + ". Its page says what changes, and has the button."})
	if err != nil {
		slog.Warn("could not tell of the drive", "error", err)
	}
}

// settleDrive has the helper go by how the drive is now. While it is missing,
// the main computer counts this one as away.
func (c *Computers) settleDrive() {
	c.lookAtDrive()
	defer c.update()
	if !c.changing.TryLock() {
		return // the next look does it
	}
	defer c.changing.Unlock()
	_, h := c.ends()
	if h == nil || c.mine == nil || c.ctx.Err() != nil {
		return
	}
	c.mu.Lock()
	missing := c.drive.missing
	c.mu.Unlock()
	if h.out == missing {
		if err := h.furnish(); err != nil {
			slog.Warn("could not use the drive", "error", err)
		}
		return
	}
	h.close()
	if err := c.connect(c.ctx, *c.mine); err != nil {
		slog.Error("could not connect with the main computer again", "error", err)
	}
}

// home is where attempts have their folders.
type home struct {
	on    *platform.Drive // nil for the app's own folder
	files transfer.Client
	git   *workspace.Manager
	bench *bench.Local
}

// away is what the main computer hears while the drive of a home is missing.
// Then nothing about the work itself went wrong, and its folder isn't gone.
func (at *home) away() error {
	if at != nil && (at.on == nil || at.on.There()) {
		return nil
	}
	return fmt.Errorf("the drive with this folder is missing: %w", bench.ErrAway)
}

func (h *helper) newHome(root string, on *platform.Drive) (*home, error) {
	git, err := workspace.New(filepath.Join(root, "worktrees"))
	if err != nil {
		return nil, err
	}
	git.Dropped = h.c.cfg.Bench.Workspaces.Dropped
	cfg := *h.c.cfg.Bench
	cfg.Workspaces, cfg.Helps, cfg.KeepWarm, cfg.Before = git, true, true, h.agree
	return &home{on: on, files: transfer.Client{Root: filepath.Join(root, "projects"+workspace.Unindexed), Workspaces: git}, git: git, bench: bench.New(&cfg)}, nil
}

func (h *helper) notes() drive {
	h.c.mu.Lock()
	defer h.c.mu.Unlock()
	return h.c.drive
}

// furnish gives the helper its home on the drive while something is there, or
// is to begin there.
func (h *helper) furnish() (err error) {
	h.furnishing.Lock()
	defer h.furnishing.Unlock()
	d, there := h.notes(), h.drive.Load()
	switch needed := !h.out && h.c.needed(d); {
	case needed && there == nil && d.There():
		if there, err = h.newHome(d.Copies(), &d.Drive); err == nil {
			err = checkscratch.Beside(h.c.cfg.Data, d.Copies())
		}
		if err == nil {
			h.drive.Store(there)
		}
	case !needed && there != nil:
		h.drive.Store(nil)
	}
	return err
}

// lost is away for an answer to the main computer, which hears of it first. It
// would otherwise try again at once, and after a few times give up on this one.
func (h *helper) lost(at *home) error {
	err := at.away()
	if peer := h.client.Peer(); err != nil && peer != nil {
		h.c.lookAtDrive()
		_, _ = ask[none](h.c.ctx, peer, "about", h.about(), nil)
	}
	return err
}

// home finds the one of a folder.
func (h *helper) home(tree workspace.Worktree) (at *home, err error) {
	if d := h.notes(); d.Mark == "" || !platform.Inside(d.Copies(), tree.Path) {
		return h.own, nil
	}
	at = h.drive.Load()
	return at, h.lost(at)
}

// next is where new work begins. The caller holds making.
func (h *helper) next() (at *home, err error) {
	if !h.notes().Use {
		return h.own, nil
	}
	if err := h.furnish(); err != nil { // the operator may have said yes a moment ago
		return nil, err
	}
	at = h.drive.Load()
	return at, h.lost(at)
}
