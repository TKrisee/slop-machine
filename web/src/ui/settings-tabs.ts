import type { Settings, Snapshot } from '../contract';

/** The sections of the Settings page. */
export type SettingsTab = 'general' | 'projects' | 'computers' | 'models' | 'providers' | 'mcp' | 'skills' | 'app' | 'about';
type Tab = { id: SettingsTab; label: string; hint?: string };
const TABS: Tab[] = [
  { id: 'general', label: 'General', hint: 'How much work runs at once, how agents talk, and where new projects go.' },
  { id: 'projects', label: 'Projects', hint: 'What the agents of each project may use, and how many work at once.' },
  { id: 'computers', label: 'Computers', hint: 'The computers that share the work on your projects.' },
  { id: 'models', label: 'Models & cost' },
  { id: 'providers', label: 'Providers & limits', hint: 'The Codex and Claude CLIs on this computer, and what happens when one runs out.' },
  { id: 'mcp', label: 'MCP servers' },
  { id: 'skills', label: 'Skills', hint: 'What the Shop knows, and where each skill came from.' },
  { id: 'app', label: 'App & storage', hint: 'How the app runs on this computer, and the disk it may use.' },
  { id: 'about', label: 'About', hint: 'Which build is running, and whether a newer release is out.' },
];
/** The sections there are: on a computer that belongs to another one, only what matters there. */
export const settingsTabs = ({ computers, settings }: Pick<Snapshot, 'computers'> & { settings: Pick<Settings, 'role'> }): Tab[] =>
  settings.role === 'helper' ? [{ id: 'computers', label: 'This computer' }, ...TABS.filter(t => t.id === 'app' || t.id === 'about')]
    : TABS.filter(t => t.id !== 'computers' || computers);
export const TAB_KEY = 'slop-machine.settingsTab';
/** The tab to open: Projects for a project's page, MCP after an MCP sign-in returns to /#settings, otherwise the last one used. */
export function initialSettingsTab(tabs: Tab[], hash: string, remembered: string | null, projectId = ''): SettingsTab {
  const wanted = projectId ? 'projects' : hash === '#settings' ? 'mcp' : remembered;
  return (tabs.find(t => t.id === wanted) ?? tabs[0]).id;
}

