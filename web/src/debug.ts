// What the page tells the app about itself, for the debug logs. While they are off, the app drops it.
const tell = (what: string, more: object = {}) =>
  void fetch('/api/debug', { method: 'POST', keepalive: true, headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ what, at: new Date().toISOString(), ...more }) }).catch(() => {});

/** The page always tells its errors: one that fails while it loads can't know yet whether the logs are on. */
export function reportErrors() {
  addEventListener('error', e => tell('error', { message: e.message, where: `${e.filename}:${e.lineno}:${e.colno}`, stack: e.error?.stack }));
  addEventListener('unhandledrejection', e => tell('unhandled rejection', { message: String(e.reason), stack: e.reason?.stack }));
}

let logging = false, watching = false;

/** While the logs are on, the page also tells how long it took to load, when it comes back into view, and when it
 * stood still, which an operator only sees as a page that doesn't react. Never what is typed. */
export function reportPage(on: boolean) {
  logging = on;
  if (!on || watching) return;
  watching = true;
  const say = (what: string, more: object = {}) => { if (logging) tell(what, more); };
  const complain = console.error;
  console.error = (...words) => { complain(...words); say('console.error', { message: words.map(String).join(' ') }); };

  let hidden = 0, last = performance.now(), shown = !document.hidden;
  document.addEventListener('visibilitychange', () => {
    if (document.hidden) { hidden = Date.now(); return say('hidden'); }
    const back = last = performance.now(); // a hidden page's timers rest
    // Two frames later the page has been drawn.
    requestAnimationFrame(() => requestAnimationFrame(() => say('visible again', { hiddenSeconds: Math.round((Date.now() - hidden) / 1000), drawnAfterMs: Math.round(performance.now() - back) })));
  });
  const loaded = (fromCache: boolean) => {
    const load = performance.getEntriesByType('navigation')[0] as PerformanceNavigationTiming | undefined;
    say('loaded', { how: load?.type, fromCache, answeredMs: Math.round(load?.responseEnd ?? 0), readyMs: Math.round(load?.domComplete ?? 0), userAgent: navigator.userAgent });
  };
  if (document.readyState === 'complete') loaded(false);
  addEventListener('pageshow', e => setTimeout(() => loaded(e.persisted), 0));
  setInterval(() => {
    // Browsers run the timer of a window nobody uses only every one or two seconds, and rest a hidden page.
    const late = performance.now() - last - 1000;
    if (late > 1500 && shown && !document.hidden) say('stood still', { ms: Math.round(late) });
    last = performance.now();
    shown = !document.hidden;
  }, 1000);
}
