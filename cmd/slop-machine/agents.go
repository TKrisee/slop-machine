package main

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/TKrisee/slop-machine/contract/schemas"
	"github.com/TKrisee/slop-machine/internal/backup"
	"github.com/TKrisee/slop-machine/internal/bench"
	"github.com/TKrisee/slop-machine/internal/checks"
	"github.com/TKrisee/slop-machine/internal/checkscratch"
	"github.com/TKrisee/slop-machine/internal/githubpr"
	"github.com/TKrisee/slop-machine/internal/mcpproxy"
	"github.com/TKrisee/slop-machine/internal/platform"
	"github.com/TKrisee/slop-machine/internal/project"
	"github.com/TKrisee/slop-machine/internal/release"
	"github.com/TKrisee/slop-machine/internal/remote"
	"github.com/TKrisee/slop-machine/internal/runner"
	"github.com/TKrisee/slop-machine/internal/server"
	"github.com/TKrisee/slop-machine/internal/skills"
	"github.com/TKrisee/slop-machine/internal/tools"
	"github.com/TKrisee/slop-machine/internal/update"
	"github.com/TKrisee/slop-machine/internal/workspace"
	"github.com/TKrisee/slop-machine/prompts"
)

type agentRuns struct {
	engine     *project.Engine
	workspaces *workspace.Manager
	computers  *remote.Computers
	bench      *bench.Config
	programs   *tools.Tools
	backups    *backup.Daily
	beginning  *backup.Beginning
}

type mcpBinding struct {
	proxy *mcpproxy.Proxy
	url   string
	pulls githubpr.Service
	// gitHub is the token of the operator's sign-in there.
	gitHub func(context.Context) (string, error)
}

// openAgentRuns discovers the providers into the app's provider runtime and
// starts the project engine on them. others is the connection to other
// computers, as far as it doesn't depend on the agents.
func openAgentRuns(ctx context.Context, providers *providerRuntime, platformRuntime *platform.Runtime, library *skills.Library, binding mcpBinding, gate *update.Gate, others remote.Config) (*agentRuns, error) {
	dataDirectory, database := providers.data, providers.database
	projects := filepath.Join(dataDirectory, "projects")
	if err := os.MkdirAll(projects, 0700); err != nil {
		return nil, err
	}
	// The TMPDIRs of checks and agent turns that a crash left go now.
	temp, err := checkscratch.Owner(dataDirectory)
	if err != nil {
		return nil, err
	}
	// So do the private files of its sessions.
	private := filepath.Join(dataDirectory, "private")
	if err := os.MkdirAll(private, 0700); err != nil {
		return nil, err
	}
	leftovers, err := fs.Glob(os.DirFS(private), runner.PrivatePrefix+"*")
	for _, name := range leftovers {
		err = errors.Join(err, os.RemoveAll(filepath.Join(private, name)))
	}
	if err != nil {
		return nil, err
	}
	discoverProviders(ctx, providers, temp, private)
	keepProviders := false
	defer func() {
		if !keepProviders {
			_ = providers.Close()
		}
	}()
	workspaces, err := workspace.New(filepath.Join(dataDirectory, "worktrees"))
	if err != nil {
		return nil, err
	}
	workspaces.Dropped = runner.ForgetSession
	if !slices.ContainsFunc(providers.providers, func(p *provider) bool { return p.cli != nil }) {
		return nil, errors.New("no installed provider passed its local startup probe")
	}
	programs, err := tools.Open(ctx, filepath.Join(dataDirectory, "tools"))
	if err != nil {
		return nil, err
	}
	programs.GitHub = binding.gitHub
	executor, err := checks.New(checks.Config{DataDir: filepath.Join(dataDirectory, "checks"), TempOwner: temp, Programs: filepath.Join(dataDirectory, "tools"), Private: private,
		GitTools: filepath.Join(dataDirectory, "unix-tools")})
	if err != nil {
		return nil, err
	}
	admit := func(path string) error {
		settings, err := database.Settings(ctx)
		if err != nil {
			return err
		}
		return platformRuntime.AdmitWork(path, settings.FreeFloorGB)
	}
	here := bench.Config{
		MCPProxy: binding.proxy, MCPProxyURL: binding.url, Store: database, Runner: providers, Checks: executor, Server: executor.Server, Workspaces: workspaces,
		Schemas: schemas.Files, Prompts: prompts.Files, Skills: library, CostPolicy: providers.costPolicy, Programs: programs,
	}
	others.Data, others.Bench, others.Accounts, others.Disk = dataDirectory, &here, providers.accounts, admit
	computers, err := remote.New(ctx, others)
	if err != nil {
		return nil, err
	}
	admitWork := func(path string) error {
		err := admit(path)
		for ; err != nil && checkscratch.Deleting() && ctx.Err() == nil; err = admit(path) { // what turns left behind still takes the space
			time.Sleep(100 * time.Millisecond)
		}
		return err
	}
	engine := project.New(project.Config{
		Config: here, Computers: computers,
		PullRequests: binding.pulls, ProgramsWriting: platform.ProgramsWriting, ProjectsDir: projects, CostUsage: providers.usageView,
		WorkActivity: platformRuntime.WorkActivity, AdmitWork: admitWork, Gate: gate, Release: release.New(database, workspaces, binding.pulls),
	})
	keepProviders = true
	app := backup.App{Version: server.Version, Store: database, Workspaces: workspaces, Data: dataDirectory, Install: programs.Install}
	return &agentRuns{engine: engine, workspaces: workspaces, computers: computers, bench: &here, programs: programs, backups: backup.NewDaily(app), beginning: &backup.Beginning{App: app, Context: ctx}}, nil
}
