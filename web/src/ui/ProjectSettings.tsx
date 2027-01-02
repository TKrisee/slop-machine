import { useState } from 'preact/hooks';
import type { Engine, Project, ProfileName, Snapshot } from '../contract';
import { levelName } from './AccessLevel';
import { Icon } from './icons';
import { ProjectMcp } from './Mcp';
import { RunsOn } from './Computers';
import { workerLimits } from './plan';
import { ProjectFolders } from './ProjectFolders';
import { ProjectIcon, ProjectLook } from './ProjectLook';
import { ProjectRemove } from './ProjectRemove';
import { ProjectWorkers } from './ProjectWorkers';
import { ProjectWorkspace } from './ProjectWorkspace';
import { PROFILES } from './providers';
import { Select } from './Select';

/** Settings > Projects: what each project may use, side by side. A press on one opens its page. */
export function ProjectList({ s, open }: { s: Snapshot; open: (projectId: string) => void }) {
  if (!s.projects.length) return <section class="sectionbox"><p>No projects yet. Tell the Shop what you want built, and it opens the first one.</p></section>;
  return <section class="sectionbox project-list">
    <div class="project-row head-row"><span>Project</span><span>Access level</span><span>Worker limit</span></div>
    {s.projects.map(p => <button type="button" class="project-row" key={p.id} onClick={() => open(p.id)}>
      <span class="project-name"><ProjectIcon project={p} /><b title={p.name}>{p.name}</b></span>
      <span>{levelName(p.access)}</span><span>{workerLimits(s.settings, p.id).own || 'Shared'}</span><Icon name="chevron" size={14} /></button>)}
  </section>;
}

/** The projects whose leads can write to this one's. A card asks for it too, when a lead first writes to one. */
function ConnectedProjects({ s, project, save }: { s: Snapshot; project: Project; save: (pairs: [string, string][], done: string) => void }) {
  const pairs = s.settings.connectedProjects, others = s.projects.filter(p => p.id !== project.id);
  const connected = (p: Project) => pairs.some(pair => pair.includes(p.id) && pair.includes(project.id));
  const name = (id: string) => others.find(p => p.id === id)?.name;
  return <div class="setting"><div><h2>Connected projects</h2>
    <p>Their leads and this project’s lead settle between them what one project needs from the other, and you see it in both chats. They ask you only when it changes what you asked for or decided, costs money or can’t be undone.</p>
    {others.some(connected) && <p class="connected">{others.filter(connected).map(p => <span class="pill" key={p.id}>{p.name} <button type="button" class="x" aria-label={`Disconnect ${p.name}`} title="Disconnect"
      onClick={() => save(pairs.filter(pair => !(pair.includes(p.id) && pair.includes(project.id))), `${p.name} isn’t connected any more.`)}>✕</button></span>)}</p>}</div>
    {!others.every(connected) && <Select class="wide-select" label="Connect a project" value="" options={[{ value: '', label: 'Connect a project' }, ...others.filter(p => !connected(p)).map(p => ({ value: p.id, label: p.name }))]}
      onChange={id => save([...pairs, [project.id, id]], `Connected with ${name(id)}.`)} />}</div>;
}

/** One project's settings, all of them. */
export function ProjectPage({ s, engine, project, back, go }: { s: Snapshot; engine: Engine; project: Project; back: () => void; go: (channelId: string) => void }) {
  const [note, setNote] = useState('');
  const chat = s.channels.find(c => c.projectId === project.id && c.kind === 'project')!.id;
  const save = async (work: Promise<unknown>, done: string) => {
    try { await work; setNote(done); }
    catch (error) { setNote(error instanceof Error ? error.message : 'Could not save'); }
  };
  return <>
    <div class="project-top"><button type="button" class="bt" onClick={back}><Icon name="back" size={14} /> All projects</button>
      <button type="button" class="bt" onClick={() => go(chat)}>Open the chat</button></div>
    <section class="sectionbox"><h2>{project.name}</h2>
      <ProjectLook engine={engine} project={project} channelId={chat} />
      <div class="setting"><div><h2>Cost profile</h2><p>Decides how much the agents put into the work. Which models each profile may use is in Settings, under Models & cost.</p></div>
        <Select class="wide-select" label="Cost profile" value={project.profile ?? ''}
          options={[{ value: '', label: `Default (${PROFILES.find(x => x.key === s.settings.profile)!.title})` }, ...PROFILES.map(x => ({ value: x.key, label: x.title }))]}
          onChange={v => void save(engine.updateProject(project.id, { profile: v as ProfileName || null }), 'Saved. The next plan uses this profile.')} /></div>
      <div class="setting"><div><h2>Worker limit</h2><p>All projects together have {s.settings.workerLimit} {s.settings.workerLimit === 1 ? 'worker' : 'workers'}. Those without their own limit share what the others leave.</p></div>
        <ProjectWorkers settings={s.settings} project={project}
          save={projectWorkers => void save(engine.updateSettings({ projectWorkers }), 'Saved. It holds for the next worker that starts.')} /></div>
      {s.projects.length > 1 && <ConnectedProjects s={s} project={project} save={(connectedProjects, done) => void save(engine.updateSettings({ connectedProjects }), done)} />}
      {s.computers && s.computers.computers.length > 1 && <RunsOn s={s} view={s.computers} engine={engine} project={project} />}
      {note && <p class="muted pop-note" role="status">{note}</p>}
    </section>
    <ProjectWorkspace engine={engine} project={project} pushDefault={s.settings.allowPush} />
    <ProjectMcp engine={engine} project={project} tools={s.settings.projectTools[project.id] ?? []} />
    <ProjectFolders engine={engine} project={project} />
    <ProjectRemove engine={engine} project={project} onRemoved={back} />
  </>;
}
