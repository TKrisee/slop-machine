package project

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"

	"github.com/TKrisee/slop-machine/internal/store"
)

type checkSpec struct {
	Command string `json:"cmd"`
	Timeout int    `json:"timeout_s"`
}

type requirement struct {
	ID        string `json:"id"`
	Text      string `json:"text"`
	CheckHint string `json:"check_hint"`
}

type milestone struct {
	Number       int      `json:"n"`
	Name         string   `json:"name,omitempty"`
	Title        string   `json:"title"`
	Goal         string   `json:"goal,omitempty"` // "It's done when", for the customer and the review
	Requirements []string `json:"requirements"`
	TryIt        string   `json:"try_it,omitempty"`
}

type question struct {
	Text       string            `json:"text"`
	Setup      []store.SetupStep `json:"setup"` // what the customer does to set up what the Lead needs
	Options    []choice          `json:"options"`
	Assumption *string           `json:"assumption"`
	Blocking   bool              `json:"blocking"`
	Parts      []string          `json:"parts"` // the parts that wait for the answer; none means everything waits
}

// choice is one thing the customer could mean: the word for it, and how to
// tell it apart.
type choice struct {
	Label  string `json:"label"`
	Detail string `json:"detail"`
}

// accessRequest is a setting or a program a part needs, with what it is for
// in the words the customer reads.
type accessRequest struct {
	Access  string `json:"access"`
	What    string `json:"what"`
	Program string `json:"program,omitempty"`
}

type partSpec struct {
	AccessNeeds    []accessRequest `json:"access_needs,omitempty"`
	Needs          []connectorNeed `json:"needs,omitempty"`
	Submodules     []string        `json:"submodules,omitempty"`
	ReadSubmodules []string        `json:"read_submodules,omitempty"`
	SeedFolders    []string        `json:"seed_folders,omitempty"`
	Folder         string          `json:"folder,omitempty"`
	ID             string          `json:"id"`
	Title          string          `json:"title"`
	CommitTitle    string          `json:"commit_title,omitempty"` // when the repository has a form for those
	Goal           string          `json:"goal"`
	Requirements   []string        `json:"requirements"`
	Dependencies   []string        `json:"depends_on"`
	Check          checkSpec       `json:"check"`
	Skills         []string        `json:"skills"`
	Model          *string         `json:"model"`
	Effort         *string         `json:"effort"`
	Narrow         bool            `json:"narrow"`
	Image          bool            `json:"image,omitempty"`
	System         string          `json:"system,omitempty"`    // the GOOS of the only computers that can do it
	Computer       string          `json:"computer,omitempty"`  // the name of the one the customer asked for
	Milestone      int             `json:"milestone,omitempty"` // the next one's number for a part that begins early, else 0
	Received       []string        `json:"received,omitempty"`  // files that parts of a delivered milestone it builds on finished
	waited         string          // for its worker: what it waited for and has now
}

type planChanges struct {
	Keep   []string `json:"keep"`
	Cancel []string `json:"cancel"`
}

type planWorkspace struct {
	Folders []store.WarmFolder `json:"folders"`
}

type plan struct {
	Workspace *planWorkspace `json:"workspace,omitempty"`
	Revision  int            `json:"revision"`
	BasedOn   *int           `json:"based_on_revision"`
	Milestone milestone      `json:"milestone"`
	Parts     []partSpec     `json:"parts"`
	Changes   planChanges    `json:"changes"`
}

type imageRequest struct {
	Prompt string `json:"prompt"`
}

// intake is where a Shop message goes, one destination for each project it is
// about. What a new project is and how it is built is the Lead's start card.
type intake struct {
	Destinations []destination `json:"destinations"`
}

type destination struct {
	Route       string        `json:"route"`
	ProjectID   *string       `json:"project_id"`
	ForwardText *string       `json:"forward_text"`
	Name        *string       `json:"name"`
	Folders     []string      `json:"folders"`
	Question    *shopQuestion `json:"question"`
	Reply       *string       `json:"reply_md"`
	Image       *imageRequest `json:"image,omitempty"`
}

type shopQuestion struct {
	Text    string   `json:"text"`
	Options []choice `json:"options"`
}

