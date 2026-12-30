package store

import (
	"cmp"
	"context"
	"crypto/rand"
	"database/sql"
	"errors"
	"maps"
	"slices"
	"strings"
)

// ToolDecision is what the operator decided for good about a tool of an MCP
// server, for one role in one project.
type ToolDecision struct {
	Server string `json:"server"` // its ID
	Role   string `json:"role"`
	Tool   string `json:"tool"`
	Allow  bool   `json:"allow"`
}

// ToolCall is a call of an MCP server's tool that an agent wants to make.
type ToolCall struct {
	ProjectID, Role    string
	Member             string // the worker, Reviewer or Tester who wants to make it, by ID
	ServerID, Revision string // the server as it was when the agent got it
	Server, Tool       string // by their names
	About, Arguments   string // what the server says of the tool, and a line for each argument
}

// ToolAnswer is whether an agent may make a call.
type ToolAnswer string

const (
	ToolAllowed ToolAnswer = "allowed"
	ToolOff     ToolAnswer = "off"    // the whole server is, for this role
	ToolNever   ToolAnswer = "never"  // the operator decided so for good
	ToolDenied  ToolAnswer = "denied" // this once
	ToolPaused  ToolAnswer = "paused" // the project is, so nobody is asked
)

const (
	callOfTool  = "mcpTool" // the kind of the card for a call
	alwaysAllow = "always_allow"
	neverAllow  = "never_allow"
	pausedCall  = "The work was paused or stopped. When the tool is still needed, you will be asked again."
)

// toolCall reports a card that asks for one call of a tool.
func (q *QuestionCard) toolCall() bool { return q.Permission != nil && q.Permission.Kind == callOfTool }

// MCPRules is what counts now for a server in a project, for one role.
type MCPRules struct {
	Mode    MCPMode
	Decided map[string]bool // by tool, whether it is allowed
	paused  bool            // nobody is asked now
}

// Answer is what the rules say about a tool, or "" when the operator is to be asked.
func (r MCPRules) Answer(tool string) ToolAnswer {
	allowed, decided := r.Decided[tool]
	switch {
	case r.Mode == MCPOff:
		return ToolOff
	case decided && !allowed:
		return ToolNever
	case decided || r.Mode == MCPAll:
		return ToolAllowed
	case r.paused:
		return ToolPaused
	}
	return ""
}

// MCPRules reads what counts now for a server as it was at that revision. It is
// off when it has been changed or removed since. On a computer that helps another
// one, its operator has set a server up for all work there.
func (s *Store) MCPRules(ctx context.Context, projectID, role, id, revision string) (MCPRules, error) {
	rules := MCPRules{Mode: MCPAll, Decided: map[string]bool{}}
	if projectID != AnyProject {
		settings, err := readSettings(ctx, s.db)
		project, _, projectErr := lookupProjectChannel(ctx, s.db, projectID)
		pausing, pausingErr := s.pressed(ctx, projectID, "pause pause-now stop")
		if err := errors.Join(err, projectErr, pausingErr); err != nil {
			return MCPRules{}, err
		}
		for _, tool := range settings.ProjectTools[projectID] {
			if tool.Server == id && tool.Role == role {
				rules.Decided[tool.Tool] = tool.Allow
			}
		}
		// The Lead answers the operator in a paused project too, so they are there.
		rules.Mode, rules.paused = project.MCPServers[id].Of(role), pausing || project.Status == "paused" && role != "lead"
	}
	// Last, because a change of the server also drops the decisions.
	rows, err := s.mcpRows(ctx, mcpRoleScope+" AND m.id=? AND m.revision=?", projectID, role, id, revision)
	if err != nil || len(rows) != 1 {
		return MCPRules{}, err
	}
	return rules, nil
}

