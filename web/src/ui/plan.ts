// How the right panel sorts a project's parts.
import type { Member, Milestone, Part, Project, Settings, Snapshot } from '../contract';

/** The milestone a project is at, and how many there are. */
export function milestoneOf(s: Pick<Snapshot, 'milestones'>, project?: Project): (Milestone & { total: number }) | undefined {
  const all = s.milestones.filter(m => m.projectId === project?.id);
  const now = all.find(m => m.index === project?.milestone?.index);
  return now && { ...now, total: all.length };
}

/** Whether a part is of the next milestone and has begun early. */
export const isAhead = (part: Part, project: Project) => (part.milestone ?? 0) > (project.milestone?.index ?? Infinity);

/** The parts somebody works on at this moment. A part stays "running" while the project is paused or stopped. */
export function partsAtWork(s: Pick<Snapshot, 'members' | 'parts'>): Part[] {
  const running = new Set(s.members.filter(m => m.state === 'running').map(m => m.id));
  return s.parts.filter(p => running.has(`worker:${p.id}`));
}

/** After a Pause the workers finish what they are at. */
export const finishing = (p: Project, members: Member[]) => p.status === 'paused' && members.some(m => m.projectId === p.id && m.kind === 'worker' && m.state === 'running');

/** A project's status in words. It says Pausing until the last worker has finished. Any other reason to stand still stays as it is. */
export const statusOf = (p: Project, members: Member[]) => p.statusText === 'Paused' && finishing(p, members) ? 'Pausing' : p.statusText;

/** The parts that nobody can go on with now, for a reason the engine gives: "Waits for …". */
export const partsWaiting = (parts: Part[]) => parts.filter(p => p.status === 'queued' && p.note);

/** How many workers a project can have at once, as in the engine's `WorkersAtOnce`: its `own` limit, or what those of the others leave to all without one. */
export function workerLimits(st: Pick<Settings, 'workerLimit' | 'projectWorkers'>, projectId: string) {
  const left = st.workerLimit - Object.values(st.projectWorkers).reduce((sum, n) => sum + n, 0);
  const own = st.projectWorkers[projectId] ?? 0;
  return { own, left, shared: Math.max(1, left + own), atOnce: own || Math.max(1, left) };
}

/** Who is at work on the places a project has: its own, or those it shares. */
export function placesTaken(s: Pick<Snapshot, 'members' | 'parts' | 'settings'>, projectId: string): number {
  const own = s.settings.projectWorkers;
  return partsAtWork(s).filter(p => own[projectId] ? p.projectId === projectId : !own[p.projectId]).length;
}

/** What needs a look comes first, what is over last. */
const states: [Part['status'], string][] = [['blocked', 'Stopped'], ['running', 'In progress'], ['queued', 'Up next'], ['merged', 'Done'], ['cancelled', 'Dropped']];

export const partGroups = (parts: Part[]) => states
  .map(([status, label]) => ({ status, label, parts: parts.filter(p => p.status === status) }))
  .filter(group => group.parts.length > 0);

/** How many of the parts are done. Those the plan has dropped don't count. */
export function partsDone(parts: Part[]): { done: number; all: number; percent: number } {
  const done = parts.filter(p => p.status === 'merged').length;
  const all = parts.filter(p => p.status !== 'cancelled').length;
  return { done, all, percent: all ? Math.round(done / all * 100) : 0 };
}
