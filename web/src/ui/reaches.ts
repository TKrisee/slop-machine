import type { Author, Member, Message, Project } from '../contract';

/** Commands that the Lead answers, whoever is tagged (`isNonWorkInput` in the engine). A worker at work answers /status itself. */
const LEADS = new Set(['how', 'why', 'teach', 'learn', 'approved']);

/** What becomes of a message to this agent, in words that follow its name, before it is sent. `question` is
 *  the agent's own that it answers. Once it is sent, the message itself says why the Lead answers
 *  (`instead`): the engine decides that. */
export function reaches(who: Pick<Author, 'id' | 'kind'>, members: Member[], project: Project | undefined, messages: Message[], question?: Message, skill = ''): string {
  if (who.kind === 'reviewer' || who.kind === 'tester') return 'doesn’t read messages, so the Lead answers';
  if (who.kind !== 'worker') return 'gets it right away';
  const state = members.find(m => m.id === who.id)?.state ?? 'offline';
  if (state === 'offline') return 'has finished, so the Lead answers';
  if (LEADS.has(skill)) return `doesn’t answer /${skill}, so the Lead answers`;
  if (project?.status === 'paused' || project?.status === 'blocked') return 'is paused, so the Lead answers';
  if (messages.some(({ id, card }) => id !== question?.id && card?.type === 'question' && card.blocking && !card.answered && (!card.waitingParts?.length || card.waitingParts.some(part => who.id.endsWith(`:${part}`)))))
    return 'waits for your answer, so the Lead answers';
  if (question) return 'gets your answer';
  return state === 'waiting' ? 'gets it when it starts' : 'gets it right away';
}

/** Why the Lead answers a message of the operator's and not the agent it is for. What they pressed on a card has
 *  no row of its own, so the card says it. */
export function leadAnswers(m: Message, messages: Message[], members: Member[]): string | undefined {
  const answer = m.card?.type === 'question' ? m.card.answerMessageId : undefined;
  const mine = m.instead ? m : answer ? messages.find(x => x.id === answer && x.action?.optionId) : undefined;
  return mine?.instead && `${members.find(x => x.id === mine.targetMemberId)?.name ?? 'That agent'} ${mine.instead}, so the Lead answers`;
}

/** Whether a reply answers the question of a worker. It goes to that worker, whatever the switch beside the reply says. */
export const answersWorker = (reply: Message) => reply.author.kind === 'worker' && reply.card?.type === 'question' && !reply.card.answered;
