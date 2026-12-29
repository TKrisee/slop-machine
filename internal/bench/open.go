package bench

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
	"slices"
	"strings"

	"github.com/TKrisee/slop-machine/internal/costprofile"
	"github.com/TKrisee/slop-machine/internal/mcpproxy"
	"github.com/TKrisee/slop-machine/internal/runner"
	"github.com/TKrisee/slop-machine/internal/skills"
)

// turnScope is what a session may do and has, besides its role.
type turnScope struct {
	CompositeReadRoots         []string
	GitData                    []string // where Git keeps its data for the folder a worker writes in
	Cache                      string   // the project's package cache
	UseHomeFolder              bool
	AllowOutsideWorkerCommands bool
	ProjectID, AvoidProvider   string
	member                     string // whose session it is, as a Seat has it
	ReadRoots                  []string
	Picks, Given               []skills.Skill // to read and follow in this turn; Given aren't in the library here
	PicksOnly                  bool           // without the role's skills and the library
	ReplyOnly, Narrow          bool
	KeepSession                bool // for the next worker in the folder
	Image, AttachmentOnly      bool
	Chat                       string // how to write in the project chat
	mcpDirectory               string
	place                      *place // the folder the turns are in, whose Git a command may have changed
	// appTools are app-served MCP tools for this session.
	appTools []mcpproxy.Internal
	main     *mcpproxy.Main // the main computer's servers, when this isn't it
	needs    []string       // the MCP servers without which it doesn't open
}

var workerSkills = []string{"principle-prove-it-works", "principle-fix-root-causes", "principle-subtract-before-you-add", "report", "principle-test-behavior-not-implementation", "principle-attack-the-premise", "tdd", "web-pictures", "web-videos", "make-pictures"}

// roleSkills are the skills every turn of a role may need.
var roleSkills = map[string][]string{
	"intake":   {"in-your-own-words", "unslop"},
	"lead":     {"skill-writing", "principle-never-block-on-the-human", "principle-subtract-before-you-add", "principle-sequence-verifiable-units", "principle-prove-it-works", "milestones", "check-commands", "commit-titles", "review", "milestone-messages", "eta", "approved", "make-pictures", "in-your-own-words", "sharpen", "reframe", "unslop", "principle-experience-first", "principle-test-behavior-not-implementation", "principle-attack-the-premise", "bro", "ketchup", "principle-separate-before-serializing-shared-state"},
	"worker":   workerSkills,
	"narrow":   workerSkills,
	"tester":   {"web-pictures"},
	"reviewer": {"web-pictures"},
	"conflict": {"merge-conflicts"},
}

// addSkillContext tells an agent which skills it has. The Lead chooses skills
// for others, so it gets the whole library with descriptions. Every other
// turn gets only the paths of its own.
func (l *Local) addSkillContext(opts *runner.SessionOptions, role string, scope turnScope) error {
	library := l.cfg.Skills
	opts.ReadRoots = append(opts.ReadRoots, library.Root())
	paths := func(intro string, given []skills.Skill) {
		if len(given) > 0 {
			opts.DeveloperInstructions += "\n" + intro
		}
		for _, skill := range given {
			opts.DeveloperInstructions += "\n- " + skill.Name + ": " + skill.Path
		}
	}
	paths("Skills picked for this work. Read each one before you start, and follow it within your permissions:", slices.Concat(scope.Picks, scope.Given))
	if scope.PicksOnly {
		library.Used(scope.Picks)
		return nil
	}
	own, _ := library.Pick(slices.DeleteFunc(slices.Clone(roleSkills[role]), func(name string) bool {
		return slices.ContainsFunc(slices.Concat(scope.Picks, scope.Given), func(picked skills.Skill) bool { return picked.Name == name })
	}))
	paths("Skills for your role. Open one when it applies:", own)
	library.Used(slices.Concat(scope.Picks, own))
	if role != "lead" {
		return nil
	}
	list, err := library.List()
	if err != nil {
		return err
	}
	opts.DeveloperInstructions += "\nThe whole skill library. A skill is at " + filepath.Join(library.Root(), "<name>", "SKILL.md") + ":"
	for _, skill := range list {
		if !skill.Archived {
			name := skill.Name
			if skill.Source == skills.Learned {
				name += " (learned)"
			}
			opts.DeveloperInstructions += "\n- " + name + ": " + skill.Description
		}
	}
	return nil
}

