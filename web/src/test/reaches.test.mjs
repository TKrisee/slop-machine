import assert from 'node:assert/strict';
import { it } from 'node:test';
import { answersWorker, leadAnswers, reaches } from '../ui/reaches.ts';

const who = (kind, id = `worker:shop:1:${kind}`) => ({ kind, id });
const members = [{ id: 'worker:shop:1:door', state: 'running' }, { id: 'worker:shop:1:sign', state: 'waiting' }, { id: 'worker:shop:1:old', state: 'offline' }];
const door = who('worker', 'worker:shop:1:door'), sign = who('worker', 'worker:shop:1:sign'), old = who('worker', 'worker:shop:1:old');
const running = { status: 'running' };
const question = (id, answered, ...waitingParts) => ({ id, author: door, card: { type: 'question', blocking: true, answered, waitingParts } });

it('says before a message is sent who gets it', () => {
  assert.equal(reaches(door, members, running, []), 'gets it right away');
  assert.equal(reaches(door, members, running, [], undefined, 'why'), 'doesn’t answer /why, so the Lead answers');
  assert.equal(reaches(door, members, running, [], undefined, 'status'), 'gets it right away');
  assert.equal(reaches(sign, members, running, []), 'gets it when it starts');
  assert.equal(reaches(who('lead'), members, { status: 'paused' }, []), 'gets it right away');
  assert.equal(reaches(old, members, { status: 'paused' }, []), 'has finished, so the Lead answers');
  assert.equal(reaches(who('worker', 'worker:shop:1:gone'), members, running, []), 'has finished, so the Lead answers');
  assert.equal(reaches(who('reviewer'), members, running, []), 'doesn’t read messages, so the Lead answers');
  assert.equal(reaches(door, members, { status: 'paused' }, []), 'is paused, so the Lead answers');
  assert.equal(reaches(door, members, running, [question('q', undefined, 'door')]), 'waits for your answer, so the Lead answers');
  assert.equal(reaches(sign, members, running, [question('q', undefined, 'door')]), 'gets it when it starts');
  assert.equal(reaches(door, members, running, [question('q', 'Blue', 'door')]), 'gets it right away');
});

it('sends the answer to a worker’s question to that worker', () => {
  const asked = question('q', undefined, 'door');
  assert.equal(answersWorker(asked), true);
  assert.equal(answersWorker(question('q', 'Blue', 'door')), false);
  assert.equal(answersWorker({ ...asked, author: who('lead') }), false);
  assert.equal(reaches(door, members, { status: 'waiting' }, [asked], asked), 'gets your answer');
  // The project shows that it waits, but the question isn't about the other one, which hasn't started.
  assert.equal(reaches(sign, members, { status: 'waiting' }, [asked]), 'gets it when it starts');
  assert.equal(reaches(sign, members, { status: 'waiting' }, [question('all', undefined)]), 'waits for your answer, so the Lead answers');
  assert.equal(reaches(door, members, running, [asked, question('other', undefined, 'door')], asked), 'waits for your answer, so the Lead answers');
  assert.equal(reaches(old, members, running, [asked], asked), 'has finished, so the Lead answers');
});

it('says on the message, or on the card that was pressed, why the Lead answers', () => {
  const named = [{ id: door.id, name: 'Worker 3' }];
  const wrote = { id: 'a', targetMemberId: door.id, instead: 'has finished' }, press = { ...wrote, action: { kind: 'choice', optionId: 'option-1' } };
  const card = { ...question('q', 'I like it', 'door'), card: { type: 'question', answered: 'I like it', answerMessageId: 'a' } };
  assert.equal(leadAnswers(wrote, [wrote], named), 'Worker 3 has finished, so the Lead answers');
  assert.equal(leadAnswers(card, [card, press], named), 'Worker 3 has finished, so the Lead answers');
  assert.equal(leadAnswers(card, [card, wrote], named), undefined); // what they typed says it itself
  assert.equal(leadAnswers({ ...wrote, instead: undefined }, [], named), undefined);
});
