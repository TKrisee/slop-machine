// Package bench is where agents work. A bench is a computer: it makes a
// part's folder, opens the agents' sessions in it, runs their commands and
// their check, and says what came of it. The project engine steers a part and
// asks its bench for all of that, so it never touches the folder itself, and
// the bench can be another computer.
package bench

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"time"

	"github.com/TKrisee/slop-machine/internal/checks"
	"github.com/TKrisee/slop-machine/internal/costprofile"
	"github.com/TKrisee/slop-machine/internal/mcpproxy"
	"github.com/TKrisee/slop-machine/internal/platform"
	"github.com/TKrisee/slop-machine/internal/runner"
	"github.com/TKrisee/slop-machine/internal/skills"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

// Bench is a computer that has folders for the work. Settings, access level,
// MCP servers, skills and providers are its own. Everything it is asked goes
// over a connection: a Worktree is the bench's own record of a folder, which
// the engine only keeps and gives back, a workspace.Project says which
// repository is meant, and a context carries the end of the wait and WithSteps.
type Bench interface {
	// Folder makes the job's folder at the job's commits. What it returns is
	// also how the folder is found again, here or on another computer (On).
	Folder(ctx context.Context, job Job) (workspace.Worktree, error)
	// Resume readies a folder that an earlier worker left, also one from before
	// a restart. It is ErrGone when the folder isn't there any more: then a new
	// one goes on from the last commit (Job.Commit).
	Resume(ctx context.Context, tree workspace.Worktree) error
	// Install has a program there for the agents and checks that start after it,
	// in the version that all computers get.
	Install(ctx context.Context, tree workspace.Worktree, program string) error
	// Save brings all of the folder's work here, for a new folder that goes on
	// with it (Job.Commit), and returns the folder as it is now. The error is
	// workspace.ErrUnsafe when something in it can't be committed, and else as
	// with Resume.
	Save(ctx context.Context, job Job, tree workspace.Worktree) (workspace.Worktree, error)
	// Sit sets the folder up for the job's agents.
	Sit(ctx context.Context, job Job, tree workspace.Worktree) (Place, error)
	// HandOver brings what the work packed for the customer into the project folder.
	HandOver(ctx context.Context, tree workspace.Worktree, title string) (workspace.Handed, error)
	// Finish says that the work in the folder ended well: it is combined, or it
	// found out that the project can be worked on there, which counts too. So
	// nothing in it needs saving, and another computer than the main one keeps
	// its warm folders (Job.Seeds) for the next work, until Drop at the latest.
	Finish(ctx context.Context, tree workspace.Worktree) error
	// Drop removes the folder. On this computer that saves work that isn't
	// combined. From another one Save has to bring it first (Drops).
	Drop(ctx context.Context, projectID string, tree workspace.Worktree) error
}

// Place is a job's folder with its agents, one after the other.
type Place interface {
	// Tree is the folder as it is now: Update moves its base.
	Tree() workspace.Worktree
	// Programs reports whether the last session opened with run_host_command:
	// that goes by the access level and by the bench's own system.
	Programs() bool
	// Open opens an agent's session. The tools the agent has here are added to
	// the seat's. Its turns always end with an EventEnd: by the end of the
	// interruption's time at the latest.
	Open(ctx context.Context, seat Seat) (runner.Channel, error)
	// Checked is the worker's own last check, which must be of the files as they are now.
	Checked(ctx context.Context) (checks.Result, error)
	// TakeUp makes an earlier check the last one, and reports whether the files are still the same.
	TakeUp(ctx context.Context, last checks.Result) (bool, error)
	// Update brings in what was combined since the work began. It lists the
	// files that differ, or those in the way, and then the folder stays as it is.
	Update(ctx context.Context) (files, conflicts []string, err error)
	// Look commits the work before someone tries it out, until PutBack.
	Look(ctx context.Context) error
	// Changes writes everything the work changed into a file for the agents here.
	Changes(ctx context.Context) (file string, err error)
	// PutBack makes the folder as it was at Look.
	PutBack(ctx context.Context) error
	// Finished names what the work packed for the customer.
	Finished() ([]string, error)
	// Files reads what an agent names in its answer.
	Files(ctx context.Context, paths []string) ([]store.WorkerAttachment, error)
}

