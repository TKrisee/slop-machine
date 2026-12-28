import assert from 'node:assert/strict';
import { describe, it } from 'node:test';
import { asksRole, listed, readiness, runsOnChoices, stateHelp, worksOn } from '../ui/computer-words.ts';

const pc = { id: 'pc', name: 'Studio PC', system: 'windows', state: 'connected', version: 'v0.5.0' };

describe('the question on the first launch', () => {
  const fresh = { computers: { computers: [pc] }, settings: {}, projects: [] };
  it('comes on a new installation', () => assert.equal(asksRole(fresh), true));
  it('does not come again, and not where projects are', () => {
    assert.equal(asksRole({ ...fresh, settings: { role: 'main' } }), false);
    assert.equal(asksRole({ ...fresh, projects: [{ id: 'p' }] }), false);
    assert.equal(asksRole({ ...fresh, computers: undefined }), false);
  });
});

describe('what a computer can do for a project', () => {
  const found = (entry, extra = {}) => readiness({ projectReadiness: entry ? { p: { pc: entry } } : {} }, 'p', { ...pc, ...extra });
  it('says what was found out, and offers another try only after a no', () => {
    assert.deepEqual(found(undefined), { text: 'hasn’t tried it yet. It does that in a copy, once the project has work.', again: false });
    assert.deepEqual(found(undefined, { trying: ['p'] }), { text: 'is trying it out now.', again: false });
    assert.deepEqual(found({ ready: true }), { text: 'can work on this project.', again: false });
    assert.deepEqual(found({ ready: false, missing: 'PHP isn’t there.' }), { text: 'can’t yet. PHP isn’t there.', again: true });
  });
  it('says when a computer that could is not connected', () =>
    assert.equal(found({ ready: true }, { state: 'away' }).text, 'can work on this project, but isn’t connected now.'));
});

it('offers Automatic first, then every computer by name', () => {
  assert.deepEqual(runsOnChoices({ computers: [{ ...pc, id: 'main', name: 'Studio Mac' }, pc] }),
    [{ value: '', label: 'Automatic' }, { value: 'main', label: 'Studio Mac' }, { value: 'pc', label: 'Studio PC' }]);
});

it('names both versions when they differ', () => {
  assert.match(stateHelp({ ...pc, state: 'outdated', version: 'v0.4.0' }, 'v0.5.0'), /^Studio PC has v0\.4\.0, this computer has v0\.5\.0\./);
  assert.equal(stateHelp(pc, 'v0.5.0'), '');
});

it('says how the older computer gets the newer version', () => {
  const older = { ...pc, state: 'outdated', version: 'v0.9.0' }, newer = { ...pc, state: 'outdated', version: 'v0.11.0' };
  assert.match(stateHelp(older, 'v0.10.0'), / It gets the new version by itself, /);
  assert.match(stateHelp({ ...older, problem: 'There isn’t enough room.' }, 'v0.10.0'), / It couldn’t get the new version: There isn’t enough room\. /);
  assert.match(stateHelp(newer, 'v0.10.0'), / Press Update now here, /);
  assert.match(stateHelp(newer, 'v0.10.0', true), / This computer gets the new version by itself, /);
  assert.match(stateHelp(older, 'v0.10.0', true), / Press Update now there, /);
  assert.match(stateHelp({ ...older, version: 'development build abc' }, 'v0.10.0'), / Put the newer one on both\. /);
});

it('says where every agent works once there are several computers', () => {
  const both = { computers: [{ ...pc, id: 'main', name: 'Studio Mac' }, pc] };
  assert.equal(worksOn(both, 'Studio PC'), 'on Studio PC');
  assert.equal(worksOn(both), 'on this computer');
  assert.equal(worksOn({ computers: [pc] }), '');
  assert.equal(worksOn(undefined), '');
});

it('lists names as a sentence does', () => {
  assert.equal(listed(['A']), 'A');
  assert.equal(listed(['A', 'B', 'C']), 'A, B and C');
});
