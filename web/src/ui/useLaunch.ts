import { useRef } from 'preact/hooks';
import type { Engine, Project } from '../contract';

/** Opens the project's delivered app, or starts it and opens its page. */
export function useLaunch(engine: Engine, project: Project | undefined, fail: (error: unknown) => void) {
  const launching = useRef(false);
  return () => {
    if (!project || launching.current) return;
    launching.current = true;
    // The controller opens static files. For a run, reserve one browser tab
    // during the user gesture and navigate it when the local server is ready.
    const tab = project.launch?.kind === 'run' ? window.open('about:blank', '_blank') : null;
    if (tab) tab.opener = null;
    engine.launch(project.id).then(r => { if (tab) { if (r.url) tab.location.href = r.url; else tab.close(); } })
      .catch(error => { tab?.close(); fail(error); })
      .finally(() => { launching.current = false; });
  };
}
