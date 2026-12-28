package server

import (
	"cmp"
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

// mcpTools lists a server's tools for the project's settings. It starts the
// server for that.
func (s *Server) mcpTools(ctx context.Context, query url.Values) (any, error) {
	type row struct {
		Name  string `json:"name"`
		About string `json:"about,omitempty"`
	}
	if s.ServerTools == nil {
		return nil, store.ErrUnsupported
	}
	tools, err := s.ServerTools(ctx, query.Get("id"))
	rows := make([]row, len(tools))
	for i, tool := range tools {
		rows[i] = row{tool.Name, cmp.Or(tool.Description, tool.Title)}
	}
	return map[string]any{"tools": rows}, err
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
