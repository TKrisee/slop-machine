package bench

import (
	"context"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/TKrisee/slop-machine/internal/costprofile"
	"github.com/TKrisee/slop-machine/internal/runner"
	"github.com/TKrisee/slop-machine/internal/skills"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/seed"
)

// The web is for an ordinary Lead or worker turn, the shell's network only for
// a worker that owns a copy, whatever skill the part uses.
func TestWebAndShellNetworkMatchTheTurnsScope(t *testing.T) {
	t.Parallel()
	b := newTestBench(t)
	cases := []struct {
		role     string
		writable bool
		scope    turnScope
		web, net bool
	}{
		{role: "worker", writable: true, web: true, net: true},
		{role: "narrow", writable: true, web: true, net: true},
		{role: "worker", web: true},
		{role: "conflict", writable: true},
		{role: "conflict", writable: true, scope: turnScope{AllowOutsideWorkerCommands: true}, net: true},
		{role: "lead", web: true},
		{role: "routing"},
		{role: "intake"},
		{role: "lead", scope: turnScope{AttachmentOnly: true}},
		{role: "worker", writable: true, scope: turnScope{ReplyOnly: true}, web: true},
		{role: "narrow", writable: true, scope: turnScope{AttachmentOnly: true}},
		{role: "worker", writable: true, scope: turnScope{Picks: []skills.Skill{{Name: "blast-radius"}}}, web: true, net: true},
	}
	for _, test := range cases {
		ch, err := b.open(t.Context(), t.TempDir(), test.role, "", "", test.writable, test.scope)
		if err != nil {
			t.Fatal(err)
		}
		Close(ch)
		opts := b.opens[len(b.opens)-1]
		if opts.AllowWeb != test.web || opts.AllowWorkerNetwork != test.net {
			t.Fatalf("%s (writable=%v, %+v): web %v, shell network %v", test.role, test.writable, test.scope, opts.AllowWeb, opts.AllowWorkerNetwork)
		}
		if test.net && (opts.Role != "worker" || opts.WritableRoot == "") {
			t.Fatalf("network escaped an owned worker scope: %+v", opts)
		}
	}
	for _, role := range []string{"lead", "intake"} {
		if _, err := b.open(t.Context(), t.TempDir(), role, "low", "", true, turnScope{}); err == nil {
			t.Fatalf("%s opened a writable channel", role)
		}
	}
}

// The Lead picks skills for others, so it gets every skill with its
// description. A worker gets the path of its picks and nothing it could pick
// from.
func TestLeadGetsTheLibraryAndAWorkerItsPicks(t *testing.T) {
	t.Parallel()
	b := newTestBench(t)
	builtIn, err := fs.Sub(seed.Files, "skills")
	if err != nil {
		t.Fatal(err)
	}
	if b.cfg.Skills, err = skills.Open(filepath.Join(t.TempDir(), "library"), builtIn); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"unity-scenes", "old-way"} {
		if err := b.cfg.Skills.Save(name, "About "+name, "Do it.", nil); err != nil {
			t.Fatal(err)
		}
	}
	if err := b.cfg.Skills.Archive("old-way", true); err != nil {
		t.Fatal(err)
	}
	guide := func(role string, names ...string) string {
		t.Helper()
		channel, err := b.Local.Open(t.Context(), Session{Project: b.project, Folder: t.TempDir(), Seat: Seat{Role: role, Skills: names}})
		if err != nil {
			t.Fatal(err)
		}
		Close(channel)
		return b.opens[len(b.opens)-1].DeveloperInstructions
	}
	if text := guide("lead"); !strings.Contains(text, "- unity-scenes (learned): About unity-scenes") || strings.Contains(text, "old-way") {
		t.Fatalf("the Lead doesn't have the library's active skills:\n%s", text)
	}
	names := []string{"check-commands", "unity-scenes"}
	picks, _ := b.cfg.Skills.Pick(names)
	text := guide("worker", names...)
	picked, own, _ := strings.Cut(text, "Skills for your role")
	if len(picks) != 2 || !strings.Contains(picked, picks[0].Path) || !strings.Contains(picked, picks[1].Path) ||
		!strings.Contains(own, "- tdd: ") || strings.Contains(text, "milestones") || strings.Contains(text, picks[0].Description) {
		t.Fatalf("the worker should get its picks and its role's skills by path:\n%s", text)
	}
}