// Job is what a bench knows about a part, or about the Tester's run.
type Job struct {
	Project   string               // its ID
	Part      string               // its ID; "" for a run that leaves nothing behind
	Folders   []workspace.Checkout // the one with the work, then the others beside it; for a new folder only
	Commit    string               // how far an earlier folder came on the first one's commit, or ""; for a new folder only
	Writable  []string             // the submodules the work may change
	Warm      bool                 // the project's warm folders are for this folder
	Seeds     []string             // more folders to copy from the project's; on another computer, from the work before
	Received  []string             // files and folders to have in workspace.ReceivedFolder: what the parts it builds on finished for the customer
	Subject   string               // of the work's commit
	Check     string
	TimeLimit time.Duration // of the check
	// Checked, if any, gets each commit that the agents had checked, before they
	// read how that went.
	Checked func(ctx context.Context, commit string) error
}

// Seat is an agent that a session is for.
type Seat struct {
	Role, Model, Effort string              // the model as provider:model
	Member              string              // a worker's, the Reviewer's or the Tester's ID in the project
	Avoid               string              // a provider that shall not have it
	Tries               string              // the model whose work a Reviewer tries: it gets another one if it can
	Image               bool                // its work is pictures
	Skills              []string            // to read and follow, besides its role's
	Given               []skills.Skill      // more of those, which aren't in this computer's library
	Chat                string              // how to write in the project chat
	Tools               []mcpproxy.Internal // the engine's
	Needs               []string            // names of the MCP servers it can't work without
	Main                *mcpproxy.Main      // the project's servers, on a computer that helps another one
}

// Session is an agent's on the main computer, outside of a part's folder.
type Session struct {
	Seat
	Project   string   // its ID
	Folder    string   // where it works
	Reads     []string // more folders it may read
	Servers   string   // the folder the project's MCP servers run in, or "" for none of them and no tools
	Narrow    bool
	OnlyPicks bool // without its role's skills and the library
	ReplyOnly bool
}

// ErrGone is a folder that is no longer there.
var ErrGone = errors.New("the part's folder is gone")

// ErrAway is a bench that can't be reached, for longer than a short break. It
// is no failure of the work: what was begun is still there, and Resume takes it
// up once the computer is back.
var ErrAway = errors.New("the other computer is out of reach")

type CheckExecutor interface {
	Run(context.Context, checks.Request) (checks.Result, error)
	RunWorkerCommand(context.Context, checks.Request) (checks.Result, error)
}

// Programs installs what a project needs and a computer doesn't have, such as
// Node.js or a game engine. The Lead names it on the part that needs it. The
// start card says so and Start allows it; later the access card asks. The app
// then installs it, never an agent, just before the part starts.
type Programs interface {
	Find(ctx context.Context, name string) (string, error) // the error says why the app can't install it
	Missing(ctx context.Context, name string) bool
	Allow(names ...string)
	Exact(ctx context.Context, name string) (string, error) // with the version that all of the customer's computers get
	Install(ctx context.Context, name string) error
	// Release, Archive and Unpacked get a server from a repository's releases.
	Release(ctx context.Context, from, key, system string) (sum string, err error)
	Archive(ctx context.Context, sum string) (io.ReadCloser, error)
	Unpacked(ctx context.Context, from, key string, release func(ctx context.Context, from, system string) (string, error), fetch func(ctx context.Context, sum, file string) error) (program string, err error)
}

type Config struct {
	MCPProxy         *mcpproxy.Proxy
	MCPProxyURL      string
	Store            *store.Store
	Runner           runner.Runner
	Checks           CheckExecutor
	Server           func(req checks.Request, argv, env []string) (group *platform.Group, done func(), err error) // see checks.Executor
	Workspaces       *workspace.Manager
	Schemas, Prompts fs.FS
	Skills           *skills.Library
	CostPolicy       func(context.Context, string) (costprofile.Policy, error)
	Programs         Programs
	Places           *Places // for this computer's long commands; nil is without end
	// Helps is for a computer that helps another one. What agents may use there
	// is the same for every project of that one's, which the store doesn't know.
	// And the worker says its check's command: the job's was written for another
	// computer and only tells what to prove, so nothing runs it there.
	Helps bool
	// KeepWarm has work begin with the warm folders of the work before. It is
	// for a computer that helps another one, where nobody else fills them.
	KeepWarm bool
	// Before runs before each turn of an agent, whoever's, and can keep it from
	// beginning.
	Before func(ctx context.Context, provider string) error
}

