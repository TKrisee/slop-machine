package project

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/TKrisee/slop-machine/internal/store"
)

// One flow asks for access. Work needs a project setting that is off: a
// connector for the lead or workers, or a higher access level. Or it needs one of the operator's own
// skills that isn't in the library, or a program that isn't installed. The
// Lead states it on a plan part, or a worker reports it. One card asks Allow or Deny, in words that say
// what it means for the customer, and the store applies the answer and keeps
// it on the card.
// A part's need makes only that part wait: the rest of the milestone runs on
// while the card is open. Allow resumes the work. Deny hands the milestone
// back to the Lead to plan around it.

// A connectorNeed with a Command is for an MCP server that isn't there yet, and
// What it is, in the agent's plain words. The yes adds it.
type connectorNeed struct {
	Server string `json:"server"`
	Role   string `json:"role"`
	store.NewServer
	What string `json:"what,omitempty"`
}

// accessNeed is what a part or turn returns when it needs a setting that is
// off. access is outside_sandbox, home_folder, full_access, program, skill or mcp; a skill
// need names the skill, an mcp need the server by name or registry ID, and
// the role that needs it. what is the need in the agent's plain words, such as
// "Unity on your computer". program is the name of one that the app can install,
// and Command is that of a server which isn't there yet, with Key if it needs one.
type accessNeed struct {
	store.NewServer
	access, server, role, what, program string
}

func (n *accessNeed) Error() string {
	return strings.TrimSpace(fmt.Sprintf("the work needs access: %s %s %s", n.access, cmp.Or(n.program, n.server), n.role))
}

// connectorsOff are the customer's connectors that an agent doesn't have, by role:
// they are off, or it works on another computer that they don't start on.
func (e *Engine) connectorsOff(ctx context.Context, projectID, on string, roles ...string) (map[string][]string, error) {
	servers, err := e.cfg.Store.MCPPermissionServers(ctx, projectID)
	there, _ := e.computer(on)
	off := map[string][]string{}
	for _, server := range servers {
		for _, role := range roles {
			if (server.Roles.Of(role) == store.MCPOff || slices.Contains(there.Broken, server.Revision)) && !slices.Contains(there.Servers, server.Name) {
				off[role] = append(off[role], server.Name)
			}
		}
	}
	return off, err
}

// partAccess returns the first need of the part that is off. The highest access
// level comes first (their names sort that way), because it includes the others:
// one card is enough. For a part on another computer, which was chosen because it
// has the rest, only the yes to a program and to a connection count.
func (e *Engine) partAccess(ctx context.Context, s *projectState, part partSpec, on string) error {
	var needs []*accessNeed
	there, _ := e.computer(on)
	for _, need := range part.AccessNeeds {
		if need.Program == "" && on == "" || need.Program != "" && e.cfg.Programs.Missing(ctx, need.Program) {
			needs = append(needs, &accessNeed{access: need.Access, what: need.What, program: need.Program})
		}
	}
	for _, need := range part.Needs {
		if need.Role == "lead" || !slices.Contains(there.Servers, need.Server) { // one that is set up there needs no yes
			needs = append(needs, &accessNeed{access: "mcp", server: need.Server, role: need.Role, NewServer: need.NewServer, what: need.What})
		}
	}
	slices.SortStableFunc(needs, func(a, b *accessNeed) int { return strings.Compare(a.access, b.access) })
	for _, need := range needs {
		wait, err := e.accessWait(ctx, s, need)
		if err != nil {
			return err
		}
		if wait != nil || need.program != "" { // never without a yes, also when a Deny has just taken it off the plan
			return need
		}
	}
	return nil
}

