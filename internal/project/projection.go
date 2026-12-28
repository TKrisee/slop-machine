package project

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"time"

	"github.com/TKrisee/slop-machine/internal/bench"
	"github.com/TKrisee/slop-machine/internal/checks"
	"github.com/TKrisee/slop-machine/internal/runner"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

func (e *Engine) projectPlan(ctx context.Context, state *projectState) error {
	current := state.Plan
	projection := store.ProjectPlan{Revision: current.Revision, Milestone: current.Milestone.Number}
	for _, spec := range state.Roadmap {
		status := "next"
		if spec.Number < projection.Milestone || (spec.Number == projection.Milestone && state.Done) {
			status = "done"
		} else if spec.Number == projection.Milestone {
			status = "current"
		}
		projection.Milestones = append(projection.Milestones, store.Milestone{
			Index: spec.Number, Name: spec.Name, Title: spec.Title, Goal: spec.Goal, State: status,
		})
	}
	for _, part := range current.Parts {
		status := "queued"
		if _, ok := state.Completed[part.ID]; ok {
			status = "merged"
		}
		folder := ""
		if member, err := state.member(part.Folder); err == nil && len(state.Members) > 1 {
			folder = member.Name
		}
		provider, model, effort := "", "", "" // what the plan names, until the worker starts
		if part.Model != nil && part.Effort != nil {
			provider, model = bench.SplitModel(*part.Model)
			effort = *part.Effort
		}
		projection.Parts = append(projection.Parts, store.Part{
			ID: state.storedID(part), ProjectID: state.ProjectID, Title: part.Title, Status: status, Folder: folder,
			Provider: provider, Model: model, Effort: effort,
			CheckCommand: part.Check.Command, Milestone: cmp.Or(part.Milestone, projection.Milestone),
			Requirements: partRequirements(state.Requirements, part.Requirements), Skills: part.Skills,
		})
	}
	for _, id := range current.Changes.Keep {
		projection.Keep = append(projection.Keep, state.storedID(current.part(id)))
	}
	return e.cfg.Store.SaveProjectPlan(ctx, state.ProjectID, projection)
}

// needs are the part's requirements in words, one a line.
func (s *projectState) needs(part partSpec) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return strings.Join(partRequirements(s.Requirements, part.Requirements), "\n- ")
}

func partRequirements(requirements []requirement, ids []string) []string {
	result := append([]string{}, ids...)
	for i, id := range ids {
		if at := slices.IndexFunc(requirements, func(r requirement) bool { return r.ID == id && r.Text != "" }); at >= 0 {
			result[i] += ": " + requirements[at].Text
		}
	}
	return result
}

// partProgress shows the part with the model that runs it: the selected one,
// or the planned one when none is selected yet.
func (e *Engine) partProgress(ctx context.Context, state *projectState, part partSpec, status string, detail string, tree workspace.Worktree, provider, model string) error {
	update := store.Part{
		ID: state.partID(part), ProjectID: state.ProjectID, Status: status,
		Provider: provider, Model: model, Note: detail, Worktree: tree.Path,
	}
	if status == "blocked" && detail != "" {
		update.Note = "It can’t go on yet."
	}
	return e.cfg.Store.UpdatePart(ctx, update)
}

func checkSummary(result checks.Result) *store.CheckSummary {
	return &store.CheckSummary{
		Command: result.Command, TreeID: result.TreeID, ExitCode: result.ExitCode, Passed: result.Passed,
		OutputTail: strings.TrimSpace(strings.TrimSpace(result.Stdout) + "\n" + strings.TrimSpace(result.Stderr)),
	}
}

func (e *Engine) leadProgress(ctx context.Context, state *projectState, status, doing string, channel runner.Channel) error {
	provider, model, effort := bench.Choice(channel, "")
	return e.cfg.Store.UpdateMember(ctx, store.Member{
		ID: "lead:" + state.ProjectID, ProjectID: state.ProjectID, Name: "Lead", Kind: "lead",
		Provider: provider, Model: model, Effort: effort, State: status, Doing: doing,
	})
}

func (e *Engine) partReport(ctx context.Context, state *projectState, partID, runID, summary string, author store.Author) error {
	if strings.TrimSpace(summary) == "" {
		return nil
	}
	return e.cfg.Store.SendPartMessage(ctx, store.PartMessageInput{
		ProjectID: state.ProjectID, PartID: partID, ClientID: "report:" + runID, Text: summary, Author: author,
	})
}

// partID names a part in the store, by the milestone it is planned for.
func (s *projectState) partID(part partSpec) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.storedID(part)
}

// storedID is partID for who holds the state's lock, or needs none.
func (s *projectState) storedID(part partSpec) string {
	return store.ProjectPartID(s.ProjectID, cmp.Or(part.Milestone, s.Plan.Milestone.Number), part.ID)
}

func (e *Engine) finishPartWorker(ctx context.Context, state *projectState, partID string) {
	finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	_, _ = e.cfg.Store.SetPartWorker(finish, state.ProjectID, partID, false, "", "", "", "")
}
