package bench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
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
