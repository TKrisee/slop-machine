package store

import (
	"context"
	"crypto/rand"
	"database/sql"
	"regexp"
	"strings"
)

const allowPermission = "allow_permission"

// PermissionRequest names the one setting a card turns on. The operator's
// answer selects one of two buttons, never the target.
type PermissionRequest struct {
	Kind           string `json:"kind"`
	ProjectID      string `json:"projectId"`
	ServerID       string `json:"serverId,omitempty"`
	Role           string `json:"role,omitempty"`
	ServerRevision string `json:"serverRevision,omitempty"`
	ServerName     string `json:"serverName,omitempty"` // of a server that isn't there yet, instead of the two above,
	Command        string `json:"command,omitempty"`    // which the yes adds with this command, see AddableServer
	SkillName      string `json:"skillName,omitempty"`
	Programs       string `json:"programs,omitempty"` // names, with spaces between
	Folders        string `json:"folders,omitempty"`  // names, a line for each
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

var publicPackage = regexp.MustCompile(`^(npm:(@[a-z0-9][\w.-]*/)?[A-Za-z0-9][\w.-]*@\d+\.\d+\.\d+([-+][A-Za-z0-9.+-]+)?|pypi:[A-Za-z0-9][\w.-]*@\d[\w.+-]*|github:[\w-]+/[\w.-]+@v?\d+\.\d+\.\d+[\w.+-]*)( [^\s\x60]+)*$`)

// AddableServer reports whether an agent can name an MCP server like this: a
// package on a public list or a release on GitHub, with its exact version, and
// the server's arguments.
func AddableServer(name, command string) bool {
	return mcpName.MatchString(name) && len(command) < 1000 && publicPackage.MatchString(command)
}

// addServer adds a server that an agent named and gives its ID. It isn't found
// when there is another one with that name by now.
func addServer(ctx context.Context, tx *sql.Tx, name string, command []string) (id string, err error) {
	fresh, data := "mcp-"+rand.Text(), asJSON{mcpMetadata{Command: command[0], Args: command[1:]}}
	if _, err = tx.ExecContext(ctx, "INSERT INTO mcp_servers(id,name,data,revision) VALUES(?,?,?,?) ON CONFLICT(name) DO NOTHING", fresh, name, data, fresh); err == nil {
		err = tx.QueryRowContext(ctx, "SELECT id FROM mcp_servers WHERE name=? AND data=?", name, data).Scan(&id)
	}
	return id, recordError(err)
}

func resolvePermission(ctx context.Context, tx *sql.Tx, channelID string, req PermissionRequest, option string) error {
	if option != allowPermission {
		return nil
	}
	project, err := permissionTarget(ctx, tx, channelID, req)
	if err == nil && req.Command != "" {
		req.ServerID, err = addServer(ctx, tx, req.ServerName, strings.Fields(req.Command))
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
