package project

import (
	"context"
	"fmt"
	"slices"

	"github.com/TKrisee/slop-machine/internal/costprofile"
	"github.com/TKrisee/slop-machine/internal/store"
)

// costGuidance tells a planning turn which models it may give the parts, and
// how much usage their providers have left.
func (e *Engine) costGuidance(ctx context.Context, policy *costprofile.Policy, seed string) string {
	if policy == nil {
		return ""
	}
	var usage []store.ProviderUsage
	if e.cfg.CostUsage != nil {
		usage = e.cfg.CostUsage(ctx)
	}
	return policy.Guidance(usage, seed)
}

// validatePlanCost holds a plan's new parts to the cost profile. The app
// chooses the model of narrow and image parts itself.
func validatePlanCost(next *plan, policy *costprofile.Policy) error {
	if next == nil || policy == nil {
		return nil
	}
	for _, part := range next.Parts {
		if part.Image || slices.Contains(next.Changes.Keep, part.ID) {
			continue
		}
		if part.Narrow {
			if policy.CheapModel == "" {
				return fmt.Errorf("part %s can't be narrow: the cost profile has no small-edit model", part.ID)
			}
			continue
		}
		if part.Model == nil || part.Effort == nil {
			return fmt.Errorf("part %s needs a model and effort from the cost profile", part.ID)
		}
		if err := policy.Check(*part.Model, *part.Effort); err != nil {
			return fmt.Errorf("part %s: %w", part.ID, err)
		}
	}
	return nil
}
