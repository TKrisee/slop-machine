import { useRef, useState } from 'preact/hooks';
import type { Access, Engine, Project, ProjectPush } from '../contract';
import { AccessLevel } from './AccessLevel';
import { Select } from './Select';

/** Project settings: what agents may use and upload, and the folders the lead brings into each worker copy. */
export function ProjectWorkspace({ engine, project, pushDefault }: { engine: Engine; project: Project; pushDefault: boolean }) {
  const [note, setNote] = useState('');
  const queue = useRef(Promise.resolve());
  const saveAccess = (level: Access) => {
    setNote('');
    const saved = queue.current.then(async () => {
      try { await engine.updateProject(project.id, { access: level }); setNote('Saved. It counts from the next command, also for agents at work.'); return true; }
      catch (error) { setNote(error instanceof Error ? error.message : 'Could not save'); return false; }
    });
    queue.current = saved.then(() => undefined);
    return saved;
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
  return <section class="sectionbox"><h2>What the agents may do</h2>
    <AccessLevel key={project.id} access={project.access} save={saveAccess}
      low="Agents work in a sandbox with this project. When they need more, a card asks you. Windows has no such sandbox: there they can already start your programs and read your files." />
    <div class="setting"><div><h2>Upload finished work</h2>
      <p>{project.pushAllowed ? 'Each finished task goes online if the project is hosted, for example on GitHub. There the app also merges it into the main branch. Your own commits that the work was built on go with it.' : 'Finished work stays on this computer. When you allow it, each finished task goes online, with your own commits that it was built on.'}</p></div>
      <Select class="wide-select" label="Upload finished work" value={project.push} onChange={v => setPush(v as ProjectPush)}
        options={[{ value: 'inherit', label: `Default (${pushDefault ? 'allowed' : 'not allowed'})` }, { value: 'allowed', label: 'Allowed' }, { value: 'denied', label: 'Not allowed' }]} /></div>
    <div class="setting"><div><h2>Worker copies start with</h2>
      <p>{folders.length ? 'Folders the lead copies for each worker.' : 'Nothing yet. The lead adds folders here when they save time.'}</p>
      {folders.map(f => <p key={f.path}><code>{f.path}</code></p>)}</div></div>
    {note && <p class="muted pop-note" role="status">{note}</p>}
  </section>;
}
