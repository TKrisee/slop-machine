package backup

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"time"
)

// Beginning lets a new installation begin from a backup. It works in the
// background, and the page asks how far it is.
type Beginning struct {
	App     App
	Context context.Context
	// Restart starts the app again, which then has what the backup had.
	Restart func()

	work sync.WaitGroup
	mu   sync.Mutex
	now  Begun
	from Keeper
	kept []Kept
}

// Begun is how far the app is.
type Begun struct {
	Folder  string  `json:"folder"`
	Doing   string  `json:"doing"`   // looking for backups, bringing one, starting again, or nothing
	Found   []Found `json:"found"`   // the latest first
	Problem string  `json:"problem"` // why the last thing failed
}

// The things that Begun.Doing can say.
const (
	looking  = "looking"
	bringing = "bringing"
	starting = "starting"
)

// Found is a backup in the folder.
type Found struct {
	ID       string    `json:"id"`
	Made     time.Time `json:"made"`
	Projects []string  `json:"projects"`
	Left     []string  `json:"left"`    // which folders aren't in it, and why
	Problem  string    `json:"problem"` // why the app can't begin from it here
}

// Now says how far the app is.
func (b *Beginning) Now() Begun {
	b.mu.Lock()
	defer b.mu.Unlock()
	now := b.now
	now.Found = append([]Found{}, now.Found...) // none is a list too
	return now
}

// do does one thing at a time in the background.
func (b *Beginning) do(what string, work func() error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.now.Doing != "" {
		return
	}
	b.now.Doing, b.now.Problem = what, ""
	b.work.Go(func() {
		err := work()
		b.mu.Lock()
		defer b.mu.Unlock()
		if err != nil {
			slog.Warn("beginning from a backup", "error", err)
			b.now.Doing, b.now.Problem = "", err.Error()
		} else if what == looking {
			b.now.Doing = ""
		} else {
			b.now.Doing = starting
			b.Restart()
		}
	})
}

// Wait returns once nothing is done in the background any more, after the
// context has ended.
func (b *Beginning) Wait() { b.work.Wait() }

// Look finds the backups in the folder that the operator chose.
func (b *Beginning) Look(folder string) {
	b.do(looking, func() error {
		from, kept, found, err := b.look(folder)
		b.mu.Lock()
		defer b.mu.Unlock()
		b.from, b.kept, b.now.Folder, b.now.Found = from, kept, folder, found
		return err
	})
}

func (b *Beginning) look(folder string) (k Keeper, kept []Kept, found []Found, err error) {
	none := fmt.Errorf("there are no backups in %s. Choose the folder with “%s” in it", folder, FolderName)
	if _, err := os.Stat(filepath.Join(Keeper{Place: folder}.folder(), "config")); err != nil {
		return k, nil, nil, none
	}
	if k, err = b.App.keeper(b.Context, "", folder); err == nil {
		kept, err = k.List(b.Context)
	}
	if err == nil && len(kept) == 0 {
		err = none
	}
	if err != nil {
		return k, nil, nil, err
	}
	found = make([]Found, len(kept))
	var reading sync.WaitGroup
	atOnce := make(chan struct{}, 4)
	for i, one := range kept {
		reading.Go(func() {
			atOnce <- struct{}{}
			defer func() { <-atOnce }()
			c, err := k.contents(b.Context, one)
			if err == nil {
				err = c.fits()
			}
			found[i] = Found{ID: one.ID, Made: one.Time, Projects: []string{}, Left: append([]string{}, c.left()...)}
			for _, project := range c.Projects {
				found[i].Projects = append(found[i].Projects, project.Name)
			}
			if err != nil {
				found[i].Problem = err.Error()
			}
		})
	}
	reading.Wait()
	return k, kept, found, nil
}

// Begin brings the backup with this ID, and starts the app again on it.
func (b *Beginning) Begin(id string) {
	b.do(bringing, func() error {
		b.mu.Lock()
		from, kept := b.from, b.kept
		b.mu.Unlock()
		i := slices.IndexFunc(kept, func(one Kept) bool { return one.ID == id })
		if i < 0 {
			return errors.New("this backup isn't there any more. Look for the backups again")
		}
		return b.App.Restore(b.Context, kept[i].Dir(), from.Get(kept[i]))
	})
}
