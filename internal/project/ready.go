package project

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/TKrisee/slop-machine/internal/bench"
	"github.com/TKrisee/slop-machine/internal/runner"
	"github.com/TKrisee/slop-machine/internal/store"
	"github.com/TKrisee/slop-machine/internal/workspace"
)

// Nobody says which project needs what. The first time a project has work, an
// agent on each of the other computers finds out in a copy whether it can be
// worked on there. Until it says yes, the main computer does the work. The
// settings keep the answer, and what that computer can use or several parts that
// couldn't go on there change it.

const (
	// readyLimit is long enough for the first import or build of a large
	// project. The first part there then begins with it.
	readyLimit = 75 * time.Minute
	// A trial that fails by itself, such as without any allowance left, says
	// nothing about the computer. No work waits for the next one.
	untriedAgain = time.Hour
	untriedThere = "An agent couldn't try it out there. The app asks again after an hour."
	trialPrefix  = "ready:" // of the engine's name for one, then the computer, a colon and the channel
)

type readyReport struct {
	Ready    bool     `json:"ready"`
	Missing  *string  `json:"missing"`
	Programs []string `json:"programs"` // all that is missing, when the app can install it
}

// trial is that question for one computer.
type trial struct {
	on                   bench.Computer
	projectID, channelID string
	members              []memberState // the main folder first
	programs             []string      // that the app installs there first
	about                string
	key                  string
}

// newTrials are the ones a project needs now. busy has those that run: each
// computer looks at one project after the other.
func (e *Engine) newTrials(ctx context.Context, s *projectState, busy map[string]bool, wakeAt func(time.Time)) (trials []trial) {
	if e.cfg.Computers == nil || s.Starting || s.Done || s.Control != "" || s.Plan.Revision == 0 {
		return nil
	}
	list := e.computers()
	fit := slices.Clone(list) // with the project's web servers
	settings, err := e.cfg.Store.Settings(ctx)
	if errors.Join(err, e.ownRules(ctx, s.ProjectID, fit)) != nil || settings.ProjectComputers[s.ProjectID] != "" { // the operator has chosen
		return nil
	}
	for i, c := range list[1:] {
		key := trialPrefix + c.ID + ":" + s.ChannelID
		found, tried := settings.ProjectReadiness[s.ProjectID][c.ID]
		working := func(other string) bool { return strings.HasPrefix(other, trialPrefix+c.ID+":") }
		if slices.ContainsFunc(slices.Collect(maps.Keys(busy)), working) || !c.Reachable || !c.Disk || c.Small || len(c.Providers) == 0 || tried && found.Missing != untriedThere {
			continue
		}
		if later := found.At.Add(untriedAgain); time.Now().Before(later) {
			wakeAt(later)
			continue
		}
		run := trial{on: c, projectID: s.ProjectID, channelID: s.ChannelID, members: slices.Clone(s.Members), key: key,
			about: "What the customer asked for, also to see which language they write:\n" + s.Request + "\n\nAbout the project:\n" + s.Brief}
		planned, fits := "", []partSpec(nil)
		fit[i+1].NoPrograms = nil           // the app tries again to install them
		for _, part := range s.Plan.Parts { // one that can't go there says nothing about the project
			if e.partAccess(ctx, s, part, c.ID) == nil && s.demand(part).Lacks(fit[i+1]) == "" {
				fits = append(fits, part)
				planned += fmt.Sprintf("\n- %s: %s Its check on the main computer: `%s`", part.Title, part.Goal, part.Check.Command)
				if programs, _, _ := e.programs(ctx, part); len(programs) != 0 {
					planned += " It needs " + strings.Join(programs, ", ") + "."
				}
			}
		}
		if planned != "" {
			run.programs, _, _ = e.programs(ctx, fits...)
			run.about += "\n\nWhat is being built now:" + planned
		}
		trials = append(trials, run)
	}
	return trials
}

// askThere has an agent on the other computer find out.
func (e *Engine) askThere(ctx context.Context, t trial) (report readyReport, err error) {
	defer e.cfg.Computers.Trying(t.projectID, t.on.ID)()
	var folders []workspace.Checkout
	for _, member := range t.members {
		tip, err := e.cfg.Workspaces.InternalTip(ctx, member.Repository)
		if err != nil {
			return report, err
		}
		folders = append(folders, wholeCopy(member.Repository, tip))
	}
	err = e.visit(ctx, t.on, t.projectID, folders, t.programs, readyLimit, bench.Seat{Role: "ready"}, func(ctx context.Context, place bench.Place, channel runner.Channel) (bool, error) {
		input := "Find out whether agents can work on the project in " + place.Tree().Path + " on this computer."
		if roots := place.Tree().SiblingFolders(); len(roots) != 0 {
			input += " Its other folders, read-only: " + strings.Join(roots, ", ") + "."
		}
		on, _ := e.computer(t.on.ID) // after the app tried to install them
		ctx, untried := bench.Untried(ctx)
		err := e.askValid(ctx, channel, nil, "Ready", input+"\n"+t.about+on.AboutPrograms(t.programs), &report, func() error {
			if report.Ready != (absent(report.Missing) && len(report.Programs) == 0) {
				return errors.New("missing or programs says what isn't there, and only when ready is false")
			}
			return errors.Join(untried(), e.cfg.Installable(ctx, report.Programs...), on.Installable(report.Programs))
		})
		report.Ready = err == nil && (report.Ready || len(report.Programs) != 0)
		return report.Ready, err
	})
	return report, err
}

// tryThere keeps the answer, which a part may wait for.
func (e *Engine) tryThere(ctx context.Context, t trial) error {
	defer func() { e.activeMu.Lock(); e.wakeBuild(t.channelID); e.activeMu.Unlock() }()
	ctx, leave := e.cfg.Gate.Hold(ctx) // the answer is only saved at the end
	defer leave()
	report, err := e.askThere(ctx, t)
	found := store.Readiness{Ready: report.Ready, At: time.Now()}
	switch {
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.Is(err, bench.ErrAway):
		return nil // once it is back
	case err != nil:
		slog.Warn("An agent couldn't find out whether a project can be worked on", "project", t.projectID, "computer", t.on.Name, "error", err)
		found.Missing = untriedThere
	case !report.Ready:
		found.Missing = *report.Missing
	}
	if now, _ := e.computer(t.on.ID); able(now) != able(t.on) {
		return nil // agents may use something else there by now, so one looks again
	}
	if known, err := e.cfg.Store.ProjectReadiness(ctx, t.projectID); err != nil || !slices.Contains([]string{"", untriedThere}, known[t.on.ID].Missing) {
		return err // a worker there has found something missing meanwhile
	}
	slog.Debug("a project was tried on a computer", "project", t.projectID, "computer", t.on.Name, "ready", found.Ready, "missing", found.Missing)
	if err := e.cfg.Store.SaveReadiness(ctx, t.projectID, t.on.ID, found); !errors.Is(err, store.ErrInvalid) { // it may have been removed
		return err
	}
	return nil
}

// able is what agents may use on a computer.
func able(c bench.Computer) string {
	return fmt.Sprint(c.Access, slices.Sorted(slices.Values(c.Servers)))
}
