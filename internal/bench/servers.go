package bench

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/TKrisee/slop-machine/internal/checks"
	"github.com/TKrisee/slop-machine/internal/checkscratch"
	"github.com/TKrisee/slop-machine/internal/mcpproxy"
	"github.com/TKrisee/slop-machine/internal/platform"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/tools"
)

// lists are the public lists of packages with servers. A server's command can
// name one of those in place of a program, as in npm:@playwright/mcp@0.0.88.
// Each has the command that gets a package and starts it.
var lists = map[string][]string{"npm": {"npx", "-y"}, "pypi": {"uvx"}}

// runners are the programs with the commands that do that.
var runners = map[string]string{"npx": "node", "npm": "node", "uvx": "uv", "bunx": "bun"}

// unpack is what starts a server, and whether the app downloads that by itself.
func unpack(command string, args []string) (string, []string, bool) {
	list, name, found := strings.Cut(command, ":")
	get := lists[list]
	if !found || get == nil {
		return command, args, tools.FromRepository(command)
	}
	return get[0], slices.Concat(get[1:], []string{name}, args), true
}

// ProgramFor is the program that a server's command needs, in the version that all
// of the customer's computers get. The yes to the server is the yes to it.
func (c *Config) ProgramFor(ctx context.Context, command string) (string, error) {
	command, _, _ = unpack(command, nil)
	program := cmp.Or(runners[command], command)
	exact, err := c.Programs.Exact(ctx, program)
	if err == nil {
		c.Programs.Allow(program)
	}
	return exact, err
}

// provide installs what a server's command needs, unless that is here.
func (c *Config) provide(ctx context.Context, command string, exact func(context.Context, string) (string, error)) error {
	if _, err := exec.LookPath(command); err == nil || exact == nil || c.Programs == nil || strings.ContainsAny(command, `/\`) {
		return nil
	}
	_, err := lasting(ctx, func(ctx context.Context) (string, error) {
		program, err := exact(ctx, command)
		if err == nil {
			err = c.Programs.Install(ctx, program)
		}
		return program, err
	})
	return err
}

// lasting gets a program that whoever gives up on it finds there later.
func lasting(ctx context.Context, get func(context.Context) (string, error)) (string, error) {
	var program string
	over := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Minute)
		defer cancel()
		var err error
		program, err = get(ctx)
		over <- err
	}()
	select {
	case err := <-over:
		return program, err
	case <-ctx.Done():
		return "", ctx.Err()
	}
}

// process makes the processes of a session's command servers. The operator's own
// start as they are. One that the app downloads by itself, or that another
// computer has it start, can do no more here than the commands of an agent, and
// for the Lead, whose folder is the operator's, it runs in one of its own.
func (c *Config) process(projectID, role, folder string) func(context.Context, mcpproxy.Upstream, string, []string, []string) (*platform.Group, func(), func(), error) {
	if role == "lead" {
		folder = ""
	}
	return func(ctx context.Context, u mcpproxy.Upstream, command string, args, env []string) (*platform.Group, func(), func(), error) {
		server := strings.Join(append([]string{command}, args...), " ")
		command, args, public := unpack(command, args)
		if c.Server == nil && (public || u.Fenced) {
			return nil, nil, nil, errors.New("agents can't work on this computer now, see Settings > Agents")
		}
		var err error
		if tools.FromRepository(command) {
			from, key := command, ""
			env = slices.DeleteFunc(env, func(one string) bool {
				value, its := strings.CutPrefix(one, tools.RepositoryKey+"=")
				if its {
					key = value
				}
				return its
			})
			command, err = lasting(ctx, func(ctx context.Context) (string, error) {
				return c.Programs.Unpacked(ctx, from, key, u.Release, u.Fetch)
			})
		} else {
			err = c.provide(ctx, command, u.Program)
		}
		if err != nil || !public && !u.Fenced {
			return nil, nil, nil, err
		}
		// What a first start left half done, such as a build, can break every one
		// after it. So a server has a cache of its own, which begins anew until the
		// server has started once.
		cache, err := c.Workspaces.CacheFolder(projectID, server)
		if err != nil {
			return nil, nil, nil, err
		}
		mark := filepath.Join(cache, "started")
		if _, missing := os.Stat(mark); missing != nil {
			err = checkscratch.RemoveAll(cache)
		}
		req := checks.Request{Worktree: folder, Cache: cache}
		if err := errors.Join(err, c.currentAccess(ctx, projectID, &req)); err != nil {
			return nil, nil, nil, err
		}
		group, done, err := c.Server(req, append([]string{command}, args...), env)
		return group, func() {
			if err := os.WriteFile(mark, nil, 0o600); err != nil {
				slog.Warn("an MCP server is downloaded again at its next start", "error", err)
			}
		}, done, err
	}
}

// ServersElsewhere are the project's servers for a member that works in a part's
// folder on another computer, where everyone has a worker's: a session with the
// web servers, or nil without any, and the command servers, which run there. waits
// holds their calls as those of an agent here.
func (c *Config) ServersElsewhere(ctx context.Context, projectID, member string, waits *mcpproxy.Background) (web *mcpproxy.Session, names []string, commands mcpproxy.Scope, err error) {
	records, _, err := c.Store.MCPRuntimeCatalog(ctx, projectID, "worker")
	if err != nil {
		return nil, nil, commands, err
	}
	who, there := store.ToolCall{ProjectID: projectID, Role: "worker", Member: member}, maps.Clone(records)
	maps.DeleteFunc(there, func(_ string, record store.MCPRuntimeDefinition) bool { return record.URL != "" })
	maps.DeleteFunc(records, func(_ string, record store.MCPRuntimeDefinition) bool { return record.URL == "" })
	if len(records) != 0 {
		web, err = c.MCPProxy.Open(c.servers(who, records, waits))
	}
	return web, slices.Sorted(maps.Keys(records)), c.servers(who, there, waits), err
}

// Addable says why the app can't add an MCP server that an agent names, if it
// names a command for one.
func (c *Config) Addable(ctx context.Context, name string, server store.NewServer) error {
	if server.Command == "" {
		return nil
	}
	servers, err := c.Store.MCPPermissionServers(ctx, "")
	switch {
	case err != nil:
		return err
	case slices.ContainsFunc(servers, func(known store.MCPPermissionServer) bool { return strings.EqualFold(known.Name, name) }):
		return fmt.Errorf("the customer has an MCP server %q already: leave command null for it, or give yours another name", name)
	case !server.Addable(name):
		return fmt.Errorf("the MCP server %q can't be added: its name has only letters, digits, dashes and underscores, its command is a package or release with its version and then the server's arguments, not %q, and its key is null or a variable and an address, as in EXAMPLE_KEY https://example.com/keys, not %q", name, server.Command, server.Key)
	}
	return nil
}

// Named are the MCP servers that the parts of a plan name.
type Named map[string]store.NewServer

// Same says that a part names one in another way than those before it: there is
// one card for all of them.
func (n Named) Same(name string, server store.NewServer) error {
	name = strings.ToLower(name)
	if first, named := n[name]; named && first != server {
		return fmt.Errorf("the MCP server %q needs the same command and key in every part", name)
	}
	n[name] = server
	return nil
}
