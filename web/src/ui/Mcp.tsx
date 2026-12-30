import { Fragment } from 'preact';
import { useEffect, useRef, useState } from 'preact/hooks';
import type { Engine, McpMode, McpServer, McpSignIn, McpSwitch, McpTool, Project, ToolDecision } from '../contract';
import { withDay } from './when';
import { tildeHome } from './format';
import { Select } from './Select';
import { fromAnywhere, mcpDraft, notOffered, parseMcpConfig, serverTools } from './sources';

const EXAMPLE = `{
  "mcpServers": {
    "laravel-boost": { "command": "php", "args": ["artisan", "boost:mcp"] },
    "docs": { "url": "https://mcp.example.com", "headers": { "Authorization": "Bearer …" } }
  }
}`;

const quote = (a: string) => /\s/.test(a) ? `"${a}"` : a;
/** Full command line, for the tooltip. */
const target = (s: McpServer) => s.transport === 'http' ? s.url : [s.command ?? '', ...(s.args ?? [])].map(quote).join(' ');
/** Shown command line: the program's name, the package or the repository, and home folders as ~. */
const shown = (s: McpServer) => s.transport === 'http' ? s.url
  : [fromAnywhere(s.command ?? '') ? s.command! : (s.command ?? '').split(/[\\/]/).pop() ?? '', ...(s.args ?? []).map(tildeHome)].map(quote).join(' ');

