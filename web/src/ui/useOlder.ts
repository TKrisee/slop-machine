import { useMemo, useState } from 'preact/hooks';
import type { Message } from '../contract';
import { olderHistory } from './older';

/** The history before a chat's live messages. After an interruption the page gets the newest messages anew, which can
 * start later: what was loaded until then no longer joins on, so it is dropped, together with a page still on its way. */
export function useOlder(from: number | undefined, fetchPage: (before: number) => Promise<Message[]>) {
  const history = useMemo(() => olderHistory(from, fetchPage), [from]);
  const [, draw] = useState(0);
  const loadOlder = async (until?: string) => { await history.loadOlder(until); draw(n => n + 1); };
  return { older: history.older, noMore: history.noMore, loadOlder };
}
