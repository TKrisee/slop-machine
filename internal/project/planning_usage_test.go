package project

import (
	"testing"

	"github.com/TKrisee/slop-machine/internal/bench"
)

func TestActualChoiceDoesNotInventProvider(t *testing.T) {
	t.Parallel()
	if provider, model, _ := bench.Choice(nil, ""); provider != "" || model != "" {
		t.Fatalf("invented %s:%s", provider, model)
	}
	if provider, model, _ := bench.Choice(nil, "local:configured"); provider != "local" || model != "configured" {
		t.Fatalf("did not preserve qualified selection: %s:%s", provider, model)
	}
}
