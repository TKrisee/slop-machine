import { useState } from 'preact/hooks';
import type { Engine, Project } from '../contract';
import { FolderBrowser } from './FolderBrowser';
import { tildeHome } from './format';
import { Icon } from './icons';

/** Project settings: the git repositories this project works across. Parts change one folder each and read the others. */
export function ProjectFolders({ engine, project }: { engine: Engine; project: Project }) {
  const [browsing, setBrowsing] = useState(false);
  const [note, setNote] = useState('');
  const [busy, setBusy] = useState(false);
  const run = async (work: () => Promise<void>, ok: string) => {
    setBusy(true);
    try { await work(); setNote(ok); }
    catch (error) { setNote(error instanceof Error ? error.message : 'Could not save'); }
    finally { setBusy(false); }
  };
  return <section class="sectionbox"><h2>Folders</h2>
    <p>The Git repositories this project works in. They can change while no milestone is running.</p>
    {project.folders.map((f, i) => <div class="setting" key={f.id}><div><h2>{f.name}</h2><p><code title={f.path}>{tildeHome(f.path)}</code></p></div>
      {i === 0 ? <span class="muted">main</span>
        : <button type="button" class="ib bad" disabled={busy} title="Remove" aria-label={`Remove ${f.name}`}
          onClick={() => void run(() => engine.removeProjectFolder(project.id, f.id), `Removed ${f.name}. Its commits stay in its repository.`)}><Icon name="trash" /></button>}</div>)}
    <button type="button" class="bt" disabled={busy} onClick={() => setBrowsing(true)}>+ Add folder</button>
    {browsing && <FolderBrowser engine={engine} start={project.folder.replace(/[\\/][^\\/]+$/, '')} onClose={() => setBrowsing(false)}
      onPick={path => { setBrowsing(false); void run(() => engine.addProjectFolder(project.id, path), 'Added. The next plan can use it.'); }} />}
    {note && <p class="muted pop-note" role="status">{note}</p>}
  </section>;
}