// accessWait builds the card for a need, or nil when the setting is on or
// the need names nothing the operator could turn on.
func (e *Engine) accessWait(ctx context.Context, s *projectState, need *accessNeed) (*operatorWait, error) {
	grant := store.PermissionRequest{ProjectID: s.ProjectID}
	wait := &operatorWait{Kind: waitAccess}
	card := &wait.Payload
	what := need.what
	switch need.access {
	case "home_folder":
		what = cmp.Or(what, "your sign-ins")
		grant.Kind = "useHomeFolder"
		card.Assumption = "Allow sets this project's access level to High: the agents can use your programs and sign-ins and read your files. They can only change their own copy of the project."
	case "outside_sandbox":
		what = cmp.Or(what, "the programs on your computer")
		grant.Kind = "workerCommandsOutsideSandbox"
		card.Assumption = "Allow sets this project's access level to Medium: the agents can use your programs and read your files. They can only change their own copy of the project."
	case "full_access":
		what = cmp.Or(what, "everything on your computer")
		grant.Kind = "fullAccess"
		card.Assumption = "Allow sets this project's access level to Full, the highest: nothing protects your files from the agents any more, and a mistake can change or delete any of them. Allow it only on a computer that holds nothing you would miss."
	case "program":
		s.mu.Lock()
		parts := slices.Clone(s.Plan.Parts)
		s.mu.Unlock()
		_, names, all := e.programs(ctx, parts...) // one card for all of them
		if !slices.Contains(names, need.program) { // the Lead's matter
			return nil, nil
		}
		what, grant.Kind, grant.Programs = all, "program", strings.Join(names, " ")
		card.Assumption = "The app installs " + strings.Join(names, " and ") + " in its own folder on each computer that does the work. Nothing else there changes."
	case "protected_folders":
		grant.Kind, grant.Folders = "folders", what
		names := strings.ReplaceAll("`"+strings.ReplaceAll(what, "\n", "`, `")+"`", "`.`", "the project folder itself")
		card.Question = "Finished work has to go where your project is protected against changes: " + names + ". Allow it?"
		card.Assumption = "Allow turns the protection off for a moment, puts the work there and turns it on again. Deny leaves these folders as they are, and the lead looks for another way."
	case "skill":
		grant.Kind, grant.SkillName = "skillImport", need.server
		wait.Kind = waitPersonalSkill
		card.Question = fmt.Sprintf("An agent wants to use your own skill %s. Allow it?", need.server)
		card.Assumption = "Allow copies the skill into Slop Machine. Your own copy stays as it is."
	case "mcp":
		servers, err := e.cfg.Store.MCPPermissionServers(ctx, s.ProjectID)
		if err != nil {
			return nil, err
		}
		index := slices.IndexFunc(servers, func(server store.MCPPermissionServer) bool {
			return strings.EqualFold(server.Name, need.server) || server.ID == need.server
		})
		grant.Kind, grant.Role = "mcp", need.role
		card.Assumption = "A card asks you before they use a tool you haven't decided about."
		if index < 0 && need.Command != "" {
			grant.ServerName, grant.NewServer = need.server, need.NewServer
			card.Question = "This project needs " + cmp.Or(what, "another tool for the agents") + ". Allow the app to add the MCP server " + need.server + "?"
			card.Assumption = fmt.Sprintf("An MCP server is a program that gives the agents more tools. The app downloads this one, `%s`, and starts it on each computer that does the work. It can read files and use the internet there, and write only where the agents can. ", need.Command) + card.Assumption
		} else if index >= 0 && servers[index].Roles.Of(need.role) == store.MCPOff {
			grant.ServerID, grant.ServerRevision = servers[index].ID, servers[index].Revision
			what = "your connection to " + servers[index].Name
			card.Assumption = "The agents can then work there in your name. " + card.Assumption
		} else {
			return nil, nil
		}
	default:
		return nil, nil
	}
	if wait.Kind == waitAccess {
		if on, err := e.cfg.Store.PermissionOn(ctx, grant); on || err != nil {
			return nil, err
		}
		card.Question = cmp.Or(card.Question, "This project needs "+what+". Allow it?")
	}
	card.Grant = grant
	return wait, nil
}

