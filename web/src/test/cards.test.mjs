import assert from 'node:assert/strict';
import { it } from 'node:test';
import { answeredSince, beforeAnswer, changedFiles, grantCard, receivedAnswers, startLines, together, unanswered, waitsForYou } from '../ui/cards.ts';

it('shows only what a start card says, and takes no typed text as its Start', () => {
  const start = { adding: 'A reminder the day before.', first: 'A booking page.', assuming: 'One barber.' };
  assert.deepEqual(startLines(start).map(line => line.label), ['What I’d add', 'You’ll get first', 'I’m assuming']);
  assert.equal(startLines({ ...start, goal: 'You see each booking in your list.' })[1].label, 'It’s done when');
  assert.equal(startLines({ ...start, existing: 'A page with your opening hours.' })[0].text, 'A page with your opening hours.');
  assert.match(startLines({ ...start, installs: 'Godot, a free game engine' }).at(-1).text, /^Godot, a free game engine\. It goes in the app’s own folder/);
  assert.equal(grantCard({ type: 'question', question: 'You want bookings.', start }), true);
  assert.equal(grantCard({ type: 'question', question: 'Which colour?' }), false);
});

it('remembers what was pressed after a reload, so the card keeps saying Saving', () => {
  const list = [
    { id: 'grant', card: { type: 'question' } },
    { id: 'start', card: { type: 'question', start: {} } },
    { id: 'reply', text: 'Allow', action: { kind: 'answer', sourceMessageId: 'grant', optionId: 'allow' } },
    { id: 'typed', text: 'Blue', action: { kind: 'answer', sourceMessageId: 'other' } },
    { id: 'moved', text: '/Users/me/Shop', action: { kind: 'answer', sourceMessageId: 'start', optionId: 'folder' } },
  ];
  assert.deepEqual([...receivedAnswers(list)], [['grant', 'Allow']]);
});

it('lists the files an operator-changes card asks about in plain words', () => {
  const card = { type: 'question', question: 'Are these yours?', assumption: 'Files: a.txt, b.txt', continuing: '', blocking: true, changes: [
    { path: 'a.txt', state: 'modified' },
    { path: 'b.txt', state: 'untracked' },
  ] };
  assert.deepEqual(changedFiles(card), [{ path: 'a.txt', change: 'changed' }, { path: 'b.txt', change: 'new' }]);
});

it('shows an agent\'s message to several others once, with everyone it is for', () => {
  const told = (id, to, text = 'Start it without a window.', author = 'lead') => ({ id, author: { id: author, kind: 'lead' }, text, targetMemberId: to, reactions: [id] });
  const rows = together([told('a', 'w1'), told('b', 'w2'), told('c', 'w1', 'Other news.'), told('d'), told('e')]);
  assert.deepEqual(rows.map(row => [row.m.id, row.rows.map(m => m.id)]), [['a', ['a', 'b']], ['c', ['c']], ['d', ['d']], ['e', ['e']]]);
  // A reaction to any of the copies shows on the one message.
  assert.deepEqual(rows[0].m.reactions, ['a', 'b']);
});

it('shows the operator\'s message to several agents once, and one that they sent twice as two', () => {
  const sent = (id, to, copyOf, more) => ({ id, author: { id: 'you', kind: 'operator' }, text: 'Stop using red.', targetMemberId: to, copyOf, reactions: [], waiting: true, ...more });
  const list = [sent('a', 'w1'), sent('b', 'w1', undefined, { edited: { at: '', consumedBefore: false } }), sent('c', 'w2', 'b', { waiting: false, edited: { at: '', consumedBefore: true } }), sent('d', 'w3', 'b')];
  const rows = together(list);
  assert.deepEqual(rows.map(row => row.rows.map(m => m.id)), [['a'], ['b', 'c', 'd']]);
  // Once one of them has read it, an edit may come too late.
  assert.equal(rows[0].m.waiting, true);
  assert.equal(rows[1].m.waiting, false);
  assert.equal(rows[1].m.edited.consumedBefore, true);
  assert.deepEqual(together(list.slice(2)).map(row => row.rows.length), [2]); // the first is on an older page
});

it('stops waiting for an answer once an agent has given one', () => {
  const said = (id, kind, replyTo, reactions = []) => ({ id, at: '10:00', author: { kind }, replyTo: replyTo && { messageId: replyTo }, waiting: kind === 'operator', reactions });
  const seen = unanswered([said('a', 'operator'), said('b', 'operator'), said('c', 'operator', undefined, [{ emoji: '👍', by: 'Worker 1' }]),
    said('d', 'operator', 'b', [{ emoji: '🎉' }]), said('e', 'lead', 'a'), { ...said('f', 'worker', 'b'), targetMemberId: 'lead:1' },
    { ...said('g', 'operator', undefined, [{ emoji: '👀', by: 'Worker 2' }]), targetMemberId: 'worker:1' }]);
  assert.deepEqual(seen.filter(m => m.waiting).map(m => m.id), ['b', 'd', 'g']);
});

it('waits for an answer again once a message was edited', () => {
  const edited = (id, reactions = []) => ({ id, at: '10:00', author: { kind: 'operator' }, waiting: true, reactions, edited: { at: '10:05', consumedBefore: true } });
  const answer = (to, at) => ({ id: `to-${to}`, at, author: { kind: 'lead' }, replyTo: { messageId: to }, reactions: [] });
  const seen = unanswered([edited('a'), edited('b'), edited('c', [{ emoji: '👍', by: 'Lead' }]), answer('a', '10:02'), answer('b', '10:06')]);
  assert.deepEqual(seen.filter(m => m.waiting).map(m => m.id), ['a', 'c']);
});

it('counts a question in the Inbox until it is answered, not until it is read', () => {
  const item = (kind, unread, resolved = false) => ({ kind, unread, resolved });
  assert.equal(waitsForYou([item('question', false), item('question', true), item('delivery', true)]), 3);
  assert.equal(waitsForYou([item('question', false, true), item('delivery', false), item('mention', false)]), 0);
});

it('lets go of a reply once its question is answered, but not of one to an answered question', () => {
  const asked = { id: 'q', card: { type: 'question', question: 'Which colour?' } };
  const done = { id: 'q', card: { ...asked.card, answered: 'Blue' } };
  assert.equal(answeredSince(asked, [asked]), false);
  assert.equal(answeredSince(asked, [done]), true);
  assert.equal(answeredSince(done, [done]), false);
});

it('ticks a pressed button, and shows the operator’s own words as theirs', () => {
  const options = [{ id: 'allow_permission', label: 'Allow once' }, { id: 'never_allow', label: 'Never allow' }];
  assert.equal(beforeAnswer({ options, answered: 'Never allow', answerMessageId: 'm1' }), '✓ ');
  assert.equal(beforeAnswer({ options, answered: 'Neither, the wrist turns too much.', answerMessageId: 'm1' }), 'You: ');
  assert.equal(beforeAnswer({ options, answered: "Worker 2 isn't waiting for this any more." }), '');
});
