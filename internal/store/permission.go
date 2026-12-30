package store

import (
	"context"
	"database/sql"
	"regexp"
	"strings"
)

const allowPermission = "allow_permission"

// NewServer is an MCP server that isn't there yet, as an agent names it: its
// command, and if the customer has to enter a key, the variable for that and the
// page where they get it.
type NewServer struct {
	Command string `json:"command,omitempty"`
	Key     string `json:"key,omitempty"`
}

// PermissionRequest names the one setting a card turns on. The operator's
// answer selects one of two buttons, never the target.
type PermissionRequest struct {
	Kind           string `json:"kind"`
	ProjectID      string `json:"projectId"`
	ServerID       string `json:"serverId,omitempty"`
	Role           string `json:"role,omitempty"`
	ServerRevision string `json:"serverRevision,omitempty"`
	ServerName     string `json:"serverName,omitempty"` // of a server that isn't there yet, instead of the two above
	NewServer             // which the yes adds
	SkillName      string `json:"skillName,omitempty"`
	Programs       string `json:"programs,omitempty"` // names, with spaces between
	Folders        string `json:"folders,omitempty"`  // names, a line for each
	Release               // which the yes publishes
	NewProject     *Tool  `json:"newProject,omitempty"` // which the yes makes
	// The call that an agent waits to make: the tool, what its server says of
	// it, and the arguments, a line for each.
	Tool      string `json:"tool,omitempty"`
	About     string `json:"about,omitempty"`
	Arguments string `json:"arguments,omitempty"`
}

type MCPPermissionServer struct {
	ID, Name, Revision string
	Roles              MCPRoles
}

// MCPPermissionServers lists the connectors and what the project may use.
func (s *Store) MCPPermissionServers(ctx context.Context, projectID string) ([]MCPPermissionServer, error) {
	return queryAll(ctx, s.db, func(row scanner) (MCPPermissionServer, error) {
		var server MCPPermissionServer
		err := row.Scan(&server.ID, &server.Name, &server.Revision, &server.Roles.Lead, &server.Roles.Worker)
		return server, err
	}, `
SELECT m.id,m.name,m.revision,coalesce(pm.lead,0),coalesce(pm.worker,0)
FROM mcp_servers m LEFT JOIN project_mcp pm ON pm.project_id=? AND pm.server_id=m.id
ORDER BY m.name,m.id`, projectID)
}

// permissionTarget is the project a card's setting belongs to. A connector no
// longer in the registry has nothing to turn on.
func permissionTarget(ctx context.Context, tx *sql.Tx, channelID string, req PermissionRequest) (Project, error) {
	if req.Kind == "mcp" && req.Command == "" {
		var exists int
		if err := tx.QueryRowContext(ctx, "SELECT 1 FROM mcp_servers WHERE id=? AND revision=?", req.ServerID, req.ServerRevision).Scan(&exists); err != nil {
			return Project{}, recordError(err)
		}
	}
	project, channel, err := lookupProjectChannel(ctx, tx, req.ProjectID)
	if err != nil {
		return Project{}, err
	}
	if channel.ID != channelID {
		return Project{}, ErrNotFound
	}
	return project, nil
}

// PermissionOn reports whether the setting a card would ask for is on.
func (s *Store) PermissionOn(ctx context.Context, req PermissionRequest) (bool, error) {
	project, _, err := lookupProjectChannel(ctx, s.db, req.ProjectID)
	return req.enabled(project), err
}

var publicPackage = regexp.MustCompile(`^(npm:(@[a-z0-9][\w.-]*/)?[A-Za-z0-9][\w.-]*@\d+\.\d+\.\d+([-+][A-Za-z0-9.+-]+)?|pypi:[A-Za-z0-9][\w.-]*@\d[\w.+-]*|(github:[\w-]+|(gitlab|forgejo):([\w-]+[.:][\w.:-]+/)?[\w.-]+(/[\w.-]+)*)/[\w.-]+@v?\d+\.\d+\.\d+[\w.+-]*)( [^\s\x60]+)*$`)

var serverKey = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]* https://[^\s\x60]+$`)

// cardServer is the ID of the server that a card adds.
func cardServer(questionID string) string { return "mcp-" + questionID }

// saveCardKey keeps the key that the customer enters on a card for a new server
// where the keys of the others are, before the yes adds the server.
func (s *Store) saveCardKey(ctx context.Context, questionID string, req PermissionRequest, key string) error {
	if key = strings.TrimSpace(key); key == "" || len(key) > 8192 || !mcpText(key) {
		return ErrInvalid
	}
	name, _, _ := strings.Cut(req.Key, " ")
	return s.saveMCPValues(ctx, cardServer(questionID), mcpValues{Env: map[string]string{name: key}})
}

// Addable reports whether the app can add this server with this name: a package on
// a public list or a release of a repository, with its exact version, and the server's
// arguments.
func (n NewServer) Addable(name string) bool {
	return mcpName.MatchString(name) && len(n.Command) < 1000 && publicPackage.MatchString(n.Command) &&
		(n.Key == "" || len(n.Key) < 500 && serverKey.MatchString(n.Key))
}

// addServer adds a server that an agent named and gives its ID. It isn't found
// when there is another one with that name by now.
func addServer(ctx context.Context, tx *sql.Tx, fresh string, req PermissionRequest) (id string, err error) {
	command := strings.Fields(req.Command)
	meta := mcpMetadata{Command: command[0], Args: command[1:]}
	if name, _, _ := strings.Cut(req.Key, " "); name != "" {
		meta.EnvKeys = []string{name}
	}
	data := asJSON{meta}
	if _, err = tx.ExecContext(ctx, "INSERT INTO mcp_servers(id,name,data,revision) VALUES(?,?,?,?) ON CONFLICT(name) DO NOTHING", fresh, req.ServerName, data, fresh); err == nil {
		err = tx.QueryRowContext(ctx, "SELECT id FROM mcp_servers WHERE name=? AND data=?", req.ServerName, data).Scan(&id)
	}
	return id, recordError(err)
}

func resolvePermission(ctx context.Context, tx *sql.Tx, question Message, option string) error {
	if option != allowPermission {
		return nil
	}
	req := *question.Card.Permission
	project, err := permissionTarget(ctx, tx, question.ChannelID, req)
	if err == nil && req.Command != "" {
		req.ServerID, err = addServer(ctx, tx, cardServer(question.ID), req)
	}
	if err != nil || req.engineAction() || req.enabled(project) {
		return err
	}
	if level, ok := accessKinds[req.Kind]; ok {
		outside, home := level.columns()
		_, err = tx.ExecContext(ctx, "UPDATE projects SET checks_outside_sandbox=?, use_home_folder=? WHERE id=?", outside, home, project.ID)
	} else {
		roles := project.MCPServers[req.ServerID]
		if req.Role == "lead" {
			roles.Lead = MCPAsk
		} else {
			roles.Worker = MCPAsk
		}
		_, err = tx.ExecContext(ctx, `
INSERT INTO project_mcp(project_id,server_id,lead,worker) VALUES(?,?,?,?)
ON CONFLICT(project_id,server_id) DO UPDATE SET lead=excluded.lead,worker=excluded.worker`,
			project.ID, req.ServerID, roles.Lead, roles.Worker)
	}
	if err != nil {
		return err
	}
	return projectUpdated(ctx, tx, project.ID)
}
