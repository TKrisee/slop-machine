package bench

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/TKrisee/slop-machine/internal/costprofile"
	"github.com/TKrisee/slop-machine/internal/mcpproxy"
	"github.com/TKrisee/slop-machine/internal/runner"
	"github.com/TKrisee/slop-machine/internal/store"
)

// session is an agent's session with the app's tools and the project's MCP
// servers around the provider's.
type session struct {
	runner.Channel
	mcp      *mcpproxy.Session // nil without tools and servers
	place    *place            // whose Git is readied before each turn, or nil
	places   *Places           // where its turns need one, or nil
	before   func(ctx context.Context, provider string) error
	turn     atomic.Pointer[runningTurn]
	commands mcpproxy.Background // the app's long calls, which a message sets aside
	reopen   func(context.Context) (runner.Channel, error)
}

// runningTurn is a session's turn and the context it runs in.
type runningTurn struct {
	*runner.Turn
	ctx context.Context
}

// FolderError is a folder that couldn't be readied for a turn. It isn't the turn's failure.
type FolderError struct{ Err error }

func (e FolderError) Error() string { return e.Err.Error() }

// Unconfirmed is why a turn ended that its provider didn't stop in time.
const Unconfirmed = "cancellation had no confirmed terminal event"

// Start runs a turn. Input that comes while it runs sets a long call of the
// app's aside first, and the turn is over only once those calls have ended.
func (s *session) Start(ctx context.Context, options runner.TurnOptions) (*runner.Turn, error) {
	leave, err := s.places.turn(ctx)
	if err != nil {
		return nil, err
	}
	turn, err := s.start(ctx, options, leave)
	if err != nil {
		leave()
	}
	return turn, err
}

// start runs a turn that has its place on the computer, and leaves that at its end.
func (s *session) start(ctx context.Context, options runner.TurnOptions, leave func()) (*runner.Turn, error) {
	if s.place != nil {
		if err := s.place.cfg.Workspaces.PointGit(s.place.tree); err != nil {
			return nil, FolderError{err}
		}
	}
	if s.before != nil {
		provider, _, _ := Choice(s, "")
		if err := s.before(ctx, provider); err != nil {
			return nil, fmt.Errorf("%w: %w", runner.ErrTurnNotDispatched, err)
		}
	}
	end := s.commands.Open(ctx)
	inner, err := s.Channel.Start(ctx, options)
	if err != nil {
		end()
		return nil, err
	}
	s.turn.Store(&runningTurn{inner, ctx})
	over, late := make(chan struct{}), make(chan struct{}, 1)
	turn, send := runner.NewTurn(func(ctx context.Context, input string) error {
		defer s.commands.Message()()
		return inner.Steer(ctx, input)
	}, func(ctx context.Context) error {
		go func() { _ = inner.Interrupt(ctx) }() // it can hang too
		select {
		case <-over:
			return nil
		case <-ctx.Done():
			select {
			case late <- struct{}{}:
			default:
			}
			return ctx.Err()
		}
	})
	go func() {
		defer close(over)
		last := noEnd
		for {
			select {
			case event, ok := <-inner.Events:
				if ok && event.Kind != runner.EventEnd {
					send(event)
					continue
				}
				if ok {
					last = event
				}
			case <-late:
				last.Text = Unconfirmed
			}
			break
		}
		end()
		leave()
		send(last)
	}()
	return turn, nil
}

// Reopen opens a session anew as it was asked for, after its channel has
// refused a turn with runner.ErrChannelPolicyChanged.
func Reopen(ctx context.Context, channel runner.Channel) (runner.Channel, error) {
	s, ok := channel.(*session)
	if !ok {
		return nil, errors.New("the session can't be opened again")
	}
	if err := s.closeMCP(); err != nil {
		return nil, err
	}
	return s.reopen(ctx)
}

// ErrServersRun is a closed session whose MCP servers may still run.
var ErrServersRun = errors.New("could not settle the project MCP session")

func (s *session) closeMCP() error {
	if s.mcp != nil && s.mcp.Close() != nil {
		return ErrServersRun
	}
	return nil
}

// Close gives the provider its own time, however long the servers took.
func (s *session) Close(context.Context) error {
	err := s.closeMCP()
	return errors.Join(err, Close(s.Channel))
}

// workplaceKey carries the workplace of the agent that calls an app tool.
type workplaceKey struct{}

// workplace is where an agent works: the folders its session may read, its
// own first, the private home and TMPDIR of its running turn, and what runs
// its long calls.
type workplace struct {
	folders    []string
	home, temp string
	commands   *mcpproxy.Background
}

