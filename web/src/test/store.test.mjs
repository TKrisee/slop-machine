import assert from 'node:assert/strict';
import { describe, it } from 'node:test';
import { reduce } from '../store.ts';

describe('unsequenced usage readings', () => {
  it('replace the whole usage list without moving the cursor, and can clear it', () => {
    const base = { seq: 7, usage: [{ provider: 'codex', windows: [] }], activity: {}, settings: { providers: [] } };
    const claude = { provider: 'claude', windows: [{ name: 'weekly', usedPct: 0 }] };
    const next = reduce(base, 7, { type: 'usage', data: { usage: [claude] } });
    assert.equal(next.seq, 7);
    assert.deepEqual(next.usage, [claude]);
    assert.deepEqual(reduce(next, 7, { type: 'usage', data: { usage: [] } }).usage, []);
  });
  it('show a sign-in without a reload', () => {
    const base = { seq: 7, usage: [], settings: { providers: [{ provider: 'claude', signInState: 'signed_out' }, { provider: 'codex', signInState: 'signed_in' }] } };
    const next = reduce(base, 7, { type: 'usage', data: { usage: [{ provider: 'claude', windows: [], signInState: 'signed_in' }] } });
    assert.deepEqual(next.settings.providers.map(p => p.signInState), ['signed_in', 'signed_in']);
  });
});

it('takes the computers as they are now, without moving the cursor', () => {
  const next = reduce({ seq: 7, computers: { computers: [], adding: { code: 'ABCD' } } }, 9, { type: 'computers', data: { computers: [{ id: 'main' }] } });
  assert.deepEqual(next, { seq: 7, computers: { computers: [{ id: 'main' }] } });
});
