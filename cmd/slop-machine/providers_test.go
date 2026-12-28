package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/TKrisee/slop-machine/internal/link"
	"github.com/TKrisee/slop-machine/internal/runner"
	"github.com/TKrisee/slop-machine/internal/shell/shelltest"
	"github.com/TKrisee/slop-machine/internal/store"
)

// fakeCLI writes a shell script that stands in for a provider's CLI.
func fakeCLI(t *testing.T, path, script string) string {
	t.Helper()
	path, err := shelltest.Program(path, script)
	if err != nil {
		t.Fatal(err)
	}
	return path
}

// readFakeClaude reads a Claude Code that gives these answers to initialize
// and get_usage.
func readFakeClaude(t *testing.T, about, usage string) account {
	t.Helper()
	answer := func(id, response string) string {
		return `{"type":"control_response","response":{"subtype":"success","request_id":"` + id + `","response":` + strings.ReplaceAll(response, "\n", "") + `}}` + "\n"
	}
	path := fakeCLI(t, filepath.Join(t.TempDir(), "claude"), "[ \"$1\" = --version ] && echo '2.1.353 (Claude Code)' && exit\ncat >/dev/null\ncat <<'EOF'\n"+
		answer("account", about)+answer("usage", usage)+"EOF\n")
	claude, err := runner.NewClaude(t.Context(), runner.Config{Executable: path})
	if err != nil {
		t.Fatal(err)
	}
	var got account
	readClaude(t.Context(), claude, &got)
	return got
}

const claudeModels = `{"models":[
 {"value":"default","resolvedModel":"claude-opus-5-6","displayName":"Default (recommended)","supportedEffortLevels":["low","high"]},
 {"value":"opus","resolvedModel":"claude-opus-5-6","displayName":"Opus 5.6","supportedEffortLevels":["low","high"]},
 {"value":"claude-opus-4-8","resolvedModel":"claude-opus-4-8","displayName":"Opus 4.8","supportedEffortLevels":["low","high"]}],
 "account":{"subscriptionType":"Claude Pro","email":"Owner@example.com","organization":"Example"}}`

func TestClaudeReportsItsModelsAndUsage(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	reset, measured := now.Add(time.Hour).Format(time.RFC3339), now.Add(-time.Minute).Format(time.RFC3339)
	limits := func(five, extra string) string {
		return `{"rate_limits":{"five_hour":{"utilization":` + five + `,"resets_at":"` + reset + `"},"seven_day":{"utilization":39,"resets_at":null},
 "seven_day_opus":null,"extra_usage":{"is_enabled":` + extra + `},"seven_day_breakdown":{"as_of":"` + measured + `"}}}`
	}
	got := readFakeClaude(t, claudeModels, limits("43", "false"))
	if got.who != (link.Account{ID: "owner@example.com", Workspace: "Example"}) || got.status.Account != "owner@example.com" {
		t.Fatalf("account: %+v", got.who)
	}
	if len(got.status.Models) != 1 || got.status.Models[0].ID != "opus" || got.status.Models[0].Label != "Opus 5.6" ||
		len(got.status.Models[0].Efforts) != 2 || got.status.SignInState != "signed_in" {
		t.Fatalf("account: %+v", got.status)
	}
	if len(got.windows) != 2 || got.windows[0] != (store.UsageWindow{Name: "5 h", UsedPct: 43, ResetsAt: reset}) ||
		got.windows[1] != (store.UsageWindow{Name: "week", UsedPct: 39}) || got.blocked || !got.at.Equal(now.Add(-time.Minute)) {
		t.Fatalf("usage: %+v", got)
	}
	// A full window stops the account, unless it may use paid extra usage.
	if got := readFakeClaude(t, claudeModels, limits("100", "false")); !got.blocked {
		t.Fatal("a used-up account isn't blocked")
	}
	if got := readFakeClaude(t, claudeModels, limits("100", "true")); got.blocked {
		t.Fatal("an account with extra usage is blocked")
	}
}

