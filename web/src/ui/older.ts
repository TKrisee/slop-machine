/** What lies before a chat's live messages, loaded page by page. `from` is the number of the live message it lies before.
 * Scroll events fire many times while the list is near the top, so a call made while a page is still loading waits for that one. */
export function olderHistory<T extends { id: string; seq?: number }>(from: number | undefined, fetchPage: (before: number) => Promise<T[]>) {
  let loaded: T[] = [];
  let loading: Promise<boolean> | undefined;
  const next = (before: number) => loading ??= fetchPage(before).then(page => {
    loaded = prependOlder(page, loaded);
    history.noMore = page.length === 0;
    return true;
  }, () => false).finally(() => { loading = undefined; });
  const history = {
    older: loaded,
    noMore: false,
    /** Loads the page before what is loaded or, for a message further back, every page up to it. */
    async loadOlder(until?: string) {
      let more = !!from;
      while (more && !history.noMore) more = await next(loaded[0]?.seq ?? from!) && !!until && !loaded.some(m => m.id === until);
      history.older = loaded;
    },
  };
  return history;
}

/** Puts an older page in front of what is loaded, skipping any message already there. */
export function prependOlder<T extends { id: string }>(page: T[], loaded: T[]): T[] {
  const have = new Set(loaded.map(m => m.id));
  const seen = new Set<string>();
  return [...page.filter(m => !have.has(m.id) && !seen.has(m.id) && seen.add(m.id)), ...loaded];
}

/** The loaded messages of a chat, in order. `live` starts with the oldest message the app sent; one from before
 * that is in it because it changed, so it only replaces its copy on an older page. */
export function inOrder<T extends { id: string; seq?: number }>(older: T[], live: T[]): T[] {
  const first = live[0]?.seq ?? 0;
  const changed = new Map(live.filter(m => m.seq && m.seq < first).map(m => [m.id, m]));
  return [...older.map(m => changed.get(m.id) ?? m), ...live.filter(m => !changed.has(m.id))];
}

/** The number of the newest live message that fits, or 0. The live list also holds changed messages from before its start (`from`). */
export const newestSeq = <T extends { seq?: number }>(live: T[], from: number | undefined, fits: (m: T) => boolean) =>
  Math.max(0, ...live.filter(m => m.seq && m.seq >= (from ?? 0) && fits(m)).map(m => m.seq!));
