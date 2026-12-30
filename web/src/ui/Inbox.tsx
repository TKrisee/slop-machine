import { useEffect, useState } from 'preact/hooks';
import type { Engine, InboxItem, Message as M, Snapshot } from '../contract';
import { Composer } from './Composer';
import { FolderBrowser } from './FolderBrowser';
import { MessageView, type MessageActions, messageActions } from './Message';
import { ProjectIcon } from './ProjectLook';
import { Select } from './Select';
import { grantCard, receivedAnswers } from './cards';
import { time } from './format';
import { Icon } from './icons';
import { inboxGroups } from './inboxGroups';
import { plain } from './Markdown';
import { useLaunch } from './useLaunch';
import { withDay } from './when';

interface Shared {
  s: Snapshot; engine: Engine; go: (channelId: string, messageId?: string) => void;
  onChannel: (slug: string) => void; onOpenAttachment: (m: M, index: number) => void; onMarkUnread: (m: M) => Promise<void>;
}

const KINDS = [{ value: '', label: 'Everything' }, { value: 'question', label: 'Questions' }, { value: 'delivery', label: 'Deliveries' }, { value: 'mention', label: 'Notices' }];
const PAGE = 60;

const projectOf = (s: Snapshot, item: InboxItem) => s.projects.find(p => p.id === item.projectId);
const Look = ({ s, item }: { s: Snapshot; item: InboxItem }) => {
  const project = projectOf(s, item);
  return project ? <ProjectIcon project={project} /> : <div class="ic sy"><Icon name="sparkle" size={17} /></div>;
};

/** Everything that was addressed to the operator, to find and to answer in one place. */
export function InboxView(shared: Shared) {
  const { s, engine } = shared;
  const [find, setFind] = useState({ words: '', project: '', kind: '' });
  const [rows, setRows] = useState(PAGE);
  const waiting = s.inbox.filter(i => i.kind === 'question' && !i.resolved);
  const [picked, setPicked] = useState(waiting[0]?.id);
  const item = s.inbox.find(i => i.id === picked);
  const groups = inboxGroups(s.inbox, find, s.projects);
  const found = groups.reduce((sum, g) => sum + g.items.length, 0);
  const look = (part: Partial<typeof find>) => { setFind({ ...find, ...part }); setRows(PAGE); };
  const read = (i: InboxItem) => { if (i.unread || i.kind === 'delivery' && !i.resolved) void engine.openInbox(i.id).catch(() => undefined); };
  let room = rows;
  return <main class="main">
    <div class="head"><span class="t shop-title"><Icon name="at" size={15} /> Inbox</span><span class="sub">What your projects ask you and tell you</span></div>
    <div class="inbox">
      <section class="inbox-list" aria-label="Messages for you">
        <div class="inbox-find">
          <div class="searchinput"><Icon name="search" /><input type="search" value={find.words} placeholder="Search questions, answers and news" aria-label="Search the Inbox"
            onInput={e => look({ words: e.currentTarget.value })} /></div>
          <Select label="Project" value={find.project} options={[{ value: '', label: 'All projects' }, ...s.projects.map(p => ({ value: p.id, label: p.name }))]} onChange={project => look({ project })} />
          <Select label="Kind" value={find.kind} options={KINDS} onChange={kind => look({ kind })} />
        </div>
        {found === 0 && <p class="muted">{s.inbox.length ? 'Nothing matches.' : 'Nothing yet. Questions and deliveries of your projects come here.'}</p>}
        {groups.map(group => {
          const shown = group.items.slice(0, Math.max(0, room));
          room -= shown.length;
          return shown.length > 0 && <div key={group.label}>
            <div class="lbl"><span>{group.label}</span>{group.label === 'New' ? <button type="button" class="link-btn" onClick={() => group.items.forEach(read)}>Mark all as read</button> : <span>{group.items.length}</span>}</div>
            {shown.map(i => <button type="button" key={i.id} class={`inbox-row${i.id === picked ? ' sel' : ''}${i.unread || waiting.includes(i) ? ' unread' : ''}`} aria-current={i.id === picked}
              onClick={() => { setPicked(i.id); read(i); }}>
              <Look s={s} item={i} />
              <span class="inbox-what">
                <span class="inbox-from"><b>{projectOf(s, i)?.name ?? 'Shop'}</b> {i.from !== 'App' && i.from}<time>{group.dated || new Date(i.at).toDateString() === new Date().toDateString() ? time(i.at) : withDay(i.at)}</time></span>
                <span class="inbox-text">{i.kind === 'delivery' && <b>Delivered: {plain(i.title)}. </b>}{plain(i.preview)}</span>
                {i.answer && <span class="inbox-answer">You: {plain(i.answer)}</span>}
              </span>
            </button>)}
          </div>;
        })}
        {found > rows && <button type="button" class="btn load-older" onClick={() => setRows(rows + PAGE)}>Show more</button>}
      </section>
      {item ? <Opened key={item.id} {...shared} item={item} next={waiting.find(i => i.id !== item.id)} onNext={setPicked} />
        : <section class="inbox-open none"><p class="muted">{waiting.length ? 'Pick a question on the left to answer it here.' : 'Nothing waits for you. The agents carry on.'}</p></section>}
    </div>
  </main>;
}