// pauseForPermission turns a failure that needs access into the one card.
// A part's failure (part names it) makes only that part wait for the card.
func (e *Engine) pauseForPermission(ctx context.Context, s *projectState, cause error, part string) (bool, error) {
	var need *accessNeed
	if !errors.As(cause, &need) {
		return false, nil
	}
	wait, err := e.accessWait(ctx, s, need)
	if err != nil || wait == nil && (need.access == "program" || !s.Wait.asks()) {
		return false, err
	}
	// One card at a time: it replaces a pause, and a part with the same need
	// joins an open card. One with another need asks once that is answered.
	// What held the whole project still does.
	s.mu.Lock()
	all := s.paused() || s.Wait.asks() && len(s.Wait.Payload.Parts) == 0
	if !s.Wait.asks() {
		s.Wait = wait
	}
	parts := &s.Wait.Payload.Parts
	if wait == nil || wait.Payload.Grant != s.Wait.Payload.Grant {
		parts = &s.Wait.Payload.Later
	}
	// The milestone itself, "", waits for its own card only behind another one.
	if (part != "" || wait != nil && parts == &s.Wait.Payload.Later) && !all && !slices.Contains(*parts, part) {
		*parts = append(*parts, part)
	}
	s.mu.Unlock()
	if err := e.save(ctx, s); err != nil {
		return true, err
	}
	return true, e.showWait(ctx, s)
}

// dropCard ends an access card's wait when the new plan has none of the parts
// that wait for it, and returns the card. Work that still needs the access
// asks again.
func (s *projectState) dropCard() string {
	if !s.Wait.asks() {
		return ""
	}
	s.Wait.Payload.Parts = slices.DeleteFunc(s.Wait.Payload.Parts, func(id string) bool {
		return !slices.ContainsFunc(s.Plan.Parts, func(part partSpec) bool { return part.ID == id })
	})
	if len(s.Wait.Payload.Parts) != 0 {
		return ""
	}
	card := s.Wait.CardID
	s.Wait = nil
	return card
}

func (e *Engine) showPermissionQuestion(ctx context.Context, s *projectState, wait *operatorWait) error {
	card := wait.Payload
	grant := card.Grant
	// One card per need and milestone: a need asked again reuses a Deny. A
	// new card, keyed after the last one, asks again after an Allow whose
	// setting is off again, and after a card that was closed unanswered.
	need := fmt.Sprintf("access:%d:%s:%s:%s:%s:%s", s.Plan.Milestone.Number, grant.Kind, grant.ServerID, grant.Role, grant.ServerRevision, grant.SkillName+grant.Programs+grant.Folders+grant.Command)
	if grant.Programs+grant.Folders != "" { // no switch in Settings: a new plan may ask again after a Deny
		need += fmt.Sprintf(":%d", s.Plan.Revision)
	}
	key := need
	for {
		card, err := e.cfg.Store.SaveQuestion(ctx, store.QuestionInput{
			ChannelID: s.ChannelID, ClientID: key, Blocking: true,
			Question: card.Question, Assumption: card.Assumption, Continuing: "The work that needs this waits for your answer.", Permission: &grant,
			Options: []store.QuestionOption{{ID: "allow_permission", Label: "Allow"}, {ID: "decline_permission", Label: "Deny"}},
		})
		if errors.Is(err, store.ErrNotFound) {
			// The setting is on already, or the connector is gone: nothing to ask.
			return e.settleAccess(ctx, s, true)
		}
		if err != nil {
			return err
		}
		q := card.Card.QuestionCard
		if q.Answered != "" && (q.PermissionGranted || q.AnswerMessageID == "") {
			key = need + ":" + card.ID
			continue
		}
		s.mu.Lock()
		wait.CardID = card.ID
		s.mu.Unlock()
		if q.Answered != "" {
			return e.settleAccess(ctx, s, false)
		}
		return e.save(ctx, s)
	}
}