func TestClaudeWithoutASubscription(t *testing.T) {
	out := readFakeClaude(t, `{"models":[],"account":{"tokenSource":"none"}}`, `{"rate_limits":null}`)
	if out.status.SignInState != "signed_out" || out.windows != nil || !out.at.IsZero() {
		t.Fatalf("signed out: %+v", out)
	}
	key := readFakeClaude(t, `{"models":[],"account":{"tokenSource":"none","apiKeySource":"ANTHROPIC_API_KEY"}}`, `{"rate_limits":null}`)
	if key.status.SignInState != "signed_in" || key.who.ID != anAPIKey || key.fresh() {
		t.Fatalf("API key: %+v", key)
	}
}

func TestASubscriptionGoesBeforeAKey(t *testing.T) {
	t.Setenv("ANTHROPIC_API_KEY", "made-up")
	signedIn := filepath.Join(t.TempDir(), "signed-in")
	if err := os.WriteFile(signedIn, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	path := fakeCLI(t, filepath.Join(t.TempDir(), "claude"), `[ "$1" = --version ] && echo '2.1.353 (Claude Code)' && exit
cat >/dev/null
token=none
[ -e '`+signedIn+`' ] && token=claude.ai
account='"tokenSource":"none"'
[ $token = claude.ai ] && account='"subscriptionType":"Claude Pro"'
[ -n "$ANTHROPIC_API_KEY" ] && account='"tokenSource":"'$token'","apiKeySource":"ANTHROPIC_API_KEY"'
echo '{"type":"control_response","response":{"subtype":"success","request_id":"account","response":{"models":[],"account":{'"$account"'}}}}'
`)
	claude, err := runner.NewClaude(t.Context(), runner.Config{Executable: path})
	if err != nil {
		t.Fatal(err)
	}
	var got account
	for range 2 {
		if readClaude(t.Context(), claude, &got); got.status.SignInState != "signed_in" || got.status.Note != "" {
			t.Fatalf("with a subscription and a key: %+v", got.status)
		}
	}
	if err := os.Remove(signedIn); err != nil {
		t.Fatal(err)
	}
	got.windows, got.blocked, got.at = []store.UsageWindow{{Name: "week", UsedPct: 100}}, true, time.Now()
	if readClaude(t.Context(), claude, &got); got.status.SignInState != "signed_in" || !strings.Contains(got.status.Note, "each use costs money") || got.windows != nil || got.blocked || got.fresh() {
		t.Fatalf("with only the key left: %+v", got)
	}
}

// With a key beside a subscription Claude Code is asked twice. When there is no
// time for that, its first answer counts.
func TestASlowSecondAnswerLosesNoModels(t *testing.T) {
	path := fakeCLI(t, filepath.Join(t.TempDir(), "claude"), `[ "$1" = --version ] && echo '2.1.353 (Claude Code)' && exit
cat >/dev/null
[ -z "$ANTHROPIC_API_KEY" ] && exit 1
echo '{"type":"control_response","response":{"subtype":"success","request_id":"account","response":{"models":[{"value":"opus","resolvedModel":"claude-opus-5-6","displayName":"Opus"}],"account":{"tokenSource":"claude.ai","apiKeySource":"ANTHROPIC_API_KEY"}}}}'
`)
	t.Setenv("ANTHROPIC_API_KEY", "made-up")
	claude, err := runner.NewClaude(t.Context(), runner.Config{Executable: path})
	if err != nil {
		t.Fatal(err)
	}
	var got account
	if readClaude(t.Context(), claude, &got); len(got.status.Models) != 1 || got.status.Note != "" {
		t.Fatalf("%+v", got.status)
	}
}

func TestOpenPagesHearOfASignIn(t *testing.T) {
	p := runtimeWith(t, both(10, 10))
	p.providers[0].read = func(_ context.Context, _ providerCLI, a *account) { a.status.Note = "Signed in" }
	before, err := p.database.Sequence(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	for range 2 { // the second finds nothing new
		p.refresh(t.Context())
	}
	events, err := p.database.Events(t.Context(), before, 10)
	if err != nil || len(events) != 1 || events[0].Type != "settings.updated" {
		t.Fatalf("%+v, %v", events, err)
	}
}

func TestCodexReportsItsModelsAndUsage(t *testing.T) {
	reset := time.Now().Add(time.Hour).Unix()
	path := fakeCLI(t, filepath.Join(t.TempDir(), "codex"), `[ "$1" = --version ] && echo 'codex-cli 0.177.1' && exit
while read -r line; do
 id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
 case "$line" in
 *'"account/read"'*) result='{"account":null,"requiresOpenaiAuth":true}' ;;
 *'"model/list"'*) result='{"data":[{"model":"new","displayName":"New","isDefault":true,"supportedReasoningEfforts":[{"reasoningEffort":"low"},{"reasoningEffort":"high"}]},{"model":"secret","hidden":true}]}' ;;
 *'"account/rateLimits/read"'*) result='{"ordinaryUsageAllowed":false,"rateLimits":{"primary":{"usedPercent":27,"windowDurationMins":300},"secondary":{"usedPercent":100,"windowDurationMins":10080,"resetsAt":`+strconv.FormatInt(reset, 10)+`}}}' ;;
 *) result='{}' ;;
 esac
 [ -n "$id" ] && printf '{"id":%s,"result":%s}\n' "$id" "$result"
done
`)
	codex, err := runner.NewCodex(t.Context(), runner.Config{Executable: path})
	if err != nil {
		t.Fatal(err)
	}
	defer codex.Close()
	var got account
	readCodex(t.Context(), codex, &got)
	if len(got.status.Models) != 1 || got.status.Models[0].ID != "new" || !got.status.Models[0].IsDefault || len(got.status.Models[0].Efforts) != 2 ||
		got.status.SignInState != "signed_out" {
		t.Fatalf("account: %+v", got.status)
	}
	if len(got.windows) != 2 || got.windows[0] != (store.UsageWindow{Name: "5 h", UsedPct: 27}) || got.windows[1].Name != "week" ||
		got.windows[1].ResetsAt != time.Unix(reset, 0).UTC().Format(time.RFC3339) || !got.blocked || !got.fresh() {
		t.Fatalf("usage: %+v", got)
	}
}

// An app server keeps the account that it was started with.
func TestCodexIsStartedAgainAfterASignIn(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	signIn := func(account string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(home, "auth.json"), []byte(account), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(filepath.Join(home, "auth.json"), time.Time{}, time.Now().Add(time.Duration(len(account))*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	signIn("me@private.example")
	path := fakeCLI(t, filepath.Join(t.TempDir(), "codex"), `[ "$1" = --version ] && echo 'codex-cli 0.177.1' && exit
account=$(cat "$CODEX_HOME/auth.json")
while read -r line; do
 id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
 result='"result":{}'
 case "$line" in
 *'"account/read"'*) result='"result":{"account":{"type":"apiKey"},"requiresOpenaiAuth":true}'
  [ "$account" = silent ] && result='"error":{"code":-1,"message":"later"}'
  [ "${account#*@}" != "$account" ] && result='"result":{"account":{"type":"chatgpt","email":"'$account'"},"workspaceRouting":{"chatgptAccountId":"w1"}}' ;;
 *'"account/rateLimits/read"'*) [ -e "$CODEX_HOME/refused" ] && [ "$(cat "$CODEX_HOME/refused")" = "$account" ] && result='"error":{"code":-32603,"message":"failed to fetch: 401 Unauthorized"}' ;;
 *'"config/read"'*) result='"result":{"config":{}}' ;;
 *'"thread/start"'*) result='"result":{"thread":{"id":"t1"}}' ;;
 esac
 [ -n "$id" ] && printf '{"id":%s,%s}\n' "$id" "$result"
done
`)
	t.Setenv("PATH", filepath.Dir(path)+string(os.PathListSeparator)+os.Getenv("PATH"))
	p := runtimeWith(t, nil)
	discoverProviders(t.Context(), p, "test", t.TempDir())
	t.Cleanup(func() { _ = p.Close() })
	first, _ := p.at("codex")
	if who := p.accounts(false)["codex"]; who != (link.Account{ID: "me@private.example", Workspace: "w1"}) || p.account("codex").status.Account != who.ID {
		t.Fatalf("%+v", who)
	}
	session, err := first.Open(t.Context(), runner.SessionOptions{CWD: t.TempDir(), Role: "worker"})
	if err != nil {
		t.Fatal(err)
	}

	signIn("Owner@company.example")
	p.refresh(t.Context())
	now, who := p.at("codex")
	if now == first || who.ID != "owner@company.example" {
		t.Fatalf("it goes on with %+v", who)
	}
	time.Sleep(1200 * time.Millisecond)
	if !first.Available() {
		t.Fatal("an agent at work lost its server")
	}
	if err := session.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	for end := time.Now().Add(10 * time.Second); first.Available(); time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the old server stays")
		}
	}

	// Codex writes the file itself when it renews its key.
	if err := os.Chtimes(filepath.Join(home, "auth.json"), time.Time{}, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	p.refresh(t.Context())
	if still, _ := p.at("codex"); still != now {
		t.Fatal("the same account got another server")
	}
	// A sign-in that is over is said, and nothing else can be done about it.
	if err := os.WriteFile(filepath.Join(home, "refused"), []byte("Owner@company.example"), 0o600); err != nil {
		t.Fatal(err)
	}
	p.refresh(t.Context())
	if still, _ := p.at("codex"); still != now || !strings.Contains(p.account("codex").status.Note, "codex login") {
		t.Fatalf("%+v", p.account("codex").status)
	}
	// Another key looks like the same account.
	signIn("key")
	p.refresh(t.Context())
	first, _ = p.at("codex")
	signIn("key 2")
	p.refresh(t.Context())
	now, who = p.at("codex")
	if now == first || who.ID != anAPIKey {
		t.Fatalf("it goes on with the old key: %+v", who)
	}
	// A server that has stopped doesn't stay away, and its account isn't taken for the new one's.
	signIn("silent")
	if err := now.Close(); err != nil {
		t.Fatal(err)
	}
	p.refresh(t.Context())
	again, who := p.at("codex")
	if again == now || !again.Available() || who.ID != "" || p.account("codex").status.Note != "" {
		t.Fatalf("%+v", p.account("codex"))
	}
}

func TestASignOutCountsOnlyWhenItLasts(t *testing.T) {
	p := runtimeWith(t, both(10, 10))
	codex := p.provider("codex")
	codex.state.status.SignInState = "signed_in"
	codex.read = func(_ context.Context, _ providerCLI, a *account) { a.status.SignInState = "signed_out" }
	for _, want := range []string{"signed_in", "signed_in", "signed_out"} {
		if want == "signed_out" {
			codex.out = codex.out.Add(-2 * time.Minute)
		}
		if p.refresh(t.Context()); p.account("codex").status.SignInState != want {
			t.Fatalf("not %s: %+v", want, p.account("codex").status)
		}
	}
}

// working is a CLI whose agents end their turns at once.
type working struct{ stubCLI }

func (working) Open(context.Context, runner.SessionOptions) (runner.Channel, error) {
	return atOnce{}, nil
}

type atOnce struct{}

func (atOnce) Close(context.Context) error { return nil }

func (atOnce) Start(context.Context, runner.TurnOptions) (*runner.Turn, error) {
	turn, send := runner.NewTurn(nil, nil)
	send(runner.Event{Kind: runner.EventEnd, Outcome: runner.OutcomeCompleted})
	return turn, nil
}

func TestALeadGoesOnWithTheNewAccount(t *testing.T) {
	p := runtimeWith(t, both(10, 10))
	for _, provider := range p.providers {
		provider.cli = working{}
	}
	for role, want := range map[string]error{"lead": runner.ErrChannelPolicyChanged, "worker": nil} {
		opts, err := p.resolve(t.Context(), runner.SessionOptions{Role: role, Provider: "codex", Model: "astra", Effort: "low", CWD: t.TempDir()})
		if err != nil {
			t.Fatal(err)
		}
		channel, err := p.Open(t.Context(), opts)
		if err != nil {
			t.Fatal(err)
		}
		p.provider(opts.Provider).state.who = link.Account{ID: role + "@example.com"}
		if _, err := channel.Start(t.Context(), runner.TurnOptions{}); !errors.Is(err, want) {
			t.Fatalf("%s: %v", role, err)
		}
	}
}

func TestRuntimeWithoutAgentRunsReportsStorageButNoProviders(t *testing.T) {
	p := runtimeWith(t, nil)
	if err := os.WriteFile(filepath.Join(p.data, "blob"), make([]byte, 1<<20), 0o600); err != nil {
		t.Fatal(err)
	}
	p.measureStorage(t.Context())
	view := p.view(t.Context())
	if view.Providers != nil || view.Usage == nil || len(view.Usage) != 0 || view.Storage.AppDataGB < 0.001 {
		t.Fatalf("view before provider discovery: %+v", view)
	}
}
