import { Fragment } from 'preact';
import { useEffect, useMemo, useRef, useState } from 'preact/hooks';
import type { ControlAction, Engine, Member, Message as M, Snapshot } from '../contract';
import { inOrder, newestSeq } from './older';
import { useLaunch } from './useLaunch';
import { useOlder } from './useOlder';
import { usePlace } from './usePlace';
import { MessageView, PinnedMessage, type MessageActions, hasRow, isWritten, messageActions, pressed, presses } from './Message';
import { searchKeys } from './format';
import { answeredSince, receivedAnswers, together, unanswered } from './cards';
import { Composer, type Unsent } from './Composer';
import { finishing, milestoneOf } from './plan';
import { reaches, recipient, stands, writable } from './reaches';
import { Doing } from './Doing';
import { FolderBrowser } from './FolderBrowser';
import { WithCode } from './ProviderRows';
import { Icon } from './icons';
import { systemName } from './computer-words';

/** A message to show. Asking for the same one again is a new object. */
export interface Focus { id: string }

// What is being written in each chat, for when the operator comes back from the settings or another chat.
const unsent = new Map<string, Unsent | undefined>();

export function Chat({ s, engine, channelId, onChannel, onOpenChannel, onOpenPart, onOpenAttachment, onMarkUnread, onSearch, onSettings, focus }: {
  s: Snapshot; engine: Engine; channelId: string;
  onChannel: (slug: string) => void; onOpenChannel: (id: string) => void; onOpenPart: (id: string) => void;
  onOpenAttachment: (m: M, index: number) => void; onMarkUnread: (m: M) => Promise<void>; onSearch: () => void; onSettings: (projectId: string) => void; focus?: Focus;
}) {
  const ch = s.channels.find(c => c.id === channelId);
  const project = ch?.projectId ? s.projects.find(p => p.id === ch.projectId) : undefined;
  const milestone = milestoneOf(s, project);
  const members = project ? s.members.filter(m => m.projectId === project.id) : [];
  const live = s.messages[channelId] ?? [];
  const { older, noMore, loadOlder } = useOlder(live[0]?.seq, before => engine.history(channelId, { before, limit: 200 }));
  // The in-app folder browser answers a card. A start card's puts the new project in another
  // new folder; the Shop's question about which folder to work in picks an existing one.
  const [folderQuestion, setFolderQuestion] = useState<M | null>(null);
  const newFolder = folderQuestion?.card?.type === 'question' && Boolean(folderQuestion.card.start);
  const [kept] = useState(() => unsent.get(channelId));
  const [replyTo, setReplyTo] = useState<M | null>(kept?.replyTo ?? null);
  const [target, setTarget] = useState<Member | null>(members.find(m => m.id === kept?.target?.id) ?? null);
  const [pinsOpen, setPinsOpen] = useState(false);
  const panelRef = useRef<HTMLDivElement>(null);
  // The pins close on a press outside them, or on Escape. The toolbar button
  // that opens them toggles them itself, so presses there are left alone, and
  // so are those in the viewer that a picture among the pins opened.
  useEffect(() => {
    if (!pinsOpen) return;
    const outside = (e: PointerEvent) => {
      const target = e.target as Element | null;
      if (!target || panelRef.current?.contains(target) || target.closest('[data-panel-toggle],.viewer')) return;
      setPinsOpen(false);
    };
    const escape = (e: KeyboardEvent) => { if (e.key === 'Escape' && !e.defaultPrevented && !document.querySelector('.viewer')) setPinsOpen(false); };
    document.addEventListener('pointerdown', outside);
    document.addEventListener('keydown', escape);
    return () => { document.removeEventListener('pointerdown', outside); document.removeEventListener('keydown', escape); };
  }, [pinsOpen]);
  const [pins, setPins] = useState<M[]>();
  const [problem, setProblem] = useState('');
  // The newest message when the operator scrolled up: a button leads back from there.
  const [left, setLeft] = useState<number | null>(null);
  const { list, rows, look, on, toEnd, jump } = usePlace(newestSeq(live, live[0]?.seq, isWritten),
    end => setLeft(was => end ? null : was ?? [...msgs].reverse().find(m => m.seq)?.seq ?? 0));
  // The unread divider sits where the operator's read position was when the chat opened.
  const [divider] = useState(() => ch && ch.unread > 0 ? ch.lastReadSeq : null);
  const msgs = unanswered(inOrder(older, live));
  // The press on Stop, Pause or Resume, or the slash command, that the app is still at.
  const press = msgs.filter(m => m.waiting && pressed(m)).pop();
  const lastPress = msgs.filter(pressed).pop()?.action?.kind;
  const said = pressed(press);
  const activity = said ? { text: said } : s.activity[channelId];
  // The Shop's newest folder-picker question, while unanswered, is the current one:
  // the composer offers it as the reply target, so a typed path answers it (see Composer).
  const folderAsk = channelId === 'shop' ? [...live].reverse().find(m => m.card?.type === 'question' && m.card.folderPicker) : undefined;
  const currentFolderQuestion = folderAsk?.card?.type === 'question' && !folderAsk.card.answered ? folderAsk : undefined;
  // Once the open question it points at is answered, here or elsewhere, the
  // reply bar lets go so the next message is a normal one.
  const answered = replyTo && answeredSince(replyTo, live);
  useEffect(() => { if (answered) setReplyTo(null); }, [answered]);

  useEffect(() => {
    if (focus) void goTo(focus.id);
  }, [focus]);

  const goTo = (id: string) => jump(id, loadOlder);
  const fail = (error: unknown) => setProblem(error instanceof Error ? error.message : 'That action failed');
  // Until they have finished, Stop and Resume both make sense.
  const stillAt = Boolean(project && finishing(project, members));
  const hurried = (press?.action?.kind ?? (stillAt && lastPress)) === 'pause-now';
  const canHurry = press ? press.action?.kind === 'pause' : stillAt && !hurried;
  const control = (action: ControlAction, icon: string, label: string, title: string) => {
    const at = hurried ? 'pause' : canHurry ? undefined : press?.action?.kind;
    return <button type="button" class={action === 'pause-now' ? 'tb late' : 'tb'} aria-label={at === action ? undefined : label} data-tip={`${label}\n${title}`} aria-busy={at === action} disabled={Boolean(at) && (at !== 'pause' || action === 'pause')}
      onClick={() => void engine.control(project!.id, action).catch(fail)}>
      {at === action ? <><i class="spin"></i> {presses[action]}</> : <><Icon name={icon} />{action === 'pause-now' && ' Pause now'}</>}</button>;
  };
  const launch = useLaunch(engine, project, fail);
  const received = receivedAnswers(msgs);
  const actions: MessageActions = {
    ...messageActions(engine, onMarkUnread, onOpenAttachment, fail),
    favorites: s.reactions,
    answerReceived: m => received.get(m.id),
    onReply: setReplyTo,
    onChooseFolder: m => setFolderQuestion(m),
    onDirect: id => setTarget(members.find(x => x.id === id) ?? null),
    onLaunch: project?.launch?.label ? launch : undefined,
    notOnline: project?.notOnline,
    project,
  };
  // Launch always runs the latest delivery, so only the newest delivery card offers it. What isn't online yet is said there too.
  const latestDelivery = [...msgs].reverse().find(m => m.card?.type === 'delivery')?.id;
  const olderActions: MessageActions = { ...actions, onLaunch: undefined, notOnline: undefined };
  const openPins = async () => {
    if (pinsOpen) { setPinsOpen(false); return; }
    setPinsOpen(true);
    setPins(await engine.history(channelId, { pinned: true, limit: 50 }).catch(() => msgs.filter(m => m.pinned)));
  };
  const pinActions = (m: M): MessageActions => ({ ...(m.id === latestDelivery ? actions : olderActions),
    onPin: () => void engine.pin(m.id, false).then(() => setPins(was => was?.filter(x => x.id !== m.id && x.copyOf !== m.id))).catch(fail) });

  // Rows as shown: a button answer its card already records is left out (the New divider counts these).
  const shown = together(msgs.filter(hasRow));
  const arrived = left === null ? 0 : shown.filter(({ m }) => (m.seq ?? 0) > left && m.author.kind !== 'operator').length;
  const isShop = channelId === 'shop';
  const memberFor = (m: M) => members.find(x => x.name === m.author.name && (x.kind === m.author.kind))?.id;
  const parts = project ? s.parts.filter(p => p.projectId === project.id) : [];
  const openPart = (id: string) => s.channels.some(item => item.kind === 'thread' && item.partId === id) || parts.some(p => p.id === id) ? () => onOpenPart(id) : undefined;
  // Every second it changes who works at what and how busy the computers are. The rows show neither, and a
  // thousand of them take long to draw, so they are drawn again only when something they show has changed.
  const drawn = useMemo(() => shown.map(({ m, rows: all }, i) => <Fragment key={m.id}>
    {divider !== null && m.seq && m.seq > divider && !(shown[i - 1]?.m.seq && shown[i - 1].m.seq! > divider) && <div class="newdiv">New</div>}
    {all.slice(1).map(copy => <span id={`msg-${copy.id}`} />)}
    <MessageView m={m} me={s.me.initials} onChannel={onChannel} onOpenChannel={onOpenChannel}
      linkedKind={s.channels.find(item => item.id === m.projectChannelId)?.kind}
      onOpenPart={openPart} onJump={id => void goTo(id)}
      replying={replyTo?.id === m.id} actions={m.id === latestDelivery ? actions : olderActions}
      agentMemberId={m.author.kind === 'lead' || m.author.kind === 'worker' ? memberFor(m) : undefined}
      recipientName={all.map(x => recipient(x, members, s.projects)).filter(Boolean).join(', ') || undefined} stands={stands(all, msgs, members)} />
  </Fragment>), [s.messages[channelId], older, divider, replyTo, s.channels, s.parts, s.members, s.projects, s.reactions, s.me]);
  return (
    <main class="main">
      {isShop
        ? <div class="head"><span class="t shop-title"><Icon name="sparkle" size={15} /> Shop</span><span class="sub">{s.agentRuns && s.settings.noAgents ? 'Agents can’t work yet. What to do is below.' : s.agentRuns ? 'Type what you want. The Shop sets it up and starts work.' : s.agentProblem ? `Agent work paused: ${s.agentProblem}` : 'Messages are saved locally. Agents aren’t connected.'}</span>
            <div class="tools"><button type="button" class="tb" aria-label="Pins" data-tip="Pins" aria-expanded={pinsOpen} data-panel-toggle onClick={openPins}><Icon name="pin" /></button><button type="button" class="tb" aria-label="Search" data-tip={`Search (${searchKeys})`} onClick={onSearch}><Icon name="search" /></button></div></div>
        : <div class="head project-header"><span class="t" title={project?.name}>{project?.name}</span>{milestone && <span class="pill acc" title={milestone.title}>M{milestone.index} {milestone.name || milestone.title}</span>}
            <div class="tools">
              {project?.launch && (project.launch.running
                ? <><a class="tb" href={project.launch.url} target="_blank" rel="noopener"><Icon name="open" /> {project.launch.url?.replace(/^https?:\/\//, '')}</a>
                    <button type="button" class="tb" title="Stop the running app" onClick={() => void engine.stopLaunch(project.id).catch(fail)}><Icon name="stop" /> Stop app</button></>
                : <button type="button" class="tb acc" title={(project.launch.command ? `Runs: ${project.launch.command}\nStarts the app and opens it` : project.launch.system ? `It’s made for ${systemName(project.launch.system)}, so it can’t start on the main computer` : 'Open the app') + (project.launch.mergedCheckSkipped ? '. Each part passed its own check. There was no separate check of everything together.' : '')} onClick={launch}><Icon name={project.launch.system ? 'open' : 'play'} /> <span>{project.launch.label}{project.launch.mergedCheckSkipped && <span class="skip-note"> (merged check skipped)</span>}{project.launch.command && <span class="runs">Runs: {project.launch.command}</span>}</span></button>)}
              {project && (project.status === 'running' || project.status === 'waiting' || stillAt) && <>{canHurry
                      ? control('pause-now', 'pause', 'Pause now', 'Don’t wait: everyone writes down where they are and stops, after 3 minutes at the latest. A longer test starts over later.')
                      : control('pause', 'pause', 'Pause', 'Everyone finishes what they are at, which can take a while. Nothing new starts.')}
                    {control('stop', 'stop', 'Stop', 'Stops everyone at once. Their files stay, but a test that was running starts over later.')}</>}
              {project && (project.status === 'paused' || project.status === 'blocked') && control('resume', 'play', 'Resume', 'Goes on with the work')}
              <button type="button" class="tb" aria-label="Pins" data-tip="Pins" aria-expanded={pinsOpen} data-panel-toggle onClick={openPins}><Icon name="pin" /></button>
              <button type="button" class="tb" aria-label="Settings" data-tip="Settings" disabled={!project} onClick={() => onSettings(project!.id)}><Icon name="sliders" /></button>
              <button type="button" class="tb" aria-label="Search" data-tip={`Search (${searchKeys})`} onClick={onSearch}><Icon name="search" /></button>
            </div></div>}
      {pinsOpen && <div class="popover pins-pop" ref={panelRef}>
        <div class="pop-head"><Icon name="pin" size={18} /><b>Pinned messages</b><button type="button" class="x" aria-label="Close" onClick={() => setPinsOpen(false)}>✕</button></div>
        <div class="pins">
        {pins?.length === 0 && <p class="muted">Nothing pinned yet. The app pins the card you started with and the plan. You can pin any message from its ⋯ menu.</p>}
        {together(pins ?? []).reverse().map(({ m: p }) => <PinnedMessage key={p.id} m={live.find(m => m.id === p.id) ?? p} me={s.me.initials} actions={pinActions(p)} onChannel={onChannel} onOpenPart={openPart}
          onJump={() => goTo(p.id).then(() => setPinsOpen(false))} />)}
        </div>
      </div>}
      <div class="msgs" ref={list} {...on} onScroll={e => {
        look();
        if (e.currentTarget.scrollTop < 40) void loadOlder();
      }}>
        <div class="spacer"></div>
        <div class="rows" ref={rows}>
        {!noMore && msgs.length >= 100 && <button type="button" class="btn load-older" onClick={() => void loadOlder()}>Load older messages</button>}
        {drawn}
        </div>
        {left !== null && <button type="button" class={`btn to-latest${arrived ? ' pri' : ''}`} onClick={toEnd}>
          <Icon name="chevron" size={14} /> {arrived ? `${arrived} new message${arrived === 1 ? '' : 's'}` : 'Latest messages'}</button>}
      </div>
      {s.agentRuns && s.settings.noAgents && <p class="send-error action-error" role="status"><b>Agents can’t work yet.</b> <WithCode text={s.settings.noAgents} /></p>}
      {problem && <p class="send-error action-error" role="alert">{problem} <button type="button" class="x" onClick={() => setProblem('')}>✕</button></p>}
      <div class="typing typing-out" role="status">{activity && <><i></i><i></i><i></i><Doing activity={activity} /></>}</div>
      {folderQuestion && <FolderBrowser engine={engine} start={newFolder ? s.settings.projectsDir : undefined} newFolder={newFolder}
        onClose={() => setFolderQuestion(null)}
        onTypePath={newFolder ? undefined : () => { setReplyTo(folderQuestion); setFolderQuestion(null); }}
        onPick={path => {
          setFolderQuestion(null);
          if (replyTo?.id === folderQuestion.id) setReplyTo(null);
          void engine.answer(folderQuestion.id, path, 'folder').catch(fail);
        }} />}
      <Composer engine={engine} channelId={channelId} projectId={project?.id} projects={s.projects} members={writable(members, parts, project)}
        placeholder={isShop ? 'Tell the Shop what you want built…' : `Message ${project?.name ?? ''}`}
        replyTo={replyTo} setReplyTo={setReplyTo} offerReplyTo={currentFolderQuestion} target={target} setTarget={setTarget}
        reaches={project && ((who, question, skill) => reaches(who, members, project, msgs, question, skill, parts))}
        onLocal={cmd => cmd === 'open' ? launch() : onSettings(project!.id)} focusKey={channelId}
        unsent={kept} keepUnsent={now => unsent.set(channelId, now)} />
    </main>
  );
}
