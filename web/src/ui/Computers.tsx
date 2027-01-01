import { Fragment, type ComponentChildren } from 'preact';
import { useEffect, useState } from 'preact/hooks';
import type { ComputerNow, ComputerRole, Computers, Engine, Limits, Project, Provider, Snapshot } from '../contract';
import { AccessLevel } from './AccessLevel';
import { BeginFromBackup } from './BeginFromBackup';
import { SIGN_IN, STATES, accountsLine, busyLine, limitHelp, limitLine, listed, lowHere, otherAccount, projectsOnlyOn, readiness, runsOnChoices, stateHelp, systemName } from './computer-words';
import { Doing } from './Doing';
import { time } from './format';
import { intoView } from './into-view';
import { providerName } from './providers';
import { McpSection } from './Mcp';
import { Select } from './Select';
import { useChange } from './useChange';
import { WithCode } from './ProviderRows';
import { WorkDrive } from './WorkDrive';
import logo from '../logo.svg';

/** On a new installation: what is this computer? */
export function ChooseRole({ s, engine }: { s: Snapshot; engine: Engine }) {
  const { busy, problem, run } = useChange();
  const [backup, setBackup] = useState(false);
  useEffect(() => { void engine.beginning().then(b => setBackup(Boolean(b.doing)), () => undefined); }, [engine]); // it may be on its way
  const choice = (role: ComputerRole, title: string, text: string) =>
    <button type="button" class="record" disabled={busy} onClick={() => void run(() => engine.updateSettings({ role }))}><strong>{title}</strong><p>{text}</p></button>;
  return <main class="boot-screen choose-role">
    <h1><img class="logo" src={logo} alt="" /> Slop Machine</h1>
    {backup ? <BeginFromBackup engine={engine} projectsDir={s.settings.projectsDir} onClose={() => setBackup(false)} /> : <>
    <p>How do you want to use this computer? You can change it in Settings as long as it has no projects.</p>
    <div class="list">
      {choice('main', 'This is my main computer', 'Your projects and the chat with the agents are here. Choose this if you have only one computer.')}
      {choice('helper', 'This computer works along with another one', 'Your projects are on another computer, and this one takes on tasks from there. You connect the two in the next step.')}
      <button type="button" class="record" disabled={busy} onClick={() => setBackup(true)}><strong>Begin from a backup</strong><p>Your projects were on another computer, and you have its daily backup. They go on here.</p></button>
    </div></>}
    {problem && <p class="send-error" role="alert">{problem}</p>}
  </main>;
}

const State = ({ c }: { c: ComputerNow }) => <span class={`pill ${STATES[c.state].look}`}>{STATES[c.state].label}</span>;

/** Why the main computer gives no work to one with another account, and what to do there. `main` says that this one belongs to `c`. */
function OtherAccount({ c, here, main }: { c: ComputerNow; here: ComputerNow; main?: boolean }) {
  const right = main ? c : here, there = main ? 'On this computer' : `On ${c.name}`, asOn = `as on ${main ? c.name : 'this computer'}`;
  const help = (p: Provider) => !right.accounts?.[p]?.includes('@') ? <>{there}, set {providerName(p)} up in the same way {asOn}.</>
    : <>{there}, open a terminal and type <code>{SIGN_IN[p][0]}</code>, then <code>{SIGN_IN[p][1]}</code>, and sign in with {right.accounts[p]}
      {c.accounts?.[p] === here.accounts?.[p] && `, in the same workspace or organization ${asOn}`}.</>;
  return <>
    {c.differ!.map(p => <p key={p}><b>{otherAccount(p, c, here, main)}</b> {help(p)}</p>)}
    <p>Until then {main ? 'this computer' : c.name} gets no tasks, so that nothing is charged to the wrong account. It goes on by itself a minute or two after you have signed in.</p>
  </>;
}

function WorkOn({ c }: { c: ComputerNow }) {
  if (!c.work?.length) return <p>Nothing to do at the moment.</p>;
  return <ul class="computer-work">{c.work.map(w => <li key={`${w.project} ${w.who} ${w.since}`}><b>{w.project}</b>, {w.who}: <Doing activity={{ text: w.doing, since: w.since }} beside={w.who} /></li>)}</ul>;
}