// MayCall is the one answer to whether an agent may make a call now, wherever it
// works. When the operator hasn't decided about the tool, a card asks them, for as
// long as ctx lasts.
func (s *Store) MayCall(ctx context.Context, call ToolCall) (answer ToolAnswer, err error) {
	card, agent := "", ""
	defer func() {
		if card != "" { // it stands only when the operator answered this very card
			note := map[ToolAnswer]string{ToolAllowed: "It may use the tool by now.", ToolNever: "It may never use the tool by now.",
				ToolOff: "The server is off by now.", ToolPaused: pausedCall}[answer]
			err = errors.Join(err, s.CloseQuestion(context.WithoutCancel(ctx), card, cmp.Or(note, agent+" isn't waiting for this any more.")))
		}
	}()
	for {
		changed := s.EventsChanged()
		var asked QuestionCard
		if card != "" { // before the rules, because Always and Never change both
			message, err := queryMessage(ctx, s.db, "WHERE m.id=?", card)
			if err != nil {
				return "", err
			}
			asked = *message.Card.QuestionCard
		}
		rules, err := s.MCPRules(ctx, call.ProjectID, call.Role, call.ServerID, call.Revision)
		if err != nil {
			return "", err
		}
		if decided := rules.Answer(call.Tool); decided != "" {
			return decided, nil
		} else if asked.PermissionGranted {
			return ToolAllowed, nil
		} else if asked.Answered == pausedCall {
			return ToolPaused, nil
		} else if asked.Answered != "" {
			return ToolDenied, nil
		}
		if card == "" {
			if agent, err = s.agentName(ctx, call); err == nil {
				card, err = s.askForCall(ctx, call, agent)
			}
			if err != nil {
				return "", err
			}
		}
		select {
		case <-changed:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
}

func (s *Store) agentName(ctx context.Context, call ToolCall) (string, error) {
	if call.Role == "lead" {
		call.Member = "lead:" + call.ProjectID
	}
	member, err := s.Member(ctx, call.ProjectID, call.Member)
	if errors.Is(err, ErrNotFound) {
		return "An agent", nil
	}
	return member.Name, err
}

func (s *Store) askForCall(ctx context.Context, call ToolCall, agent string) (string, error) {
	_, channel, err := lookupProjectChannel(ctx, s.db, call.ProjectID)
	if err != nil {
		return "", err
	}
	servers, err := s.mcpRows(ctx, " WHERE m.id=? AND m.revision=?", call.ServerID, call.Revision)
	if err != nil {
		return "", err
	}
	from := ""
	if len(servers) == 1 {
		// The operator can have typed arguments behind it, and a key among them.
		if got, _, _ := strings.Cut(servers[0].meta.Command, " "); publicPackage.MatchString(got) {
			from = call.Server + " comes from `" + got + "`. "
		}
	}
	tool := strings.Join(strings.Fields(strings.ReplaceAll(call.Tool, "`", "'")), " ") // it is the server's word
	who := map[string]string{"lead": "the Lead", "worker": "all workers"}[call.Role]
	card, err := s.SaveQuestion(ctx, QuestionInput{
		ChannelID: channel.ID, ClientID: "call-" + rand.Text(),
		Question: agent + " wants to use the tool `" + tool + "` of the MCP server " + call.Server + ".",
		Continuing: from + agent + " waits for this, the others go on. With **Always allow** or **Never allow** you aren't asked about this tool again, for " + who + " in this project. " +
			"If no card should ask about " + call.Server + " any more, set it to **Everything** for " + who + " under **Settings** > **Projects** > this project.",
		Permission: &PermissionRequest{Kind: callOfTool, ProjectID: call.ProjectID, ServerID: call.ServerID, Role: call.Role,
			Tool: call.Tool, About: call.About, Arguments: call.Arguments},
		Options: []QuestionOption{{ID: allowPermission, Label: "Allow once"}, {ID: alwaysAllow, Label: "Always allow"},
			{ID: "decline_permission", Label: "Deny"}, {ID: neverAllow, Label: "Never allow"}},
	})
	return card.ID, err
}

// answerCall settles the card of a call, of connecting two projects or of a version,
// with the button that the operator pressed. It is no message in the chat: only the
// agent's call or message, or the version, waits for it.
func (s *Store) answerCall(ctx context.Context, cardID, pressed string) (Message, error) {
	return writeValue(ctx, s, func(tx *sql.Tx) (Message, error) {
		card, err := queryMessage(ctx, tx, "WHERE m.id=?", cardID)
		if err != nil {
			return Message{}, err
		}
		chosen, asked := option(card.Card.QuestionCard, pressed), card.Card.Permission
		if chosen == nil || card.Card.Answered != "" {
			return Message{}, ErrInvalid
		}
		card.Card.Answered, card.Card.PermissionGranted = chosen.Label, pressed == allowPermission || pressed == alwaysAllow
		if pressed == alwaysAllow || pressed == neverAllow {
			err = decideTool(ctx, tx, asked.ProjectID, ToolDecision{asked.ServerID, asked.Role, asked.Tool, pressed == alwaysAllow}, true)
		} else if card.Card.connects() && pressed == allowPermission {
			err = connect(ctx, tx, card)
		}
		return card, errors.Join(err, saveResolvedQuestion(ctx, tx, card))
	})
}

// DecideTool changes what the operator decided about a tool, or forgets it.
func (s *Store) DecideTool(ctx context.Context, projectID string, tool ToolDecision, keep bool) error {
	if tool.Server == "" || tool.Tool == "" || tool.Role != "lead" && tool.Role != "worker" {
		return ErrInvalid
	}
	return s.write(ctx, func(tx *sql.Tx) error { return decideTool(ctx, tx, projectID, tool, keep) })
}

func decideTool(ctx context.Context, tx *sql.Tx, projectID string, tool ToolDecision, keep bool) error {
	if _, _, err := lookupProjectChannel(ctx, tx, projectID); err != nil {
		return err
	}
	settings, err := readSettings(ctx, tx)
	if err != nil {
		return err
	}
	tools := slices.DeleteFunc(settings.ProjectTools[projectID], func(old ToolDecision) bool {
		old.Allow = tool.Allow
		return old == tool
	})
	if keep {
		tools = append(tools, tool)
	}
	settings.ProjectTools[projectID] = tools
	return saveProjectTools(ctx, tx, settings)
}

func saveProjectTools(ctx context.Context, tx *sql.Tx, settings Settings) error {
	maps.DeleteFunc(settings.ProjectTools, func(_ string, tools []ToolDecision) bool { return len(tools) == 0 })
	return errors.Join(writeSettings(ctx, tx, settings), addEvent(ctx, tx, ShopID, "settings.updated", settings))
}

// WaitingCalls are the open cards of calls in a project's chat, or everywhere.
func (s *Store) WaitingCalls(ctx context.Context, channelID string) ([]Message, error) {
	return waitingCalls(ctx, s.db, channelID)
}

func waitingCalls(ctx context.Context, q querier, channelID string) ([]Message, error) {
	return queryMessages(ctx, q, "JOIN inbox_items i ON i.message_id=m.id WHERE NOT i.resolved AND "+cardOfCall+" AND ?1 IN ('',m.channel_id) ORDER BY m.seq", channelID)
}

// closeCalls closes those cards. An agent that still needs the tool asks again.
func closeCalls(ctx context.Context, tx *sql.Tx, channelID, note string) error {
	cards, err := waitingCalls(ctx, tx, channelID)
	for _, card := range cards {
		card.Card.Answered = note
		err = errors.Join(err, saveResolvedQuestion(ctx, tx, card))
	}
	return err
}

// cardOfCall picks the cards of calls among messages, in SQL.
const cardOfCall = "json_extract(CAST(m.card AS TEXT),'$.permission.kind') IS '" + callOfTool + "'"
