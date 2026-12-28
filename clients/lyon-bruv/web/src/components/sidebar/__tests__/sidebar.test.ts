// @vitest-environment jsdom
import { act, createElement } from 'react';
import { createRoot, type Root } from 'react-dom/client';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { api } from '../../../api/client';
import type { Bot } from '../../../api/types';
import { useAppStore } from '../../../state/store';
import { LeftSidebar } from '../LeftSidebar';

const bots: Bot[] = ['Alpha', 'Bravo', 'Charlie', 'Delta', 'Echo', 'Foxtrot'].map(slug => ({
  bot_id: slug, slug, thread_id: 'legacy', main_thread_id: `${slug}-chat`, user_id: 'u', session_id: 's',
  lifecycle_status: 'ACTIVE', hidden: false, created_at: '', is_primary: false,
}));
let host: HTMLDivElement, root: Root;
const select = vi.fn();
const render = (rail = false) => act(() => root.render(createElement(LeftSidebar, { rail, onSelectAssistant: select })));
const row = (id: string) => host.querySelector<HTMLButtonElement>(`nav button[aria-label="${id}"]`)!;
const menu = () => document.querySelector('[role="menu"]')!;
function rightClick(target: Element) {
  const event = new MouseEvent('contextmenu', { bubbles: true, cancelable: true, button: 2 });
  act(() => { target.dispatchEvent(event); });
  expect(event.defaultPrevented).toBe(true);
}
const open = (id: string) => rightClick(row(id));
const labels = () => Array.from(menu().querySelectorAll('button'), b => b.textContent);
const click = async (label: string) => {
  const button = Array.from(document.querySelectorAll('button')).find(b => b.textContent === label)!;
  await act(async () => button.click());
};
const key = (el: Element, key: string) => act(() => {
  el.dispatchEvent(new KeyboardEvent('keydown', { bubbles: true, key, shiftKey: key === 'F10' }));
});
const pins = () => Array.from(host.querySelectorAll<HTMLElement>('[data-pin]'), el => el.dataset.pin);

beforeEach(() => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true);
  useAppStore.getState().resetSessionState();
  useAppStore.getState().setLocale('en-US');
  useAppStore.setState({ bots, selectedBotId: 'Alpha', sidebarWidth: 340, sidebarCollapsed: false,
    pinnedBotIds: [], pinPreferences: [], pinsCustomized: true, sidebarSections: [], unreadByBot: {} });
  host = document.body.appendChild(document.createElement('div'));
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

it('suppresses native menus on buttons, menu items and row padding when switching bots', async () => {
  render();
  open('Alpha');
  const first = menu();
  rightClick(first.querySelector('button')!);
  expect(menu()).toBe(first);
  rightClick(host.querySelector('[data-bot-entry="Bravo"]')!);
  expect(document.querySelectorAll('[role="menu"]')).toHaveLength(1);
  await click('Pin');
  expect(pins()).toEqual(['Bravo']);
});

it('opens once after a 500ms touch hold and consumes trailing touchend and contextmenu', () => {
  vi.useFakeTimers();
  render();
  const button = row('Alpha');
  const down = Object.assign(new MouseEvent('pointerdown', { bubbles: true, clientX: 80 }), { pointerType: 'touch' });
  act(() => { button.dispatchEvent(down); });
  act(() => vi.advanceTimersByTime(499));
  expect(menu()).toBeNull();
  act(() => vi.advanceTimersByTime(1));
  expect((menu() as HTMLElement).style.left).toBe('80px');
  const end = new Event('touchend', { bubbles: true, cancelable: true });
  act(() => { button.dispatchEvent(end); });
  expect(end.defaultPrevented).toBe(true);
  rightClick(button);
  expect((menu() as HTMLElement).style.left).toBe('80px');
});

