package backup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/TKrisee/slop-machine/internal/store"
)

// late is how long the operator isn't bothered while there is no complete backup.
const late = 3 * 24 * time.Hour

// Daily makes a backup every day in the folder that the operator chose, while
// the agents go on working.
type Daily struct {
	from    Source
	install func(ctx context.Context, program string) error // and puts it on the PATH
	save    func(context.Context, store.Backup) (left []string, err error)
	pressed chan struct{}
	stop    atomic.Pointer[context.CancelFunc] // of the one that is being made
}

func NewDaily(from Source, install func(ctx context.Context, program string) error) *Daily {
	d := &Daily{from: from, install: install, pressed: make(chan struct{}, 1)}
	d.save = d.keep
	return d
}

// Now has a backup made at once.
func (d *Daily) Now() {
	select {
	case d.pressed <- struct{}{}:
	default: // one is about to begin
	}
}

// Chosen hears that the folder was chosen: what is being made for the one before
// stops, and the first one is made in the new one.
func (d *Daily) Chosen() {
	if stop := d.stop.Load(); stop != nil {
		(*stop)()
	}
	d.Now()
}

// Run makes the backups until ctx ends. What fails is tried again an hour later.
func (d *Daily) Run(ctx context.Context) {
	// The app may have ended in the middle of one.
	err := d.from.Store.NoteBackup(ctx, func(b *store.Backup) { b.Running = false })
	for next := 5 * time.Minute; ; next = time.Hour { // after a start the agents come first
		if err != nil && ctx.Err() == nil {
			slog.Warn("no backup was made", "error", err)
		}
		pressed := false
		select {
		case <-ctx.Done():
			return
		case <-d.pressed:
			pressed = true
		case <-time.After(next):
		}
		if settings, readErr := d.from.Store.Settings(ctx); readErr != nil {
			err = readErr
		} else if made, _ := time.Parse(time.RFC3339, settings.Backup.Made); settings.Backup.Folder != "" && settings.Role != store.RoleHelper &&
			(pressed || err != nil || made.Local().Format(time.DateOnly) != time.Now().Format(time.DateOnly)) {
			err = d.once(ctx)
		} else {
			err = nil
		}
	}
}

// once makes a backup and notes what came of it.
func (d *Daily) once(ctx context.Context) error {
	run, stop := context.WithCancel(ctx)
	defer stop()
	d.stop.Store(&stop)
	var b store.Backup
	if err := d.from.Store.NoteBackup(ctx, func(now *store.Backup) { now.Running, b = now.Folder != "", *now }); err != nil || b.Folder == "" {
		return err
	}
	began, problem := time.Now().UTC().Format(time.RFC3339), ""
	left, failed := d.save(run, b)
	switch {
	case failed != nil:
		problem = "The last try failed: " + failed.Error()
	case len(left) != 0:
		problem = "The last backup has everything but this: " + strings.Join(left, ", ")
	}
	ours := false
	if err := d.from.Store.NoteBackup(ctx, func(now *store.Backup) {
		now.Running, ours = false, run.Err() == nil && now.Folder == b.Folder
		if !ours { // the folder was chosen again meanwhile
			return
		}
		now.Problem = problem
		if failed == nil {
			now.Made = began
		}
		if problem == "" {
			now.Since = began
		}
	}); err != nil || !ours {
		return err
	}
	since, err := time.Parse(time.RFC3339, b.Since)
	if problem == "" || err != nil || time.Since(since) < late {
		return errors.Join(failed, err)
	}
	_, err = d.from.Store.SendAppMessage(ctx, store.AppMessageInput{
		ChannelID: store.ShopID, ClientID: "backup-late:" + b.Since, Title: "No backup", MentionOperator: true,
		Text: fmt.Sprintf("There has been no complete backup since %s. %s\n\nThe app keeps trying. If the folder is gone, choose another one in **Settings** > **App & storage**.", since.Local().Format("Monday, 2 January"), problem),
	})
	return errors.Join(failed, err)
}

// keep makes a backup with restic, which the app gets when it is first needed.
func (d *Daily) keep(ctx context.Context, b store.Backup) ([]string, error) {
	if err := d.install(ctx, Program); err != nil {
		return nil, fmt.Errorf("the app couldn't get restic, the program that makes the backups: %w", err)
	}
	restic, err := exec.LookPath("restic")
	own := filepath.Join(d.from.Data, "backup")
	if err := errors.Join(err, os.MkdirAll(own, 0o700)); err != nil {
		return nil, err
	}
	k := Keeper{Restic: restic, ID: b.ID, Place: b.Folder, Own: own}
	if b.New {
		if err := k.Begin(ctx); err != nil {
			return nil, err
		}
		if err := d.from.Store.NoteBackup(ctx, func(now *store.Backup) { now.New = now.Folder != b.Folder }); err != nil {
			return nil, err
		}
	}
	return k.Save(ctx, d.from)
}