// open opens a session of a role in the folder cwd, which it may change when
// it is writable.
func (l *Local) open(ctx context.Context, cwd, role, effort, model string, writable bool, scope turnScope) (runner.Channel, error) {
	promptRole := map[string]string{"narrow": "worker", "conflict": "worker"}[role]
	if promptRole == "" {
		promptRole = role
	}
	if scope.AttachmentOnly {
		promptRole = "picture"
	}
	provider, model := SplitModel(model)
	opts := runner.SessionOptions{
		CWD: cwd, Model: model, Effort: effort, Role: role, As: role, Provider: provider,
		DeveloperInstructions: l.prompt(promptRole),
		CompositeReadRoots:    scope.CompositeReadRoots, GitData: scope.GitData,
		ProjectID: scope.ProjectID, ReadRoots: scope.ReadRoots, AvoidProvider: scope.AvoidProvider,
		Image: scope.Image,
	}
	opts.AllowWeb = slices.Contains([]string{"lead", "worker", "narrow"}, role) && !scope.AttachmentOnly
	if opts.AllowWeb {
		opts.DeveloperInstructions += "\nWeb access: on."
	}
	skillRole, trying := role, tries(role)
	if role == "conflict" || trying {
		opts.Role = "worker"
		opts.DisableImages = true
	}
	if trying { // a worker's turn, without its web search
		role, opts.Exact = "worker", true
	}
	if writable && role != "worker" && role != "narrow" && role != "conflict" {
		return nil, errors.New("only worker channels can edit project worktrees")
	}
	if role == "narrow" {
		opts.Role, opts.Narrow = "worker", true
	}
	opts.ReplyOnly, opts.KeepSession = scope.ReplyOnly, scope.KeepSession
	opts.Narrow = opts.Narrow || scope.Narrow
	if opts.Narrow {
		opts.Effort = "low"
	}
	if !scope.AttachmentOnly {
		if err := l.addSkillContext(&opts, skillRole, scope); err != nil {
			return nil, err
		}
	}
	if writable {
		opts.WritableRoot, opts.Cache = cwd, scope.Cache
	}
	if writable && !scope.ReplyOnly && !scope.AttachmentOnly && (role != "conflict" || scope.AllowOutsideWorkerCommands) {
		opts.AllowWorkerNetwork = true
		opts.UseHomeFolder = scope.UseHomeFolder
		opts.AllowOutsideWorkerCommands = scope.AllowOutsideWorkerCommands
	}
	if l.serves() {
		opts.DeveloperInstructions += scope.Chat
		if slices.ContainsFunc(scope.appTools, func(tool mcpproxy.Internal) bool { return tool.Name == "run_check" }) {
			opts.DeveloperInstructions += "\nThis part offers the run_check tool."
		}
	}
	switch {
	case opts.AllowOutsideWorkerCommands:
		opts.DeveloperInstructions += "\nCommands outside the sandbox: allowed, only with the app's run_host_command tool. Any other shell you have stays in the sandbox. Network: on."
	case opts.AllowWorkerNetwork:
		opts.DeveloperInstructions += "\nNetwork: on."
	default:
		opts.DeveloperInstructions += "\nNetwork: off."
	}
	return l.openSession(ctx, opts, mcpRole(role, writable, scope), scope)
}

// tries reports whether an agent of the role only tries something out: the
// Tester, the Reviewer, and the one that finds out whether a project can be
// worked on here (ready). What they change is not kept.
func tries(role string) bool { return role == "tester" || role == "reviewer" || role == "ready" }

// openTrying opens one of them on a model of the project's cost profile. Whose
// work it tries is a model too, or "": a model of another provider comes first
// then, and that model itself last. A small model works only when no other of
// its provider can now, but whether a project is ready is a small question.
func (l *Local) openTrying(ctx context.Context, folder, role, whose string, scope turnScope) (runner.Channel, error) {
	policy, err := l.Cost(ctx, scope.ProjectID)
	if err != nil {
		return nil, err
	}
	if policy == nil {
		return l.open(ctx, folder, role, "", "", true, scope)
	}
	models := slices.DeleteFunc(costprofile.Neutral(scope.ProjectID, policy.Models), func(model string) bool { return slices.Contains(policy.Small, model) })
	size := 1
	if role == "ready" {
		models, size = append(slices.Clone(policy.Small), models...), 0
	} else {
		models = append(models, policy.Small...)
	}
	provider, _ := SplitModel(whose)
	closeness := func(model string) int {
		switch other, _ := SplitModel(model); {
		case model == whose:
			return 2
		case other == provider:
			return 1
		}
		return 0
	}
	slices.SortStableFunc(models, func(a, b string) int { return closeness(a) - closeness(b) })
	err = errors.New("no model can work now")
	for _, model := range models {
		efforts := policy.Supported(model)
		if len(efforts) == 0 {
			continue
		}
		channel, openErr := l.open(ctx, folder, role, efforts[min(size, len(efforts)-1)], model, true, scope)
		if openErr == nil {
			return channel, nil
		}
		err = openErr
	}
	return nil, err
}

// prompt is the instructions of a role.
func (l *Local) prompt(role string) string {
	if l.cfg.Prompts == nil {
		return ""
	}
	raw, _ := fs.ReadFile(l.cfg.Prompts, role+".md")
	return string(raw)
}

// SplitModel splits a model such as codex:gpt-main. The provider is "" when it isn't named.
func SplitModel(model string) (string, string) {
	provider, name, qualified := strings.Cut(model, ":")
	if qualified && provider != "" && name != "" {
		return provider, name
	}
	return "", model
}

// Choice is what a session runs on, or the fallback when its channel can't say.
func Choice(channel runner.Channel, fallback string) (provider, model, effort string) {
	if s, ok := channel.(*session); ok {
		channel = s.Channel
	}
	if chosen, ok := channel.(interface {
		Choice() (provider, model, effort string)
	}); ok {
		provider, model, effort = chosen.Choice()
	}
	if provider == "" {
		provider, model = SplitModel(fallback)
	}
	return provider, model, effort
}
