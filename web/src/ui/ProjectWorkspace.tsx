import { useEffect, useRef, useState } from 'preact/hooks';
import type { Access, Engine, Project, ProjectPush } from '../contract';
import { Select } from './Select';

const levels: Record<Access, { label: string; text: string }> = {
  low: { label: 'Low: the project only', text: 'Agents work in a sandbox with this project. When they need more, a card asks you. Windows has no such sandbox: there they can already start your programs and read your files.' },
  medium: { label: 'Medium: also your programs', text: 'Agents can also start the programs on this computer and read your files. They can only change their own copy of the project.' },
  high: { label: 'High: also your sign-ins', text: 'Agents can also use your sign-ins and licences, through your home folder. They can only change their own copy of the project.' },
  full: { label: 'Full: everything, no protection', text: 'Nothing protects your files from the agents: a mistake can change or delete any of them.' },
};

// Kept outside the component, so it runs once when the box opens, not at every render.
const intoView = (el: HTMLElement | null) => el?.scrollIntoView({ block: 'nearest' });

/** Project settings: what agents may use and upload, and the folders the lead brings into each worker copy. */
export function ProjectWorkspace({ engine, project, pushDefault }: { engine: Engine; project: Project; pushDefault: boolean }) {
  const [access, setAccess] = useState(project.access);
  const [sure, setSure] = useState(false); // Full waits for a second press
  const [note, setNote] = useState('');
  const queue = useRef(Promise.resolve());
  useEffect(() => { setAccess(project.access); setSure(false); }, [project.id, project.access]);
  const saveAccess = (level: Access) => {
    setAccess(level); setSure(false);
    queue.current = queue.current.then(async () => {
      try { await engine.updateProject(project.id, { access: level }); setNote('Saved. It counts from the next command, also for agents at work.'); }
      catch (error) { setAccess(project.access); setNote(error instanceof Error ? error.message : 'Could not save'); }
    });
  };
  const setPush = (v: ProjectPush) => {
    queue.current = queue.current.then(async () => {
      try {
        await engine.updateProject(project.id, { push: v });
        const allowed = v === 'inherit' ? pushDefault : v === 'allowed';
        setNote(allowed ? 'Saved. Finished work is uploaded.' : 'Saved. Finished work stays on this computer.');
      } catch (error) { setNote(error instanceof Error ? error.message : 'Could not save'); }
    });
  };
  const folders = project.warmFolders ?? [];
  return <div class="project-ws">
    <div class="ws-row"><b>Upload finished work</b>
      <Select class="push-select" label="Upload finished work" value={project.push} onChange={v => setPush(v as ProjectPush)}
        options={[{ value: 'inherit', label: `Default (${pushDefault ? 'allowed' : 'not allowed'})` }, { value: 'allowed', label: 'Allowed' }, { value: 'denied', label: 'Not allowed' }]} />
      <p class="muted">{project.pushAllowed ? 'Each finished task goes online if the project is hosted, for example on GitHub. There the app also merges it into the main branch. Your own commits that the work was built on go with it.' : 'Finished work stays on this computer. When you allow it, each finished task goes online, with your own commits that it was built on.'}</p></div>
    <div class="ws-row"><b>Access level</b>
      <Select class="push-select" label="Access level" value={sure ? 'full' : access}
        onChange={v => { setNote(''); if (v === 'full') setSure(access !== 'full'); else if (v === access) setSure(false); else saveAccess(v as Access); }}
        options={Object.entries(levels).map(([value, { label }]) => ({ value, label }))} />
      {sure ? <div class="remove-confirm" role="alert" ref={intoView}>
        <p><b>Turn on Full access?</b> The agents' programs then run with all your rights on this computer. Nothing stops a mistake from changing or deleting any of your files, also outside this project. Choose it only on a computer that holds nothing you would miss.</p>
        <div class="answer-row"><button type="button" class="btn bad" onClick={() => saveAccess('full')}>Turn on Full access</button>
          <button type="button" class="btn" onClick={() => setSure(false)}>Cancel</button></div>
      </div> : <p class="muted">{levels[access].text}</p>}
    </div>
    <div class="ws-warm"><b>Worker copies start with</b>
      <p class="muted">{folders.length ? 'Folders the lead copies for each worker.' : 'Nothing yet. The lead adds folders here when they save time.'}</p>
      {folders.length > 0 && <ul class="warm-list">{folders.map(f => <li><code>{f.path}</code>
        <span class="pill ok" title="A private copy for each worker">copied</span></li>)}</ul>}
    </div>
    {note && <p class="muted pop-note" role="status">{note}</p>}
  </div>;
}
