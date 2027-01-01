// Inline chat formatting (bold, italic, code, links, @mentions, #projects, line breaks) from the shared Markdown renderer.
import type { JSX } from 'preact';
import { inlineLines } from './Markdown';

export function fmt(text: string, onChannel?: (slug: string) => void): JSX.Element[] {
  return inlineLines(text, { chat: true, onChannel }).map(part => typeof part === 'string' ? <>{part}</> : part);
}

// One for all: Safari takes long to make one, and a chat shows the time of a thousand messages.
const clock = new Intl.DateTimeFormat([], { hour: '2-digit', minute: '2-digit', hourCycle: 'h23' });
export const time = (iso: string) => clock.format(new Date(iso));
/** The keys that open the search, as this computer writes them. */
export const searchKeys = /Mac|iP/.test(navigator.platform) ? '⌘K' : 'Ctrl+K';
/** A file size in B, KB or MB. */
export const bytes = (n: number) => n >= 1e9 ? `${(n / 1e9).toFixed(1)} GB` : n >= 1e6 ? `${(n / 1e6).toFixed(1)} MB` : n >= 1e3 ? `${Math.round(n / 1e3)} KB` : `${n} B`;

/** A merged part has joined the milestone being built, not the operator's folder: that
 * happens when the milestone is delivered. So it reads "done". */
export const partLabel = (st: string) => st === 'merged' ? 'done' : st;
export const partPill = (st: string) => st === 'merged' ? 'ok' : st === 'cancelled' || st === 'blocked' ? 'bad' : st === 'queued' ? '' : 'acc';
export const projectDot = (status: string) => status === 'running' ? 'work' : status === 'done' ? 'done' : status === 'blocked' ? 'bad' : 'pause';
/** A path with the user's home folder (macOS, Linux or Windows) shown as ~. */
export const tildeHome = (path: string) => path.replace(/^(\/Users\/[^/]+|\/home\/[^/]+|[A-Za-z]:\\Users\\[^\\]+)/, '~');
