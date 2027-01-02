package project

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/TKrisee/slop-machine/internal/bench"
	"github.com/TKrisee/slop-machine/internal/checks"
	"github.com/TKrisee/slop-machine/internal/mcpproxy"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

// preparePartAttempt gives a part its own folder on a computer and saves it. It
// begins with the work at commit, if there is one, from the folder old, which
// has no path when an earlier plan cancelled the part (LastWork).
func (e *Engine) preparePartAttempt(ctx context.Context, s *projectState, part partSpec, on bench.Computer, old workspace.Worktree, commit string) (workspace.Worktree, error) {
	tree, err := e.partFolder(ctx, s, part, on, old, commit)
	if err == nil && ctx.Err() != nil { // the plan may have dropped the part meanwhile
		e.dropCopy(ctx, s, tree)
		err = ctx.Err()
	}
	if err == nil {
		err = e.cfg.Workspaces.NameWork(ctx, s.ProjectID, s.partID(part), tree)
	}
	if err == nil && (commit != "" || old.Path != "") {
		s.known(part.ID, func(f *partFacts) { f.moved = true })
		// With a word after it, a check that passed there doesn't count as
		// finished, also after a restart: files that Git doesn't keep are not here.
		from := "the start."
		if commit != "" { // for the next one, if nothing comes from this folder either
			from, err = "the last state that was saved.", e.cfg.Workspaces.KeepWork(ctx, s.ProjectID, tree, commit)
		}
		err = errors.Join(err, e.cfg.Store.SendPartMessage(ctx, store.PartMessageInput{ProjectID: s.ProjectID, PartID: s.partID(part), ClientID: "moved:" + tree.On + ":" + tree.Path,
			Text: "This part goes on in a new folder on " + on.Name + ", from " + from, Author: store.Author{Kind: "app", ID: "app", Name: "App"}}))
	}
	if err != nil {
		return tree, err
	}
	return tree, e.change(ctx, s, func() { s.Attempts[part.ID] = tree })
}

// partFolder makes a folder of the project a part changes, with the part's
// submodules. In a multi-folder project the other folders come along beside
// it, read-only, at their combined tips. Work that was begun before keeps the
// commits it builds on, so that combining takes all of it.
func (e *Engine) partFolder(ctx context.Context, s *projectState, part partSpec, on bench.Computer, old workspace.Worktree, commit string) (workspace.Worktree, error) {
	member, err := s.member(part.Folder)
	if err != nil {
		return workspace.Worktree{}, err
	}
	if on.ID == store.MainComputer { // the others say themselves whether they have room
		if err := e.cfg.AdmitWork(member.Repository.Folder); err != nil {
			e.drops.Here(s.ProjectID) // they may free enough
			if err := e.cfg.AdmitWork(member.Repository.Folder); err != nil {
				return workspace.Worktree{}, err
			}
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
		if commit != "" {
			for _, folder := range append([]workspace.Worktree{old}, old.Siblings...) {
				if folder.Project.Equal(other.Repository) {
					base = folder.Base
				}
			}
		}
		folder := workspace.Checkout{Project: other.Repository, Commit: base}
		if other.ID == member.ID {
			folder.Submodules = selectedSubmodules(part)
			folders = slices.Insert(folders, 0, folder)
		} else {
			folders = append(folders, folder)
		}
	}
	job := s.job(part, member.Repository)
	job.Folders, job.Commit = folders, commit
	return on.Bench.Folder(ctx, job)
}

// sameFolder reports whether two records are of one folder.
func sameFolder(a, b workspace.Worktree) bool { return a.Path == b.Path && a.On == b.On }

// job is what the bench knows about a part that works in this repository. The
// project's warm folders are those of the primary one.
func (s *projectState) job(part partSpec, in workspace.Project) bench.Job {
	return bench.Job{Project: s.ProjectID, Part: part.ID, Writable: part.Submodules, Seeds: part.SeedFolders, Received: s.received(part), Subject: part.subject(),
		Warm:  in.CommonDir == s.Repository.CommonDir,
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
			if !sameFolder(s.Attempts[part.ID], tree) {
				return "", errors.New("the plan has no use for this folder any more")
			}
			s.Attempts[part.ID] = tree
			text := fmt.Sprintf("Your folder has it now, with your own changes on top. %d files differ from before", len(files))
			if len(files) > 40 {
				files, text = files[:40], text+", among them"
			}
			return text + ": " + strings.Join(files, ", "), errors.Join(e.cfg.Workspaces.NameWork(ctx, s.ProjectID, s.storedID(part), tree), e.saveLocked(ctx, s))
		},
	}
}

