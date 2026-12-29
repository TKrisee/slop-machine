import { useState } from 'preact/hooks';

/** Runs one change at a time and keeps what went wrong with it. */
export function useChange() {
  const [busy, setBusy] = useState(false);
  const [problem, setProblem] = useState('');
  const run = async (work: () => Promise<unknown>) => {
    setBusy(true); setProblem('');
    try { await work(); return true; }
    catch (error) { setProblem(error instanceof Error ? error.message : 'That did not work'); return false; }
    finally { setBusy(false); }
  };
  return { busy, problem, run };
}