// reconcileManualAccessQuestions settles the card the operator answered by
// turning the setting on in Project settings instead.
func (e *Engine) reconcileManualAccessQuestions(ctx context.Context, s *projectState) error {
	wait := s.Wait
	if wait == nil || wait.CardID == "" {
		return nil
	}
	message, err := e.cfg.Store.Message(ctx, wait.CardID)
	if err != nil || message.Card == nil || message.Card.QuestionCard == nil || !message.Card.PermissionGranted || message.Card.AnswerMessageID != "" {
		return err
	}
	return e.settleAccess(ctx, s, true)
}

// settleAccess ends the wait. Allow resumes the work. Deny goes to the
// Lead to plan around.
func (e *Engine) settleAccess(ctx context.Context, s *projectState, allowed bool, answers ...string) error {
	wait := s.Wait
	if wait.Kind == waitPersonalSkill {
		return e.settleSkillImport(ctx, s, allowed, answers...)
	}
	programs := strings.Fields(wait.Payload.Grant.Programs)
	s.mu.Lock()
	s.Wait = nil
	for i, part := range s.Plan.Parts { // no other card asks again for a program they don't want
		s.Plan.Parts[i].AccessNeeds = slices.DeleteFunc(slices.Clone(part.AccessNeeds), func(need accessRequest) bool { return !allowed && slices.Contains(programs, need.Program) })
		s.Plan.Parts[i].Needs = slices.Clone(part.Needs)
		for j, need := range part.Needs { // it is one of the customer's now, until they remove it
			if allowed && wait.Payload.Grant.Command != "" && strings.EqualFold(need.Server, wait.Payload.Grant.ServerName) {
				s.Plan.Parts[i].Needs[j].NewServer = store.NewServer{}
			}
		}
	}
	s.mu.Unlock()
	s.setPause(ctx) // the Lead may get a turn for it below
	if allowed {
		if len(programs) != 0 {
			e.cfg.Programs.Allow(programs...)
		}
		if folders := wait.Payload.Grant.Folders; folders != "" && s.Delivery != nil {
			s.Delivery.Open = append(s.Delivery.Open, strings.Split(folders, "\n")...)
		}
		return e.save(ctx, s, answers...)
	}
	card := wait.Payload
	declined := fmt.Sprintf("Answer to %q: Deny. The work goes on without it.", card.Question)
	s.assume(declined)
	if err := e.save(ctx, s, answers...); err != nil {
		return err
	}
	if _, err := e.cfg.Store.SendAppMessage(ctx, store.AppMessageInput{ChannelID: s.ChannelID, ClientID: "without:" + wait.CardID,
		Text: "OK, I'll do the work without it."}); err != nil {
		return err
	}
	if len(card.Parts) != 0 { // the rest goes on
		var err error
		for _, part := range s.Plan.Parts {
			if slices.Contains(card.Parts, part.ID) {
				err = errors.Join(err, e.partStopped(ctx, s, partResult{part: part,
					err: errors.New(declined + " Return a revised plan in which the part neither needs nor names it.")}))
			}
		}
		return err
	}
	if card.Grant.Folders != "" {
		s.Delivery = nil // what the Lead plans now is delivered instead
	}
	cause := &workFailure{cause: errors.New(declined)}
	handled, err := e.repairWorkFailure(ctx, s, cause)
	if errors.Is(err, errInputPending) { // the Lead is busy: it reads this next
		_, err = e.cfg.Store.SendAppMessage(ctx, store.AppMessageInput{ChannelID: s.ChannelID, ClientID: stoppedNote + ":" + rand.Text(), TargetMemberID: leadID(s.ProjectID),
			Text: "The Lead is still busy with something else and plans around this next.", Detail: declined + " Return a revised plan that neither needs nor names it."})
		e.Wake()
	}
	if handled {
		return err
	}
	s.pause(time.Time{}, declined)
	return errors.Join(e.save(ctx, s), e.progress(ctx, s, "paused", "Paused. Write in the chat how to go on, or turn it on in the project's settings and press Resume."))
}