/** Settings › MCP servers: one list for the whole app; projects switch servers on for their lead and workers. */
export function McpSection({ engine, everywhere = false }: {
  engine: Engine;
  /** Every project can use them, as on a computer that belongs to another one. */
  everywhere?: boolean;
}) {
  const [servers, setServers] = useState<McpServer[] | null>(null);
  const [text, setText] = useState('');
  const [editing, setEditing] = useState<string | null>(null);
  const [problem, setProblem] = useState('');
  // A GitHub device sign-in waiting for the operator to enter its code on github.com.
  const [device, setDevice] = useState<(McpSignIn & { serverId: string; flowId: string }) | null>(null);
  const [copied, setCopied] = useState(false);
  const starting = useRef(false);
  const load = () => engine.mcpServers().then(setServers).catch(e => setProblem(e instanceof Error ? e.message : 'Could not load MCP servers'));
  useEffect(() => {
    void load();
    // A browser sign-in finishes in another tab: refresh when the operator comes back.
    const back = () => { if (document.visibilityState === 'visible') void load(); };
    document.addEventListener('visibilitychange', back);
    window.addEventListener('focus', back);
    return () => { document.removeEventListener('visibilitychange', back); window.removeEventListener('focus', back); };
  }, []);
  const signIn = async (s: McpServer) => {
    if (starting.current || device) return;
    starting.current = true;
    setProblem('');
    // Open the tab first, inside the click, so the browser doesn't block it as a popup.
    let tab: Window | null = null;
    try {
      tab = window.open('', '_blank');
      if (tab) tab.opener = null;
      const started = await engine.signInMcpServer(s.id);
      const page = started.url ?? started.verificationUri;
      if (page && tab) tab.location.href = page; else tab?.close();
      if (started.flowId && started.userCode) { setCopied(false); setDevice({ ...started, serverId: s.id, flowId: started.flowId }); }
      await load();
    } catch (e) { tab?.close(); setProblem(e instanceof Error ? e.message : 'Could not start sign-in'); }
    finally { starting.current = false; }
  };
  // Ask how the device sign-in is going until it ends. The engine polls GitHub itself.
  useEffect(() => {
    if (!device) return;
    const timer = setInterval(() => void engine.mcpSignInStatus(device.flowId).then(({ status }) => {
      if (status === 'pending') return;
      setDevice(null);
      setProblem(status === 'denied' ? 'The sign-in was declined on GitHub.'
        : status === 'expired' ? 'The code expired before it was entered. Click Sign in for a new one.'
        : status === 'failed' ? 'The sign-in failed. Click Sign in to try again.' : '');
      void load();
    // A failed check says so and keeps the code on screen; the next check may still succeed.
    }).catch(e => setProblem(e instanceof Error ? e.message : 'Could not check the sign-in')), 3000);
    return () => clearInterval(timer);
  }, [device?.flowId]);
  const cancelDevice = () => {
    if (!device) return;
    void engine.cancelMcpSignIn(device.flowId).catch(() => undefined);
    setDevice(null);
  };
  const copyCode = async () => {
    if (!device?.userCode) return;
    try { await navigator.clipboard.writeText(device.userCode); setCopied(true); } catch { setCopied(false); }
  };
  const config = text.trim() ? parseMcpConfig(text) : null;
  const elsewhere = notOffered(text);
  const save = async () => {
    if (!config) return;
    setProblem('');
    try { await engine.saveMcpServers(config, editing ?? undefined); setText(''); setEditing(null); await load(); }
    catch (e) { setProblem(e instanceof Error ? e.message : 'Could not save'); }
  };
  const remove = async (s: McpServer) => {
    if (!confirm(`Remove ${s.name}? Projects that use it lose it at their next agent start.`)) return;
    try { await engine.removeMcpServer(s.id); await load(); } catch (e) { setProblem(e instanceof Error ? e.message : 'Could not remove'); }
  };
  return <section class="sectionbox mcp"><h2>MCP servers</h2>
    <p>{everywhere ? 'Extra tools for the agents, in every project that runs here. You can leave this empty: a project’s own servers come from your main computer.' : 'Tools agents can use. Switch each one on in a project’s Settings.'}</p>
    {servers === null ? <p class="d">{problem || 'Loading…'}</p> : <>
      {servers.length === 0 && <p class="d">No MCP servers yet.</p>}
      {servers.map(s => <div class="setting mcp-row">
        <div><h2><span class="mcp-name">{s.name}</span><span class="pill" style="margin-left:8px">{s.transport === 'http' ? 'web' : 'command'}</span>
          {s.locked ? <span class="pill men" style="margin-left:6px">locked</span>
            : s.auth === 'oauth' && <span class={`pill ${s.signedIn ? 'ok' : 'men'}`} style="margin-left:6px">{s.signedIn ? 'signed in' : 'not signed in'}</span>}</h2>
          <p><code class="mcp-target" title={target(s)}>{shown(s)}</code></p>
          {s.locked && <p class="d">Slop Machine can’t read this server’s secrets. Unlock your system’s password store and restart Slop Machine, or enter them again.</p>}
          {Boolean(s.envKeys?.length || s.headerKeys?.length) && <p class="d">Secrets: {[...(s.envKeys ?? []), ...(s.headerKeys ?? [])].map(k => `${k} ••••`).join(', ')}</p>}
          {s.installUrl && s.signedIn && device?.serverId !== s.id && <p class="d">Choose which private repositories the app can access. <a href={s.installUrl} target="_blank" rel="noopener noreferrer">Choose repos</a></p>}
          {device?.serverId === s.id && <div class="mcp-device" role="status">
            <p>Enter this code on <a href={device.verificationUri} target="_blank" rel="noopener noreferrer">{device.verificationUri?.replace(/^https:\/\//, '')}</a>:</p>
            <p class="mcp-code-row"><code class="mcp-code">{device.userCode}</code>
              <button type="button" class="bt" onClick={() => void copyCode()}>{copied ? 'Copied' : 'Copy code'}</button>
              <button type="button" class="bt" onClick={cancelDevice}>Cancel</button></p>
            <p class="d">Waiting for you to approve it.{device.expiresAt && Number.isFinite(Date.parse(device.expiresAt)) && ` The code works until ${withDay(device.expiresAt)}.`}</p>
            {device.installUrl && <p class="d">Choose which private repositories the app can access. <a href={device.installUrl} target="_blank" rel="noopener noreferrer">Choose repos</a></p>}
          </div>}
          </div>
        <span class="btnrow">
          {s.transport === 'http' && (s.auth === 'oauth' || (s.auth !== 'static' && !s.headerKeys?.length)) &&
            <button type="button" disabled={device !== null} class={`bt${s.auth === 'oauth' && !s.signedIn ? ' pri' : ''}`} title={s.auth === 'oauth' ? 'Sign in in your browser' : 'Check whether this server offers a browser sign-in'}
              onClick={() => void signIn(s)}>{s.auth === 'oauth' ? (s.signedIn ? 'Sign in again' : 'Sign in') : 'Check sign-in'}</button>}
          <button type="button" class="bt" onClick={() => { setEditing(s.id); setText(mcpDraft(s)); }}>Edit</button>
          <button type="button" class="bt" disabled={device?.serverId === s.id} onClick={() => void remove(s)}>Remove</button></span></div>)}
      <div class="mcp-paste">
        <h2>{editing ? `Edit ${servers.find(s => s.id === editing)?.name ?? 'server'}` : 'Add servers'}</h2>
        <p class="d">{editing
          ? `Secrets you leave out stay as they are; null removes one. A new command or address needs every secret again${everywhere ? '' : ' and switches the server off in every project'}.`
          : 'Paste the mcpServers text from the tool’s own instructions. Secrets go only in env or headers. If it needs a sign-in, a button appears here.'}</p>
        <p class="d">A server can also come from a repository’s releases. GitHub, GitLab and Forgejo (such as Codeberg) are supported. The command is then <code>github:owner/repository</code>, <code>gitlab:owner/repository</code> or <code>forgejo:owner/repository</code>.</p>
        <textarea class="field mcp-json" rows={editing ? Math.min(24, Math.max(12, text.split('\n').length + 2)) : 7} spellcheck={false} placeholder={EXAMPLE} value={text} onInput={e => setText((e.target as HTMLTextAreaElement).value)} />
        {elsewhere ? <p class="send-error">The app can’t get a server from {elsewhere}. It supports repositories on GitHub, GitLab and Forgejo: github:owner/repository, gitlab:owner/repository or forgejo:owner/repository.</p>
          : text.trim() && !config && <p class="send-error">That isn’t an {'{ "mcpServers": { … } }'} object with at least one server.</p>}
        <div class="btnrow">{editing && <button type="button" class="bt" onClick={() => { setEditing(null); setText(''); }}>Cancel</button>}
          <button type="button" class="bt pri" disabled={!config || Boolean(elsewhere)} onClick={() => void save()}>{editing ? 'Save' : 'Add'}</button></div>
      </div></>}
    {problem && servers !== null && <p class="send-error" role="alert">{problem}</p>}
  </section>;
}

const MODES = [{ value: 'off', label: 'Off' }, { value: 'ask', label: 'Ask first' }, { value: 'all', label: 'Everything' }];
const DECISIONS = [{ value: '', label: 'Default' }, { value: 'yes', label: 'Always allow' }, { value: 'no', label: 'Never allow' }];
const ROLES = { lead: 'the lead', worker: 'workers' };

/** A server's tools, each with what the operator decided about it. */
function ServerTools({ engine, projectId, server, decided, decide }: {
  engine: Engine; projectId: string; server: McpServer; decided: ToolDecision[]; decide: (tool: ToolDecision, allow: boolean | null) => void;
}) {
  const [listed, setListed] = useState<McpTool[] | null>(null);
  const [problem, setProblem] = useState('');
  const ask = () => { setProblem(''); engine.mcpTools(projectId, server.id).then(setListed).catch(e => setProblem(e instanceof Error ? e.message : 'The server didn’t answer.')); };
  useEffect(ask, [server.id]);
  return <div class="mcp-tools">
    <p>{problem ? <>{problem} <button type="button" class="link-btn accent" onClick={ask}>Try again</button></> : !listed ? 'Asking the server for its tools…'
      : listed.length ? <><b>Default</b> follows what you chose for the server.</> : 'The server named no tools.'}</p>
    {serverTools(listed ?? [], decided).map(tool => <div class="mcp-switches" key={tool.name}><span title={tool.about}><code>{tool.name}</code> <span class="muted">{tool.about}</span></span>
      {(['lead', 'worker'] as const).map(role => {
        const made = decided.find(d => d.tool === tool.name && d.role === role);
        return <Select key={role} label={`${tool.name} of ${server.name} for ${ROLES[role]}`} value={made ? made.allow ? 'yes' : 'no' : ''} options={DECISIONS}
          onChange={v => decide({ server: server.id, role, tool: tool.name, allow: v === 'yes' }, v ? v === 'yes' : null)} />;
      })}
    </div>)}
  </div>;
}

/** What a project's lead and workers may use of each MCP server, and of its tools when a row is open. The project's
 * map from the engine is the truth (it changes when a server's target is edited); saves run one at a time from the latest map. */
export function ProjectMcp({ engine, project, tools }: { engine: Engine; project: Project; tools: ToolDecision[] }) {
  const [servers, setServers] = useState<McpServer[] | null>(null);
  const [on, setOn] = useState<Record<string, McpSwitch>>(project.mcpServers ?? {});
  const [note, setNote] = useState('');
  const [open, setOpen] = useState('');
  const latest = useRef(on);
  const queue = useRef<Promise<void>>(Promise.resolve());
  useEffect(() => { void engine.mcpServers().then(setServers).catch(() => setServers([])); }, []);
  const incoming = JSON.stringify(project.mcpServers ?? {});
  useEffect(() => { latest.current = project.mcpServers ?? {}; setOn(latest.current); }, [project.id, incoming]);
  const choose = (id: string, role: keyof McpSwitch, mode: McpMode) => {
    const projectId = project.id;
    queue.current = queue.current.then(async () => {
      const before = latest.current;
      const current = before[id] ?? { lead: 'off', worker: 'off' };
      const next = { ...before, [id]: { ...current, [role]: mode } };
      latest.current = next; setOn(next);
      try { await engine.updateProject(projectId, { mcpServers: next }); setNote(current[role] === 'off' ? 'Saved. Agents get the server when they next start.' : 'Saved.'); }
      catch (e) { latest.current = before; setOn(before); setNote(e instanceof Error ? e.message : 'Could not save'); }
    });
  };
  const decide = (tool: ToolDecision, allow: boolean | null) =>
    engine.decideTool(project.id, tool, allow).then(() => setNote('Saved.')).catch(e => setNote(e instanceof Error ? e.message : 'Could not save'));
  if (servers === null) return null;
  return <section class="sectionbox">
    <div class="mcp-head"><h2>MCP servers</h2>{servers.length > 0 && <><span>Lead</span><span>Workers</span></>}
      <p>{servers.length === 0 ? 'None yet. Add them in the MCP servers section first.'
        : <>With <b>Ask first</b>, a card asks you when an agent wants to use a tool you haven’t decided about.</>}</p></div>
    {servers.map(s => {
      const decided = tools.filter(t => t.server === s.id);
      return <Fragment key={s.id}><div class="mcp-switches">
        <span><button type="button" class="link-btn" title={target(s)} aria-expanded={open === s.id} onClick={() => setOpen(open === s.id ? '' : s.id)}>{open === s.id ? '▾' : '▸'} {s.name}</button>
          {decided.length > 0 && <span class="muted"> {new Set(decided.map(t => t.tool)).size} decided</span>}</span>
        {(['lead', 'worker'] as const).map(role =>
          <Select key={role} label={`${s.name} for ${ROLES[role]}`} value={on[s.id]?.[role] ?? 'off'} options={MODES} onChange={mode => choose(s.id, role, mode as McpMode)} />)}
      </div>{open === s.id && <ServerTools engine={engine} projectId={project.id} server={s} decided={decided} decide={decide} />}</Fragment>;
    })}
    {note && <p class="muted pop-note" role="status">{note}</p>}
  </section>;
}