// workspace is what a project's agents may use on this computer.
func (c *Config) workspace(ctx context.Context, projectID string) (store.ProjectWorkspace, error) {
	if !c.Helps {
		return c.Store.ProjectWorkspace(ctx, projectID)
	}
	settings, err := c.Store.Settings(ctx)
	return store.ProjectWorkspace{Access: settings.WorkAccess}, err
}

// serversOf is the project whose MCP servers in the store a project's agents get.
func (c *Config) serversOf(projectID string) string {
	if c.Helps {
		return store.AnyProject
	}
	return projectID
}

// Local is the bench of the computer the app runs on.
type Local struct {
	cfg  *Config
	warm warm
}

var _ Bench = (*Local)(nil)

func New(cfg *Config) *Local {
	return &Local{cfg: cfg,
		warm: warm{turns: map[string]chan struct{}{}, seeds: map[string][]string{}, finished: map[string][]left{}}}
}

func (l *Local) Folder(ctx context.Context, job Job) (workspace.Worktree, error) {
	if job.Part == "" {
		trees, err := l.cfg.Workspaces.PrepareFolders(ctx, job.Folders)
		if err != nil {
			return workspace.Worktree{}, err
		}
		trees[0].Siblings = trees[1:]
		return trees[0], nil
	}
	tree, err := l.cfg.Workspaces.PrepareWork(ctx, job.Folders)
	tree = tree.Allow(job.Writable)
	if err == nil && job.Commit != "" {
		if err = l.cfg.Workspaces.Continue(ctx, tree, job.Commit); err != nil {
			err = errors.Join(err, l.Drop(context.WithoutCancel(ctx), job.Project, tree))
		}
	}
	return tree, err
}

func (l *Local) Resume(ctx context.Context, tree workspace.Worktree) error {
	if _, err := os.Stat(tree.Path); errors.Is(err, fs.ErrNotExist) {
		return ErrGone
	}
	return l.cfg.Workspaces.UndoCheck(ctx, tree)
}

func (l *Local) Install(ctx context.Context, _ workspace.Worktree, program string) error {
	if !l.cfg.Helps { // else the main computer has said which version
		exact, err := l.cfg.Programs.Exact(ctx, program)
		if err != nil {
			return err
		}
		program = exact
	}
	return l.cfg.Programs.Install(ctx, program)
}

func (l *Local) Save(ctx context.Context, job Job, tree workspace.Worktree) (workspace.Worktree, error) {
	err := l.Resume(ctx, tree) // what a check that was cut short changed isn't the work
	if err != nil {
		return tree, err
	}
	commit, err := l.cfg.Workspaces.BeginCheck(ctx, tree, job.Subject)
	if err == nil {
		err = l.cfg.Workspaces.KeepWork(ctx, job.Project, tree, commit)
	}
	return tree, err
}

func (l *Local) Sit(ctx context.Context, job Job, tree workspace.Worktree) (Place, error) {
	config, err := l.cfg.workspace(ctx, job.Project)
	if err != nil {
		return nil, err
	}
	if !job.Warm {
		config.WarmFolders = nil
	}
	if l.cfg.KeepWarm {
		l.warm.atWork(tree, job.Seeds)
	}
	over, err := l.warmTurn(ctx, tree)
	if err == nil {
		err = l.cfg.Workspaces.PrepareWarmInputs(ctx, tree, config.WarmFolders, job.Seeds...)
		over()
	}
	if err != nil {
		return nil, fmt.Errorf("warm folder setup: %w", err)
	}
	if !l.cfg.Helps { // else they came from the main computer (transfer.Client.Receive)
		if err := l.cfg.Workspaces.Receive(ctx, tree, job.Received); err != nil {
			return nil, fmt.Errorf("the finished files of the parts before: %w", err)
		}
	}
	request, err := l.checkRequest(job, tree)
	if l.cfg.Helps {
		request.Command = ""
	}
	notes := l.cfg.Store.ProjectDir(job.Project)
	if err := errors.Join(err, os.MkdirAll(notes, 0o700)); err != nil {
		return nil, err
	}
	return &place{Local: l, job: job, tree: tree, request: request, notes: notes, access: config.Access}, nil
}

