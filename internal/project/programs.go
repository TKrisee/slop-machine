package project

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/TKrisee/slop-machine/internal/bench"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

// validatePrograms refuses a plan with a program or an MCP server that the app
// can't get.
func (e *Engine) validatePrograms(ctx context.Context, next *plan) error {
	servers := bench.Named{}
	for _, part := range next.Parts {
		for _, need := range part.AccessNeeds {
			if (need.Access == "program") != (need.Program != "") || strings.TrimSpace(need.What) == "" {
				return fmt.Errorf("part %s: an access need says in what for the customer, and access program goes with the program's name", part.ID)
			}
		}
		for _, need := range part.Needs {
			if err := errors.Join(e.cfg.Addable(ctx, need.Server, need.NewServer), servers.Same(need.Server, need.NewServer)); err != nil {
				return fmt.Errorf("part %s: %w", part.ID, err)
			}
		}
	}
	_, missing, _ := e.programs(ctx, next.Parts...)
	return e.cfg.Installable(ctx, missing...)
}

// programs are those that parts need and the app installs: the ones it may
// install, and the ones the customer has yet to allow, by name and in words.
func (e *Engine) programs(ctx context.Context, parts ...partSpec) (allowed, missing []string, what string) {
	var each []string
	for _, part := range parts {
		for _, need := range part.AccessNeeds {
			switch {
			case need.Program == "" || slices.Contains(allowed, need.Program) || slices.Contains(missing, need.Program):
			case e.cfg.Programs.Missing(ctx, need.Program):
				missing, each = append(missing, need.Program), append(each, need.What+" ("+need.Program+")")
			default:
				allowed = append(allowed, need.Program)
			}
		}
	}
	return allowed, missing, strings.Join(each, ", and ")
}

// tryInstall installs what it can of these.
func tryInstall(ctx context.Context, at bench.Bench, tree workspace.Worktree, programs []string) {
	for _, name := range programs {
		if err := at.Install(ctx, tree, name); err != nil {
			slog.Warn("A program couldn't be installed", "program", name, "folder", tree.Path, "error", err)
		}
	}
}

// installPrograms installs what a part needs on a computer, once the customer
// allowed it.
func (e *Engine) installPrograms(ctx context.Context, s *projectState, part partSpec, at bench.Bench, tree workspace.Worktree) error {
	for _, need := range part.AccessNeeds {
		if need.Program == "" {
			continue
		}
		doing, clear := e.activity(ctx, "", "Installing "+need.What, s.ChannelID, "thread:"+s.partID(part))
		setComputer(doing, tree.On)
		err := at.Install(doing, tree, need.Program)
		clear()
		if err != nil { // the part then goes to another computer, or to the Lead
			return fmt.Errorf("the app couldn't install %s: %w", need.Program, errors.Join(err, &accessNeed{access: need.Access, what: need.What}))
		}
	}
	return nil
}
