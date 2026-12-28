import { useEffect, useRef, useState } from 'preact/hooks';
import type { Engine, UpdateStatus } from '../contract';
import { loadAgain } from '../http-engine';
import { updating } from './update-words';

export interface UpdateState { status: UpdateStatus | null; check: () => Promise<void>; install: () => Promise<void>; hurry: () => Promise<void>; cancel: () => Promise<void> }

/** The release check and the update, read from the app twice a minute, and every second while it updates itself. */
export function useUpdate(engine: Engine): UpdateState {
  const [status, setStatus] = useState<UpdateStatus | null>(null);
  const version = useRef<string>();
  const busy = updating(status);
  useEffect(() => {
    let live = true;
    const load = () => engine.updateStatus().then(next => {
      if (!live) return;
      if (version.current && version.current !== next.current) loadAgain();
      version.current = next.current;
      setStatus(next);
    }).catch(() => { // there is no answer while the app starts again
      if (live) setStatus(now => updating(now) ? { ...now!, install: { step: 'restarting' } } : now);
    });
    void load();
    const timer = setInterval(load, busy ? 1000 : 30_000);
    return () => { live = false; clearInterval(timer); };
  }, [engine, busy]);
  const check = async () => {
    setStatus(current => current && { ...current, state: 'checking' });
    try { setStatus(await engine.checkForUpdate()); }
    catch { setStatus(current => current && { ...current, state: 'failed', problem: 'The app could not check. Try again.' }); }
  };
  const install = async () => setStatus(await engine.installUpdate());
  const hurry = async () => setStatus(await engine.hurryUpdate());
  const cancel = async () => setStatus(await engine.cancelUpdate());
  return { status, check, install, hurry, cancel };
}
