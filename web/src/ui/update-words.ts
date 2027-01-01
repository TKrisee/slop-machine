// What the About page says of the newest release and of an update that is under way.
import type { UpdateStatus } from '../contract';
import { listed } from './computer-words.ts';
import { withDay } from './when.ts';

/** Where the newest release is, when the app couldn't ask. */
export const RELEASES = 'https://github.com/TKrisee/slop-machine/releases/latest';

/** Whether the app gets the new version now, so that the page asks often how far it is. */
export const updating = (u: UpdateStatus | null) => Boolean(u?.install) && u!.install!.step !== 'failed';

/** A heading and a sentence or two. `main` is the computer this one belongs to; `shares` says that others belong to this one. */
export function updateWords(u: UpdateStatus | null, main = '', shares = false): [string, string] {
  const checked = u?.checkedAt ? ` Checked ${withDay(u.checkedAt)}.` : '';
  switch (u?.install?.step) {
    case 'downloading': return ['Downloading the new version…', 'Your agents go on working meanwhile.'];
    case 'waiting': return u.install.hurried ? ['Stopping your agents', 'They write down where they are and stop, after 3 minutes at the latest. After the update they go on from there.'] : main ? ['Waiting for the agents here', 'They finish first. Until the update is done, nobody starts anything new here.'] : ['Waiting for a good moment', `${u.install.waitsFor?.length
      ? `${listed(u.install.waitsFor)} ${u.install.waitsFor.length === 1 ? 'is' : 'are'} at work, and one of them is in the middle of something long, such as a test`
      : 'Someone is in the middle of something long, such as a test'}. Until that is over, the work goes on as always.`];
    case 'restarting': return ['Starting again…', 'This page comes back by itself, in about half a minute. If it doesn’t, open Slop Machine again.'];
    case 'failed': return ['The update didn’t work', `${u.install.problem} You can also download the new version and replace the app yourself.`];
  }
  switch (u?.state) {
    case 'off': return ['Update checks are off', 'Check now still asks GitHub once.'];
    case 'checking': return ['Checking…', 'Asking GitHub for the latest release.'];
    case 'current': return ['You’re up to date', `${u.current} is the latest release.${checked}`];
    case 'available': return [`${u.latest} is available`, `You have ${u.current}.${u.publishedAt ? ` Released ${withDay(u.publishedAt)}.` : ''} ${main
      ? `This computer gets it by itself once ${main} has it.`
      : `The app waits for a good moment, starts again, and your agents go on from where they were.${shares ? ' Your other computers get it by themselves.' : ''}`}`];
    case 'development': return ['Built from source', `${u.latest ? `The latest release is ${u.latest}.` : 'Release builds are offered updates.'}${checked}`];
    case 'failed': return ['Couldn’t check', `${u.problem ?? 'Something went wrong.'}${checked}`];
  }
  return ['Not checked yet', 'The first check runs a minute after the app starts.'];
}
