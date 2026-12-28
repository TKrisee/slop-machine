package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/TKrisee/slop-machine/internal/link"
	"github.com/TKrisee/slop-machine/internal/platform"
	"github.com/TKrisee/slop-machine/internal/runner"
	"github.com/TKrisee/slop-machine/internal/store"
)

// providerRuntime is the operator's CLIs, for the app the one runner.Runner.
type providerRuntime struct {
	database  *store.Store
	data      string
	providers []*provider // empty until discoverProviders ran
	reading   sync.Mutex  // one refresh at a time
	asked     time.Time   // when the last one ended
	mu        sync.RWMutex
	storage   store.Storage
}

// provider is one of the operator's CLIs.
type provider struct {
	name string
	read func(context.Context, providerCLI, *account)
	// start starts the CLI again, when it is one that runs all the time.
	start  func(context.Context) (providerCLI, error)
	signIn string    // runner.CodexSignIn when it was started, or looked at since
	out    time.Time // when it was first seen to be signed out

	// Guarded by providerRuntime.mu. Only a refresh changes them.
	cli   providerCLI // nil when its startup check failed
	state account
}

type providerCLI interface {
	runner.Runner
	Available() bool
	Version() string
}

// account is what a provider's CLI last said about itself and its usage.
type account struct {
	status  store.ProviderStatus
	who     link.Account
	refused bool // the provider doesn't take its sign-in any more
	windows []store.UsageWindow
	blocked bool      // the account takes no turn until a window resets
	at      time.Time // when the usage was measured
}

// fresh reports whether the usage still counts: for five minutes, and until
// one of its windows resets.
func (a account) fresh() bool {
	now := time.Now()
	return now.Sub(a.at) < 5*time.Minute && !slices.ContainsFunc(a.windows, func(window store.UsageWindow) bool {
		reset, err := time.Parse(time.RFC3339, window.ResetsAt)
		return err == nil && !reset.After(now)
	})
}

func (a account) atReserve(reserve int) bool {
	return a.fresh() && (a.blocked || a.used() >= float64(100-reserve))
}

// used is the percentage used of the fullest window.
func (a account) used() float64 {
	used := 0.0
	for _, window := range a.windows {
		used = max(used, window.UsedPct)
	}
	return used
}

// discoverProviders checks the installed CLIs and reads their accounts. Until
// it runs, p only measures storage and reports no providers.
func discoverProviders(ctx context.Context, p *providerRuntime, temp, private string) {
	config := runner.Config{TempOwner: temp, Private: private}
	signIn := runner.CodexSignIn()
	start := func(ctx context.Context) (providerCLI, error) { return runner.NewCodex(ctx, config) }
	codex, codexErr := start(ctx)
	p.add("codex", "Codex", runner.MinimumCodexVersion, codex, codexErr, func(ctx context.Context, cli providerCLI, a *account) { readCodex(ctx, cli.(*runner.Codex), a) })
	server := p.provider("codex")
	server.start, server.signIn = start, signIn
	claude, claudeErr := runner.NewClaude(ctx, config)
	p.add("claude", "Claude Code", runner.MinimumClaudeVersion, claude, claudeErr, func(ctx context.Context, cli providerCLI, a *account) { readClaude(ctx, cli.(*runner.Claude), a) })
	p.refresh(ctx)
}

func (p *providerRuntime) add(name, label, minimum string, cli providerCLI, err error, read func(context.Context, providerCLI, *account)) {
	status := store.ProviderStatus{Provider: name, Installed: !errors.Is(err, exec.ErrNotFound), SignInState: "unknown"}
	var version *runner.ProviderVersionError
	switch {
	case err == nil:
		status.Version = cli.Version()
	case !status.Installed:
		status.Note = fmt.Sprintf("%s is missing from PATH. Install %s %s or newer and restart Slop Machine.", label, name, minimum)
	case errors.As(err, &version):
		status.Version, status.Note = version.Version, version.Error()
	case errors.Is(err, runner.ErrClaudeFromNPM):
		status.Note = err.Error()
	default:
		status.Note = label + " did not pass startup checks. Check the installed CLI and restart Slop Machine."
	}
	if err != nil {
		cli = nil
		slog.Warn(status.Note)
	}
	p.providers = append(p.providers, &provider{name: name, cli: cli, read: read, state: account{status: status}})
}

