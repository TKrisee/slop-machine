// Package costprofile decides which models and efforts a cost profile allows,
// and which of them fit the Lead and small edits.
package costprofile

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/TKrisee/slop-machine/internal/store"
)

// Efforts is the effort ladder, lowest first.
var Efforts = []string{"low", "medium", "high", "xhigh"}

// smallFamilies are the providers' small models. It is the one thing about a
// model that the profiles need and neither CLI reports.
var smallFamilies = []string{"haiku", "luna", "terra"}

func small(model string) bool {
	return slices.ContainsFunc(smallFamilies, func(family string) bool { return strings.Contains(model, family) })
}

// limits are each profile's own most effort for parts and for the Lead, what
// every agent is told, and how the Lead chooses models and efforts.
var limits = map[string]struct{ parts, lead, told, choosing string }{
	"budget": {"medium", "medium",
		"The customer chose the Budget profile: reach the goal in full with as little usage as you can. Read only what this work needs, and nothing twice. Take the first simple way that does it, without trying out others. Keep your thinking and your answers short, and stop once it is done and checked. Never save on what was asked for, on the check or the review, or on fixing what they find.",
		"Plan as few parts as you can: what one worker can do in one go is one part, with the small edits beside it, because every part costs another reading of the project and another review. Take the smallest model and the lowest effort that can do the part well."},
	"balanced": {"high", "high",
		"The customer chose the Balanced profile: put into each piece of work what it deserves. Take your time for what is hard, risky or can't easily be undone, and get simple things done quickly.",
		"Choose the model and the effort that fit the task: more for hard or risky parts, little for simple ones."},
	"all_in": {"xhigh", "high",
		"The customer chose the All-in profile: the result counts, not the usage. Understand the work and what is around it before you change anything. Where there are several real ways, compare them before you choose. Test more than you have to: rare cases, wrong input, and how it is to use. Then go over your own result once more as its harshest critic, and correct it. The customer still waits for it, so go as deep as the size and the risk of the work call for: a small piece of work stays a matter of minutes. All of this goes into what the customer asked for or agreed to: never add anything else.",
		"Take the most capable model that fits the part. Its effort goes by how hard the part is: the highest only for what is really hard, medium for what is small or clear."},
}

// Policy is a cost profile applied to the models the providers offer now.
// Models are named "provider:model".
type Policy struct {
	store.CostProfile
	Name string
	// Leads and Small are the models for the Lead and for small edits: the
	// one the operator chose, or every one that fits. No provider comes first
	// for good. Those of one provider are for the Lead in the order of its list.
	Leads, Small []string
	offered      map[string][]string // each usable model's efforts
}

// Told is what the profile says to every agent.
func (p Policy) Told() string { return limits[p.Name].told }

// Choosing is what it says to the Lead about the models and efforts of parts.
func (p Policy) Choosing() string { return limits[p.Name].choosing }

// Choice is a project's profile with the operator's changes to it, and what
// they want when a provider's usage runs out.
type Choice struct {
	Name          string
	Choices       store.CostProfile
	SwitchWorkers bool           // store.Settings.SwitchWorkersOnLimit
	Reserve       map[string]int // store.Settings.ReservePct
}

type choiceKey struct{}

// WithChoice is the context for work on a project of another computer, whose
// choice this one doesn't have in its settings.
func WithChoice(ctx context.Context, choice Choice) context.Context {
	return context.WithValue(ctx, choiceKey{}, choice)
}

// ChoiceOf is what WithChoice put into the context.
func ChoiceOf(ctx context.Context) (choice Choice, ok bool) {
	choice, ok = ctx.Value(choiceKey{}).(Choice)
	return choice, ok
}

// New applies the profile called name, with the operator's choices, to what
// the providers offer. The same seed always gives the same order.
func New(name, seed string, chosen store.CostProfile, providers []store.ProviderStatus) Policy {
	p := Policy{CostProfile: chosen, Name: name, offered: map[string][]string{}}
	limit := limits[name]
	p.MaxEffort = cmp.Or(chosen.MaxEffort, limit.parts)
	p.LeadEffort = Lower(cmp.Or(chosen.LeadEffort, limit.lead), p.MaxEffort)
	p.LeadModelAuto, p.CheapModelAuto = chosen.LeadModel == "", chosen.CheapModel == ""

	// Without a choice of models, Budget has the cheaper ones, Balanced adds
	// each provider's own default, and All-in has them all. A default that
	// Budget leaves out can still be its Lead.
	listed, standard, spare := []string{}, []string{}, []string{}
	for _, provider := range providers {
		for _, model := range provider.Models {
			id := provider.Provider + ":" + model.ID
			listed = append(listed, id)
			if provider.SignInState != "signed_out" {
				p.offered[id] = model.Efforts
			}
			if name == "all_in" || small(id) || id == "claude:sonnet" || model.IsDefault && name == "balanced" ||
				id == chosen.LeadModel || id == chosen.CheapModel {
				standard = append(standard, id)
			} else if model.IsDefault {
				spare = append(spare, id)
			}
		}
	}
	able := chosen.Models
	if chosen.Models == nil {
		p.Models, able = standard, slices.Concat(standard, spare)
	}
	p.Leads, p.Small = []string{chosen.LeadModel}, []string{chosen.CheapModel}
	if p.LeadModelAuto {
		// Each CLI lists first the model that its provider recommends.
		p.Leads = inTurn(seed, slices.DeleteFunc(listed, func(id string) bool { return small(id) || p.offered[id] == nil || !slices.Contains(able, id) }))
	}
	if p.CheapModelAuto {
		p.Small = Neutral(seed, slices.DeleteFunc(slices.Clone(p.Models), func(id string) bool { return !small(id) || p.Check(id, "low") != nil }))
	}
	p.LeadModel, p.CheapModel = first(p.Leads), first(p.Small)
	return p
}

