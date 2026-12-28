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
});

it('takes the computers as they are now, without moving the cursor', () => {
  const next = reduce({ seq: 7, computers: { computers: [], adding: { code: 'ABCD' } } }, 9, { type: 'computers', data: { computers: [{ id: 'main' }] } });
  assert.deepEqual(next, { seq: 7, computers: { computers: [{ id: 'main' }] } });
});
