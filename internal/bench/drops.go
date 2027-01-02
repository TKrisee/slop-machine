package bench

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/TKrisee/slop-machine/internal/workspace"
)

// Drops are the projects' copies that are being removed. That can take long, so
// the work goes on meanwhile.
type Drops struct {
	mu    sync.Mutex
	going []*dropping
}

type dropping struct {
	project, part string // whole IDs
	tree          workspace.Worktree
	over          chan struct{}      // closes when it has ended
	leave         context.CancelFunc // nobody goes on with its work any more
}

// Drop removes a copy in the background. part is the one whose work in it isn't
// combined, if any: a later plan may list that again and have it go on. So
// another computer first sends what hasn't come yet, such as what was done in a
// turn that was stopped, once it can be reached (Of, Leave).
func (d *Drops) Drop(ctx context.Context, among Computers, at Bench, projectID, part string, tree workspace.Worktree) {
	ctx = context.WithoutCancel(ctx)
	saving, leave := context.WithCancel(ctx)
	one := &dropping{projectID, part, tree, make(chan struct{}), leave}
	d.mu.Lock()
	defer d.mu.Unlock()
	if slices.ContainsFunc(d.going, func(other *dropping) bool { return other.tree.On == tree.On && other.tree.Path == tree.Path }) {
		return
	}
	d.going = append(d.going, one)
	go func() {
		if part != "" && tree.On != "" {
			save(saving, among, at, tree)
		}
		if err := at.Drop(ctx, projectID, tree); err != nil && !errors.Is(err, ErrAway) { // a computer that is away removes it by itself
			slog.Warn("Slop Machine kept a copy it doesn't need for now", "folder", tree.Path, "error", err)
		}
		leave()
		d.mu.Lock()
		defer d.mu.Unlock()
		d.going = slices.DeleteFunc(d.going, func(other *dropping) bool { return other == one })
		close(one.over)
	}()
}

// mostSaving is how long the work in a copy may take to come here, so that a
// transfer that hangs holds up nobody for good.
const mostSaving = 10 * time.Minute

// save tries again each time a computer that was out of reach is back.
func save(ctx context.Context, among Computers, at Bench, tree workspace.Worktree) {
	for {
		limited, cancel := context.WithTimeout(ctx, mostSaving)
		_, err := at.Save(limited, Job{}, tree)
		cancel()
		if errors.Is(err, ErrAway) && comesBack(ctx, among, tree.On) {
			continue
		}
		if err != nil && !errors.Is(err, ErrAway) && !errors.Is(err, ErrGone) && ctx.Err() == nil {
			slog.Warn("the last work in a copy on another computer could not be saved", "folder", tree.Path, "error", err)
		}
		return
	}
}

// comesBack waits until a computer can be reached again, and a second at least:
// the list may not show yet that it can't. It is false for one that isn't listed
// any more, and when ctx ends.
func comesBack(ctx context.Context, among Computers, id string) bool {
	select {
	case <-time.After(time.Second):
	case <-ctx.Done():
		return false
	}
	for {
		listed := among.Listed()
		if there, known := find(among, id); !known || there.Reachable {
			return known
		}
		select {
		case <-listed:
		case <-ctx.Done():
			return false
		}
	}
}

func find(among Computers, id string) (there Computer, known bool) {
	list := among.List()
	i := slices.IndexFunc(list, func(c Computer) bool { return c.ID == id })
	if i < 0 {
		return there, false
	}
	return list[i], true
}

func (d *Drops) list(which func(*dropping) bool) (some []*dropping) {
	d.mu.Lock()
	defer d.mu.Unlock()
	for _, one := range d.going {
		if which(one) {
			some = append(some, one)
		}
	}
	return some
}

// Here waits for the project's copies on this computer.
func (d *Drops) Here(projectID string) {
	for _, one := range d.list(func(one *dropping) bool { return one.project == projectID && one.tree.On == "" }) {
		<-one.over
	}
}

// Leave has nothing more sent of a part that has begun without it, or of a whole
// project that is removed.
func (d *Drops) Leave(id string) {
	for _, one := range d.list(func(one *dropping) bool { return one.part == id || one.project == id }) {
		one.leave()
	}
}

// Of waits until the work in a part's copy is saved, for a part that is listed
// again at once. It doesn't wait for a computer that can't be reached: the part
// may have to, or begins somewhere else with what has come. A pause or a stop
// ends the wait, with an error.
func (d *Drops) Of(ctx context.Context, among Computers, part string) error {
	for _, one := range d.list(func(one *dropping) bool { return one.part == part }) {
		if err := one.wait(ctx, among); err != nil {
			return err
		}
	}
	return nil
}

func (one *dropping) wait(ctx context.Context, among Computers) error {
	for {
		var listed <-chan struct{}
		if one.tree.On != "" {
			listed = among.Listed()
			if there, _ := find(among, one.tree.On); !there.Reachable {
				return nil
			}
		}
		select {
		case <-one.over:
			return nil
		case <-listed:
		case <-Paused(ctx):
			return ErrPaused
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}
