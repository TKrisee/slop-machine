package bench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/TKrisee/slop-machine/internal/mcpproxy"
)

// ProgramTool has an agent look which programs there are, and which the app can
// install.
func (c *Config) ProgramTool() mcpproxy.Internal {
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
				found, err := c.Programs.Find(ctx, name)
				fmt.Fprintln(&out, found)
				if err != nil {
					fmt.Fprintln(&out, err)
				}
			}
			return out.String(), nil
		},
	}
}

// Installable says which of these programs the app can't install.
func (c *Config) Installable(ctx context.Context, names ...string) (err error) {
	for _, name := range names {
		_, cant := c.Programs.Find(ctx, name)
		err = errors.Join(err, cant)
	}
	return err
}

// Installable says which of these programs the app couldn't install on a
// computer a short while ago.
func (c Computer) Installable(names []string) (err error) {
	for _, name := range names {
		if slices.Contains(c.NoPrograms, name) {
			err = errors.Join(err, fmt.Errorf("the app couldn't install %s on this computer", name))
		}
	}
	return err
}

// AboutPrograms tells the Scout what the app does there about the programs that
// the planned tasks need.
func (c Computer) AboutPrograms(names []string) (text string) {
	var installs, not []string
	for _, name := range names {
		if c.Installable([]string{name}) == nil {
			installs = append(installs, name)
		} else {
			not = append(not, name)
		}
	}
	if len(not) != 0 {
		text = "\nThe app couldn't install these on this computer: " + strings.Join(not, ", ") + ". The tasks that need them go to another computer, so leave them out and go by the others."
	}
	if len(installs) != 0 {
		text += "\nThe app installs these before each task that needs them, so when one isn't there yet, go by the rest: " + strings.Join(installs, ", ")
	}
	return text
}
