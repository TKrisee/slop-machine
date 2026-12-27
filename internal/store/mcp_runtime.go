package store

import (
	"context"
	"strings"
)

// MCPRuntimeDefinition is the private, credential-free view for opening a
// project channel. The proxy resolves an entry before using it.
type MCPRuntimeDefinition struct {
	ID, Revision, URL string
	OAuth             bool
}

func (s *Store) MCPRuntimeCatalog(ctx context.Context, projectID, role string) (map[string]MCPRuntimeDefinition, string, error) {
	if role != "lead" && role != "worker" {
		return nil, "", ErrInvalid
	}
	rows, err := s.mcpRows(ctx, mcpRoleScope+" ORDER BY m.id", projectID, role)
	if err != nil {
		return nil, "", err
	}
	servers := make(map[string]MCPRuntimeDefinition, len(rows))
	var revisions []string
	for _, row := range rows {
		meta := row.meta
		oauth := meta.SignedIn != nil
		servers[row.name] = MCPRuntimeDefinition{ID: row.id, Revision: row.revision, URL: meta.URL, OAuth: oauth}
		revision := row.revision
		switch {
		case meta.signedIn():
			revision += ":signed"
		case oauth:
			revision += ":signin"
		}
		revisions = append(revisions, revision)
	}
	return servers, strings.Join(revisions, ","), nil
}

// MCPAllowed reports whether a role in a project may use a server now, as it was
// at that revision: the server is switched on for the role and hasn't been
// changed or removed since.
func (s *Store) MCPAllowed(ctx context.Context, projectID, role, id, revision string) (bool, error) {
	rows, err := s.mcpRows(ctx, mcpRoleScope+" AND m.id=? AND m.revision=?", projectID, role, id, revision)
	return len(rows) == 1, err
}

// ResolveMCPRuntime never holds a database cursor or the editing lock over a
// native unlock prompt.
func (s *Store) ResolveMCPRuntime(ctx context.Context, projectID, role, id, revision string) (MCPRuntimeServer, error) {
	if (role != "lead" && role != "worker") || id == "" || revision == "" {
		return MCPRuntimeServer{}, ErrInvalid
	}
	rows, err := s.mcpRows(ctx, mcpRoleScope+" AND m.id=? AND m.revision=?", projectID, role, id, revision)
	if err != nil {
		return MCPRuntimeServer{}, err
	}
	if len(rows) != 1 {
		return MCPRuntimeServer{}, ErrNotFound
	}
	if meta := rows[0].meta; meta.SignedIn != nil && !meta.signedIn() {
		return MCPRuntimeServer{}, ErrMCPSignInRequired
	}
	return s.resolveMCP(ctx, rows[0])
}
