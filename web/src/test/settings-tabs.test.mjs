import assert from 'node:assert/strict';
import { it } from 'node:test';
import { initialSettingsTab, settingsTabs } from '../ui/settings-tabs.ts';

const computers = { computers: [] };
const main = settingsTabs({ computers, settings: {} });

it('opens MCP servers when a sign-in returns to Settings', () => {
  assert.equal(initialSettingsTab(main, '#settings', 'about'), 'mcp');
});

it('opens Projects for the page of a project', () => {
  assert.equal(initialSettingsTab(main, '', 'about', 'project-1'), 'projects');
});

it('reopens the last section used, or General', () => {
  assert.equal(initialSettingsTab(main, '', 'about'), 'about');
  assert.equal(initialSettingsTab(main, '', 'gone'), 'general');
  assert.equal(initialSettingsTab(main, '', null), 'general');
});

it('shows only what matters on a computer that belongs to another one', () => {
  const tabs = settingsTabs({ computers, settings: { role: 'helper' } });
  assert.deepEqual(tabs.map(t => t.id), ['computers', 'app', 'about']);
  assert.equal(initialSettingsTab(tabs, '#settings', 'models'), 'computers');
});

it('has no section for computers when the app can’t connect any', () => {
  assert.equal(settingsTabs({ settings: {} }).some(t => t.id === 'computers'), false);
});
