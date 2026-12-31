import type { Author, Member, Message, Part, Project } from '../contract';

/** Commands that the Lead answers, whoever is tagged (`Beside` in the store). A worker at work answers /status itself. */
const LEADS = new Set(['how', 'why', 'teach', 'learn', 'approved']);

/** What becomes of a message to this agent, in words that follow its name, before it is sent. `question` is
 *  the agent's own that it answers, and `parts` are the project's. Once it is sent, the message itself says why the Lead answers
 *  (`instead`): the engine decides that. */
export function reaches(who: Pick<Author, 'id' | 'kind'>, members: Member[], project: Project | undefined, messages: Message[], question?: Message, skill = '', parts: Part[] = []): string {
  if (who.kind === 'reviewer' || who.kind === 'tester') return 'doesn’t read messages, so the Lead answers';
  if (who.kind === 'lead' && !members.some(m => m.id === who.id)) return 'is in another project, so the Lead here answers';
  if (who.kind !== 'worker') return 'gets it right away';
  const state = members.find(m => m.id === who.id)?.state ?? 'offline';
  if (state === 'offline') return 'has finished, so the Lead answers';
  if (LEADS.has(skill)) return `doesn’t answer /${skill}, so the Lead answers`;
  if (project?.status === 'paused' || project?.status === 'blocked') return 'is paused, so the Lead answers';
  if (messages.some(({ id, card }) => id !== question?.id && card?.type === 'question' && card.blocking && !card.answered && (!card.waitingParts?.length || card.waitingParts.some(part => who.id.endsWith(`:${part}`)))))
    return 'waits for your answer, so the Lead answers';
  if (parts.some(p => who.id === `worker:${p.id}` && p.waitsFor === `${p.projectId}:${p.milestone}`)) return 'waits for the next milestone, so the Lead answers';
  if (question) return 'gets your answer';
  return state === 'waiting' ? 'gets it when it starts' : 'gets it right away';
}

/** How a message of the operator's stands, with a row for each agent it is for: why the Lead answers and not one of
 *  them, and who hasn't read it yet. What they pressed on a card has no row of its own, so the card says it. */
export function stands(rows: Message[], messages: Message[], members: Member[]): string | undefined {
  const name = (m: Message) => members.find(x => x.id === m.targetMemberId)?.name;
  const list = (parts: string[]) => new Intl.ListFormat('en').format(parts);
  const mine = rows.map(m => {
    const answer = m.card?.type === 'question' ? m.card.answerMessageId : undefined;
    return answer ? messages.find(x => x.id === answer && x.action?.optionId) ?? m : m;
  });
  const instead = mine.filter(m => m.instead).map(m => `${name(m) ?? 'That agent'} ${m.instead}`);
  const waiting = rows.filter(m => m.waiting && !m.instead).map(m => name(m) ?? 'the Lead');
  return [instead.length ? `${list(instead)}, so the Lead answers` : '', waiting.length ? `Waiting for ${list(waiting)}` : ''].filter(Boolean).join('. ') || undefined;
}

/** Who a message is for, by name: a member of the project, or the lead of another one. */
export const recipient = (m: Message, members: Member[], projects: Project[]) => members.find(x => x.id === m.targetMemberId)?.name
  ?? projects.filter(p => m.targetMemberId === `lead:${p.id}`).map(p => `Lead of ${p.name}`)[0];

/** Who can be written to: the Lead and the workers of this milestone and the next, finished ones too. */
export const writable = (members: Member[], parts: Part[], project?: Project) => members.filter(m => m.kind === 'lead' || m.kind === 'worker' && m.state !== 'offline'
  || parts.some(p => m.id === `worker:${p.id}` && p.milestone! >= project?.milestone?.index! && p.status !== 'cancelled'));

/** Whether a reply answers the question of a worker. It goes to that worker, whatever the switch beside the reply says. */
export const answersWorker = (reply: Message) => reply.author.kind === 'worker' && reply.card?.type === 'question' && !reply.card.answered;
