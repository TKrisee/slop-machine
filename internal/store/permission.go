package store

import (
	"context"
	"database/sql"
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
	SkillName      string `json:"skillName,omitempty"`
	Programs       string `json:"programs,omitempty"` // names, with spaces between
	// The call that an agent waits to make: the tool, what its server says of
	// it, and the arguments, a line for each.
	Tool      string `json:"tool,omitempty"`
	About     string `json:"about,omitempty"`
	Arguments string `json:"arguments,omitempty"`
}

type MCPPermissionServer struct {
	ID, Name, Revision string
	Web                bool // it has an address, so the app reaches it for an agent on any computer
	Roles              MCPRoles
}

// MCPPermissionServers lists the connectors and what the project may use.
func (s *Store) MCPPermissionServers(ctx context.Context, projectID string) ([]MCPPermissionServer, error) {
	return queryAll(ctx, s.db, func(row scanner) (MCPPermissionServer, error) {
		var server MCPPermissionServer
		err := row.Scan(&server.ID, &server.Name, &server.Revision, &server.Web, &server.Roles.Lead, &server.Roles.Worker)
		return server, err
	}, `
SELECT m.id,m.name,m.revision,coalesce(json_extract(m.data,'$.URL'),'')<>'',coalesce(pm.lead,0),coalesce(pm.worker,0)
FROM mcp_servers m LEFT JOIN project_mcp pm ON pm.project_id=? AND pm.server_id=m.id
ORDER BY m.name,m.id`, projectID)
}

// permissionTarget is the project a card's setting belongs to. A connector no
// longer in the registry has nothing to turn on.
func permissionTarget(ctx context.Context, tx *sql.Tx, channelID string, req PermissionRequest) (Project, error) {
	if req.Kind == "mcp" {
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

func resolvePermission(ctx context.Context, tx *sql.Tx, channelID string, req PermissionRequest, option string) error {
	if option != allowPermission {
		return nil
	}
	project, err := permissionTarget(ctx, tx, channelID, req)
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
	project, _, err = lookupProjectChannel(ctx, tx, project.ID)
	if err != nil {
		return err
	}
	return addEvent(ctx, tx, channelID, "project.updated", project)
}
