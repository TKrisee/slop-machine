package bench

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/TKrisee/slop-machine/internal/checks"
	"github.com/TKrisee/slop-machine/internal/gittest"
	"github.com/TKrisee/slop-machine/internal/mcpproxy"
	"github.com/TKrisee/slop-machine/internal/platform"
)

// installer has one version of every program.
type installer struct {
	Programs
	done []string
}

func (*installer) Find(context.Context, string) (string, error)         { return "", nil }
func (*installer) Missing(context.Context, string) bool                 { return false }
func (i *installer) Allow(names ...string)                              { i.done = append(i.done, names...) }
func (*installer) Exact(_ context.Context, name string) (string, error) { return name + "@1", nil }
func (i *installer) Install(_ context.Context, name string) error {
	i.done = append(i.done, name)
	return nil
}

func (*installer) Unpacked(_ context.Context, from, key string, _ func(context.Context, string, string) (string, error), _ func(context.Context, string, string) error) (string, error) {
	return "/unpacked/" + key + "/" + from, nil
}

// The operator's own server starts as they set it up. One that the app gets has
// the limits of the agents' commands, gets what it runs with installed, and
// doesn't run in the operator's folder for the Lead.
func TestHowAServerStarts(t *testing.T) {
	b := newTestBench(t)
	t.Setenv("PATH", t.TempDir()) // nothing is installed
	var started, its []string
	var limits checks.Request
	b.cfg.Server = func(req checks.Request, argv, env []string) (*platform.Group, func(), error) {
		started, limits, its = argv, req, env
		return &platform.Group{}, func() {}, nil
	}
	folder := t.TempDir()
	start := func(role string, u mcpproxy.Upstream, command string) (*platform.Group, []string) {
		t.Helper()
		programs := &installer{}
		b.cfg.Programs, started, limits = programs, nil, checks.Request{}
		u.Program = b.cfg.ProgramFor
		cmd, _, _, err := b.cfg.process(b.project, role, folder)(t.Context(), u, command, []string{"--flag"}, []string{"REPOSITORY_KEY=theirs", "OTHER=1"})
		if err != nil {
			t.Fatal(err)
		}
		return cmd, programs.done
	}
	if cmd, _ := start("worker", mcpproxy.Upstream{}, "/their/own"); cmd != nil || started != nil {
		t.Errorf("their own server has limits: %q", started)
	}
	if cmd, _ := start("worker", mcpproxy.Upstream{}, "npm"); cmd != nil {
		t.Error("a program with the name of a list counts as a package")
	}
	idle := &Config{}
	if err := idle.provide(t.Context(), "no-such-program", idle.ProgramFor); err != nil {
		t.Errorf("without agents a server of the operator's own starts as it is: %v", err)
	}
	if cmd, _ := start("worker", mcpproxy.Upstream{Fenced: true}, "/their/own"); cmd == nil || !slices.Equal(started, []string{"/their/own", "--flag"}) || limits.Worktree != folder {
		t.Errorf("another computer's server: %q in %q", started, limits.Worktree)
	}
	for _, public := range []struct {
		role, command, in string
		argv, installed   []string
	}{
		{"worker", "npm:@example/one@1.2.3", folder, []string{"npx", "-y", "@example/one@1.2.3", "--flag"}, []string{"node", "node@1"}},
		{"lead", "pypi:two@4.5", "", []string{"uvx", "two@4.5", "--flag"}, []string{"uv", "uv@1"}},
		{"worker", "gitlab:customer/tools/sketch", folder, []string{"/unpacked/theirs/gitlab:customer/tools/sketch", "--flag"}, nil},
	} {
		if cmd, installed := start(public.role, mcpproxy.Upstream{}, public.command); cmd == nil || !slices.Equal(started, public.argv) || limits.Worktree != public.in ||
			limits.Cache == "" || !slices.Equal(installed, public.installed) {
			t.Errorf("%s: %q in %q, installed %q", public.command, started, limits.Worktree, installed)
		}
		if gets := slices.Contains(its, "REPOSITORY_KEY=theirs"); gets != (public.installed != nil) || !slices.Contains(its, "OTHER=1") {
			t.Errorf("%s gets %q", public.command, its)
		}
	}
}

// A build that was cut off is in the way of the next one.
func TestAServersFirstStartBeginsAnew(t *testing.T) {
	b := newTestBench(t)
	b.cfg.Programs = &installer{}
	var cache string
	b.cfg.Server = func(req checks.Request, _, _ []string) (*platform.Group, func(), error) {
		cache = req.Cache
		return &platform.Group{}, func() {}, os.MkdirAll(req.Cache, 0o700)
	}
	start := func(command string) (ready func()) {
		t.Helper()
		_, ready, _, err := b.cfg.process(b.project, "worker", t.TempDir())(t.Context(), mcpproxy.Upstream{Program: b.cfg.ProgramFor}, command, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return ready
	}
	left := func() bool {
		_, err := os.Stat(filepath.Join(cache, "half"))
		return err == nil
	}
	start("npm:one@1")
	one := cache
	gittest.Write(t, cache, "half", "built")
	if start("npm:other@1"); cache == one {
		t.Error("two servers share a cache")
	}
	ready := start("npm:one@1")
	if cache != one || left() {
		t.Error("it began with what the first start left")
	}
	gittest.Write(t, cache, "half", "built")
	ready()
	if start("npm:one@1"); !left() {
		t.Error("it is downloaded again")
	}
}
