import { useUpdate } from './useUpdate';
import { useEffect, useRef, useState } from 'preact/hooks';
import type { Channel, Engine, EngineEvent, Message as M, Snapshot } from '../contract';
import { reduce } from '../store';
import { Sidebar } from './Sidebar';
import { Chat, type Focus } from './Chat';
import { InboxView } from './Inbox';
import { ShopLive, ProjectPanel } from './Live';
import { PartInfo, PartThread } from './Thread';
import { SettingsView } from './Settings';
import { ChooseRole } from './Computers';
import { GoOnHere } from './BeginFromBackup';
import { asksRole } from './computer-words';
import { updating } from './update-words';
import { SearchOverlay, Viewer, type ViewerItem, type ViewerList } from './Overlays';
import { slug } from './mentions';
import { plain } from './Markdown';
import { messageActions } from './Message';
import { reportPage } from '../debug';

const PAGES = ['inbox', 'settings'];

export function App({ engine }: { engine: Engine }) {
  const update = useUpdate(engine);
  const [s, setS] = useState<Snapshot | null>(null);
  const [problem, setProblem] = useState('');
  const [away, setAway] = useState(false);
  const [reload, setReload] = useState(0);
  // The MCP sign-in callback returns to /#settings.
  const [sel, setSel] = useState(() => location.hash === '#settings' ? 'settings' : new URLSearchParams(location.search).get('c') ?? 'shop');
  const [settingsOf, setSettingsOf] = useState(() => new URLSearchParams(location.search).get('project') ?? ''); // the project whose settings page is open
  const [partID, setPartID] = useState<string | null>(() => new URLSearchParams(location.search).get("part"));
  const [focus, setFocus] = useState<Focus | undefined>();
  const [searching, setSearching] = useState(false);
  const unreadHold = useRef<string>();
  const [viewer, setViewer] = useState<{ items: ViewerItem[]; index: number; list?: ViewerList } | null>(null);

  useEffect(() => {
    let disposed = false;
    let disconnect = () => {};
    // A new plan sends a hundred events at once. Everything that arrives together is drawn once.
    let arrived: [number, EngineEvent][] = [];
    const apply = () => {
      const events = arrived;
      arrived = [];
      if (!disposed) setS(current => current && events.reduce((state, [seq, event]) => reduce(state, seq, event), current));
    };
    const connect = async () => {
      try {
        const snapshot = await engine.snapshot();
        if (disposed) return;
        setS(snapshot);
        setProblem('');
        setAway(false);
        disconnect = engine.subscribe(snapshot.seq, (seq, event) => {
          if (disposed) return;
          if (event.type === 'resync') { disconnect(); void connect(); }
          else if (event.type === 'away') setAway(true);
          else if (arrived.push([seq, event]) === 1) setTimeout(apply, 30); // not a frame: a hidden page gets none, but notifies
        });
      } catch (error) {
        if (!disposed) setProblem(error instanceof Error ? error.message : 'Could not load Slop Machine');
      }
    };
    void connect();
    return () => { disposed = true; disconnect(); };
  }, [engine, reload]);

  useEffect(() => {
    const key = (e: KeyboardEvent) => { if ((e.metaKey || e.ctrlKey) && e.key.toLowerCase() === 'k') { e.preventDefault(); setSearching(true); } };
    window.addEventListener('keydown', key);
    return () => window.removeEventListener('keydown', key);
  }, []);

  useEffect(() => {
    let told = 0;
    const back = () => {
      if (document.visibilityState !== 'visible' || Date.now() - told < 5000) return;
      told = Date.now();
      void engine.returned().catch(() => undefined);
    };
    document.addEventListener('visibilitychange', back);
    window.addEventListener('focus', back);
    return () => { document.removeEventListener('visibilitychange', back); window.removeEventListener('focus', back); };
  }, [engine]);

  const selected = s?.channels.find(c => c.id === sel);
  // A channel can disappear while it's open, for example when its project is
  // removed. Go back to the Shop and drop the stale address and thread.
  useEffect(() => {
    if (!s || selected || PAGES.includes(sel) || sel === 'shop') return;
    setSel('shop'); setPartID(null); setFocus(undefined);
    history.replaceState(null, '', '?c=shop');
  }, [s, selected, sel]);
  const channelId = selected || PAGES.includes(sel) ? sel : 'shop';
  const channel = selected ?? s?.channels.find(c => c.id === channelId);
  const part = channel?.projectId && partID ? s?.parts.find(p => p.id === partID && p.projectId === channel.projectId) : undefined;
  const threadChannel = part ? s?.channels.find(c => c.kind === 'thread' && c.partId === part.id) : undefined;

  // An open chat is read up to its newest message, once for each: being read is an event too, so doing it on
  // every event would answer itself.
  const useRead = (open?: Channel) => {
    const unread = Boolean(open && (open.unread || open.mentions));
    useEffect(() => {
      if (open && unread && s && open.id !== unreadHold.current) void engine.read(open.id, s.seq).catch(() => undefined);
    }, [engine, open?.id, unread, open && s?.messages[open.id]?.at(-1)?.id]);
  };
  const waits = Boolean(s?.settings.fromBackup); // and no chat is shown
  useRead(waits ? undefined : channel);
  useRead(waits ? undefined : threadChannel);
  const logging = !!(s?.settings.debugLogs || s?.settings.debugFlag);
  useEffect(() => reportPage(logging), [logging]);
  // Notifications for @you (09: deliveries, questions, problems), only while the tab is hidden.
  useEffect(() => {
    if (!s || s.settings.notifications === 'off' || !('Notification' in window)) return;
    if (Notification.permission === 'default') void Notification.requestPermission();
  }, [s?.settings.notifications]);
  const [notified] = useState(() => new Set<string>());
  useEffect(() => {
    if (!s || s.settings.notifications === 'off' || !('Notification' in window) || Notification.permission !== 'granted') return;
    for (const item of s.inbox) {
      if (!item.unread || item.resolved || notified.has(item.id)) continue;
      notified.add(item.id);
      if (document.hidden) new Notification(plain(item.title), { body: plain(item.preview), tag: item.id });
    }
  }, [s?.inbox]);

  const go = (id: string, messageId?: string, threadOf?: string) => {
    unreadHold.current = undefined;
    setSettingsOf('');
    const destination = s?.channels.find(c => c.id === id);
    if (destination?.kind === 'thread') {
      const owner = s?.channels.find(c => c.projectId === destination.projectId && c.kind === 'project');
      if (!owner) return;
      setSel(owner.id); setPartID(destination.partId ?? null);
    } else {
      setSel(id); setPartID(threadOf ?? null);
    }
    history.replaceState(null, '', `?c=${encodeURIComponent(destination?.kind === 'thread' ? s!.channels.find(c => c.projectId === destination.projectId && c.kind === 'project')!.id : id)}`);
    setFocus(messageId ? { id: messageId } : undefined);
  };
  const openSettings = (projectId: string) => {
    go('settings');
    setSettingsOf(projectId);
    if (projectId) history.replaceState(null, '', `?c=settings&project=${encodeURIComponent(projectId)}`);
  };
  const showPart = (id: string | null) => { setFocus(undefined); setPartID(id); };
  useEffect(() => { // message links: ?c=channel#m=<id>
    const m = /#m=([\w-]+)/.exec(location.hash);
    if (s && m) { setFocus({ id: m[1] }); history.replaceState(null, '', location.pathname + location.search); }
  }, [Boolean(s)]);

  if (problem || !s) {
    return <main class="boot-screen">
      <h1>Slop Machine</h1>
      <p role={problem ? 'alert' : 'status'}>{problem || 'Loading…'}</p>
      {problem && <button class="btn" type="button" onClick={() => { setProblem(''); setReload(v => v + 1); }}>Try again</button>}
    </main>;
  }

  const gone = away && !updating(update.status)
    && <p class="away" role="alert">This page can’t reach Slop Machine. It has stopped, or the connection to it is gone. Open Slop Machine again, and this page goes on by itself.</p>;
  if (waits) return <>{gone}<GoOnHere s={s} engine={engine} /></>;
  if (asksRole(s)) return <>{gone}<ChooseRole s={s} engine={engine} /></>;
  // A computer that belongs to another one has no projects and no chat, only its settings.
  if (s.settings.role === 'helper') return <div class="app alone">{gone}<SettingsView s={s} engine={engine} update={update} projectId="" openProject={openSettings} go={go} /></div>;

  /** Opens the chat with that name or the message with that number. */
  const goSlug = async (name: string) => {
    if (/^\d+$/.test(name)) {
      const hit = (await engine.search(`#${name}`, channel?.projectId).catch(() => undefined))?.hits.find(h => h.named);
      if (hit) go(hit.channelId, hit.messageId, hit.threadOf);
      return;
    }
    const project = s.projects.find(p => slug(p.name) === name);
    const destination = project && s.channels.find(c => c.projectId === project.id && c.kind === 'project');
    if (destination) go(destination.id);
  };
  const openAttachment = (m: M, index: number) => {
    const items: ViewerItem[] = m.attachments.map(a => ({ attachment: a, messageId: m.id, channelId: m.channelId, at: m.at, authorName: m.author.name }));
    setViewer({ items, index });
  };
  const markUnread = async (m: M) => {
    unreadHold.current = m.channelId;
    try { await engine.markUnread(m.id); }
    catch (error) { unreadHold.current = undefined; throw error; }
  };
  const threadActions = { ...messageActions(engine, markUnread, openAttachment, () => undefined), favorites: s.reactions };
  const page = PAGES.includes(channelId);
  return (
    <div class={`app${page ? ' no-right' : ''}`}>
      {gone}
      <Sidebar s={s} sel={channelId} go={go} onSearch={() => setSearching(true)} updateReady={update.status?.state === 'available'} />
      {channelId === 'inbox' ? <InboxView s={s} engine={engine} go={go} onChannel={goSlug} onOpenAttachment={openAttachment} onMarkUnread={markUnread} />
        : channelId === 'settings' ? <SettingsView s={s} engine={engine} update={update} projectId={settingsOf} openProject={openSettings} go={go} />
        : part ? <PartThread key={part.id} channel={threadChannel} part={part} s={s} engine={engine} focus={focus} onChannel={goSlug} onClose={() => showPart(null)} actions={threadActions} />
        : <Chat key={channelId} s={s} engine={engine} channelId={channelId} onChannel={goSlug} onOpenChannel={go}
            onOpenPart={showPart} onOpenAttachment={openAttachment} onMarkUnread={markUnread} onSearch={() => setSearching(true)}
            onSettings={openSettings} focus={focus} />}
      {channelId === 'shop' && <ShopLive s={s} go={go} />}
      {!page && part
        ? <PartInfo part={part} providers={s.settings.providers} />
        : !page && channel?.projectId && <ProjectPanel s={s} engine={engine} projectId={channel.projectId} go={go} onOpenPart={showPart}
            onOpenFile={(items, index, list) => setViewer({ items, index, list })} />}
      {searching && <SearchOverlay s={s} engine={engine} projectId={channel?.projectId} onClose={() => setSearching(false)} go={go} />}
      {viewer && <Viewer items={viewer.items} index={viewer.index} list={viewer.list} onClose={() => setViewer(null)}
        onJump={item => go(item.channelId, item.messageId)} />}
    </div>
  );
}
