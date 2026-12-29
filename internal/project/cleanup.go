package project

import (
	"context"
	"errors"
	"log/slog"

	"github.com/TKrisee/slop-machine/internal/workspace"
)

// reconcileCleanup cleans every project's unused folders, at startup and
// after a clean stop. Then whatever else the app's folder of worktrees holds
// goes, such as what a killed run left.
func (e *Engine) reconcileCleanup(ctx context.Context) error {
	states, err := e.load(ctx)
	if err != nil {
		return err
	}
	var ids, live []string
	for _, s := range states {
		if err := e.flushCleanup(ctx, s); err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			slog.Warn("Slop Machine kept some of its copies of a project", "project", s.ProjectID, "error", err)
		}
		ids = append(ids, s.ProjectID)
		live = append(live, s.liveCopies()...)
	}
	if e.cfg.Computers != nil {
		e.cfg.Computers.Clean(live)
	}
	if err := e.cfg.Workspaces.CleanLeftovers(ctx, ids, live); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		slog.Warn("Slop Machine kept some leftovers in its copy folder", "error", err)
	}
	return nil
}

// flushCleanup removes the app's folders of the project that no part,
// delivery or check uses any more. Git lists them, and a worker's unsaved
// work is saved on an archive ref first.
func (e *Engine) flushCleanup(ctx context.Context, s *projectState) error {
	_ = e.dropElsewhere(ctx, s, nil)
	if e.testing(s.ProjectID) {
		return nil // the state doesn't name the Tester's folders; a later cleanup catches up
	}
	return e.cleanCopies(ctx, s, s.liveCopies())
}

// dropElsewhere removes what a new plan has no use for any more on other
// computers, where Git here doesn't list it: once nobody works, and only when
// saving the plan went well.
func (e *Engine) dropElsewhere(ctx context.Context, s *projectState, saved error) error {
	for _, old := range s.left {
		if saved == nil && old.Attempt.On != "" {
			e.dropCopy(ctx, s, old.Attempt)
		}
	}
	return saved
}

// cleanCopies removes every folder of the project's that live doesn't name.
// The project's package caches go with the last one.
func (e *Engine) cleanCopies(ctx context.Context, s *projectState, live []string) error {
	var projects []workspace.Project
	s.mu.Lock()
	for _, member := range s.Members {
		projects = append(projects, member.Repository)
	}
	s.mu.Unlock()
	failure := e.cfg.Workspaces.CleanCopies(ctx, projects, s.ProjectID, live)
	if len(live) == 0 {
		failure = errors.Join(failure, e.cfg.Workspaces.RemoveCache(s.ProjectID))
	}
	return failure
}

// liveCopies are the paths of the folders the project still works in. One
// path keeps the folders set up beside it too. One on another computer has a
// folder here that stands for it.
func (s *projectState) liveCopies() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var live []string
	add := func(tree workspace.Worktree) {
		if tree.On != "" {
			live = append(live, tree.GitDir)
		} else if tree.Path != "" {
			live = append(live, tree.Path)
		}
	}
	for _, tree := range s.Attempts {
		add(tree)
	}
	if !s.Done {
		for _, part := range s.checkedAgain(s.Plan) {
			add(s.Completed[part.ID].Attempt)
		}
	}
	if s.Delivery != nil {
		for _, m := range s.Delivery.Members {
			add(m.Candidate.Worktree)
		}
	}
	return live
}
