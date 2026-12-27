import assert from 'node:assert/strict';
import { it } from 'node:test';
import { inboxGroups } from '../ui/inboxGroups.ts';

const now = new Date(2026, 11, 27, 11, 0);
const projects = [{ id: 'shop', name: 'Bike shop' }, { id: 'game', name: 'Maze' }];
const at = (day, hour) => new Date(2026, 11, day, hour).toISOString();
const items = [
  { id: 'new', projectId: 'shop', kind: 'delivery', from: 'App', title: 'Booking page', preview: 'Try it.', at: at(27, 10), unread: true, resolved: false },
  { id: 'open', projectId: 'game', kind: 'question', from: 'Worker 4', title: 'Question', preview: 'Is the maze dark enough?', at: at(26, 9), unread: false, resolved: false },
  { id: 'seen', projectId: 'game', kind: 'mention', from: 'App', title: 'Notice', preview: 'The upload failed.', at: at(26, 8), unread: false, resolved: false },
  { id: 'old', projectId: 'shop', kind: 'question', from: 'Worker 2', title: 'Question', preview: 'Which colour for the button?', answer: 'Dark green', at: at(20, 9), unread: false, resolved: true },
];
const shown = find => inboxGroups(items, { words: '', project: '', kind: '', ...find }, projects, now).map(g => [g.label, g.items.map(i => i.id)]);

it('puts what waits for an answer first, then what is new, then the rest by day', () => {
  assert.deepEqual(shown({}), [['Needs you', ['open']], ['New', ['new']], ['Yesterday', ['seen']], ['Sunday 20 December', ['old']]]);
});

it('finds by the question, the answer, the project and who asked', () => {
  assert.deepEqual(shown({ words: 'green BUTTON' }), [['Sunday 20 December', ['old']]]);
  assert.deepEqual(shown({ words: 'maze worker 4' }), [['Needs you', ['open']]]);
  assert.deepEqual(shown({ words: 'green maze' }), []);
  assert.deepEqual(shown({ project: 'shop', kind: 'delivery' }), [['New', ['new']]]);
});