/** How much of a computer the agents may use, and the sliders that change it. */
function Limit({ c, engine }: { c: ComputerNow; engine: Engine }) {
  const { busy: saving, problem, run } = useChange();
  const [now, set] = useState<Limits>();
  if (!c.busy?.cores) return null;
  const { cores, memoryGB, limits } = c.busy;
  const all: Limits = { cores, memoryGB }, least: Limits = { cores: 1, memoryGB: Math.min(4, memoryGB) };
  const slider = (what: keyof Limits, label: string, unit: string) => <label><span>{label}</span>
    <input type="range" min={least[what]} max={all[what]} value={now![what]} disabled={saving} onInput={e => set({ ...now!, [what]: Number(e.currentTarget.value) })} />
    <output>{now![what]} of {all[what]} {unit}</output></label>;
  const save = () => void run(() => engine.limitComputer(c.id, { cores: now!.cores < cores ? now!.cores : 0, memoryGB: now!.memoryGB < memoryGB ? now!.memoryGB : 0 })).then(done => done && set(undefined));
  return <>
    <p>{limitLine(c.busy)} {!now && <button type="button" class="link-btn accent" aria-label={`Change how much of ${c.name} agents may use`}
      onClick={() => set({ cores: Math.min(limits.cores || cores, cores), memoryGB: Math.min(limits.memoryGB || memoryGB, memoryGB) })}>Change</button>}</p>
    {now && <div class="limits" ref={intoView} role="group" aria-label={`How much of ${c.name} agents may use`}>
      {slider('cores', 'Processor', cores === 1 ? 'core' : 'cores')}{slider('memoryGB', 'Memory', 'GB')}
      <p>{limitHelp(c.system)}</p>
      <div class="answer-row"><button type="button" class="btn pri" disabled={saving} onClick={save}>{saving ? 'Saving…' : 'Save'}</button>
        <button type="button" class="btn" disabled={saving} onClick={() => set(undefined)}>Cancel</button></div>
      {problem && <p class="send-error" role="alert">{problem}</p>}
    </div>}
  </>;
}