it('centers wrapped pins with constant pitch, preserves append order and stacks each bot once on rail', async () => {
  render();
  for (const bot of bots.slice(0, 5)) {
    open(bot.bot_id);
    await click('Pin');
    const first = host.querySelector<HTMLElement>('[data-pin]')!;
    expect(first.parentElement!.classList.contains('justify-center')).toBe(true);
    expect(first.parentElement!.classList.contains('flex-wrap')).toBe(true);
    expect(first.style.flexBasis).toMatch(/max\(25%, 8[45]/);
  }
  expect(pins()).toEqual(['Alpha', 'Bravo', 'Charlie', 'Delta', 'Echo']);
  open('Bravo');
  await click('Unpin');
  expect(pins()).toEqual(['Alpha', 'Charlie', 'Delta', 'Echo']);
  render(true);
  expect(host.querySelectorAll('nav button')).toHaveLength(6);
  expect(host.querySelector('nav hr')).toBeTruthy();
  expect(host.querySelectorAll('footer button')).toHaveLength(4);
  expect(host.querySelector('time, .sidebar-action')).toBeNull();
  expect(host.querySelector<HTMLElement>('[data-pin]')!.style.flexBasis).toBe('100%');
});

it('offers four groups and eight commands, then six on pins, and marks a selected row unread', async () => {
  render();
  key(row('Alpha'), 'F10');
  expect(labels()).toEqual(['Pin', 'Move to new section', 'Mark as unread', 'New window', 'Rename Bot', 'Copy conversation ID', 'Hide from sidebar', 'Delete']);
  expect(menu().querySelectorAll('hr')).toHaveLength(3);
  await click('Mark as unread');
  expect(row('Alpha').querySelector('.sidebar-unread')).toBeTruthy();
  open('Alpha');
  await click('Pin');
  open('Alpha');
  expect(labels()).toEqual(['Unpin', 'Mark as read', 'New window', 'Copy conversation ID', 'Hide from sidebar', 'Delete']);
  const popup = vi.spyOn(window, 'open').mockReturnValue(null);
  await click('New window');
  expect(popup).toHaveBeenCalledWith('/assistant/Alpha', '_blank', expect.stringContaining('noopener'));
});

it.each([true, false])('selects an inline name, cancels or commits with the current revision (rail=%s)', async rail => {
  const patch = vi.spyOn(api, 'patchBot').mockResolvedValue({ ...bots[0], profile_json: { display_name: 'Edited' } });
  vi.spyOn(api, 'botRevision').mockResolvedValue({ bot: bots[0], etag: 'revision' });
  render(rail);
  open('Alpha');
  await click('Rename Bot');
  const input = host.querySelector('input')!;
  expect(document.activeElement).toBe(input);
  expect([input.selectionStart, input.selectionEnd]).toEqual([0, 5]);
  key(input, 'Escape');
  expect(patch).not.toHaveBeenCalled();
  open('Alpha');
  await click('Rename Bot');
  const edit = host.querySelector('input')!;
  edit.value = ' Edited ';
  await act(async () => { edit.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true })); });
  expect(patch).toHaveBeenCalledWith('Alpha', { profile_json: { display_name: 'Edited' } }, 'revision');
  expect(row('Edited')).toBeTruthy();
});

it('keeps the copy menu open and shows a check only after main conversation ID is written', async () => {
  vi.useFakeTimers();
  let resolve!: () => void;
  const writeText = vi.fn(() => new Promise<void>(done => { resolve = done; }));
  vi.stubGlobal('navigator', { clipboard: { writeText } });
  render();
  open('Alpha');
  await click('Copy conversation ID');
  expect(writeText).toHaveBeenCalledWith('Alpha-chat');
  expect(menu().querySelector('.lucide-check')).toBeNull();
  await act(async () => resolve());
  expect(menu().querySelector('.lucide-check')).toBeTruthy();
  act(() => vi.advanceTimersByTime(1500));
  expect(menu()).toBeNull();
});

it('creates an editable section and moves another bot into it', async () => {
  render();
  open('Alpha');
  await click('Move to new section');
  expect(host.textContent).toContain('Unassigned');
  const edit = host.querySelector('input')!;
  edit.value = 'Team';
  key(edit, 'Enter');
  open('Bravo');
  await click('Move to');
  await act(async () => menu().querySelector('button')!.click());
  expect(host.querySelector('section[aria-label="Team"]')!.contains(row('Bravo'))).toBe(true);
  expect(useAppStore.getState().sidebarSections[0].botIds).toEqual(['Alpha', 'Bravo']);
  expect(JSON.parse(localStorage.getItem('lyon-bruv:sidebarSections:')!)[0]).toMatchObject({ name: 'Team', botIds: ['Alpha', 'Bravo'] });
});

it('requires confirmation in a named dialog before deleting and protects the primary bot', async () => {
  useAppStore.setState({ bots: [bots[0], { ...bots[1], is_primary: true }] });
  const remove = vi.spyOn(api, 'deleteBot').mockResolvedValue({ lifecycle_status: 'REMOVED', unresolved_count: 0 });
  render();
  open('Lyon');
  expect(labels()).not.toContain('Delete');
  open('Alpha');
  await click('Delete');
  expect(document.querySelector('[role="dialog"]')?.textContent).toContain('Alpha');
  await click('Cancel');
  expect(remove).not.toHaveBeenCalled();
  open('Alpha');
  await click('Delete');
  await click('Delete');
  expect(remove).toHaveBeenCalledWith('Alpha');
  expect(row('Alpha')).toBeNull();
});

it('sorts by activity, shares thinking dots across rows and pins and portals a rail preview', async () => {
  vi.useFakeTimers();
  const progress_json = { status: 'RUNNING', current_action: 'thinking', summary: 'Comparing results', updated_at: '2026-01-01' };
  useAppStore.setState({ bots: [bots[0], { ...bots[1], progress_json }] });
  render();
  expect(host.querySelector('nav button')).toBe(row('Bravo'));
  expect(row('Bravo').querySelectorAll('.grok-dot')).toHaveLength(3);
  expect(row('Bravo').textContent).toContain('Comparing results');
  open('Bravo');
  await click('Pin');
  expect(row('Bravo').querySelectorAll('.grok-dot')).toHaveLength(3);
  render(true);
  act(() => row('Bravo').focus());
  act(() => vi.advanceTimersByTime(400));
  expect(document.body.querySelector('[role="tooltip"]')?.textContent).toContain('Comparing results');
  expect(host.querySelector('[role="tooltip"]')).toBeNull();
});