// Again moves a finished part's folder to other commits, by repository, and
// runs the check once more. It is ErrGone when the folder isn't there.
func (l *Local) Again(ctx context.Context, job Job, tree workspace.Worktree, commits map[string]string) (checks.Result, error) {
	if _, err := os.Stat(tree.Path); errors.Is(err, fs.ErrNotExist) {
		return checks.Result{}, ErrGone
	}
	if err := l.cfg.Workspaces.Place(ctx, tree, commits); err != nil {
		return checks.Result{}, err
	}
	req, err := l.checkRequest(job, tree)
	if err != nil {
		return checks.Result{}, err
	}
	defer l.room(ctx, req.Timeout)()
	return l.runCheck(ctx, job.Project, commits[tree.Project.CommonDir], req)
}

func (l *Local) HandOver(ctx context.Context, tree workspace.Worktree, title string) (workspace.Handed, error) {
	return l.cfg.Workspaces.HandOver(ctx, tree, title)
}

func (l *Local) Finish(_ context.Context, tree workspace.Worktree) error {
	l.warm.ended(tree)
	return l.cfg.Workspaces.Finish(tree)
}

func (l *Local) Drop(ctx context.Context, projectID string, tree workspace.Worktree) error {
	l.warm.dropped(tree)
	over, err := l.warmTurn(ctx, tree) // its folders may be on their way to the next work
	if err != nil {
		return err
	}
	over()
	if _, err := os.Stat(tree.Path); err != nil {
		return nil // it is gone already
	}
	if len(tree.Writable()) != 0 { // else its last commit, which is kept, doesn't lead to what was done in submodules
		if _, err := l.cfg.Workspaces.Commit(ctx, tree, "Slop Machine saved this copy's unsaved work"); err != nil {
			slog.Warn("Work in submodules can't go on in another folder", "folder", tree.Path, "error", err)
		}
	}
	return l.cfg.Workspaces.Drop(ctx, projectID, append([]workspace.Worktree{tree}, tree.Siblings...)...)
}

// Open opens a session of the Lead or the Shop, which change nothing.
func (l *Local) Open(ctx context.Context, s Session) (runner.Channel, error) {
	return l.open(ctx, s.Folder, s.Role, s.Effort, s.Model, false, l.scope(s))
}

// Conflict opens the agent that resolves a merge conflict in the folder, which
// begins with the same warm folders as the job's own. On Windows the agent runs
// commands with the app's tool too, as nothing holds a CLI's own shell there.
func (l *Local) Conflict(ctx context.Context, job Job, tree workspace.Worktree, s Session) (runner.Channel, error) {
	sat, err := l.Sit(ctx, job, tree)
	if err != nil {
		return nil, err
	}
	scope := l.scope(s)
	scope.GitData = tree.GitData()
	if runtime.GOOS == "windows" {
		sat.(*place).letOutside(&scope)
	}
	return l.open(ctx, tree.Path, "conflict", s.Effort, s.Model, true, scope)
}

// Cost is the project's cost profile, or nil without one.
func (l *Local) Cost(ctx context.Context, projectID string) (*costprofile.Policy, error) {
	if l.cfg.CostPolicy == nil {
		return nil, nil
	}
	policy, err := l.cfg.CostPolicy(ctx, projectID)
	return &policy, err
}

func (l *Local) scope(s Session) turnScope {
	picks, _ := l.cfg.Skills.Pick(s.Skills)
	return turnScope{ProjectID: s.Project, member: s.Member, ReadRoots: s.Reads, Picks: picks, PicksOnly: s.OnlyPicks, ReplyOnly: s.ReplyOnly,
		Narrow: s.Narrow, Chat: s.Chat, mcpDirectory: s.Servers, appTools: s.Tools}
}

// place is a job's folder on this computer.
type place struct {
	*Local
	job     Job
	tree    workspace.Worktree
	request checks.Request // how commands and the check run here
	notes   string         // the project's folder of files for its agents
	access  store.Access
	first   bool          // the agent here finds out whether the project can be worked on
	looked  string        // the commit someone tries out
	last    checks.Result // of the check; its TreeID is the commit it ran on
	packed  bool          // whether there were packed files after it, which Git doesn't see
	took    string        // how long it took
	untold  bool          // it ended after its call had returned early, so the worker hasn't read it yet
}

func (p *place) Tree() workspace.Worktree { return p.tree }

