import assert from 'node:assert/strict';
import { it } from 'node:test';
import { updateWords, updating } from '../ui/update-words.ts';

const available = { state: 'available', current: 'v0.6.0', latest: 'v0.7.0' };

it('offers a release, and on a computer that belongs to another one says who comes first', () => {
  assert.equal(updateWords(available)[0], 'v0.7.0 is available');
  assert.doesNotMatch(updateWords(available)[1], /other computers/);
  assert.match(updateWords(available, '', true)[1], /other computers get it by themselves/);
  assert.match(updateWords(available, 'Studio Mac')[1], /once Studio Mac has it/);
});

it('says how far the update is, whatever the release check says', () => {
  const at = install => ({ state: 'unchecked', current: 'v0.6.0', install });
  assert.match(updateWords(at({ step: 'waiting', waitsFor: ['Kiln', 'Mara'] }))[1], /^Kiln and Mara are at work, .* the work goes on as always\.$/);
  assert.match(updateWords(at({ step: 'waiting', waitsFor: ['Kiln'], hurried: true }))[1], /after 3 minutes at the latest/);
  assert.match(updateWords(at({ step: 'waiting' }))[1], /^Someone is in the middle of something long/);
  assert.match(updateWords(at({ step: 'waiting' }), 'Studio Mac')[1], /^They finish first\./);
  assert.match(updateWords(at({ step: 'failed', problem: 'No room.' }))[1], /^No room\. .*yourself\.$/);
  assert.equal(updating(at({ step: 'restarting' })), true);
  assert.equal(updating(at({ step: 'failed' })), false);
  assert.equal(updating(available), false);
});
