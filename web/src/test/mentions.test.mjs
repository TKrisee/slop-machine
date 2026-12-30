import assert from 'node:assert/strict';
import { it } from 'node:test';
import { mentioned, withoutTags } from '../ui/mentions.ts';

const members = ['Lead', 'Worker 1', 'Worker 4', 'Worker 12'].map(name => ({ id: name, name }));
const names = text => mentioned(text, members).map(m => m.name);

it('finds every agent that a message tags, wherever the tag stands', () => {
  assert.deepEqual(names('tell @Worker 4 and @Worker 12 to stop using red'), ['Worker 4', 'Worker 12']);
  assert.deepEqual(names('@Worker 12 make it blue'), ['Worker 12']); // and not Worker 1
  assert.deepEqual(names('Make it blue @worker 4, (@WORKER 1) and @lead.'), ['Worker 4', 'Worker 1', 'Lead']);
  assert.deepEqual(names('- **@Worker 4**: the door\n- @worker4: the sign\n\n| who |\n| --- |\n| @Worker 1 |'), ['Worker 4', 'Worker 1']);
  assert.deepEqual(names('@Lead 2 things are wrong'), ['Lead']);
  assert.deepEqual(names('@Worker 40 and @Worker and @someone'), []);
});

it('takes no address, link or code for a tag', () => {
  assert.deepEqual(names('write to anna@worker 4 or bob@lead.com'), []);
  assert.deepEqual(names('https://example.com/@lead and [@Worker 4](https://example.com) and ![@Worker 1](https://example.com/a.png)'), []);
  assert.deepEqual(names('`@Worker 4` and\n```\n@Worker 1\n```'), []);
  assert.deepEqual(names(''), []);
});

it('takes the tags beside a command off it, but none out of a sentence', () => {
  const left = text => withoutTags(text, members);
  assert.equal(left('@Worker 4 @worker 12, /status now'), '/status now');
  assert.equal(left('@Lead /status'), '/status');
  assert.equal(left('/status @Worker 4'), '/status');
  assert.equal(left('/learn @Lead /home/me/examples'), '/learn /home/me/examples');
  assert.equal(left('/learn /home/me/examples @Lead, @Worker 4'), '/learn /home/me/examples');
  assert.equal(left('/status @Worker 4 and @Worker 12'), '/status @Worker 4 and @Worker 12');
  assert.equal(left('/correct @Worker 4 do it like @Worker 1'), '/correct @Worker 4 do it like @Worker 1');
  assert.equal(left('@Worker 4 look at /tmp'), '@Worker 4 look at /tmp');
  assert.equal(left('@Worker 1/2'), '@Worker 1/2');
});
