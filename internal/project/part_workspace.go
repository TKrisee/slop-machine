package project

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/TKrisee/slop-machine/internal/bench"
	"github.com/TKrisee/slop-machine/internal/checks"
	"github.com/TKrisee/slop-machine/internal/mcpproxy"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

// preparePartAttempt gives a part its own folder and saves it.
func (e *Engine) preparePartAttempt(ctx context.Context, s *projectState, part partSpec) (workspace.Worktree, error) {
	tree, err := e.partFolder(ctx, s, part, e.bench)
	if err == nil && ctx.Err() != nil { // the plan may have dropped the part meanwhile
		e.dropCopy(ctx, s, tree)
		err = ctx.Err()
	}
	if err != nil {
		return tree, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Attempts[part.ID] = tree
	return tree, e.saveLocked(ctx, s)
}

// partFolder makes a folder of the project a part changes, with the part's
// submodules. In a multi-folder project the other folders come along beside
// it, read-only, at their combined tips.
func (e *Engine) partFolder(ctx context.Context, s *projectState, part partSpec, on bench.Bench) (workspace.Worktree, error) {
	member, err := s.member(part.Folder)
	if err != nil {
		return workspace.Worktree{}, err
	}
	if err := e.admitWork(member.Repository.Folder); err != nil {
		s.waitForDrops() // they may free enough
		if err := e.admitWork(member.Repository.Folder); err != nil {
			return workspace.Worktree{}, err
		}
	}
	s.mu.Lock()
	members := slices.Clone(s.Members)
	s.mu.Unlock()
	var folders []workspace.Checkout
	for _, other := range members {
		base, err := e.cfg.Workspaces.InternalTip(ctx, other.Repository)
		if err != nil {
			return workspace.Worktree{}, err
		}
		folder := workspace.Checkout{Project: other.Repository, Commit: base}
		if other.ID == member.ID {
			folder.Submodules = selectedSubmodules(part)
			folders = slices.Insert(folders, 0, folder)
		} else {
			folders = append(folders, folder)
		}
	}
	job := s.job(part)
	job.Folders = folders
	return on.Folder(ctx, job)
}

// job is what the part's bench knows about it.
func (s *projectState) job(part partSpec) bench.Job {
	return bench.Job{Project: s.ProjectID, Part: part.ID, Writable: part.Submodules, Seeds: part.SeedFolders, Subject: part.subject(),
		Check: part.Check.Command, TimeLimit: time.Duration(part.Check.Timeout) * time.Second}
}

// updateTool lets a worker build on what the others finished since it began.
func (e *Engine) updateTool(s *projectState, part partSpec, place bench.Place) mcpproxy.Internal {
	return mcpproxy.Internal{
		Name: "get_finished_work", Timeout: time.Minute, Aside: true,
		Description: "Bring what the other workers have finished since you began into your folder. Your own changes stay. The app combines all parts at the end anyway: call it only when your part builds on theirs, or when your check fails over something that isn't yours.",
		InputSchema: map[string]any{"type": "object", "properties": map[string]any{}, "additionalProperties": false},
		Handle: func(ctx context.Context, _ json.RawMessage) (string, error) {
			files, conflicts, err := place.Update(ctx)
			if err != nil {
				return "", err
			}
			if len(conflicts) != 0 {
				return "Your folder stays as it is: the others changed the same places as you in " + strings.Join(conflicts, ", ") + ". Finish your part on what you have; the app has these resolved when it combines it.", nil
			}
			if len(files) == 0 {
				return "Your folder already has everything the others have finished.", nil
			}
			tree := place.Tree()
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.Attempts[part.ID].Path != tree.Path {
				return "", errors.New("the plan has no use for this folder any more")
			}
			s.Attempts[part.ID] = tree
			text := fmt.Sprintf("Your folder has it now, with your own changes on top. %d files differ from before", len(files))
			if len(files) > 40 {
				files, text = files[:40], text+", among them"
			}
			return text + ": " + strings.Join(files, ", "), e.saveLocked(ctx, s)
		},
	}
}

// checkAgain runs a finished part's check once more, in its own folder with
// its build caches, moved to commits, which are by repository. A folder that
// was cleaned up while another part built on this one is made anew.
func (e *Engine) checkAgain(ctx context.Context, s *projectState, part partSpec, commits map[string]string) (checks.Result, error) {
	receipt := s.Completed[part.ID]
	result, err := e.local.Again(ctx, s.job(part), receipt.Attempt, commits)
	if !errors.Is(err, bench.ErrGone) {
		return result, err
	}
	if receipt.Attempt, err = e.partFolder(ctx, s, part, e.local); err != nil {
		return checks.Result{}, err
	}
	s.mu.Lock()
	s.Completed[part.ID] = receipt
	s.mu.Unlock()
	return e.local.Again(ctx, s.job(part), receipt.Attempt, commits)
}
