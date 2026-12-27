package project

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/TKrisee/slop-machine/internal/store"
)

// settlePartSkills takes the names the library doesn't have off a part, with a
// note in its thread.
func (e *Engine) settlePartSkills(ctx context.Context, s *projectState, part partSpec) (partSpec, error) {
	_, missing := e.cfg.Skills.Pick(part.Skills)
	if len(missing) == 0 {
		return part, nil
	}
	if _, err := e.cfg.Store.SendAppMessage(ctx, store.AppMessageInput{
		ChannelID: "thread:" + store.ProjectPartID(s.ProjectID, s.Plan.Milestone.Number, part.ID), ClientID: "missing-optional-skills",
		Text: "This part will continue without skills that aren’t available in the library. Skipped " + learningTail(strings.Join(missing, ", ")) + ".",
	}); err != nil {
		return part, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	part = part.withoutSkills(missing)
	s.Plan.Parts[slices.IndexFunc(s.Plan.Parts, func(planned partSpec) bool { return planned.ID == part.ID })] = part
	return part, e.saveLocked(ctx, s)
}

func (p partSpec) withoutSkills(names []string) partSpec {
	p.Skills = slices.DeleteFunc(slices.Clone(p.Skills), func(name string) bool { return slices.Contains(names, name) })
	return p
}

func (e *Engine) personalSkillPlanningNote() string {
	names := e.cfg.Skills.Personal()
	if len(names) == 0 {
		return ""
	}
	data, _ := json.Marshal(names)
	return "\nPersonal skills (the operator's own; the app asks them before a part uses one): " + string(data)
}

// offerPersonalSkills asks on the access card before a part uses one of the
// operator's own skills that isn't in the library yet. The parts that use it
// wait for the card, like any part that needs access.
func (e *Engine) offerPersonalSkills(ctx context.Context, s *projectState) error {
	personal := e.cfg.Skills.Personal()
	for _, part := range s.Plan.Parts {
		if _, done := s.Completed[part.ID]; done {
			continue
		}
		for _, name := range part.Skills {
			if !slices.Contains(personal, name) {
				continue
			}
			if _, err := e.pauseForPermission(ctx, s, &accessNeed{access: "skill", server: name}, part.ID); err != nil {
				return err
			}
			break
		}
	}
	return nil
}

// settleSkillImport ends a skill card. Allow copies the skill into the
// library, where the parts find it by name. Deny takes it off the parts.
func (e *Engine) settleSkillImport(ctx context.Context, s *projectState, allowed bool, answers ...string) error {
	name := s.Wait.Payload.Grant.SkillName
	if allowed {
		if err := e.cfg.Skills.Import([]string{name}); err != nil {
			allowed = false
			if _, err := e.cfg.Store.SendAppMessage(ctx, store.AppMessageInput{ChannelID: s.ChannelID, Detail: err.Error(),
				Text: "I couldn't copy your skill " + name + ", so the work goes on without it."}); err != nil {
				return err
			}
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !allowed {
		for i, part := range s.Plan.Parts {
			s.Plan.Parts[i] = part.withoutSkills([]string{name})
		}
	}
	s.Wait = nil
	return e.saveLocked(ctx, s, answers...)
}