/** One message of the Inbox with its pictures and buttons, answered here or looked up in its chat. */
function Opened({ s, engine, go, onChannel, onOpenAttachment, onMarkUnread, item, next, onNext }: Shared & { item: InboxItem; next?: InboxItem; onNext: (id: string) => void }) {
  const [read, setRead] = useState<M>();
  const [problem, setProblem] = useState('');
  const [writing, setWriting] = useState(0);
  const [choosing, setChoosing] = useState(false);
  const fail = (error: unknown) => setProblem(error instanceof Error ? error.message : 'That action failed');
  // The page only holds a chat's newest messages. One from before is read by its number.
  const live = s.messages[item.channelId]?.find(m => m.id === item.messageId);
  const load = () => engine.history(item.channelId, { before: item.seq + 1, limit: 1 }).then(([m]) => setRead(m)).catch(fail);
  useEffect(() => { if (!live) void load(); }, [Boolean(live), item.resolved]);
  const m = live ?? read;
  const card = m?.card?.type === 'question' && !m.card.answered ? m.card : undefined;
  const typed = Boolean(card && !grantCard(card) && !card.changes?.length);
  const project = projectOf(s, item);
  const launch = useLaunch(engine, project, fail);
  // The app that is opened is that of the latest delivery, so only its card offers it.
  const latest = item.kind === 'delivery' && item.id === s.inbox.find(i => i.kind === 'delivery' && i.projectId === item.projectId)?.id;
  const actions: MessageActions = {
    ...messageActions(engine, onMarkUnread, onOpenAttachment, fail),
    favorites: s.reactions,
    project,
    onLaunch: project?.launch?.label && latest ? launch : undefined,
    notOnline: latest ? project?.notOnline : undefined,
    onChooseFolder: () => setChoosing(true),
    answerReceived: q => receivedAnswers(s.messages[item.channelId] ?? []).get(q.id),
    onReact: (q, emoji, on) => void engine.react(q.id, emoji, on).then(() => { if (!live) void load(); }).catch(fail),
    onReply: typed ? () => setWriting(n => n + 1) : undefined,
  };
  return <section class="inbox-open" aria-label="The message">
    <div class="inbox-open-head"><Look s={s} item={item} /><div><b>{project?.name ?? 'Shop'}</b><span class="muted">{withDay(item.at)}</span></div>
      {item.kind === 'question' && item.resolved && next && <button type="button" class="btn pri" onClick={() => onNext(next.id)}>Next question</button>}
      <button type="button" class="btn" onClick={() => go(item.channelId, item.messageId)}>Open in chat</button></div>
    <div class="inbox-message">{m ? <MessageView m={m} me={s.me.initials} onChannel={onChannel} onOpenChannel={go} onJump={id => go(item.channelId, id)} actions={actions} />
      : !problem && <p class="muted"><i class="spin"></i> Loading…</p>}</div>
    {problem && <p class="send-error" role="alert">{problem}</p>}
    {m && choosing && <FolderBrowser engine={engine} start={card?.start ? s.settings.projectsDir : undefined} newFolder={Boolean(card?.start)} onClose={() => setChoosing(false)}
      onPick={path => { setChoosing(false); void engine.answer(m.id, path, 'folder').catch(fail); }} />}
    {m && typed && <Composer engine={engine} channelId={item.channelId} projectId={item.projectId} projects={s.projects} members={[]} placeholder="Answer in your own words…"
      replyTo={m} setReplyTo={() => undefined} target={null} setTarget={() => undefined} focusKey={writing} />}
  </section>;
}
