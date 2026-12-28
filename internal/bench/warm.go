package bench

import (
	"context"
	"log/slog"
	"sync"

	"github.com/TKrisee/slop-machine/internal/workspace"
)

// warm is what a computer that helps another one has instead of the operator's
// own build caches: the warm folders that finished work leaves there for the
// next. It is only in memory, so after a restart of the app nothing is kept of
// the work that was going on.
type warm struct {
	mu       sync.Mutex
	turns    map[string]chan struct{} // for each project folder, which is copied from or changed by one at a time
	seeds    map[string][]string      // of the copies at work, by their path
	finished map[string][]left        // by project folder, the oldest first
}

// left is a copy whose work ended well.
type left struct {
	tree  workspace.Worktree
	seeds []string
}

// atWork notes which of a copy's folders the next work can use.
func (w *warm) atWork(tree workspace.Worktree, seeds []string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.seeds[tree.Path] = seeds
}

// ended notes that a copy's work ended well. Its folders are moved later, as
// somebody may copy from the project's for minutes, and nobody waits for that
// here. The next work finds them all the same: warmTurn moves them first.
func (w *warm) ended(tree workspace.Worktree) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if seeds := w.seeds[tree.Path]; len(seeds) != 0 {
		w.finished[tree.Project.Folder] = append(w.finished[tree.Project.Folder], left{tree, seeds})
	}
	delete(w.seeds, tree.Path)
}

// dropped forgets a copy that goes. The folders of work that didn't end well go
// with it.
func (w *warm) dropped(tree workspace.Worktree) {
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.seeds, tree.Path)
}

// warmTurn waits until nobody else copies the project's warm folders, and
// brings in those of the work that ended since. The returned function lets the
// next one. On the main computer they are the operator's, and stay as they are.
func (l *Local) warmTurn(ctx context.Context, tree workspace.Worktree) (over func(), err error) {
	if !l.cfg.KeepWarm {
		return func() {}, nil
	}
	project := tree.Project.Folder
	l.warm.mu.Lock()
	turn := l.warm.turns[project]
	if turn == nil {
		turn = make(chan struct{}, 1)
		l.warm.turns[project] = turn
	}
	l.warm.mu.Unlock()
	select {
	case turn <- struct{}{}:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	l.warm.mu.Lock()
	ended := l.warm.finished[project]
	delete(l.warm.finished, project)
	l.warm.mu.Unlock()
	for _, work := range ended {
		for _, path := range work.seeds {
			if err := l.cfg.Workspaces.KeepWarm(ctx, work.tree, path); err != nil { // such as when a program still has a file open there
				slog.Warn("A warm folder wasn't kept for the next work", "folder", path, "copy", work.tree.Path, "error", err)
			}
		}
	}
	return func() { <-turn }, nil
}
