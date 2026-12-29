import { useState } from 'preact/hooks';
import type { Engine, SettingsPatch, Snapshot } from '../contract';
import { BeginFromBackup } from './BeginFromBackup';
import { FolderBrowser } from './FolderBrowser';
import { useChange } from './useChange';
import { withDay } from './when';

/** The daily backups: the folder they go in, how the last one went, and one at once. */
export function BackupSection({ s, engine, save }: { s: Snapshot; engine: Engine; save: (patch: SettingsPatch, what: string) => Promise<unknown> }) {
  const { folder, made, problem, running } = s.settings.backup;
  const agents = Boolean(s.agentRuns); // with them runs the part of the app that makes backups
  const { busy, problem: refused, run } = useChange();
  const [browsing, setBrowsing] = useState(false);
  const [beginning, setBeginning] = useState(false);
  const choose = (to: string) => void save({ backupFolder: to }, 'Backup');
  return <><section class="sectionbox"><h2>Daily backup</h2>
    <p>Your chats, projects, rules, settings and skills, copied once a day while the agents go on working. The last seven days are kept. Sign-ins and files that Git ignores, such as .env, don't come back from it.</p>
    <div class="setting stack"><div><h2>Folder</h2><p>Best on another disk or on your network storage. Anyone who can open it can read your chats and your projects.</p></div>
      <form class="btnrow" key={folder} onSubmit={e => {
        e.preventDefault();
        choose(new FormData(e.currentTarget).get('folder')!.toString());
      }}>
        <input name="folder" class="field" defaultValue={folder} aria-label="Backup folder" placeholder="No backups yet" required />
        <button type="button" class="bt" onClick={() => setBrowsing(true)}>Browse…</button>
        <button type="submit" class="bt" aria-label="Save backup folder">Save</button>
      </form></div>
    {folder && <div class="setting"><div><h2>Last backup{agents && !running && (made || problem) && <span class={`pill ${problem ? 'bad' : 'ok'}`} style="margin-left:8px">{problem ? 'Problem' : 'OK'}</span>}</h2>
      <p>{!agents ? 'Backups are made once the agents are connected.' : running ? 'Making one now. The first one can take a while.' : [made && `${withDay(made)}.`, problem].filter(Boolean).join(' ') || 'There is none yet.'}</p>{refused && <p class="send-error" role="alert">{refused}</p>}</div>
      <div class="btnrow"><button type="button" class="bt" disabled={running || busy || !agents} onClick={() => void run(() => engine.backUp())}>Back up now</button>
        <button type="button" class="bt" onClick={() => choose('')}>Turn off</button></div></div>}
    {agents && !s.projects.length && <div class="setting stack"><div><h2>Begin from a backup</h2><p>If your projects were on another computer, they can go on here. As long as this one has none, its chats, settings and skills give way to those of the backup.</p></div>
      {beginning ? <BeginFromBackup engine={engine} projectsDir={s.settings.projectsDir} onClose={() => setBeginning(false)} />
        : <div class="btnrow"><button type="button" class="bt" onClick={() => setBeginning(true)}>Begin from a backup</button></div>}</div>}
  </section>
    {/* A Mac has its other disks and network storages in /Volumes. Elsewhere the list begins at home. */}
    {browsing && <FolderBrowser engine={engine} start={folder || '/Volumes'} onClose={() => setBrowsing(false)} onPick={path => { setBrowsing(false); choose(path); }} />}
  </>;
}