func workplaceOf(ctx context.Context) workplace {
	at, _ := ctx.Value(workplaceKey{}).(workplace)
	return at
}

func mcpRole(role string, writable bool, scope turnScope) string {
	if scope.mcpDirectory == "" || scope.ProjectID == "" {
		return ""
	}
	switch role {
	case "lead":
		return "lead"
	case "worker", "narrow", "conflict":
		if writable && !scope.ReplyOnly {
			return "worker"
		}
	}
	return ""
}

// spending are the roles that hear what the project's cost profile wants.
var spending = []string{"lead", "worker", "narrow", "conflict", "reviewer", "tester"}

// openSession opens a session. role is what the project's MCP servers are
// allowed to, or "" for a session without them and without the app's tools.
func (l *Local) openSession(ctx context.Context, opts runner.SessionOptions, role string, scope turnScope) (runner.Channel, error) {
	s := &session{place: scope.place, before: l.cfg.Before}
	if scope.KeepSession { // a worker's: the others need little, and some have only so much time
		s.places = l.cfg.Places
	}
	s.reopen = func(next context.Context) (runner.Channel, error) { return l.openSession(next, opts, role, scope) }
	with, err := opts, error(nil)
	if slices.Contains(spending, opts.As) && !scope.AttachmentOnly {
		var policy *costprofile.Policy
		if policy, err = l.Cost(ctx, scope.ProjectID); policy != nil {
			with.DeveloperInstructions += "\n" + policy.Told()
		}
	}
	if err == nil && role != "" {
		err = l.openMCP(ctx, s, &with, role, scope)
	}
	if err == nil {
		s.Channel, err = l.cfg.Runner.Open(ctx, with)
	}
	if err != nil {
		_ = s.closeMCP()
		return nil, err
	}
	return s, nil
}

func (l *Local) openMCP(ctx context.Context, s *session, opts *runner.SessionOptions, role string, scope turnScope) error {
	records, _, err := l.cfg.Store.MCPRuntimeCatalog(ctx, l.cfg.serversOf(scope.ProjectID), role)
	if err != nil {
		return err
	}
	var main []string
	commands := map[string]mcpproxy.Upstream{} // the project's that run here
	if scope.main != nil {
		main = scope.main.Servers
		maps.DeleteFunc(records, func(name string, _ store.MCPRuntimeDefinition) bool { // the project's own wins
			return slices.ContainsFunc(main, func(other string) bool { return strings.EqualFold(name, other) })
		})
		for name, command := range scope.main.Commands { // one set up here by hand wins
			if !slices.ContainsFunc(slices.Collect(maps.Keys(records)), func(own string) bool { return strings.EqualFold(name, own) }) {
				command.Fenced = true
				commands[name] = command
			}
		}
	}
	opts.DeveloperInstructions += "\nUse only MCP tools made available through the Slop Machine project connection. Do not probe a separate native connector or guess a tool name. If a tool is absent, use available project evidence and state what you couldn't verify."
	if names := slices.AppendSeq(slices.AppendSeq(slices.Clone(main), maps.Keys(records)), maps.Keys(commands)); len(names) != 0 {
		slices.Sort(names)
		opts.DeveloperInstructions += "\nThe project connection has these configured servers for this role: " + strings.Join(names, ", ") + ". These are server labels. Use the actual tools listed in the Slop Machine connection."
	}
	var tools []mcpproxy.Internal
	if l.serves() {
		tools = slices.Clone(scope.appTools)
	}
	folders := slices.Concat([]string{opts.CWD}, opts.ReadRoots, opts.CompositeReadRoots)
	for i, tool := range tools {
		opts.ToolTimeout = max(opts.ToolTimeout, tool.Timeout+5*time.Second)
		handle := tool.Handle
		if tool.Aside {
			handle = func(ctx context.Context, args json.RawMessage) (string, error) {
				return s.commands.Run(ctx, tool.Name, true, goesOn+"Then call "+tool.Name+" again for the result.", nil, func(ctx context.Context) (string, error) {
					return tool.Handle(ctx, args)
				})
			}
		}
		tools[i].Handle = func(ctx context.Context, args json.RawMessage) (string, error) {
			at := workplace{folders: folders, commands: &s.commands}
			if turn := s.turn.Load(); turn != nil {
				at.home, at.temp = turn.Folders()
				ctx = context.WithValue(ctx, stepsKey{}, turn.ctx.Value(stepsKey{}))
				if choice, ok := costprofile.ChoiceOf(turn.ctx); ok {
					ctx = costprofile.WithChoice(ctx, choice)
				}
			}
			defer Step(ctx, tool.Doing)()
			return handle(WithFiles(context.WithValue(ctx, workplaceKey{}, at), at.readFile), args)
		}
	}
	if len(records)+len(main)+len(commands)+len(tools) == 0 {
		return nil
	}
	if !l.serves() {
		return errors.New("project MCP proxy is unavailable")
	}
	if len(records)+len(main)+len(commands) != 0 {
		opts.ToolTimeout = max(opts.ToolTimeout, answerTime+longestWait)
	}
	with := l.cfg.servers(store.ToolCall{ProjectID: scope.ProjectID, Role: role, Member: scope.member}, records, &s.commands)
	with.CWD, with.Main, with.Internal, with.Process = scope.mcpDirectory, scope.main, tools, l.cfg.process(scope.ProjectID, role, scope.mcpDirectory)
	if len(commands) != 0 {
		maps.Copy(with.Servers, commands)
		rules, mayCall := with.Rules, with.MayCall
		with.Rules = func(ctx context.Context, server string) (store.MCPRules, error) {
			if _, its := commands[server]; its {
				return scope.main.Rules(ctx, server)
			}
			return rules(ctx, server)
		}
		with.MayCall = func(ctx context.Context, call store.ToolCall, arguments json.RawMessage) (store.ToolAnswer, error) {
			if _, its := commands[call.Server]; its {
				return scope.main.MayCall(ctx, call, arguments)
			}
			return mayCall(ctx, call, arguments)
		}
	}
	with.Activity = func(server string) func() {
		if turn := s.turn.Load(); turn != nil {
			return Step(turn.ctx, " is using "+server)
		}
		return func() {}
	}
	if s.mcp, err = l.cfg.MCPProxy.Open(with); err != nil {
		return errors.New("could not open the project MCP session")
	}
	opts.MCPProxy = &runner.MCPProxy{URL: l.cfg.MCPProxyURL, Token: s.mcp.Token()}
	for _, server := range scope.needs {
		if err := s.mcp.Start(ctx, server); err != nil {
			return err
		}
	}
	return nil
}

