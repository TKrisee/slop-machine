import assert from 'node:assert/strict';
import { it } from 'node:test';
import { isAhead, milestoneOf, partGroups, partsAtWork, partsDone, partsWaiting, placesTaken, statusOf, workerLimits } from '../ui/plan.ts';

const parts = ['merged', 'cancelled', 'running', 'merged', 'blocked', 'queued'].map((status, i) => ({ id: `p${i}`, status }));

it('sorts parts by state, what needs a look first, and leaves empty groups out', () => {
  assert.deepEqual(partGroups(parts).map(g => [g.label, g.parts.map(p => p.id)]),
    [['Stopped', ['p4']], ['In progress', ['p2']], ['Up next', ['p5']], ['Done', ['p0', 'p3']], ['Dropped', ['p1']]]);
  assert.deepEqual(partGroups(parts.slice(0, 1)).map(g => g.label), ['Done']);
});

it('shows nobody at work on a part whose worker stands still', () => {
  const running = [{ id: 'a', status: 'running' }, { id: 'b', status: 'running' }];
  const members = [{ id: 'worker:a', state: 'waiting' }, { id: 'worker:b', state: 'running' }, { id: 'lead:x', state: 'running' }];
  assert.deepEqual(partsAtWork({ parts: running, members }).map(p => p.id), ['b']);
});

it('says Pausing until the last worker of that project has finished', () => {
  const paused = { id: 'a', status: 'paused', statusText: 'Paused' };
  const worker = (projectId, state, kind = 'worker') => ({ projectId, kind, state });
  assert.equal(statusOf(paused, [worker('a', 'waiting'), worker('a', 'running')]), 'Pausing');
  assert.equal(statusOf(paused, [worker('a', 'waiting'), worker('b', 'running'), worker('a', 'running', 'lead')]), 'Paused');
  assert.equal(statusOf({ ...paused, statusText: 'Waiting for free disk space' }, [worker('a', 'running')]), 'Waiting for free disk space');
});

it('shows which parts wait, and for what', () => {
  const waits = { id: 'w', status: 'queued', note: 'Waits for the PC, which can’t be reached now' };
  assert.deepEqual(partsWaiting([...parts, waits, { id: 'x', status: 'merged', note: 'Added the button' }]), [waits]);
});

it('counts a dropped part neither as done nor as open', () => {
  assert.deepEqual(partsDone(parts), { done: 2, all: 5, percent: 40 });
  assert.deepEqual(partsDone([]), { done: 0, all: 0, percent: 0 });
});

it('takes the current milestone and their number from the plan of that project', () => {
  const milestones = [{ projectId: 'a', index: 1 }, { projectId: 'b', index: 2, name: 'Mails' }, { projectId: 'b', index: 1 }];
  assert.deepEqual(milestoneOf({ milestones }, { id: 'b', milestone: { index: 2 } }), { ...milestones[1], total: 2 });
  assert.equal(milestoneOf({ milestones }, { id: 'b' }), undefined);
});

it('knows the parts of the next milestone that began early', () => {
  const project = { id: 'b', milestone: { index: 2 } };
  assert.deepEqual([1, 2, 3].map(milestone => isAhead({ milestone }, project)), [false, false, true]);
  assert.equal(isAhead({ milestone: 1 }, { id: 'b' }), false);
});

it('gives a project its own places, or those the others leave', () => {
  const settings = { workerLimit: 10, projectWorkers: { a: 6 } };
  assert.deepEqual(workerLimits(settings, 'a'), { own: 6, left: 4, shared: 10, atOnce: 6 });
  assert.deepEqual(workerLimits(settings, 'b'), { own: 0, left: 4, shared: 4, atOnce: 4 });
  assert.equal(workerLimits({ workerLimit: 6, projectWorkers: { a: 6 } }, 'b').atOnce, 1);
  const parts = ['a', 'a', 'b', 'c'].map((projectId, i) => ({ id: `p${i}`, projectId, status: 'running' }));
  const s = { settings, parts, members: parts.map(p => ({ id: `worker:${p.id}`, state: 'running' })) };
  assert.deepEqual(['a', 'b', 'c'].map(id => placesTaken(s, id)), [2, 2, 2]);
  assert.equal(placesTaken({ ...s, settings: { ...settings, projectWorkers: {} } }, 'b'), 4);
});