// startProposal is the start card: what the customer reads, and what the app
// builds from once they press Start.
type startProposal struct {
	Understood   string        `json:"understood_md"`
	Existing     *string       `json:"existing_md"`
	Adding       *string       `json:"adding_md"`
	Goal         string        `json:"goal_md"`
	First        string        `json:"first_md"`
	Assuming     string        `json:"assuming_md"`
	Folder       *string       `json:"folder"`
	Brief        string        `json:"brief_md"`
	Requirements []requirement `json:"requirements"`
	Milestones   []milestone   `json:"milestones"`
}

type review struct {
	Milestone int               `json:"milestone"`
	Revision  int               `json:"revision"`
	Verdict   string            `json:"verdict"`
	Summary   string            `json:"summary_md"`
	Launch    *store.LaunchSpec `json:"launch"`
}

// reply is a chat message of the Lead, to the customer or to the agents it
// names, or an emoji on the message with that number.
type reply struct {
	To     []string `json:"to"`
	Text   string   `json:"text"`
	Detail string   `json:"detail"`
	On     int64    `json:"on"`
}

// roadmapChange is what a change of the project's goal does to its roadmap.
type roadmapChange struct {
	Requirements []requirement `json:"requirements"` // the new ones, and those that read differently now
	Milestones   []milestone   `json:"milestones"`   // every one that isn't delivered yet
}

type leadTurn struct {
	Replies     []reply        `json:"replies"`
	Questions   []question     `json:"questions"`
	Answered    []int64        `json:"answered"` // the questions the chat answered, by their number in it
	Rules       []string       `json:"rules_added"`
	Assumptions []string       `json:"assumptions_changed"`
	Dropped     []string       `json:"assumptions_dropped"` // rules and earlier notes that no longer hold, by ID
	Review      *review        `json:"review"`
	Plan        *plan          `json:"plan"`
	Roadmap     *roadmapChange `json:"roadmap,omitempty"`
	Done        bool           `json:"done"`
	GoOn        bool           `json:"go_on"` // the customer wants stopped or paused work to go on
	Pause       string         `json:"pause"` // the button that does what they want: "pause" or "pause-now"
	Start       *startProposal `json:"start,omitempty"`
	Waiting     []partWait     `json:"waiting"`
}

// pauses reports that the customer wrote, in the messages the turn heard, that
// all work should stop or pause. What else the turn was for waits for Resume.
func (t *leadTurn) pauses(heard []store.Message) bool {
	return (t.Pause == "pause" || t.Pause == "pause-now") && operatorMessage(heard).ID != ""
}

// partWait is a stopped part that goes on with another part, the answer to an open
// question or another project's word. On is its ID, for what the Lead calls it (Awaited).
type partWait struct {
	Part string `json:"part"`
	On   string `json:"on"`
}

// blocker is what the app can do about it when a worker can't go on. All of it
// can be empty: why it can't is in the summary.
type blocker struct {
	Access   string `json:"access,omitempty"`
	What     string `json:"what,omitempty"`
	Program  string `json:"program,omitempty"`   // that the app can install
	Server   string `json:"server,omitempty"`    // a connection of the customer's that the worker doesn't have
	WaitsFor string `json:"waits_for,omitempty"` // what the worker calls it (Awaited)
	TurnHere bool   `json:"turn_here,omitempty"` // it waits for what others use on this computer
	store.NewServer
}

type workerReport struct {
	runID   string  // Assigned by the app to the turn that returned this report.
	paused  bool    // The turn had to end before the work was done.
	Status  string  `json:"status"` // done or blocked
	Summary string  `json:"summary"`
	Message *string `json:"message"` // posted in the project chat
	Blocker blocker `json:"blocker"`
}

var partID = regexp.MustCompile(`^p-[a-z0-9-]{2,40}$`)