// refresh asks every provider's CLI for its account. What a CLI doesn't
// answer in time stays as it was.
func (p *providerRuntime) refresh(ctx context.Context) { p.refreshAfter(ctx, 0) }

// refreshAfter does so when the last time is longer ago than that.
func (p *providerRuntime) refreshAfter(ctx context.Context, old time.Duration) {
	p.reading.Lock()
	defer p.reading.Unlock()
	if time.Since(p.asked) < old {
		return
	}
	defer func() { p.asked = time.Now() }()
	ctx, cancel := context.WithTimeout(ctx, 8*time.Second)
	defer cancel()
	var group sync.WaitGroup
	var changed atomic.Bool
	for _, provider := range p.providers {
		if provider.cli == nil {
			continue
		}
		group.Go(func() {
			before := p.account(provider.name)
			next := before
			if provider.cli.Available() {
				provider.read(ctx, provider.cli, &next)
			} else {
				next.status.Note = "The CLI stopped. Restart Slop Machine."
			}
			cli := provider.renewed(ctx, &next)
			// To sign in with another account one signs out first. Until that has
			// lasted, nobody else is told, or work would be planned without it.
			switch {
			case before.status.SignInState != signInState(true) || next.status.SignInState != signInState(false):
				provider.out = time.Time{}
			case provider.out.IsZero():
				provider.out = time.Now()
				next = before
			case time.Since(provider.out) < 2*time.Minute:
				next = before
			}
			p.mu.Lock()
			defer p.mu.Unlock()
			if !reflect.DeepEqual(next.status, provider.state.status) {
				changed.Store(true)
			}
			provider.cli, provider.state = cli, next
		})
	}
	group.Wait()
	if changed.Load() {
		p.tell()
	}
}

// renewed is the CLI to go on with. One that runs all the time keeps the account
// it was started with, so after a sign-in, or when the provider refuses that
// account or the CLI has stopped, a new one is asked. It takes the other's place
// unless it says the same. Agents at work finish with the old one.
func (p *provider) renewed(ctx context.Context, now *account) providerCLI {
	signIn, runs := runner.CodexSignIn(), p.cli.Available()
	if p.start == nil || runs && !now.refused && signIn == p.signIn {
		return p.cli
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 8*time.Second) // asking the old one can have taken all the time
	defer cancel()
	fresh, err := p.start(ctx)
	if err != nil {
		slog.Warn("could not start a CLI again", "provider", p.name, "error", err)
		return p.cli
	}
	next := account{status: now.status}
	next.status.SignInState, next.status.Account, next.status.Note, next.status.Version = "", "", "", fresh.Version()
	p.read(ctx, fresh, &next)
	answered := next.status.SignInState != ""
	if answered {
		p.signIn = signIn
	}
	same := next.status.SignInState == now.status.SignInState && next.who.Same(now.who) && next.who.ID != anAPIKey && next.who.ID != unnamed
	if runs && (!answered || same && (next.refused || !now.refused)) {
		_ = fresh.Close()
		return p.cli
	}
	if !answered {
		next.status.SignInState = "unknown"
	}
	slog.Info("a CLI was started again for its sign-in", "provider", p.name)
	if old, ok := p.cli.(*runner.Codex); ok {
		old.Retire()
	}
	*now = next
	return fresh
}

// accounts are the ones that the providers which are signed in here work with.
// now asks the CLIs first, unless that was just done.
func (p *providerRuntime) accounts(now bool) map[string]link.Account {
	if now {
		p.refreshAfter(context.Background(), 5*time.Second)
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	accounts := map[string]link.Account{}
	for _, provider := range p.providers {
		if provider.cli != nil && provider.state.status.SignInState != signInState(false) {
			accounts[provider.name] = provider.state.who
		}
	}
	return accounts
}

// tell has open pages show what changed here: they get it with the settings.
func (p *providerRuntime) tell() {
	if _, err := p.database.UpdateSettingsWithCatalog(context.Background(), store.SettingsPatch{}, nil); err != nil {
		slog.Warn("open pages show an old state of the accounts and the storage", "error", err)
	}
}

func (p *providerRuntime) provider(name string) *provider {
	for _, provider := range p.providers {
		if provider.name == name {
			return provider
		}
	}
	return nil
}

func (p *providerRuntime) account(name string) account {
	p.mu.RLock()
	defer p.mu.RUnlock()
	return p.provider(name).state
}

// monitor keeps the accounts and the storage numbers current.
func (p *providerRuntime) monitor(ctx context.Context) {
	accounts := time.NewTicker(time.Minute)
	defer accounts.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-accounts.C:
			p.refresh(ctx)
		}
	}
}

