import assert from 'node:assert/strict';
import { it } from 'node:test';
import { CHAT_WORDS, mentioned, projectsFor, slug, typing, withoutTags } from '../ui/mentions.ts';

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

it('lists the projects that a # can mean, the one it names first', () => {
  const projects = ['Sign Maker Pro', 'Flower shop', 'Sign maker', 'Émile’s café', '2048 clone', '2048', '🎮'].map(name => ({ name }));
  const listed = text => projectsFor(typing(text).slice(1), projects).map(p => p.name);
  assert.deepEqual(listed('ask #'), ['Sign Maker Pro', 'Flower shop', 'Sign maker', 'Émile’s café', '2048 clone']); // a number is a message's
  assert.deepEqual(listed('#sign-maker'), ['Sign maker', 'Sign Maker Pro']);
  assert.deepEqual(listed('ask #MAKER'), ['Sign Maker Pro', 'Sign maker']);
  assert.deepEqual(listed('#shop'), ['Flower shop']);
  assert.deepEqual(listed('#café'), ['Émile’s café']);
  assert.deepEqual(listed('#2048-'), ['2048 clone']);
  for (const other of ['#nobody', '#aker', '#ign']) assert.deepEqual(listed(other), [], other); // a word of the name begins so
});

it('opens a list only for the tag or command being typed', () => {
  assert.equal(typing('tell @Work'), '@Work');
  assert.equal(typing('/sta'), '/sta');
  for (const text of ['see #12', '# Title', '## ', 'a#b', '#sign-maker ', '']) assert.equal(typing(text), '', text);
});

it('finds in a message the project that a # names', () => {
  const named = text => [...text.matchAll(CHAT_WORDS)].map(m => m[2]);
  for (const name of ['Sign maker', 'Émile’s café', '2048 clone', 'Größe & Co. (new)', '東京 map', 'ゲーム'])
    assert.deepEqual(named(`Ask #${slug(name)}, please.`), [slug(name)]);
  assert.equal(slug('Émile’s café'), 'émile-s-café');
  assert.deepEqual(named('see #12 and C#sharp, &#39;, a/#b, #13を確認'), ['12', '13']);
});