// validateIntake checks only what the engine needs to act on the routes.
func validateIntake(in intake, existing map[string]bool) error {
	if len(in.Destinations) == 0 {
		return errors.New("the message needs a destination")
	}
	for _, to := range in.Destinations {
		switch {
		case !slices.Contains([]string{"image", "answer", "existing", "new", "ask"}, to.Route):
			return fmt.Errorf("unknown route %q", to.Route)
		case to.Route == "image" && (to.Image == nil || strings.TrimSpace(to.Image.Prompt) == ""):
			return errors.New("an attachment-only image needs an image description")
		case to.Route == "answer" && absent(to.Reply):
			return errors.New("an answer needs reply_md")
		case to.Route == "existing" && (to.ProjectID == nil || !existing[*to.ProjectID] || absent(to.ForwardText)):
			return errors.New("existing route requires a known project and forward_text")
		case to.Route == "new" && absent(to.Name):
			return errors.New("a new project needs a name")
		case to.Route == "ask" && (to.Question == nil || strings.TrimSpace(to.Question.Text) == ""):
			return errors.New("asking needs a question")
		case len(in.Destinations) > 1 && (to.Route != "new" && to.Route != "existing" || absent(to.ForwardText)):
			return errors.New("several destinations are each new or existing, with the forward_text for that project")
		}
	}
	return nil
}

// validateStart checks a start card's roadmap and first plan, and that the
// customer has something to read in it.
func validateStart(start startProposal, first *plan) error {
	if slices.ContainsFunc([]string{start.Understood, start.Goal, start.First, start.Assuming}, func(text string) bool { return strings.TrimSpace(text) == "" }) {
		return errors.New("the start card needs understood_md, goal_md, first_md and assuming_md")
	}
	if first == nil || len(start.Milestones) == 0 {
		return errors.New("the start card comes with its milestones and the plan for the first one")
	}
	if err := validateRoadmap(start.Requirements, start.Milestones); err != nil {
		return err
	}
	return errors.Join(validatePlan(*first, nil, start.Milestones[0], start.Milestones[1:]...), first.tooLarge(plan{}, mostParts))
}

func validateRoadmap(requirements []requirement, roadmap []milestone) error {
	for i, item := range roadmap {
		if item.Number != i+1 {
			return fmt.Errorf("milestone %d must have the number %d", item.Number, i+1)
		}
		for _, id := range item.Requirements {
			if !slices.ContainsFunc(requirements, func(known requirement) bool { return known.ID == id }) {
				return fmt.Errorf("unknown milestone requirement %s", id)
			}
		}
	}
	return nil
}

// noteID names an assumption by its text, so that the Lead can drop it while
// others come and go.
func noteID(text string) string { return "n" + safeID(text)[:8] }

// changedRoadmap is the project's requirements and milestones after change.
// The delivered milestones stay as they are.
func (s *projectState) changedRoadmap(change *roadmapChange) ([]requirement, []milestone) {
	if change == nil {
		return s.Requirements, s.Roadmap
	}
	requirements := slices.Clone(s.Requirements)
	for _, item := range change.Requirements {
		if i := slices.IndexFunc(requirements, func(old requirement) bool { return old.ID == item.ID }); i >= 0 {
			requirements[i] = item
		} else {
			requirements = append(requirements, item)
		}
	}
	delivered := s.Roadmap
	if !s.Done {
		delivered = s.Roadmap[:s.Plan.Milestone.Number-1]
	}
	return requirements, append(slices.Clone(delivered), change.Milestones...)
}

// validateRevision checks a Lead turn's plan for milestone number, on the
// roadmap as the turn leaves it.
func (s *projectState) validateRevision(out leadTurn, number int) error {
	requirements, roadmap := s.changedRoadmap(out.Roadmap)
	if out.Roadmap != nil {
		if err := validateRoadmap(requirements, roadmap); err != nil {
			return err
		}
	}
	if number > len(roadmap) {
		return fmt.Errorf("add milestone %d to the roadmap", number)
	}
	if out.Plan == nil {
		return errors.New("a changed roadmap comes with a plan revision; keep the parts that go on")
	}
	before := s.before(number)
	return validatePlan(*out.Plan, &before, roadmap[number-1], roadmap[number:]...)
}