func first(models []string) string {
	if len(models) == 0 {
		return ""
	}
	return models[0]
}

// Lower is the lower of two efforts.
func Lower(a, b string) string {
	if slices.Index(Efforts, b) < slices.Index(Efforts, a) {
		return b
	}
	return a
}

// Supported lists the efforts a worker may use model at, lowest first. It is
// empty for a model that the profile doesn't allow or no provider offers.
func (p Policy) Supported(model string) []string {
	if !slices.Contains(p.Models, model) {
		return nil
	}
	return p.upTo(model, p.MaxEffort)
}

func (p Policy) upTo(model, limit string) []string {
	return slices.DeleteFunc(slices.Clone(Efforts[:slices.Index(Efforts, limit)+1]), func(effort string) bool {
		return !slices.Contains(p.offered[model], effort)
	})
}

// Check is the one rule for whether a worker may run on model at effort, when
// a plan names them and again when a turn starts.
func (p Policy) Check(model, effort string) error {
	if slices.Contains(p.Supported(model), effort) {
		return nil
	}
	return fmt.Errorf("%s at %s effort is not available in the %s cost profile. Check the provider's sign-in and the profile in Settings", model, effort, p.Name)
}

// InPlaceOf is model at effort where a worker may use that here. Otherwise it is
// another model, a small one last, at the most effort up to that.
func (p Policy) InPlaceOf(seed, model, effort string) (string, string) {
	if p.Check(model, effort) == nil {
		return model, effort
	}
	others := slices.DeleteFunc(Neutral(seed, p.Models), func(other string) bool { return slices.Contains(p.Small, other) })
	for _, other := range append(others, p.Small...) {
		if efforts := p.upTo(other, Lower(effort, p.MaxEffort)); len(efforts) != 0 {
			return other, efforts[len(efforts)-1]
		}
	}
	return model, effort
}

// LeadAt is the highest effort up to limit that the Lead may use model at, or
// "" when the Lead can't run on it.
func (p Policy) LeadAt(model, limit string) string {
	efforts := p.upTo(model, limit)
	if !slices.Contains(p.Leads, model) || len(efforts) == 0 {
		return ""
	}
	return efforts[len(efforts)-1]
}

// Neutral orders models so that no provider or model is preferred: by hash,
// one of each provider per round. The same seed always gives the same order.
func Neutral(seed string, models []string) []string {
	return inTurn(seed, slices.SortedFunc(slices.Values(models), func(a, b string) int { return cmp.Compare(hash(seed, a), hash(seed, b)) }))
}

// inTurn takes one model of each provider per round, and each provider's own in
// the order they are in. Which provider begins goes by hash.
func inTurn(seed string, models []string) []string {
	provider := func(model string) string { name, _, _ := strings.Cut(model, ":"); return name }
	round, seen := map[string]int{}, map[string]int{}
	for _, model := range models {
		round[model] = seen[provider(model)]
		seen[provider(model)]++
	}
	slices.SortFunc(models, func(a, b string) int {
		return cmp.Or(cmp.Compare(round[a], round[b]), cmp.Compare(hash(seed, provider(a)), hash(seed, provider(b))))
	})
	return models
}

func hash(seed, name string) string {
	sum := sha256.Sum256([]byte(seed + "\x00" + name))
	return string(sum[:])
}

// Profiles are the cost profiles as Settings shows them.
func Profiles(chosen map[string]store.CostProfile, providers []store.ProviderStatus) map[string]store.CostProfile {
	out := make(map[string]store.CostProfile, len(limits))
	for name := range limits {
		out[name] = New(name, "settings", chosen[name], providers).CostProfile
	}
	return out
}

var ErrProfileLeadRemoved = errors.New("switch the lead model before removing it from the profile")

// Merge applies a change to the operator's choices. A field that the change
// leaves out stays, and an empty model is chosen automatically.
func Merge(settings *store.Settings, changes map[string]json.RawMessage, providers []store.ProviderStatus) error {
	for name, change := range changes {
		profile := settings.Profiles[name]
		profile.Models = slices.Clone(profile.Models) // json reuses the slice
		if _, known := limits[name]; !known || json.Unmarshal(change, &profile) != nil ||
			profile.Models != nil && len(profile.Models) == 0 ||
			!slices.Contains(Efforts, cmp.Or(profile.MaxEffort, "low")) || !slices.Contains(Efforts, cmp.Or(profile.LeadEffort, "low")) {
			return store.ErrInvalid
		}
		allowed := New(name, "", profile, providers).Models
		if profile.LeadModel != "" && !slices.Contains(allowed, profile.LeadModel) {
			return ErrProfileLeadRemoved
		}
		if profile.CheapModel != "" && !slices.Contains(allowed, profile.CheapModel) {
			return store.ErrInvalid
		}
		settings.Profiles[name] = profile
	}
	return nil
}
