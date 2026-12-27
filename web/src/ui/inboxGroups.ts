import type { InboxItem, Project } from '../contract';

/** What the operator looks for in the Inbox. Left empty, each takes everything. */
export interface InboxFind { words: string; project: string; kind: string }

/** The Inbox's sections: what waits for an answer, what is new, and everything else by day. `items` come newest first. */
export function inboxGroups(items: InboxItem[], find: InboxFind, projects: Pick<Project, 'id' | 'name'>[], now = new Date()): { label: string; dated: boolean; items: InboxItem[] }[] {
  const words = find.words.toLowerCase().split(/\s+/).filter(Boolean);
  const groups = new Map<string, InboxItem[]>([['Needs you', []], ['New', []]]);
  for (const item of items) {
    const project = projects.find(p => p.id === item.projectId)?.name ?? 'Shop';
    const text = [project, item.from, item.title, item.preview, item.answer].join(' ').toLowerCase();
    if (find.project && item.projectId !== find.project || find.kind && item.kind !== find.kind || !words.every(word => text.includes(word))) continue;
    const label = item.kind === 'question' && !item.resolved ? 'Needs you' : item.unread && !item.resolved ? 'New' : dayName(new Date(item.at), now);
    groups.set(label, [...groups.get(label) ?? [], item]);
  }
  return [...groups].map(([label, items], i) => ({ label, dated: i > 1, items })).filter(group => group.items.length > 0);
}

function dayName(at: Date, now: Date): string {
  const yesterday = new Date(now);
  yesterday.setDate(now.getDate() - 1);
  return at.toDateString() === now.toDateString() ? 'Today' : at.toDateString() === yesterday.toDateString() ? 'Yesterday'
    : at.toLocaleDateString('en-GB', { weekday: 'long', day: 'numeric', month: 'long', ...(at.getFullYear() !== now.getFullYear() ? { year: 'numeric' } : {}) });
}
