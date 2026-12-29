import type { McpMode, McpServer, McpSwitch, McpTool, ToolDecision } from '../contract';

/** Parses the pasted standard MCP config; null when it isn't one. */
export function parseMcpConfig(text: string): { mcpServers: Record<string, unknown> } | null {
  try {
    const value = JSON.parse(text) as { mcpServers?: unknown };
    const servers = value?.mcpServers;
    if (!servers || typeof servers !== 'object' || Array.isArray(servers) || !Object.keys(servers).length) return null;
    return Object.values(servers).every(s => s && typeof s === 'object' && !Array.isArray(s)) ? { mcpServers: servers as Record<string, unknown> } : null;
  } catch { return null; }
}

/** The editable part of a server, without secret values (those are never sent back). */
export function mcpDraft(server: McpServer): string {
  const spec = server.transport === 'http' ? { url: server.url } : { command: server.command, ...(server.args?.length ? { args: server.args } : {}) };
  return JSON.stringify({ mcpServers: { [server.name]: spec } }, null, 2);
}

/** For each step of a set-up card, the ID of the server that one press lets the project use: at the last open step for it, once it can be used at all. */
export function allowable(steps: { server?: string | null; done?: boolean }[], servers: McpServer[]): (string | undefined)[] {
  const named = steps.map(step => step.done ? undefined : step.server?.toLowerCase());
  return named.map((name, i) => name && named.lastIndexOf(name) === i
    ? servers.find(s => s.name.toLowerCase() === name && !s.locked && (s.auth !== 'oauth' || s.signedIn))?.id : undefined);
}

/** What a project may do with a server after a press on Allow. */
export function switchedOn(now?: McpSwitch): McpSwitch {
  const on = (mode?: McpMode) => !mode || mode === 'off' ? 'ask' : mode;
  return { lead: on(now?.lead), worker: on(now?.worker) };
}

/** A server's tools by name, with those the operator decided about that it doesn't have (now). */
export function serverTools(listed: McpTool[], decided: ToolDecision[]): McpTool[] {
  const byName = new Map<string, McpTool>([...decided.map(d => ({ name: d.tool })), ...listed].map(t => [t.name, t]));
  return [...byName.values()].sort((a, b) => a.name.localeCompare(b.name));
}