// before is the plan that one for milestone number revises: the current one,
// or what is planned of the next one already. Everything else that this builds
// on is delivered then.
func (s *projectState) before(number int) plan {
	was := s.Plan
	if number == was.Milestone.Number {
		return was
	}
	was.Milestone, was.Parts = milestone{Number: number}, nil
	for _, part := range s.Plan.Parts {
		if part.Milestone == number {
			part.Received = s.received(part)
			part.Dependencies = slices.DeleteFunc(slices.Clone(part.Dependencies), func(id string) bool { return s.Plan.part(id).Milestone != number })
			part.Milestone = 0
			was.Parts = append(was.Parts, part)
		}
	}
	return was
}

func absent(value *string) bool {
	return value == nil || strings.TrimSpace(*value) == ""
}

// validatePlan checks what the engine needs to run a plan: the roadmap
// milestone it belongs to, the next revision, real and unique part ids,
// acyclic dependencies, known requirement ids, kept parts it can reuse, and
// check commands it can run. Parts may belong to the first of the later
// milestones, but none of this one may need them. Coverage and wording are the
// Lead's call.
func validatePlan(next plan, previous *plan, expected milestone, later ...milestone) error {
	if next.Milestone.Number != expected.Number {
		return fmt.Errorf("plan must be for roadmap milestone %d", expected.Number)
	}
	if previous == nil {
		if next.Revision != 1 || next.BasedOn != nil {
			return fmt.Errorf("first revision must be 1 with null based_on_revision")
		}
	} else if next.BasedOn == nil || *next.BasedOn != previous.Revision || next.Revision != previous.Revision+1 {
		return fmt.Errorf("new plan must advance revision %d by one", previous.Revision)
	}
	known := make(map[string]bool)
	for _, part := range next.Parts {
		if !partID.MatchString(part.ID) || known[part.ID] {
			return fmt.Errorf("part id %q must be unique and match p-[a-z0-9-]", part.ID)
		}
		if err := validateCheck(part.Check); err != nil {
			return fmt.Errorf("part %s: %w", part.ID, err)
		}
		of := expected
		if part.Milestone != 0 {
			if len(later) == 0 || part.Milestone != later[0].Number {
				return fmt.Errorf("part %s is for milestone %d: a plan has parts of its own milestone and of the next one in the roadmap", part.ID, part.Milestone)
			}
			of = later[0]
		}
		for _, id := range part.Requirements {
			if !slices.Contains(of.Requirements, id) {
				return fmt.Errorf("part %s covers unknown requirement %s", part.ID, id)
			}
		}
		for _, dep := range part.Dependencies {
			if on := next.part(dep); on.ID == "" {
				return fmt.Errorf("part %s depends on unknown part %s", part.ID, dep)
			} else if part.Milestone == 0 && on.Milestone != 0 {
				return fmt.Errorf("part %s can't depend on %s, which is for the next milestone", part.ID, dep)
			}
		}
		known[part.ID] = true
	}
	for done := map[string]bool{}; len(done) < len(next.Parts); {
		ready := readyParts(next, done)
		if len(ready) == 0 {
			return fmt.Errorf("part dependencies contain a cycle")
		}
		for _, part := range ready {
			done[part.ID] = true
		}
	}
	return validateChanges(next, previous)
}

// mostParts is how many parts the Lead plans for a milestone at most.
const mostParts = 15

// tooLarge refuses a plan in which the milestone has more than most parts, or
// the next one more than mostParts. One that has more already goes on, but
// doesn't grow.
func (p plan) tooLarge(before plan, most int) error {
	n, had := len(p.current().Parts), len(before.current().Parts)
	early, begun := len(p.Parts)-n, len(before.Parts)-had
	if n > max(most, had) || early > max(mostParts, begun) {
		return fmt.Errorf("milestone %d can have %d parts at most and the next one %d, and this plan has %d and %d: leave to later milestones what their goals can be met without", p.Milestone.Number, max(most, had), max(mostParts, begun), n, early)
	}
	return nil
}

// validateChanges checks the two lists the engine acts on: a kept part's
// finished work is reused, so it must be unchanged; every other part of the
// previous revision must be cancelled, so its worker stops.
func validateChanges(next plan, before *plan) error {
	old := cmp.Or(before, &plan{})
	for _, id := range next.Changes.Keep {
		if part := old.part(id); part.ID == "" || !samePart(part, next.part(id)) {
			return fmt.Errorf("kept part %q must be unchanged from the previous revision", id)
		}
	}
	for _, part := range old.Parts {
		if !slices.Contains(next.Changes.Keep, part.ID) && !slices.Contains(next.Changes.Cancel, part.ID) {
			return fmt.Errorf("previous part %q must be kept or cancelled", part.ID)
		}
	}
	return nil
}