/** Settings > Computers on the main computer. */
export function ComputersSection({ s, view, engine, openProjects }: { s: Snapshot; view: Computers; engine: Engine; openProjects: () => void }) {
  const { busy, problem, run } = useChange();
  const [removing, setRemoving] = useState('');
  const st = s.settings;
  const [here, ...others] = view.computers;
  const other = (c: ComputerNow) => {
    const help = stateHelp(c, st.appVersion);
    const only = projectsOnlyOn(st, s.projects, c.id);
    return <Fragment key={c.id}>
      <div class="setting computer"><div><h2>{c.name} <State c={c} /></h2>
        <p>{[systemName(c.system), c.state === 'connected' && busyLine(c)].filter(Boolean).join('. ')}</p>
        {c.state === 'account' ? <OtherAccount c={c} here={here} /> : accountsLine(c, here) && <p>{accountsLine(c, here)}</p>}
        {help && <p>{help}{(c.state === 'away' || c.state === 'drive') && ' After ten minutes, another computer takes over its tasks.'}</p>}
        {c.state === 'connected' && <><Limit c={c} engine={engine} /><WorkOn c={c} />
          {c.noServers && <p>{listed(c.noServers)} {c.noServers.length === 1 ? 'doesn’t' : 'don’t'} start there. Tasks that need {c.noServers.length === 1 ? 'this MCP server' : 'these MCP servers'} run on another computer, and the app tries it there again after an hour.</p>}
          {c.drive?.state === 'offer' && <p>Far less could be written to its SSD. Open Slop Machine on {c.name}: its page shows how.</p>}
          <p>Projects that can run there use it by themselves. <button type="button" class="link-btn accent" onClick={openProjects}>The projects’ settings</button> show which ones can.</p></>}
      </div>
        {removing !== c.id && <button type="button" class="btn bad" onClick={() => setRemoving(c.id)}>Remove</button>}</div>
      {removing === c.id && <div class="remove-confirm" ref={intoView} role="group" aria-label={`Remove ${c.name}?`}>
        <p>Remove <b>{c.name}</b>? Your projects stay here, and another computer takes over the tasks it works on now.
          {only.length > 0 && ` ${listed(only)}, which now ${only.length === 1 ? 'runs' : 'run'} only there, will run wherever ${only.length === 1 ? 'it' : 'they'} can.`} To add it again you need a new code.</p>
        <div class="answer-row"><button type="button" class="btn bad" disabled={busy} onClick={() => void run(() => engine.removeComputer(c.id)).then(done => done && setRemoving(''))}>{busy ? 'Removing…' : `Remove ${c.name}`}</button>
          <button type="button" class="btn" disabled={busy} onClick={() => setRemoving('')}>Cancel</button></div>
      </div>}
    </Fragment>;
  };
  return <>
    {problem && <p class="send-error" role="alert">{problem}</p>}
    <section class="sectionbox">
      <div class="setting computer"><div><h2>{here.name} <span class="pill">This computer</span></h2>
        <p>{[systemName(here.system), busyLine(here)].filter(Boolean).join('. ')}</p>{others.length > 0 && accountsLine(here) && <p>{accountsLine(here)}</p>}<Limit c={here} engine={engine} /><WorkOn c={here} /></div></div>
      {others.map(other)}
    </section>
    <WorkDrive key={here.drive?.state} c={here} engine={engine} />
    <section class="sectionbox">
      <div class="setting"><div><h2>Add a computer</h2><p>Your computers then share the work on your projects. They need the same version of Slop Machine and the same Codex and Claude accounts, and have to be in the same home or office network.</p></div>
        {!view.adding && <button type="button" class="bt pri" disabled={busy} onClick={() => void run(engine.addComputer)}>Add a computer</button>}</div>
      {view.adding && <div class="mcp-device" role="status" ref={intoView}>
        <p>Open Slop Machine on the other computer, choose “This computer works along with another one” and type this in. If it was set up before, first press Change in its Settings, under Computers.</p>
        <dl class="join-code"><dt>Address</dt><dd>{view.adding.addresses.map(a => <code class="mcp-code" key={a}>{a}</code>)}</dd>
          <dt>Code</dt><dd><code class="mcp-code">{view.adding.code}</code></dd></dl>
        {view.adding.addresses.length > 1 && <p>If the first address doesn’t work, try the next one.</p>}
        <p>The code works until {time(view.adding.until)}, for one computer.</p>
        <button type="button" class="bt" disabled={busy} onClick={() => void run(engine.stopAdding)}>Cancel</button>
      </div>}
    </section>
    <section class="sectionbox">
      <div class="setting"><div><h2>If this isn’t your main computer</h2>
        <p>{s.projects.length || others.length ? 'A computer that has projects or other computers has to stay a main one.' : 'It can work along with another one. It then has no projects of its own and takes on tasks from there.'}</p></div>
        <button type="button" class="bt" disabled={busy || s.projects.length > 0 || others.length > 0} onClick={() => void run(() => engine.updateSettings({ role: 'helper' }))}>Change</button></div>
    </section>
  </>;
}

/** Which computers do a project's tasks, on the project's page. Shown only when there is more than one. */
export function RunsOn({ s, view, engine, project }: { s: Snapshot; view: Computers; engine: Engine; project: Project }) {
  const { problem, run } = useChange();
  const on = s.settings.projectComputers[project.id] ?? '';
  const name = view.computers.find(c => c.id === on)?.name;
  const missing = s.settings.projectReadiness[project.id]?.[on]?.missing;
  return <>
    <div class="setting"><div><h2>Runs on</h2>
      <p>{name ? `All of its tasks run on ${name}, so the programs the project needs have to be there.${missing ? ` When an agent tried it: ${missing}` : ''}` : 'The app gives each task to the least busy computer that can work on this project.'}</p></div>
      <Select class="wide-select" label="Runs on" value={on} options={runsOnChoices(view)}
        onChange={v => void run(() => engine.updateSettings({ projectComputers: { [project.id]: v } }))} /></div>
    {!on && <ul class="readiness">{view.computers.slice(1).map(c => {
      const { text, again } = readiness(s.settings, project.id, c);
      return <li key={c.id}><span><b>{c.name}</b> {text}</span>
        {again && <button type="button" class="bt" aria-label={`Check again on ${c.name}`} onClick={() => void run(() => engine.checkComputer(project.id, c.id))}>Check again</button>}</li>;
    })}</ul>}
    {problem && <p class="send-error" role="alert">{problem}</p>}
  </>;
}

