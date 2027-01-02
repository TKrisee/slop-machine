import { useState } from 'preact/hooks';
import type { ComputerNow, DriveChange, Engine } from '../contract';
import { intoView } from './into-view';
import { useChange } from './useChange';

/** A drive of its own for the agents' copies, on the page of the computer that has it or could. `main` is the name of the computer with the projects. */
export function WorkDrive({ c, engine, main = 'your main computer' }: { c: ComputerNow; engine: Engine; main?: string }) {
  const { busy, problem, run } = useChange();
  const [open, setOpen] = useState(false); // what a button leads to
  if (!c.drive) return null;
  const { state, gb, problem: failed } = c.drive, root = c.drive.root.slice(0, 2);
  const go = (what: DriveChange) => void run(() => engine.changeDrive(what)).then(() => setOpen(false));
  const said = failed || problem;
  const box = (title: string, text: string, buttons?: preact.ComponentChildren) => <section class="sectionbox">
    <div class="setting"><div><h2>{title}</h2><p>{text}</p></div>{buttons}</div>
    {said && <p class="send-error" role="alert">That didn’t work: {said}.</p>}
  </section>;
  const press = (label: string, what: () => void, look = 'btn') => <button type="button" class={look} disabled={busy} onClick={what}>{label}</button>;
  const sure = (what: DriveChange, question: string, text: string, label: string) => <div class="remove-confirm" ref={intoView} role="group" aria-label={question}>
    <p><b>{question}</b> {text}</p><div class="answer-row">{press(label, () => go(what), 'btn bad')}{press('Cancel', () => setOpen(false))}</div></div>;
  switch (state) {
    case 'asking': return box('Windows is asking for your permission', 'If you don’t see its question, click the blinking shield in the taskbar. After your Yes it takes up to a minute. The agents go on meanwhile.');
    case 'leaving': return box(`Drive ${root} isn’t needed much longer`, 'Some tasks still have their folders there, mostly because an agent is at work on them. Once it has finished, you can take the drive away. New tasks have their folders on C: already.', press('Take it away', () => go('undo')));
    case 'unused': return box('The drive for the agents’ copies isn’t used any more', 'Its file still takes space on C:. Windows asks for your permission to take it away.', press('Take it away', () => go('undo')));
    case 'on': return <section class="sectionbox">
      <div class="setting"><div><h2>The agents’ copies are on drive {root}</h2><p>There they share much of what is the same, and far less gets written to the SSD. The drive is one file on C:, which grows over time, up to {gb} GB. Keep nothing of your own on it, and don’t eject it in Explorer: the agents here couldn’t go on.</p></div>
        {!open && press('Undo', () => setOpen(true))}</div>
      {open && sure('undo', `Take drive ${root} away?`, 'New tasks then have their folders on C: again. Tasks that only wait go on there too, from their saved work, and are checked again. Those at work on the drive finish there first. Windows asks for your permission.', 'Undo')}
      {said && <p class="send-error" role="alert">That didn’t work: {said}.</p>}
    </section>;
    case 'missing': return <section class="sectionbox"><h2>Drive {root} isn’t there</h2>
      <p>Tasks on this computer have their folders on it, so it gets no tasks until the drive is back. What they have handed over is on {main}. What they did since then is only on the drive. After ten minutes, another computer goes on from what was handed over.</p>
      {!open && <div class="answer-row">{press('Bring it back', () => go('back'), 'btn pri')}{press('Go on without it', () => setOpen(true))}</div>}
      {open && sure('without', `Go on without drive ${root}?`, `What the tasks here did and haven’t handed over to ${main} is then gone for good, and is done again. New tasks have their folders on C:. Windows asks for your permission to take away what is left of the drive.`, 'Go on without it')}
      {said && <p class="send-error" role="alert">That didn’t work: {said}.</p>}
    </section>;
  }
  if (state === 'declined' && !open) return box('A drive for the agents’ copies', 'With it, far less gets written to this computer’s SSD.', press('Look at it', () => setOpen(true), 'bt'));
  return <section class="sectionbox"><h2>Write far less to this computer’s SSD</h2>
    <p>Every task works in its own copy of the project. On a drive of their own, these copies share much of what is the same. That way far less gets written, and your SSD lasts longer.</p>
    <p>You then see a new drive, {root}, in Explorer. It is really one file on C:, which grows over time, up to {gb} GB. Your own files stay where they are, and you can undo it here at any time. The first task of each project takes longer after that.</p>
    <p>Windows asks for your permission once. It says that the publisher is unknown, because Slop Machine has no paid signature on Windows.</p>
    <div class="answer-row">{press('Set it up', () => go('make'), 'btn pri')}{press('Not now', () => state === 'declined' ? setOpen(false) : go('no'))}</div>
    {said && <p class="send-error" role="alert">That didn’t work: {said}. Everything is as it was before.</p>}
  </section>;
}
