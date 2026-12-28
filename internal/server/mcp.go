package server

import (
	"context"
	"net/url"

	"github.com/TKrisee/slop-machine/internal/store"
)

const mcpCredentialsLocked = "MCP credentials are locked. Unlock your system credential store and reopen Slop Machine."

// MCPProxyPath is where agent sessions reach the MCP proxy.
const MCPProxyPath = "/api/mcp/proxy"

// mcpRow is a registry row as Settings shows it: the GitHub row also links the
// GitHub App install page, where the operator chooses which repos it may reach.
type mcpRow struct {
	store.MCPDescriptor
	InstallURL string `json:"installUrl,omitempty"`
}

func (s *Server) mcpServers(ctx context.Context, _ url.Values) (any, error) {
	return mcpRows(s.Store.MCPServers(ctx))
}

func (s *Server) saveMCPServers(ctx context.Context, input struct {
	ID      string                   `json:"id"`
	Servers map[string]store.MCPEdit `json:"mcpServers"`
}) (any, error) {
	return mcpRows(s.Store.SaveMCPServers(ctx, input.ID, input.Servers))
}

func mcpRows(servers []store.MCPDescriptor, err error) (any, error) {
	rows := make([]mcpRow, len(servers))
	for i, row := range servers {
		rows[i] = mcpRow{MCPDescriptor: row}
		if row.URL == githubMCPURL {
			rows[i].InstallURL = githubMCPInstallURL
		}
	}
	return map[string]any{"servers": rows}, err
}

func (s *Server) removeMCPServer(ctx context.Context, input idInput) (any, error) {
	return map[string]bool{"ok": true}, s.Store.RemoveMCPServer(ctx, input.ID)
}
