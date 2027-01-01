import assert from 'node:assert/strict';
import { describe, it } from 'node:test';
import { accountsLine, asksRole, busyLine, limitHelp, limitLine, listed, otherAccount, readiness, runsOnChoices, stateHelp, worksOn } from '../ui/computer-words.ts';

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
    assert.deepEqual(found(undefined, { busy: { small: true } }), { text: 'gets no tasks, because it has too little memory.', again: false });
    assert.deepEqual(found(undefined, { trying: ['p'] }), { text: 'is trying it out now.', again: false });
    assert.deepEqual(found({ ready: true }), { text: 'can work on this project.', again: false });
    assert.deepEqual(found({ ready: false, missing: 'PHP isn’t there.' }), { text: 'can’t yet. PHP isn’t there.', again: true });
  });
  it('says when a computer that could is not connected', () =>
    assert.equal(found({ ready: true }, { state: 'away' }).text, 'can work on this project, but isn’t connected now.'));
});

it('says how busy a computer is, and whether it is too small for any task', () => {
  assert.equal(busyLine(pc), '');
  assert.equal(busyLine({ ...pc, busy: { processor: 7, memory: 40 } }), 'Processor 7%, memory 40%');
  assert.equal(busyLine({ ...pc, busy: { processor: 97, memory: 40, agents: 74 } }), 'Processor 97% (agents 74%), memory 40%');
  assert.match(busyLine({ ...pc, busy: { processor: 7, memory: 40, small: true } }), /less memory than the 3 GB/);
});

it('offers Automatic first, then every computer by name', () => {
  assert.deepEqual(runsOnChoices({ computers: [{ ...pc, id: 'main', name: 'Studio Mac' }, pc] }),
    [{ value: '', label: 'Automatic' }, { value: 'main', label: 'Studio Mac' }, { value: 'pc', label: 'Studio PC' }]);
});

it('names both versions when they differ', () => {
  assert.match(stateHelp({ ...pc, state: 'outdated', version: 'v0.4.0' }, 'v0.5.0'), /^Studio PC has v0\.4\.0, this computer has v0\.5\.0\./);
  assert.equal(stateHelp(pc, 'v0.5.0'), '');
  assert.match(stateHelp({ ...pc, state: 'drive', drive: { state: 'missing', root: 'W:\\', gb: 200 } }), /on drive W:, which isn’t there\. Open Slop Machine on Studio PC /);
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

it('says which accounts differ, from both sides', () => {
  const mac = { ...pc, id: 'main', name: 'Studio Mac', accounts: { codex: 'me@company.example' } }, there = { ...pc, state: 'account', accounts: { codex: 'me@private.example' }, differ: ['codex'] };
  assert.equal(otherAccount('codex', there, mac), 'Codex works with me@private.example there, but with me@company.example on this computer.');
  assert.equal(otherAccount('codex', { ...mac, id: 'mac' }, there, true), 'Codex works with me@private.example on this computer, but with me@company.example on Studio Mac.');
  assert.match(otherAccount('codex', { ...there, accounts: mac.accounts }, mac), /^Codex is signed in as me@company\.example on both computers, but with another workspace/);
});

it('shows the accounts, and when it can’t tell whether they are the same', () => {
  assert.equal(accountsLine(pc), '');
  const key = { ...pc, accounts: { claude: 'a@example.com', codex: 'an API key' } };
  assert.equal(accountsLine(key), 'Codex: an API key. Claude: a@example.com.');
  assert.equal(accountsLine(key, { ...pc, accounts: { claude: 'a@example.com' } }), accountsLine(key));
  assert.match(accountsLine(key, key), /Claude: a@example\.com\. Codex on this computer has one too\. The app can’t see/);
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

it('says how much of a computer agents may use', () => {
  const has = { processor: 7, memory: 40, cores: 10, memoryGB: 64 };
  assert.equal(limitLine({ ...has, limits: { cores: 0, memoryGB: 0 } }), 'Agents may use all of it: 10 cores and 64 GB of memory.');
  assert.equal(limitLine({ ...has, limits: { cores: 6, memoryGB: 32 } }), 'Agents may use 6 of 10 cores and 32 of 64 GB of memory.');
  assert.equal(limitLine({ ...has, limits: { cores: 0, memoryGB: 32 } }), 'Agents may use all 10 cores and 32 of 64 GB of memory.');
  assert.match(limitHelp('windows'), /never get more of the processor/);
  assert.match(limitHelp('darwin'), /slows them down/);
});
