import { useState } from 'preact/hooks';
import type { Engine, Settings, SettingsPatch } from '../contract';
import { FolderBrowser } from './FolderBrowser';
import { withDay } from './when';

/** The daily backups: the folder they go in, how the last one went, and one at once. */
export function BackupSection({ backup, agents, engine, save }: {
  backup: Settings['backup']; /** Whether the part of the app that makes them runs. */ agents: boolean; engine: Engine; save: (patch: SettingsPatch, what: string) => Promise<unknown>;
}) {
  const { folder, made, problem, running } = backup;
  const [browsing, setBrowsing] = useState(false);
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
      <p>{!agents ? 'Backups are made once the agents are connected.' : running ? 'Making one now. The first one can take a while.' : [made && `${withDay(made)}.`, problem].filter(Boolean).join(' ') || 'There is none yet.'}</p></div>
      <div class="btnrow"><button type="button" class="bt" disabled={running || !agents} onClick={() => void engine.backUp()}>Back up now</button>
        <button type="button" class="bt" onClick={() => choose('')}>Turn off</button></div></div>}
  </section>
    {/* A Mac has its other disks and network storages in /Volumes. Elsewhere the list begins at home. */}
    {browsing && <FolderBrowser engine={engine} start={folder || '/Volumes'} onClose={() => setBrowsing(false)} onPick={path => { setBrowsing(false); choose(path); }} />}
  </>;
}