// answerTime is how long one call waits for the operator to allow it. After that
// the agent has to make it again, so that its turn shows a sign of life.
const answerTime = time.Hour

// servers has a session use these servers as far as the operator allows who
// calls: when they have to be asked, waits holds the call until they answer.
func (c *Config) servers(who store.ToolCall, records map[string]store.MCPRuntimeDefinition, waits *mcpproxy.Background) mcpproxy.Scope {
	project := c.serversOf(who.ProjectID)
	upstreams := make(map[string]mcpproxy.Upstream, len(records))
	var program func(context.Context, string) (string, error)
	if !c.Helps { // else only the main computer knows the versions
		program = c.ProgramFor
	}
	for name, record := range records {
		upstreams[name] = mcpproxy.Upstream{ID: record.ID, Revision: record.Revision, URL: record.URL, Program: program, Resolve: func(ctx context.Context) (mcpproxy.Upstream, error) {
			resolved, err := c.Store.ResolveMCPRuntime(ctx, project, who.Role, record.ID, record.Revision)
			return mcpproxy.Upstream{ID: resolved.ID, Command: resolved.Command, Args: resolved.Args, URL: resolved.URL,
				Env: resolved.Env, Headers: resolved.Headers, RequireOAuth: record.OAuth}, err
		}}
	}
	rules := func(ctx context.Context, server string) (store.MCPRules, error) {
		return c.Store.MCPRules(ctx, project, who.Role, records[server].ID, records[server].Revision)
	}
	return mcpproxy.Scope{Servers: upstreams, Rules: rules, MayCall: func(ctx context.Context, call store.ToolCall, arguments json.RawMessage) (store.ToolAnswer, error) {
		var given map[string]json.RawMessage
		_ = json.Unmarshal(arguments, &given) // the next time they may come in another order
		same, _ := json.Marshal([]any{call.Server, call.Tool, given})
		now, err := rules(ctx, call.Server)
		if answer := now.Answer(call.Tool); err != nil || answer != "" {
			waits.Forget(string(same))
			return answer, err
		}
		call.ProjectID, call.Role, call.Member = who.ProjectID, who.Role, who.Member
		call.ServerID, call.Revision = records[call.Server].ID, records[call.Server].Revision
		answer, err := waits.Ask(ctx, string(same), answerTime, func(ctx context.Context) (string, error) {
			answer, err := c.Store.MayCall(ctx, call)
			return string(answer), err
		})
		return store.ToolAnswer(answer), err
	}}
}

