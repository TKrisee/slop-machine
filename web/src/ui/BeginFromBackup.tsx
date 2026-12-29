import { useEffect, useState } from 'preact/hooks';
import type { Beginning, Engine, McpServer, Snapshot } from '../contract';
import logo from '../logo.svg';
import { FolderBrowser } from './FolderBrowser';
import { ProviderRows } from './ProviderRows';
import { useChange } from './useChange';
import { withDay } from './when';

const DOING = {
  looking: 'Looking for backups. The first time, this can take a minute or two.',
  bringing: 'Your projects are on their way. With large ones this can take a while. You can leave this page, but don’t quit the app.',
  starting: 'Everything is here. The app starts again…',
};

/** On a new installation: which backup to begin from. */
export function BeginFromBackup({ engine, projectsDir, onClose }: { engine: Engine; projectsDir: string; onClose: () => void }) {
  const { busy, problem, run } = useChange();
  const [now, setNow] = useState<Beginning>();
  const [folder, setFolder] = useState('');
  const [browsing, setBrowsing] = useState(false);
  const [picked, setPicked] = useState('');
  const [other, setOther] = useState(false); // another folder is typed than the backups were found in
  useEffect(() => {
    const look = () => void engine.beginning().then(setNow, () => undefined); // there is no answer while the app starts again
    look();
    const timer = setInterval(look, 1000);
    return () => clearInterval(timer);
  }, [engine]);
  const search = (path: string) => { setFolder(path); setPicked(''); setOther(true); void run(() => engine.lookForBackups(path).then(next => { setOther(false); setNow(next); })); };
  if (now?.doing) return <p role="status">{DOING[now.doing]}</p>;
  const found = !other && now?.found || [];
  const chosen = picked || found.find(b => !b.problem)?.id;
  return <>
    <p>Choose the folder that the other computer makes its daily backups in. Your chats, projects, rules, settings and skills come back as they were then. The projects go in {projectsDir}. Sign-ins and files that Git ignores, such as .env, aren’t in a backup.</p>
    <form class="btnrow" onSubmit={e => { e.preventDefault(); search(new FormData(e.currentTarget).get('folder')!.toString().trim()); }}>
      <input name="folder" class="field" key={now?.folder} defaultValue={folder || now?.folder} onInput={() => setOther(true)} aria-label="Folder with the backups" required />
      <button type="button" class="bt" onClick={() => setBrowsing(true)}>Browse…</button>
      <button type="submit" class="bt" disabled={busy}>Look for backups</button>
    </form>
    {(problem || now?.problem) && <p class="send-error" role="alert">{problem || `That didn’t work: ${now!.problem}.`}</p>}
    {found.length > 0 && <div class="list backups" role="radiogroup" aria-label="Backups">{found.map(b => <label class="record" key={b.id}>
      <input type="radio" name="backup" checked={b.id === chosen} disabled={Boolean(b.problem)} onChange={() => setPicked(b.id)} />
      <span><strong>{withDay(b.made)}</strong><p>{b.projects.join(', ') || 'No projects'}</p>
        {b.left.length > 0 && <p><b>Without the files in {b.left.join(', ')}.</b> An older backup may have them.</p>}
        {b.problem && <p>You can’t begin from this one: {b.problem}.</p>}</span></label>)}</div>}
    <div class="btnrow">{found.length > 0 && <button type="button" class="btn pri" disabled={busy || !chosen} onClick={() => void run(() => engine.beginFrom(chosen!).then(setNow))}>Begin from this backup</button>}
      <button type="button" class="btn" onClick={onClose}>Back</button></div>
    {/* A Mac has its other disks and network storages in /Volumes. Elsewhere the list begins at home. */}
    {browsing && <FolderBrowser engine={engine} start={now?.folder || '/Volumes'} onClose={() => setBrowsing(false)} onPick={path => { setBrowsing(false); search(path); }} />}
  </>;
}

/** After beginning from a backup: no agent works until the operator has said that the other computer doesn't go on. */
export function GoOnHere({ s, engine }: { s: Snapshot; engine: Engine }) {
  const { busy, problem, run } = useChange();
  const [servers, setServers] = useState<McpServer[]>([]);
  useEffect(() => { void engine.mcpServers().then(setServers, () => undefined); }, [engine]);
  const without = servers.filter(x => x.locked || x.auth === 'oauth' && !x.signedIn).map(x => x.name);
  return <main class="boot-screen choose-role">
    <h1><img class="logo" src={logo} alt="" /> Slop Machine</h1>
    <p>The backup of {withDay(s.settings.fromBackup!)} is here. No agent works yet.</p>
    <section class="sectionbox"><h2>Stop the app on the other computer</h2>
      <p>Does Slop Machine still run on the computer that the backup comes from? Then open Settings there, switch off “Start on login” under App & storage, and press “Stop”. Otherwise both computers work on the same projects and undo each other’s work.</p></section>
    <section class="sectionbox"><h2>Sign in again</h2><ProviderRows providers={s.settings.providers} help />
      {without.length > 0 && <p>After you have pressed Go on here, also in Settings, under MCP servers: {without.join(', ')}.</p>}
    </section>
    <section class="sectionbox"><h2>Set up again after that</h2>
      <p>In Settings, choose a folder for the daily backups of this computer, under App & storage. If other computers worked along, add them again, under Computers.</p></section>
    {problem && <p class="send-error" role="alert">{problem}</p>}
    <div class="btnrow"><button type="button" class="btn pri" disabled={busy} onClick={() => void run(() => engine.updateSettings({ goOn: true }))}>Go on here</button></div>
  </main>;
}
