package project

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"

	"github.com/TKrisee/slop-machine/internal/bench"
	"github.com/TKrisee/slop-machine/internal/mcpproxy"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

func (e *Engine) programTool() mcpproxy.Internal {
	return mcpproxy.Internal{
		Name: "find_programs", Description: "Look which programs are on this computer, in which version, and which the app can install, here and on the customer's other computers. One that is too old, or that only says it isn't really installed, counts as missing.",
		InputSchema: map[string]any{
			"type": "object", "additionalProperties": false, "required": []string{"names"},
			"properties": map[string]any{"names": map[string]any{"type": "array", "minItems": 1, "maxItems": 10, "items": map[string]any{"type": "string"},
				"description": "Their command names, such as node, php or godot, with a version when only that one will do: node@22."}},
		},
		Handle: func(ctx context.Context, args json.RawMessage) (string, error) {
			var in struct{ Names []string }
			if err := json.Unmarshal(args, &in); err != nil {
				return "", errors.New("give names as a list of texts")
			}
			var out strings.Builder
			for _, name := range in.Names {
				found, err := e.cfg.Programs.Find(ctx, name)
				fmt.Fprintln(&out, found)
				if err != nil {
					fmt.Fprintln(&out, err)
				}
			}
			return out.String(), nil
		},
	}
}

// validatePrograms refuses a plan with a program the app can't install.
func (e *Engine) validatePrograms(ctx context.Context, next *plan) error {
	for _, part := range next.Parts {
		for _, need := range part.AccessNeeds {
			if (need.Access == "program") != (need.Program != "") || strings.TrimSpace(need.What) == "" {
				return fmt.Errorf("part %s: an access need says in what for the customer, and access program goes with the program's name", part.ID)
			}
		}
	}
	_, missing, _ := e.programs(ctx, next.Parts...)
	return e.installable(ctx, missing...)
}

// installable says which of these programs the app can't install.
func (e *Engine) installable(ctx context.Context, names ...string) (err error) {
	for _, name := range names {
		_, cant := e.cfg.Programs.Find(ctx, name)
		err = errors.Join(err, cant)
	}
	return err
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
