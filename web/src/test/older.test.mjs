import assert from 'node:assert/strict';
import { it } from 'node:test';
import { inOrder, newestSeq, olderHistory, prependOlder } from '../ui/older.ts';

const page = (...seqs) => seqs.map(seq => ({ id: `m${seq}`, seq }));

it('sends one request when calls overlap a slow page, and every caller waits for it', async () => {
  const asked = [];
  let release;
  const history = olderHistory(200, before => { asked.push(before); return new Promise(r => { release = () => r(page(101, 102, 103)); }); });
  const calls = [history.loadOlder(), history.loadOlder(), history.loadOlder()];
  release();
  await Promise.all(calls);
  assert.deepEqual(history.older, page(101, 102, 103));
  assert.deepEqual(asked, [200]);
});

it('goes on before the oldest loaded message, up to one further back or the start', async () => {
  const asked = [];
  const history = olderHistory(200, async before => { asked.push(before); return before > 192 ? page(before - 2, before - 1) : []; });
  await history.loadOlder();
  await history.loadOlder('m194');
  assert.deepEqual(asked, [200, 198, 196]);
  assert.deepEqual(history.older, page(194, 195, 196, 197, 198, 199));
  assert.equal(history.noMore, false);
  await history.loadOlder('gone');
  await history.loadOlder();
  assert.deepEqual(asked, [200, 198, 196, 194, 192]);
  assert.equal(history.noMore, true);
});

it('lets a failed request be retried, also by a caller that waited for it', async () => {
  let fail = true;
  const history = olderHistory(5, async () => { await Promise.resolve(); if (fail) throw new Error('offline'); return page(1); });
  await Promise.all([history.loadOlder(), history.loadOlder('m1')]);
  assert.deepEqual(history.older, []);
  fail = false;
  await history.loadOlder();
  assert.deepEqual(history.older, page(1));
});

it('asks for nothing before a chat without messages', async () => {
  const history = olderHistory(undefined, () => assert.fail('asked'));
  await history.loadOlder();
  assert.deepEqual(history.older, []);
});

it('never shows a message twice when the same page arrives again', () => {
  const loaded = prependOlder(page(1, 2), page(3));
  assert.deepEqual(prependOlder(page(1, 2), loaded).map(m => m.id), ['m1', 'm2', 'm3']);
  assert.deepEqual(prependOlder([...page(1), ...page(1)], []).map(m => m.id), ['m1']);
});

it('keeps a changed old message in its place, and leaves it out while its page is not loaded', () => {
  const live = [...page(201, 202), { id: 'm5', seq: 5, pinned: false }];
  assert.deepEqual(inOrder([], live), page(201, 202));
  assert.deepEqual(inOrder(page(4, 5, 6), live), [...page(4), live[2], ...page(6, 201, 202)]);
});

it('finds the newest message that fits, not an old one that changed', () => {
  const live = [...page(201, 202, 203), { id: 'm5', seq: 5 }];
  assert.equal(newestSeq(live, 201, m => m.id !== 'm203'), 202);
  assert.equal(newestSeq(live, 201, m => m.id === 'm5'), 0);
  assert.equal(newestSeq([], undefined, () => true), 0);
});