// ServerTools lists what an MCP server has for a project's agents, by the names
// that the operator's decisions have, whatever they are.
func (c *Config) ServerTools(ctx context.Context, projectID, id string) ([]*mcp.Tool, error) {
	folders, err := c.Store.ProjectFolders(ctx, projectID)
	if err != nil {
		return nil, err
	}
	records, _, err := c.Store.MCPRuntimeCatalog(ctx, store.AnyProject, "worker")
	maps.DeleteFunc(records, func(_ string, record store.MCPRuntimeDefinition) bool { return record.ID != id })
	if err == nil && len(records) == 0 {
		err = store.ErrNotFound
	}
	asking, cancel := context.WithTimeout(ctx, 30*time.Second) // the system may ask for the saved keys
	defer cancel()
	for _, record := range records { // says why, when it can't be used
		_, err = c.Store.ResolveMCPRuntime(asking, store.AnyProject, "worker", id, record.Revision)
	}
	if err != nil {
		return nil, err
	}
	with := c.servers(store.ToolCall{ProjectID: store.AnyProject, Role: "worker"}, records, nil)
	with.CWD, with.Process = folders[0].Path, c.process(projectID, "lead", "") // some servers belong to the project, such as Laravel's
	session, err := c.MCPProxy.Open(with)
	if err != nil {
		return nil, err
	}
	tools, err := session.Tools(ctx)
	_ = session.Close() // a server that doesn't end well has still told its tools
	return tools, err
}

// serves reports whether sessions can have the app's tools.
func (l *Local) serves() bool { return l.cfg.MCPProxy != nil && l.cfg.MCPProxyURL != "" }

type filesKey struct{}

// WithFiles is the context in which an app tool runs: read gets a file of the
// agent that calls the tool, if it has no more than limit bytes.
func WithFiles(ctx context.Context, read func(path string, limit int) ([]byte, error)) context.Context {
	return context.WithValue(ctx, filesKey{}, read)
}

// Reader is what WithFiles put into the context of a tool's call.
func Reader(ctx context.Context) func(path string, limit int) ([]byte, error) {
	read, _ := ctx.Value(filesKey{}).(func(string, int) ([]byte, error))
	return read
}

// Files adds what the agent that calls an app tool attaches to the files its
// message has, all or none, within the attachment limits.
func Files(ctx context.Context, paths []string, files ...store.WorkerAttachment) ([]store.WorkerAttachment, error) {
	read := Reader(ctx)
	if len(files)+len(paths) > store.MaxAttachments {
		return nil, fmt.Errorf("one message can have %d files, and this one has %d already", store.MaxAttachments, len(files))
	}
	remaining := store.MaxAttachmentBytes
	for _, file := range files {
		remaining -= file.Size()
	}
	for _, path := range paths {
		data, err := read(path, remaining)
		if err != nil {
			return nil, fmt.Errorf("%s can't be attached: %w", path, err)
		}
		// The agent can be on Windows and the app not, or the other way round.
		file, err := store.NewWorkerAttachment(path[strings.LastIndexAny(path, `/\`)+1:], data)
		if err != nil {
			return nil, fmt.Errorf("%s can't be attached: give it a plain name", path)
		}
		remaining -= len(data)
		files = append(files, file)
	}
	return files, nil
}

// ReadIn reads files in a folder and nowhere else, for WithFiles.
func ReadIn(folder string) func(path string, limit int) ([]byte, error) {
	return workplace{folders: []string{folder}}.readFile
}

// readFile reads a regular file in a folder the agent works in. Hidden ones
// stay out: they hold settings and passwords.
func (w workplace) readFile(path string, limit int) ([]byte, error) {
	path = filepath.Clean(strings.Replace(path, "$TMPDIR", w.temp, 1)) // no shell has expanded it
	for _, folder := range append(slices.Clone(w.folders), w.temp) {
		inside := path
		if filepath.IsAbs(path) {
			inside, _ = filepath.Rel(folder, path)
		}
		if folder == "" || !filepath.IsLocal(inside) || hidden(inside) {
			continue
		}
		root, err := os.OpenRoot(folder)
		if err != nil {
			continue
		}
		defer root.Close()
		switch info, err := root.Lstat(inside); {
		case err != nil:
			continue
		case !info.Mode().IsRegular():
			return nil, errors.New("it is not a file")
		case info.Size() > int64(limit):
			return nil, fmt.Errorf("the files of one message can have %d MB together", store.MaxAttachmentBytes/1_000_000)
		}
		return root.ReadFile(inside)
	}
	return nil, errors.New("there is no such file in your folder or $TMPDIR")
}