// Open has the provider that resolve picks open a session.
func (p *providerRuntime) Open(ctx context.Context, opts runner.SessionOptions) (runner.Channel, error) {
	opts, err := p.resolve(ctx, opts)
	if err != nil {
		return nil, err
	}
	cli, who := p.at(opts.Provider)
	channel, err := cli.Open(ctx, opts)
	if err != nil {
		return nil, err
	}
	return runner.Routed(channel, opts, func(ctx context.Context, bound runner.SessionOptions) error {
		// A Lead's session can stay open for days.
		if now, account := p.at(bound.Provider); isLead(bound) && (now != cli || !account.Same(who)) {
			return runner.ErrChannelPolicyChanged
		}
		return p.validate(ctx, bound)
	}), nil
}

// at is a provider's CLI and the account it works with.
func (p *providerRuntime) at(name string) (providerCLI, link.Account) {
	p.mu.RLock()
	defer p.mu.RUnlock()
	provider := p.provider(name)
	return provider.cli, provider.state.who
}

func (p *providerRuntime) Close() (err error) {
	for _, provider := range p.providers {
		if provider.cli != nil {
			err = errors.Join(err, provider.cli.Close())
		}
	}
	return err
}

func (p *providerRuntime) view(ctx context.Context) store.RuntimeView {
	settings, _ := p.database.Settings(ctx)
	p.mu.RLock()
	storage := p.storage
	p.mu.RUnlock()
	return store.RuntimeView{Storage: storageAtVolume(storage, p.data, settings.FreeFloorGB), Providers: p.catalog(), Usage: p.usageView(ctx)}
}

// catalog is each provider's status with the models it offers.
func (p *providerRuntime) catalog() []store.ProviderStatus {
	var catalog []store.ProviderStatus
	for _, provider := range p.providers {
		catalog = append(catalog, p.account(provider.name).status)
	}
	return catalog
}

func (p *providerRuntime) usageView(ctx context.Context) []store.ProviderUsage {
	usage := []store.ProviderUsage{}
	settings, err := p.database.Settings(ctx)
	if err != nil {
		return usage
	}
	for _, provider := range p.providers {
		account, reserve := p.account(provider.name), settings.ReservePct[provider.name]
		view := store.ProviderUsage{Provider: provider.name, Windows: []store.UsageWindow{}, ReservePct: reserve,
			Fresh: account.fresh(), AtReserve: account.atReserve(reserve)}
		if !account.at.IsZero() {
			view.Windows = append(view.Windows, account.windows...)
			view.ObservedAt = account.at.UTC().Format(time.RFC3339)
		}
		usage = append(usage, view)
	}
	return usage
}

// watchStorage measures the app's data now and then. The working copies can have
// hundreds of thousands of files, so it takes a while.
func (p *providerRuntime) watchStorage(ctx context.Context) {
	for ctx.Err() == nil {
		p.measureStorage(ctx)
		select {
		case <-ctx.Done():
		case <-time.After(30 * time.Minute):
		}
	}
}

func (p *providerRuntime) measureStorage(ctx context.Context) {
	var appBytes int64
	_ = filepath.WalkDir(p.data, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if d.Type().IsRegular() {
			info, err := d.Info()
			if err != nil {
				return nil
			}
			appBytes += info.Size()
		}
		return nil
	})
	if ctx.Err() != nil {
		return
	}
	p.mu.Lock()
	p.storage = store.Storage{AppDataGB: float64(appBytes) / 1e9}
	p.mu.Unlock()
	p.tell()
}

func storageAtVolume(storage store.Storage, path string, floor *int) store.Storage {
	usage, err := platform.Disk(path)
	if err != nil {
		return storage
	}
	usage = usage.WithFreeFloor(floor)
	storage.FreeGB = float64(usage.Free) / float64(platform.GB)
	effective := float64(usage.Floor) / float64(platform.GB)
	atFloor := usage.Free < usage.Floor
	storage.FreeFloorGB, storage.AtFreeFloor = &effective, &atFloor
	return storage
}