func (p *place) Programs() bool { return p.access.Programs() }

func (p *place) Open(ctx context.Context, seat Seat) (runner.Channel, error) {
	settings, err := p.cfg.workspace(ctx, p.job.Project) // it may have changed since the last one
	if err != nil {
		return nil, err
	}
	p.access = settings.Access
	picks, _ := p.cfg.Skills.Pick(seat.Skills)
	scope := turnScope{ProjectID: p.job.Project, member: seat.Member, AvoidProvider: seat.Avoid, Image: seat.Image, Picks: picks, Given: seat.Given, Chat: seat.Chat, ReadRoots: []string{p.notes},
		CompositeReadRoots: p.tree.SiblingFolders(), GitData: p.tree.GitData(), UseHomeFolder: p.access >= store.AccessHigh,
		mcpDirectory: p.tree.Path, appTools: slices.Clone(seat.Tools), main: seat.Main, needs: seat.Needs}
	if seat.Role != "tester" && seat.Role != "ready" {
		scope.Cache = p.request.Cache
	}
	p.first = seat.Role == "ready"
	if tries(seat.Role) {
		p.letOutside(&scope)
		return p.openTrying(ctx, p.tree.Path, seat.Role, seat.Tries, scope)
	}
	scope.place, scope.KeepSession, scope.AllowOutsideWorkerCommands = p, true, p.access.Programs()
	scope.appTools = append(scope.appTools, p.checkTool())
	if scope.AllowOutsideWorkerCommands {
		scope.appTools = append(scope.appTools, p.hostCommandTool())
	}
	if !seat.Image {
		scope.appTools = append(scope.appTools, p.Pictures(ctx, p.job.Project)...)
	}
	return p.open(ctx, p.tree.Path, seat.Role, seat.Effort, seat.Model, true, scope)
}

func (p *place) Checked(ctx context.Context) (checks.Result, error) {
	commit, err := p.cfg.Workspaces.Commit(ctx, p.tree, p.job.Subject)
	if err != nil {
		return checks.Result{}, err
	}
	if p.last.TreeID != commit {
		return checks.Result{}, errors.New("no run_check result matches the finished files; resume the part to check the current files")
	}
	return p.last, nil
}

func (p *place) TakeUp(ctx context.Context, last checks.Result) (bool, error) {
	commit, err := p.cfg.Workspaces.Commit(ctx, p.tree, p.job.Subject)
	if err != nil || commit != last.TreeID {
		return false, err
	}
	p.last = last
	return true, nil
}

func (p *place) Update(ctx context.Context) (files, conflicts []string, err error) {
	tree, files, err := p.cfg.Workspaces.Update(ctx, p.tree, p.job.Subject)
	if conflict := (*workspace.ConflictError)(nil); errors.As(err, &conflict) {
		return nil, conflict.Paths, nil
	}
	if err == nil && len(files) == 0 {
		return nil, nil, nil
	}
	// The last check ran without them, also when they are only in a folder
	// beside the work's, or when an error kept some of them out.
	p.last = checks.Result{}
	if err != nil {
		return nil, nil, err
	}
	p.tree = tree
	return files, nil, nil
}

func (p *place) Look(ctx context.Context) error {
	err := p.cfg.Workspaces.PointGit(p.tree)
	if err == nil {
		p.looked, err = p.cfg.Workspaces.BeginCheck(ctx, p.tree, p.job.Subject)
	}
	return err
}

func (p *place) changesFile() string {
	return filepath.Join(p.notes, "review-"+p.job.Part+".diff")
}

func (p *place) Changes(ctx context.Context) (string, error) {
	changes, err := p.cfg.Workspaces.Diff(ctx, p.tree, p.looked)
	return p.changesFile(), errors.Join(err, os.WriteFile(p.changesFile(), changes, 0o600))
}

func (p *place) PutBack(ctx context.Context) error {
	_ = os.Remove(p.changesFile())
	return p.cfg.Workspaces.Restore(context.WithoutCancel(ctx), p.tree)
}

func (p *place) Finished() ([]string, error) { return p.cfg.Workspaces.Finished(p.tree) }

func (p *place) Files(ctx context.Context, paths []string) ([]store.WorkerAttachment, error) {
	return Files(WithFiles(ctx, ReadIn(p.tree.Path)), paths)
}