/** The page of a computer that belongs to another one. */
export function ThisComputer({ s, view, engine, signIns }: { s: Snapshot; view: Computers; engine: Engine; signIns: ComponentChildren }) {
  const { busy, problem, run } = useChange();
  const [leaving, setLeaving] = useState(false);
  const [note, setNote] = useState('');
  const here = view.computers[0];
  const main = view.main;
  const leave = () => void run(engine.leaveComputer).then(done => done && setLeaving(false));
  return <>
    {s.agentProblem && <p class="send-error" role="alert">Agents can’t work here now: {s.agentProblem}</p>}
    {s.settings.noAgents && <p class="send-error" role="status"><b>Agents can’t work here yet.</b> <WithCode text={s.settings.noAgents} /></p>}
    {main ? <section class="sectionbox">
      <div class="setting computer"><div><h2>{main.state === 'removed' ? `${main.name} has removed this computer` : <>This computer belongs to {main.name} <State c={main} /></>}</h2>
        {main.state === 'account' ? <OtherAccount c={main} here={here} main />
          : <p>{stateHelp(main, s.settings.appVersion, true) || (main.state === 'connecting' ? 'This takes a moment.' : `Your projects and the chat are on ${main.name}. This computer takes on tasks from there.`)}</p>}</div>
        {!leaving && <button type="button" class="btn bad" disabled={busy} onClick={() => main.state === 'removed' ? leave() : setLeaving(true)}>Disconnect</button>}</div>
      {leaving && <div class="remove-confirm" ref={intoView} role="group" aria-label={`Disconnect from ${main.name}?`}>
        <p>Disconnect from <b>{main.name}</b>? Another computer takes over the tasks this one works on now. To connect again you need a new code.</p>
        <div class="answer-row"><button type="button" class="btn bad" disabled={busy} onClick={leave}>{busy ? 'Disconnecting…' : 'Disconnect'}</button>
          <button type="button" class="btn" disabled={busy} onClick={() => setLeaving(false)}>Cancel</button></div>
      </div>}
      {problem && <p class="send-error" role="alert">{problem}</p>}
      <div class="setting"><div><h2>Now</h2>{busyLine(here) && <p>{busyLine(here)}</p>}<Limit c={here} engine={engine} /><WorkOn c={here} /></div></div>
    </section> : <section class="sectionbox"><h2>Connect to your main computer</h2>
      <p>On your main computer, open Settings, then Computers, and press “Add a computer”. Type in here the address and the code that it shows.</p>
      <form class="join-form" onSubmit={e => {
        e.preventDefault();
        const typed = new FormData(e.currentTarget);
        void run(() => engine.joinComputer(String(typed.get('address')).trim(), String(typed.get('code')).trim()));
      }}>
        <label>Address<input name="address" class="field" autocomplete="off" autocapitalize="off" spellcheck={false} required /></label>
        <label>Code<input name="code" class="field" autocomplete="off" autocapitalize="characters" spellcheck={false} required /></label>
        <button type="submit" class="btn pri" disabled={busy}>{busy ? 'Connecting…' : 'Connect'}</button>
      </form>
      {problem && <p class="send-error" role="alert">{problem}</p>}
      <div class="setting"><div><h2>Make this your main computer instead</h2><p>Your projects and the chat are then here.</p></div>
        <button type="button" class="bt" disabled={busy} onClick={() => void run(() => engine.updateSettings({ role: 'main' }))}>Change</button></div>
    </section>}
    {main && main.state !== 'removed' && <WorkDrive key={here.drive?.state} c={here} engine={engine} main={main.name} />}
    <section class="sectionbox"><h2>What the agents may do here</h2>
      <AccessLevel access={s.settings.workAccess} low={lowHere(here.system)} save={async level => {
        try { await engine.updateSettings({ workAccess: level }); setNote('Saved. It counts from the next command, also for agents at work.'); return true; }
        catch (error) { setNote(error instanceof Error ? error.message : 'Could not save'); return false; }
      }} />
      {note && <p class="muted pop-note" role="status">{note}</p>}
    </section>
    <section class="sectionbox"><h2>Codex and Claude</h2>
      <p>This computer needs a sign-in of its own, with the same account as your main computer. One of the two is enough.</p>{signIns}</section>
    <McpSection engine={engine} everywhere />
  </>;
}