// part is the plan's part with this ID, or an empty one.
func (p plan) part(id string) partSpec {
	for _, part := range p.Parts {
		if part.ID == id {
			return part
		}
	}
	return partSpec{}
}

// current is the plan without the next milestone's parts.
func (p plan) current() plan {
	p.Parts = slices.DeleteFunc(slices.Clone(p.Parts), func(part partSpec) bool { return part.Milestone != 0 })
	return p
}

// fillKept adds the parts the Lead keeps and didn't write out again, each part
// in its old place. In a large milestone they are most of the plan, and no
// message reaches the Lead while it writes. What was planned early of a
// milestone that begins is kept without a word.
func (p *plan) fillKept(before plan, begins bool) {
	for i := range p.Parts {
		if p.Parts[i].Milestone == p.Milestone.Number {
			p.Parts[i].Milestone = 0
		}
	}
	if begins {
		said := p.Changes
		p.Changes = planChanges{}
		for _, part := range before.Parts {
			list := &p.Changes.Keep
			if slices.Contains(said.Cancel, part.ID) || p.part(part.ID).ID != "" && !slices.Contains(said.Keep, part.ID) {
				list = &p.Changes.Cancel
			}
			*list = append(*list, part.ID)
		}
	}
	var parts []partSpec
	for _, part := range before.Parts {
		if i := slices.IndexFunc(p.Parts, func(own partSpec) bool { return own.ID == part.ID }); i >= 0 {
			p.Parts[i].Received = part.Received
			parts, p.Parts = append(parts, p.Parts[i]), slices.Delete(slices.Clone(p.Parts), i, i+1)
		} else if slices.Contains(p.Changes.Keep, part.ID) {
			parts = append(parts, part)
		}
	}
	p.Parts = append(parts, p.Parts...)
}

// settleChanges starts a kept part again when a part it builds on does.
func (p *plan) settleChanges() {
	for i := 0; i < len(p.Changes.Keep); i++ {
		id := p.Changes.Keep[i]
		if slices.ContainsFunc(p.Parts, func(part partSpec) bool {
			return part.ID == id && slices.ContainsFunc(part.Dependencies, func(dep string) bool { return !slices.Contains(p.Changes.Keep, dep) })
		}) {
			p.Changes.Keep, p.Changes.Cancel = slices.Delete(p.Changes.Keep, i, i+1), append(p.Changes.Cancel, id)
			i = -1
		}
	}
}

// samePart compares parts as saved, so an empty list and a missing one match.
func samePart(a, b partSpec) bool {
	left, errA := json.Marshal(a)
	right, errB := json.Marshal(b)
	return errA == nil && errB == nil && string(left) == string(right)
}

func validateCheck(check checkSpec) error {
	if strings.TrimSpace(check.Command) == "" {
		return fmt.Errorf("check needs a command")
	}
	if check.Timeout < 10 || check.Timeout > 3600 {
		return fmt.Errorf("its check can have 10 to 3600 seconds, not %d: split what takes longer over several parts", check.Timeout)
	}
	return nil
}

// validateReport refuses that a worker can't go on when it hasn't tried, or
// needs a program that the app can't install or a connector that isn't in off.
func (e *Engine) validateReport(ctx context.Context, report workerReport, off []string, untried func() error) error {
	if report.Status != "blocked" || report.paused {
		return nil
	}
	if need := report.Blocker; need.Access == "mcp" && need.Command != "" {
		if err := e.cfg.Addable(ctx, need.Server, need.NewServer); err != nil {
			return err
		}
	} else if need.Access == "mcp" && !slices.Contains(off, need.Server) {
		return fmt.Errorf("server must be the exact name of a connector that isn't there for you now, one of %q", off)
	}
	if err := untried(); err != nil || report.Blocker.Program == "" {
		return err
	}
	return e.cfg.Installable(ctx, report.Blocker.Program)
}