// bringIn brings what a part builds on now into the folder that it goes on in,
// when the plan has changed that since or its milestone began after the part, and
// says so for its worker.
func (e *Engine) bringIn(ctx context.Context, s *projectState, part partSpec, place bench.Place) (news string, err error) {
	tree, current := place.Tree(), true
	s.mu.Lock()
	done, members := maps.Clone(s.Completed), slices.Clone(s.Members)
	s.mu.Unlock()
	for _, folder := range append([]workspace.Worktree{tree}, tree.Siblings...) {
		tip, err := e.cfg.Workspaces.InternalTip(ctx, folder.Project)
		if err != nil {
			return "", err
		}
		has := func(tip, commit string) bool { return e.cfg.Workspaces.Contains(ctx, folder.Project, tip, commit) }
		early := slices.ContainsFunc(members, func(m memberState) bool { return m.Repository.Equal(folder.Project) && !has(folder.Base, m.start()) })
		current = current && !early && has(tip, folder.Base) && !slices.ContainsFunc(part.Dependencies, func(id string) bool {
			built := done[id].Integration
			if built.Commit == "" { // it changed nothing, and may have tried all there was
				return !has(folder.Base, tip)
			}
			return built.Worktree.Project.CommonDir == folder.Project.CommonDir && !has(folder.Base, built.Commit)
		})
	}
	if current {
		return "", nil
	}
	// With a word after it, no check that passed before counts any more, also when
	// the app stops right after the folder has changed.
	if err := e.cfg.Store.SendPartMessage(ctx, store.PartMessageInput{ProjectID: s.ProjectID, PartID: s.partID(part), ClientID: "news:" + rand.Text(),
		Text: "What this part builds on has changed, so its check has to pass again.", Author: store.Author{Kind: "app", ID: "app", Name: "App"}}); err != nil {
		return "", err
	}
	answer, err := e.updateTool(s, part, place).Handle(ctx, nil)
	if errors.Is(err, bench.ErrAway) || errors.Is(err, bench.ErrGone) {
		return "", err
	} else if err != nil { // its worker can put that right
		answer = "It failed: " + err.Error()
	}
	return "\nWhat this part builds on has changed since then, so the app has called get_finished_work for you. " + answer, nil
}

// checkAgain runs a finished part's check once more, in its own folder with
// its build caches, moved to commits, which are by repository. A folder that
// was cleaned up while another part built on this one is made anew, and so is
// one on another computer: this check runs without an agent, which only the
// main computer does, and it is the plan's own command.
func (e *Engine) checkAgain(ctx context.Context, s *projectState, part partSpec, commits map[string]string) (checks.Result, error) {
	receipt, result, err := s.Completed[part.ID], checks.Result{}, bench.ErrGone
	job := s.job(part, receipt.Attempt.Project)
	if receipt.Attempt.On == "" {
		result, err = e.local.Again(ctx, job, receipt.Attempt, commits)
	}
	if errors.Is(err, bench.ErrGone) {
		if receipt.Attempt, err = e.partFolder(ctx, s, part, e.computers()[0], workspace.Worktree{}, ""); err != nil {
			return result, err
		}
		if _, err = e.local.Sit(ctx, job, receipt.Attempt); err == nil { // with the project's prepared folders
			result, err = e.local.Again(ctx, job, receipt.Attempt, commits)
		}
	}
	if err == nil && result.Passed {
		receipt.Check, receipt.CheckedOn = result, commits
	}
	return result, errors.Join(err, e.change(ctx, s, func() { s.Completed[part.ID] = receipt }))
}
