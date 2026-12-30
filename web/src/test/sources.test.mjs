import assert from 'node:assert/strict';
import { it } from 'node:test';
import { allowable, mcpDraft, notOffered, parseMcpConfig, serverTools, switchedOn } from '../ui/sources.ts';

it('accepts the standard mcpServers object and nothing else', () => {
  assert.deepEqual(parseMcpConfig('{"mcpServers":{"boost":{"command":"php","args":["artisan","boost:mcp"]}}}'),
    { mcpServers: { boost: { command: 'php', args: ['artisan', 'boost:mcp'] } } });
  for (const text of ['', 'not json', '{}', '{"mcpServers":{}}', '{"mcpServers":[]}', '{"mcpServers":{"x":"cmd"}}', '{"boost":{"command":"php"}}'])
    assert.equal(parseMcpConfig(text), null, text);
});

it('knows a place that the app gets no servers from', () => {
  const config = command => JSON.stringify({ mcpServers: { docs: { url: 'https://x' }, sketch: { command } } });
  for (const command of ['bitbucket:you/sketch', 'https://github.com/you/sketch', 'git@gitlab.com:you/sketch.git', 'github:https://github.com/you/sketch', 'github:github.com/you/sketch', 'gitlab:sketch', 'gitlab:git.example.com:you/sketch'])
    assert.equal(notOffered(config(command)), command);
  for (const command of ['php', '/opt/sketch', 'C:\\tools\\sketch.exe', 'npm:@you/sketch@1.2.3', 'github:you/sketch', 'gitlab:you/tools/sketch@v1.2.0', 'forgejo:git.example.com:8443/you/sketch'])
    assert.equal(notOffered(config(command)), undefined, command);
  assert.equal(notOffered('https://codeberg.org/you/sketch'), 'https://codeberg.org/you/sketch');
  assert.equal(notOffered('{"mcpServers":'), undefined);
});

it('edits a server without echoing secrets', () => {
  const draft = JSON.parse(mcpDraft({ id: 'a', name: 'docs', transport: 'http', url: 'https://x', headerKeys: ['Authorization'] }));
  assert.deepEqual(draft, { mcpServers: { docs: { url: 'https://x' } } });
  assert.deepEqual(JSON.parse(mcpDraft({ id: 'b', name: 'boost', transport: 'stdio', command: 'php', args: ['artisan'], envKeys: ['TOKEN'] })),
    { mcpServers: { boost: { command: 'php', args: ['artisan'] } } });
});

it('lists a tool once, also one that was decided about and is gone', () => {
  const decided = (role, tool) => ({ server: 'a', role, tool, allow: true });
  assert.deepEqual(serverTools([{ name: 'open', about: 'Opens a card' }, { name: 'add' }], [decided('lead', 'open'), decided('worker', 'old'), decided('lead', 'old')]),
    [{ name: 'add' }, { name: 'old' }, { name: 'open', about: 'Opens a card' }]);
});

it('offers one press for a server that is there, at the last step for it', () => {
  const steps = [{ text: 'Add it', server: 'Trello' }, { text: 'Use it', server: 'trello' }, { text: 'Install a program' }];
  const server = { id: 'a', name: 'trello', transport: 'http' };
  assert.deepEqual(allowable(steps, []), [undefined, undefined, undefined]);
  assert.deepEqual(allowable(steps, [server]), [undefined, 'a', undefined]);
  assert.deepEqual(allowable(steps, [{ ...server, auth: 'oauth', signedIn: false }]), [undefined, undefined, undefined]);
  assert.deepEqual(allowable(steps, [{ ...server, auth: 'oauth', signedIn: true }]), [undefined, 'a', undefined]);
  assert.deepEqual(allowable(steps.map(step => ({ ...step, done: true })), [server]), [undefined, undefined, undefined]);
  assert.deepEqual(switchedOn(), { lead: 'ask', worker: 'ask' });
  assert.deepEqual(switchedOn({ lead: 'all', worker: 'off' }), { lead: 'all', worker: 'ask' });
});
