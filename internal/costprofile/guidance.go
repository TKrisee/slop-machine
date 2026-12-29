package costprofile

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/TKrisee/slop-machine/internal/store"
)

// Guidance tells a planning turn which models it may give the parts, and how
// much usage their providers have left.
func (p Policy) Guidance(usage []store.ProviderUsage, seed string) string {
	var prompt strings.Builder
	prompt.WriteString("\nAllowed worker models with their efforts. The order carries no preference.")
	var providers []string
	for _, model := range Neutral(seed, p.Models) {
		efforts := p.Supported(model)
		if len(efforts) == 0 {
			continue
		}
		fmt.Fprintf(&prompt, "\n- %s: %s", model, strings.Join(efforts, ", "))
		if provider, _, _ := strings.Cut(model, ":"); !slices.Contains(providers, provider) {
			providers = append(providers, provider)
		}
	}
	if p.CheapModel == "" {
		prompt.WriteString("\nNarrow work is unavailable in this profile.")
	} else {
		prompt.WriteString("\nNarrow work uses the profile's small-edit model at low. Leave its model and effort null.")
	}
	prompt.WriteString(" Give each normal work part a supported model and effort. " + p.Choosing() + " Treat providers equally. Remaining usage and reset times are additional context for similarly suitable choices. An eligible alternative may be worth considering when a comparably suitable provider has little known headroom, even if the alternative has no fresh observation. Unknown usage does not imply available capacity. Keep explicit operator choices within the profile, role limits and reserves. Every worker can draw pictures with code. Only Codex generates them; other workers can ask it to with make_picture. Where most of a part is art that is best generated, image true gives the part to Codex: then narrow is false, and model and effort are null. Lead and intake never edit files.")
	prompt.WriteString("\nRemaining usage of the workers' providers:")
	for _, provider := range providers {
		index := slices.IndexFunc(usage, func(item store.ProviderUsage) bool { return item.Provider == provider })
		if index < 0 || !usage[index].Fresh || len(usage[index].Windows) == 0 {
			fmt.Fprintf(&prompt, "\n- %s: unknown.", provider)
			continue
		}
		fmt.Fprintf(&prompt, "\n- %s:", provider)
		for _, window := range usage[index].Windows {
			fmt.Fprintf(&prompt, " %s %.6g%% remaining", window.Name, 100-window.UsedPct)
			if resets, err := time.Parse(time.RFC3339, window.ResetsAt); err == nil {
				prompt.WriteString(" (resets " + resets.Local().Format("Monday at 15:04") + ")")
			}
			prompt.WriteString(";")
		}
		fmt.Fprintf(&prompt, " no new workers at %d%% or less.", usage[index].ReservePct)
	}
	return prompt.String()
}
