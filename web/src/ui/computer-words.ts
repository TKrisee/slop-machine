// What the pages say of the computers that work together.
import type { Computers, ComputerNow, Project, Provider, Settings, Snapshot } from '../contract';
import { providerName } from './providers.ts';
import { withDay } from './when.ts';

/** Whether to ask what this computer is: on an installation without projects, once. */
export const asksRole = (s: Pick<Snapshot, 'computers' | 'settings' | 'projects'>) => Boolean(s.computers) && !s.settings.role && !s.projects.length;

const SYSTEMS: Record<string, string> = { darwin: 'Mac', windows: 'Windows', linux: 'Linux' };
export const systemName = (system: string) => SYSTEMS[system] ?? system;

/** A computer's state in a word or two, and the pill's look. */
export const STATES: Record<ComputerNow['state'], { label: string; look: string }> = {
  connected: { label: 'Connected', look: 'ok' },
  connecting: { label: 'Connecting…', look: '' },
  away: { label: 'Not reachable', look: 'men' },
  outdated: { label: 'Needs the same version', look: 'men' },
  account: { label: 'Needs the same account', look: 'bad' },
  drive: { label: 'Needs its drive', look: 'bad' },
  removed: { label: 'Removed', look: 'bad' },
};

/** Whether a release is a later one than another. */
const newer = (tag: string, than: string) => /^v\d/.test(tag) && /^v\d/.test(than) && tag.localeCompare(than, 'en', { numeric: true }) > 0;

/** What to do about a computer that isn't connected, or nothing. `here` is the version of the app on this one, and `main` says that this one belongs to it. */
export function stateHelp(c: ComputerNow, here = '', main = false, now = new Date()): string {
  if (c.state === 'away') return `${c.since ? `Not reachable since ${withDay(c.since, now)}. ` : ''}It connects again by itself once it is on and Slop Machine is open there.`;
  if (c.state === 'outdated') {
    const byItself = main ? newer(c.version, here) && 'This computer' : newer(here, c.version) && 'It';
    const help = c.problem ? `It couldn’t get the new version: ${c.problem} It tries again every half hour, or at once if you press Try again there, in Settings under About.`
      : byItself ? `${byItself} gets the new version by itself, in a minute or two. If it doesn’t, open the new version there once.`
      : newer(c.version, here) ? 'Press Update now here, under About.'
      : newer(here, c.version) ? 'Press Update now there, in Settings under About.'
      : 'Put the newer one on both.';
    return `${c.name} has ${c.version || 'another version'}, this computer has ${here || 'another one'}. ${help} Until then they don’t share any work.`;
  }
  if (c.state === 'drive') return `Its tasks have their folders on drive ${c.drive?.root.slice(0, 2)}, which isn’t there. Open Slop Machine on ${c.name} and press “Bring it back”. Until then it gets no tasks.`;
  if (c.state === 'removed') return 'Press Disconnect to finish. Then you can connect it again with a new code, or make it your main computer.';
  return '';
}

/** What to type in a terminal to sign in with another account. */
export const SIGN_IN: Record<Provider, [string, string]> = { codex: ['codex logout', 'codex login'], claude: ['claude auth logout', 'claude auth login'] };

/** Which other account a provider works with on a computer. `main` says that this one belongs to it. */
export function otherAccount(provider: Provider, c: ComputerNow, here: ComputerNow, main = false): string {
  const name = providerName(provider), mine = here.accounts?.[provider], its = c.accounts?.[provider];
  if (mine === its) return `${name} is signed in as ${mine} on both computers, but with another workspace or organization.`;
  return main ? `${name} works with ${mine} on this computer, but with ${its} on ${c.name}.` : `${name} works with ${its} there, but with ${mine} on this computer.`;
}

/** The accounts that Codex and Claude work with on a computer. Two without an e-mail address, such as API keys, can't be compared. */
export function accountsLine(c: ComputerNow, here?: ComputerNow): string {
  const known = (['codex', 'claude'] as const).filter(p => c.accounts?.[p]);
  const unsure = known.filter(p => c.accounts![p] === here?.accounts?.[p] && !c.accounts![p]!.includes('@')).map(providerName);
  return [...known.map(p => `${providerName(p)}: ${c.accounts![p]}.`),
    unsure.length > 0 && `${listed(unsure)} on this computer has one too. The app can’t see whether it is the same, so make sure of that yourself.`].filter(Boolean).join(' ');
}

/** What the access level Low means on a computer that belongs to another one. */
export const lowHere = (system: string) => (system === 'windows'
  ? 'Agents can only change their own copy of the project. On Windows they can also start your programs and read your files.'
  : 'Agents work in a sandbox with the project.') + ' A task that needs more goes to another computer.';

export const busyLine = (c: ComputerNow) => c.busy ? `Processor ${c.busy.processor}%${c.busy.agents ? ` (agents ${c.busy.agents}%)` : ''}, memory ${c.busy.memory}%${c.busy.small ? '. It has less memory than the 3 GB that a task takes.' : ''}` : '';

/** How much of a computer the agents may use. */
export function limitLine({ cores, memoryGB, limits }: NonNullable<ComputerNow['busy']>): string {
  if (!limits.cores && !limits.memoryGB) return `Agents may use all of it: ${cores} cores and ${memoryGB} GB of memory.`;
  const of = (some: number, all: number) => some && some < all ? `${some} of ${all}` : `all ${all}`;
  return `Agents may use ${of(limits.cores, cores)} cores and ${of(limits.memoryGB, memoryGB)} GB of memory.`;
}

/** What a limit means there. */
export const limitHelp = (system: string) => 'This counts for the agents and everything they start. '
  + (system === 'windows' ? 'They never get more of the processor than that.' : system === 'linux' ? 'They run on only that many cores.' : 'When they use more of the processor than that, the app slows them down for moments.')
  + ' What doesn’t fit yet waits. A single program can take more memory for a while.';

/** Where an agent works, or nothing while there is only this computer. */
export const worksOn = (view: Computers | undefined, name = 'this computer') => (view?.computers.length ?? 0) > 1 ? `on ${name}` : '';

/** Where a project can run. The first choice leaves it to the app. */
export const runsOnChoices = (view: Computers) => [{ value: '', label: 'Automatic' }, ...view.computers.map(c => ({ value: c.id, label: c.name }))];

/** Whether another computer can work on a project, as a sentence that goes on after its name. `again` offers to try once more. */
export function readiness(st: Pick<Settings, 'projectReadiness'>, projectId: string, c: ComputerNow): { text: string; again: boolean } {
  if (c.trying?.includes(projectId)) return { text: 'is trying it out now.', again: false };
  if (c.busy?.small) return { text: 'gets no tasks, because it has too little memory.', again: false };
  const found = st.projectReadiness[projectId]?.[c.id];
  if (found) {
    if (!found.ready) return { text: `can’t yet. ${found.missing}`, again: true };
    return { text: `can work on this project${c.state === 'connected' ? '' : ', but isn’t connected now'}.`, again: false };
  }
  return { text: 'hasn’t tried it yet. It does that in a copy, once the project has work.', again: false };
}

/** The names of the projects that run only on this computer. */
export const projectsOnlyOn = (st: Pick<Settings, 'projectComputers'>, projects: Project[], id: string) =>
  projects.filter(p => st.projectComputers[p.id] === id).map(p => p.name);

/** "A", "A and B", "A, B and C". */
export const listed = (names: string[]) => names.length < 2 ? names.join('') : `${names.slice(0, -1).join(', ')} and ${names[names.length - 1]}`;
