import type { Snapshot } from '../contract';
import logo from '../logo.svg';
import { Icon } from './icons';
import { plain } from './Markdown';
import { waitsForYou } from './cards';
import { projectDot, searchKeys } from './format';
import { ProjectIcon } from './ProjectLook';

export function Sidebar({ s, sel, go, onSearch, updateReady }: { s: Snapshot; sel: string; go: (channelId: string) => void; onSearch: () => void; updateReady?: boolean }) {
  const inboxWaits = waitsForYou(s.inbox);
  const item = (id: string, ic: any, nm: string, st: any, unread: number, mentions: number) => (
    <button type="button" class={`item${sel === id ? ' sel' : ''}${unread && sel !== id ? ' unread' : ''}`} title={nm} aria-current={sel === id} onClick={() => go(id)}>
      {ic}
      <div class="meta"><div class="nm">{nm}</div><div class="st">{st}</div></div>
      {sel !== id && (mentions ? <span class="badge men">{mentions}</span> : unread ? <span class="badge">{unread}</span> : null)}
    </button>
  );
  return (
    <aside class="side">
      <div class="brand"><img class="logo" src={logo} alt="" />Slop Machine</div>
      <button type="button" class="search" onClick={onSearch}><Icon name="search" /> Search everything <kbd>{searchKeys}</kbd></button>
      <div class="nav">
        {item('shop', <div class="ic sy"><Icon name="sparkle" size={17} /></div>, 'Shop', 'New requests and follow-ups', 0, 0)}
        {item('inbox', <div class="ic sy"><Icon name="at" size={17} /></div>, 'Inbox', inboxWaits ? `${inboxWaits} for you` : 'Nothing for you', inboxWaits, inboxWaits)}
        <div class="sec"><span>Projects</span><span>{s.projects.length}</span></div>
        {s.projects.map(p => {
          const ch = s.channels.find(c => c.projectId === p.id && c.kind === 'project');
          return ch && item(ch.id, <ProjectIcon project={p} />, p.name,
            <><span class={`dot ${projectDot(p.status)}`}></span> {plain(p.statusText)}</>, ch?.unread ?? 0, ch?.mentions ?? 0);
        })}
      </div>
      <div class="me"><div class="av op">{s.me.initials}</div><div><div style="color:var(--tx0);font-weight:600">{s.me.name}</div><div style="font-size:12px;color:var(--tx3)">Operator</div></div><button type="button" class="gear" title={updateReady ? 'Settings, update available' : 'Settings'} aria-label={updateReady ? 'Settings, update available' : 'Settings'} onClick={() => go('settings')}><Icon name="gear" size={18} />{updateReady && <i class="gear-dot" />}</button></div>
    </aside>
  );
}