// Whoever plans, builds or tries something out hears what the project's cost
// profile wants, and a session that opens again hears what it wants by then.
func TestAgentsHearWhatTheCostProfileWants(t *testing.T) {
	t.Parallel()
	b := newTestBench(t)
	profile := "budget"
	b.cfg.CostPolicy = func(context.Context, string) (costprofile.Policy, error) {
		return costprofile.New(profile, "", store.CostProfile{}, nil), nil
	}
	heard := func() (said []string) {
		for _, name := range []string{"budget", "balanced", "all_in"} {
			if strings.Count(b.opens[len(b.opens)-1].DeveloperInstructions, "\n"+costprofile.Policy{Name: name}.Told()) == 1 {
				said = append(said, name)
			}
		}
		return said
	}
	for role, hears := range map[string]bool{"lead": true, "worker": true, "narrow": true, "conflict": true, "reviewer": true, "tester": true, "intake": false, "ready": false} {
		channel, err := b.open(t.Context(), t.TempDir(), role, "", "", false, turnScope{})
		if err != nil {
			t.Fatal(err)
		}
		if said := heard(); hears != slices.Equal(said, []string{"budget"}) || !hears && len(said) != 0 {
			t.Errorf("%s heard %q", role, said)
		}
		if profile = "all_in"; hears {
			if channel, err = Reopen(t.Context(), channel); err != nil || !slices.Equal(heard(), []string{"all_in"}) {
				t.Errorf("%s, opened again, heard %q, %v", role, heard(), err)
			}
		}
		profile = "budget"
		Close(channel)
	}
}

// limitedRunner is a provider of whose models only the last one asked for
// still works.
type limitedRunner struct {
	models int
	asked  []string
}

func (r *limitedRunner) Open(_ context.Context, opts runner.SessionOptions) (runner.Channel, error) {
	r.asked = append(r.asked, opts.Provider+":"+opts.Model+" "+opts.Effort)
	if len(r.asked) < r.models {
		return nil, &runner.LimitError{Provider: opts.Provider, Reason: "reached its usage limit"}
	}
	return testChannel(nil), nil
}

func (*limitedRunner) Close() error { return nil }

// The Reviewer's model is one of another provider than the worker's when it can
// work now, then another one of the same, then the same. The Tester, like it,
// takes any that can.
func TestTryingTakesTheModelFurthestFromTheWorkersThatCanWork(t *testing.T) {
	t.Parallel()
	b := newTestBench(t)
	b.cfg.CostPolicy = func(context.Context, string) (costprofile.Policy, error) {
		return costprofile.New("all_in", "", store.CostProfile{}, []store.ProviderStatus{
			{Provider: "codex", Models: []store.ProviderModel{{ID: "gpt-main", IsDefault: true, Efforts: []string{"low", "medium", "high"}}, {ID: "gpt-luna", Efforts: []string{"low"}}}},
			{Provider: "claude", Models: []store.ProviderModel{{ID: "sonnet", IsDefault: true, Efforts: []string{"low", "medium"}}, {ID: "opus", Efforts: []string{"low", "medium"}}}},
		}), nil
	}
	p := b.sit("true")
	for whose, want := range map[string][]string{
		"":              {"claude:opus medium", "claude:sonnet medium", "codex:gpt-main medium", "codex:gpt-luna low"},
		"claude:sonnet": {"codex:gpt-main medium", "codex:gpt-luna low", "claude:opus medium", "claude:sonnet medium"},
	} {
		provider := &limitedRunner{models: len(want)}
		b.cfg.Runner = provider
		if _, err := p.Open(t.Context(), Seat{Role: "tester", Tries: whose}); err != nil {
			t.Fatal(err)
		}
		asked := provider.asked
		if whose == "" {
			slices.Sort(asked[:3]) // the big models favour no provider
		}
		if !slices.Equal(asked, want) {
			t.Errorf("trying the work of %q asked %q, want %q", whose, asked, want)
		}
	}
}
