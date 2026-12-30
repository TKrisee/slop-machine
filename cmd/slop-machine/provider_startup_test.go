package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/TKrisee/slop-machine/internal/mcpproxy"
	"github.com/TKrisee/slop-machine/internal/platform"
	"github.com/TKrisee/slop-machine/internal/remote"
	"github.com/TKrisee/slop-machine/internal/runner"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/update"
)

// A new computer often has neither CLI yet. The app is all there for it, says
// what to install, and goes on by itself once that is done.
func TestTheAppStartsWithoutACLIAndSeesALaterOne(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	bin, data := filepath.Join(root, "bin"), filepath.Join(root, "data")
	if err := errors.Join(os.Mkdir(bin, 0o700), os.Mkdir(data, 0o700)); err != nil {
		t.Fatal(err)
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	path := []string{bin, filepath.Dir(git)}
	if runtime.GOOS != "windows" { // where Git can be in one folder with the CLIs
		path[1] = "/usr/bin:/bin"
		if err := os.Symlink(git, filepath.Join(bin, "git")); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", strings.Join(path, string(os.PathListSeparator)))
	t.Setenv("CODEX_HOME", root)
	db, err := store.Open(filepath.Join(root, "state.sqlite3"), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	proxy := mcpproxy.New(mcpproxy.Config{})
	defer proxy.Close()
	providers := &providerRuntime{database: db, data: data}
	agents, err := openAgentRuns(t.Context(), providers, platform.New(platform.Config{}), nil, mcpBinding{proxy: proxy}, &update.Gate{},
		remote.Config{Version: "v1", Problem: func() string { return "" }, Listen: "127.0.0.1:0"})
	if err != nil {
		t.Fatal(err)
	}
	defer providers.Close()
	defer agents.computers.Close()
	if view := agents.computers.View(); len(view.Computers) != 1 {
		t.Fatalf("the page can't ask what this computer is: %+v", view)
	}
	why := providers.view(t.Context()).NoAgents
	if !strings.Contains(why, "Codex isn’t installed") || !strings.Contains(why, "codex/install.") || providers.noCLI() == "" {
		t.Fatalf("no agent can work, and it says %q", why)
	}
	if _, err := providers.resolve(t.Context(), runner.SessionOptions{Role: "lead", CWD: root}); err == nil || !strings.HasPrefix(err.Error(), why) || !strings.HasSuffix(err.Error(), "send your message again.") {
		t.Fatalf("the Lead's answer is %v", err)
	}

	fakeCLI(t, filepath.Join(bin, "codex"), `[ "$1" = --version ] && echo 'codex-cli 0.177.1' && exit
while read -r line; do
 id=${line#*'"id":'}
 id=${id%%[!0-9]*}
 result='{}'
 case "$line" in *'"account/read"'*) result=$(cat "$CODEX_HOME/account.json") ;; esac
 [ -n "$id" ] && printf '{"id":%s,"result":%s}\n' "$id" "$result"
done
`)
	works := make(chan bool, 1)
	go func() { works <- providers.ready(t.Context()) }()
	account := func(answer string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, "account.json"), []byte(answer), 0o600); err != nil {
			t.Fatal(err)
		}
		providers.refresh(t.Context())
	}
	account(`{"account":null,"requiresOpenaiAuth":true}`)
	why = providers.view(t.Context()).NoAgents
	if status := providers.account("codex").status; !status.Installed || status.Note != "" || !strings.Contains(why, "Nobody is signed in to Codex on") || !strings.Contains(why, "`codex login`") || providers.noCLI() != "" {
		t.Fatalf("%q, %+v", why, status)
	}
	select {
	case <-works:
		t.Fatal("waiting work begins, and fails, before anybody has signed in")
	case <-time.After(300 * time.Millisecond):
	}
	account(`{"account":{"type":"apiKey"},"requiresOpenaiAuth":true}`)
	if !<-works || providers.noAgents() != "" {
		t.Fatalf("somebody has signed in, and it says %q", providers.noAgents())
	}
}

func TestStartupReportsMissingAndOldProviderVersions(t *testing.T) {
	for _, test := range []struct {
		name, codex, claude           string
		wantCodex, wantClaude, noWork string
	}{
		{"missing Codex and old Claude", "", "2.1.247 (Claude Code)", "Install it with", "2.1.247 is too old", "Codex isn’t installed"},
		{"old Codex and missing Claude", "codex-cli 0.177.0", "", "0.177.0 is too old", "Install it with", "0.177.0 is too old"},
	} {
		t.Run(test.name, func(t *testing.T) {
			root, err := filepath.EvalSymlinks(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			bin := filepath.Join(root, "bin")
			if err := os.Mkdir(bin, 0700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", bin)
			for name, version := range map[string]string{"codex": test.codex, "claude": test.claude} {
				if version == "" {
					continue
				}
				fakeCLI(t, filepath.Join(bin, name), "[ \"$#\" = 1 ] && [ \"$1\" = --version ] || exit 99\nprintf '%s\\n' '"+version+"'\n")
			}
			db, err := store.Open(filepath.Join(root, "state.sqlite3"), nil)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			providers := &providerRuntime{database: db, data: root}
			discoverProviders(t.Context(), providers, "test", root)
			if why := providers.view(t.Context()).NoAgents; !strings.Contains(why, test.noWork) || len(providers.accounts(false)) != 0 {
				t.Fatalf("%q, %v", why, providers.accounts(false))
			}
			for name, want := range map[string]string{"codex": test.wantCodex, "claude": test.wantClaude} {
				value := providers.account(name).status
				if !strings.Contains(value.Note, want) || value.Installed && !strings.Contains(value.Note, map[string]string{"codex": runner.MinimumCodexVersion, "claude": runner.MinimumClaudeVersion}[name]) {
					t.Fatalf("unexpected %s startup note: %q", name, value.Note)
				}
				if value.Installed != strings.Contains(want, "too old") {
					t.Fatalf("unexpected %s installed flag: %v", name, value.Installed)
				}
			}
			if test.codex != "" && providers.account("codex").status.Version != "0.177.0" {
				t.Fatal("Codex version was lost")
			}
			if test.claude != "" && providers.account("claude").status.Version != "2.1.247" {
				t.Fatal("Claude version was lost")
			}
		})
	}
}
