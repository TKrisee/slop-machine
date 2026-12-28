import assert from 'node:assert/strict';
import { it } from 'node:test';
import { decidedTools, mcpDraft, parseMcpConfig } from '../ui/sources.ts';

it('accepts the standard mcpServers object and nothing else', () => {
  assert.deepEqual(parseMcpConfig('{"mcpServers":{"boost":{"command":"php","args":["artisan","boost:mcp"]}}}'),
    { mcpServers: { boost: { command: 'php', args: ['artisan', 'boost:mcp'] } } });
  for (const text of ['', 'not json', '{}', '{"mcpServers":{}}', '{"mcpServers":[]}', '{"mcpServers":{"x":"cmd"}}', '{"boost":{"command":"php"}}'])
    assert.equal(parseMcpConfig(text), null, text);
});

it('edits a server without echoing secrets', () => {
  const draft = JSON.parse(mcpDraft({ id: 'a', name: 'docs', transport: 'http', url: 'https://x', headerKeys: ['Authorization'] }));
  assert.deepEqual(draft, { mcpServers: { docs: { url: 'https://x' } } });
  assert.deepEqual(JSON.parse(mcpDraft({ id: 'b', name: 'boost', transport: 'stdio', command: 'php', args: ['artisan'], envKeys: ['TOKEN'] })),
    { mcpServers: { boost: { command: 'php', args: ['artisan'] } } });
});

it('lists the decided tools by server and role, and none of a server that is gone', () => {
  const tool = (server, role, name, allow = true) => ({ server, role, tool: name, allow });
  const rows = decidedTools([tool('b', 'worker', 'add'), tool('gone', 'lead', 'add'), tool('a', 'worker', 'open'), tool('b', 'lead', 'remove', false), tool('b', 'lead', 'add')],
    [{ id: 'a', name: 'tracker' }, { id: 'b', name: 'board' }]);
  assert.deepEqual(rows.map(r => [r.name, r.role, r.tool, r.allow]),
    [['board', 'lead', 'add', true], ['board', 'lead', 'remove', false], ['board', 'worker', 'add', true], ['tracker', 'worker', 'open', true]]);
});
