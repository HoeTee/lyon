// @vitest-environment jsdom
import { act, createElement } from 'react';
import { createRoot, type Root } from 'react-dom/client';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { api, APIError } from '../../../api/client';
import type { Bot, InboxItem } from '../../../api/types';
import css from '../../../index.css?raw';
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
  vi.restoreAllMocks();
  vi.useRealTimers();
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
  expect(host.querySelector('aside > div:first-child .lucide-search')).toBeTruthy();
  expect(host.querySelector('aside > div:first-child .lucide-plus')).toBeTruthy();
  expect(host.querySelectorAll('footer button')).toHaveLength(3);
  expect(host.querySelector('time, .sidebar-action')).toBeNull();
  expect(host.querySelector<HTMLElement>('[data-pin]')!.style.flexBasis).toBe('100%');
});

it('offers seven commands, then six on pins, and marks a selected row unread', async () => {
  render();
  key(row('Alpha'), 'F10');
  expect(labels()).toEqual(['Pin', 'Move to', 'Mark as unread', 'New window', 'Copy conversation ID', 'Hide from sidebar', 'Delete']);
  expect(menu().querySelectorAll('hr')).toHaveLength(2);
  await click('Mark as unread');
  expect(row('Alpha').querySelector('.sidebar-unread')).toBeTruthy();
  expect(row('Alpha').querySelector('.bot-idle')).toBeTruthy();
  open('Alpha');
  await click('Pin');
  open('Alpha');
  expect(labels()).toEqual(['Unpin', 'Mark as read', 'New window', 'Copy conversation ID', 'Hide from sidebar', 'Delete']);
  const popup = vi.spyOn(window, 'open').mockReturnValue(null);
  await click('New window');
  expect(popup).toHaveBeenCalledWith('/assistant/Alpha', '_blank', expect.stringContaining('noopener'));
});

const request: InboxItem = {
  item_id: 'first', thread_id: 'Alpha-chat', user_id: 'u', session_id: 's', kind: 'DESKTOP_TAKEOVER',
  priority: 0, title: 'Take control: Log in', status: 'OPEN', created_at: '',
};

it('limits the wave, waiting loop and one-shot smile motion to no-preference', () => {
  const motion = [...css.matchAll(/@media \(prefers-reduced-motion: no-preference\)\s*\{([^@]*?)\n\}/g)]
    .map(match => match[1]).join('\n');
  expect(motion).toContain('sidebar-wave 1333ms ease-in-out infinite');
  expect(motion).toContain('animation-delay: 444ms');
  expect(motion).toContain('animation-delay: 888ms');
  expect(motion).toContain('bot-wait 2100ms ease-in-out infinite');
  expect(motion).toContain('bot-celebrate 1800ms ease-in-out;');
});

it.each(['row', 'pin', 'rail'])('shows one fixed dot and the open request ahead of unread in %s', layout => {
  vi.useFakeTimers();
  const pinned = layout === 'pin';
  useAppStore.setState({ pinnedBotIds: pinned ? ['Alpha'] : [], unreadByBot: { Alpha: true },
    inboxItems: [request, { ...request, item_id: 'second', bot_id: 'Alpha', thread_id: '' }] });
  render(layout === 'rail');
  const button = row('Alpha');
  expect(button.parentElement!.querySelectorAll('button')).toHaveLength(1);
  expect(button.textContent).not.toMatch(/\d/);
  expect(button.querySelectorAll('.sidebar-dot')).toHaveLength(1);
  expect(button.querySelector('.sidebar-unread')).toBeNull();
  expect(button.querySelector('.bot-waiting .bot-squint')).toBeTruthy();
  const dot = button.querySelector('.sidebar-dot')!;
  expect(dot.parentElement).toBe(layout === 'row' ? button : button.querySelector('svg')!.parentElement);
  expect(button.getAttribute('aria-description')).toBe('Waiting for you: Log in');
  act(() => button.focus());
  act(() => vi.advanceTimersByTime(300));
  const preview = layout === 'row' ? button : document.querySelector('[role="tooltip"]');
  expect(preview?.textContent).toContain('Waiting for you: Log in');
  act(() => useAppStore.setState({ inboxItems: [{ ...request, status: 'RESOLVED' }, { ...request, bot_id: 'Bravo' }] }));
  expect(button.querySelectorAll('.sidebar-unread')).toHaveLength(1);
  expect(button.querySelector('.bot-waiting')).toBeNull();
  act(() => useAppStore.getState().selectBot('Alpha'));
  expect(button.querySelector('.sidebar-dot')).toBeNull();
  expect(row('Bravo').querySelector('.bot-waiting')).toBeTruthy();
});

it('prioritizes an open request over thinking dots without adding extra bot menu items', async () => {
  useAppStore.setState({ bots: [{ ...bots[0], progress_json: { status: 'RUNNING', current_action: 'thinking' } }],
    inboxItems: [{ ...request, payload_json: { reason: 'Take control: Verify the order' } }] });
  render();
  expect(row('Alpha').querySelector('.grok-dot')).toBeNull();
  expect(row('Alpha').textContent).toContain('Waiting for you: Verify the order');
  open('Alpha');
  expect(labels()).not.toContain('Needs you');
});

it('keeps waiting through a reply and does not replay it when the request closes', () => {
  useAppStore.setState({ locale: 'zh-CN', inboxItems: [{ ...request, title: 'Take control：请登录' }] });
  render();
  expect(row('Alpha').textContent).toContain('等待你的操作：请登录');
  act(() => useAppStore.setState({ celebrateNonceByBot: { Alpha: 1 } }));
  expect(row('Alpha').querySelector('.bot-waiting')).toBeTruthy();
  act(() => useAppStore.setState({ inboxItems: [] }));
  expect(row('Alpha').querySelector('.sidebar-dot')).toBeNull();
  expect(row('Alpha').querySelector('.bot-idle')).toBeTruthy();
  act(() => useAppStore.setState({ celebrateNonceByBot: { Alpha: 2 } }));
  expect(row('Alpha').querySelector('.bot-celebrate')).toBeTruthy();
  expect(row('Alpha').querySelector('.sidebar-dot')).toBeNull();
});

it('restarts the smile on a new reply only, keeping unread after 1800ms and across remounts', () => {
  vi.useFakeTimers();
  const reply = (seq: number) => act(() => useAppStore.getState().applyPlane1Event({
    kind: 'bot.progress', feed_seq: seq, payload: { bot_id: 'Bravo', last_reply_seq: seq, status: seq === 1 ? 'RUNNING' : 'IDLE', current_action: 'searching' },
  }));
  useAppStore.getState().setBots(bots);
  reply(1);
  render();
  expect(row('Bravo').querySelector('.bot-working')).toBeTruthy();
  reply(2);
  const smile = () => row('Bravo').querySelector('.bot-celebrate .bot-smile');
  const first = smile();
  expect(first).toBeTruthy();
  act(() => vi.advanceTimersByTime(1000));
  reply(3);
  expect(smile()).not.toBe(first);
  act(() => vi.advanceTimersByTime(1799));
  reply(3);
  expect(smile()).toBeTruthy();
  act(() => vi.advanceTimersByTime(1));
  expect(row('Bravo').querySelector('.bot-idle')).toBeTruthy();
  act(() => root.render(null));
  render(true);
  expect(smile()).toBeNull();
  expect(row('Bravo').querySelector('.sidebar-unread')).toBeTruthy();
});

it('collapses, renames, reorders and deletes only the section shell', async () => {
  useAppStore.setState({ sidebarSections: [{ id: '1', name: 'One', botIds: ['Alpha'] }] });
  render();
  const header = () => host.querySelector<HTMLButtonElement>('section > button')!;
  await click('One');
  expect(header().getAttribute('aria-expanded')).toBe('false');
  expect(row('Alpha').closest('[inert]')).toBeTruthy();
  await click('One');
  expect(row('Alpha').closest('[inert]')).toBeNull();
  rightClick(header());
  expect(labels()).toEqual(['Rename', 'Move up', 'Move down', 'Delete', 'Create section']);
  expect(menu().querySelectorAll('button:disabled')).toHaveLength(2);
  await click('Rename');
  const edit = host.querySelector('input')!;
  edit.value = 'Team';
  key(edit, 'Enter');
  rightClick(header());
  await click('Create section');
  const second = host.querySelector('input')!;
  second.value = 'Cancelled';
  key(second, 'Escape');
  expect(host.textContent).not.toContain('Cancelled');
  rightClick(header());
  expect(menu().querySelector('button:disabled')?.textContent).toBe('Move up');
  await click('Move down');
  const team = host.querySelector('section[aria-label="Team"] > button')!;
  expect(header()).not.toBe(team);
  rightClick(team);
  expect(menu().querySelector('button:disabled')?.textContent).toBe('Move down');
  await click('Move up');
  expect(header()).toBe(team);
  rightClick(team);
  await click('Delete');
  expect(document.querySelector('[role=dialog]')?.textContent).toContain('Ungrouped');
  await click('Cancel');
  expect(team.isConnected).toBe(true);
  rightClick(team);
  await click('Delete');
  await click('Delete');
  expect(team.isConnected).toBe(false);
  expect(row('Alpha').closest('section')).toBeNull();
  expect(useAppStore.getState().bots).toEqual(bots);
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
  await click('Move to');
  await click('Create section');
  expect(host.textContent).toContain('Ungrouped');
  const edit = host.querySelector('input')!;
  edit.value = 'Team';
  key(edit, 'Enter');
  open('Bravo');
  await click('Move to');
  await act(async () => menu().querySelector<HTMLButtonElement>('[data-move] button')!.click());
  expect(host.querySelector('section[aria-label="Team"]')!.contains(row('Bravo'))).toBe(true);
  expect(useAppStore.getState().sidebarSections[0].botIds).toEqual(['Alpha', 'Bravo']);
  expect(JSON.parse(localStorage.getItem('lyon-bruv:sidebarSections:')!)[0]).toMatchObject({ name: 'Team', botIds: ['Alpha', 'Bravo'] });
  open('Bravo');
  await click('Move to');
  expect(menu().querySelector('[data-move] .lucide-check')).toBeTruthy();
  await act(async () => [...menu().querySelectorAll('button')].find(b => b.textContent === 'Ungrouped')!.click());
  expect(row('Bravo').closest('section')).toBeNull();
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

const state = useAppStore.getState;
const account = { user_id: 'sync-user', username: 'sync', role: 'user' };
const accountBots = bots.map(bot => ({ ...bot, user_id: account.user_id }));
const prefs = (revision: number, pins: string[] = []) => ({
  accent: 'bot_color', timezone: 'auto', spell_check: true, language: 'en-US' as const,
  sidebar: { revision, pinned_bot_ids: pins, sections: [] },
});

function startAccount() {
  vi.useFakeTimers();
  localStorage.clear();
  state().setAuthState(account);
  state().setBots(bots);
  const get = vi.spyOn(api, 'getPreferences').mockResolvedValue(prefs(4));
  const put = vi.spyOn(api, 'updatePreferences').mockResolvedValue(prefs(6));
  return { get, put };
}

function deferredPreferences() {
  let resolve!: (value: ReturnType<typeof prefs>) => void;
  let reject!: (error: APIError) => void;
  const promise = new Promise<ReturnType<typeof prefs>>((yes, no) => { resolve = yes; reject = no; });
  return { promise, resolve, reject };
}
const stale = (revision: number) => new APIError(409, { code: 'STALE_REVISION', preferences: prefs(revision, ['Charlie']) });

it('keeps edits made before initial hydration and saves against the fetched revision', async () => {
  const { get, put } = startAccount();
  const pending = deferredPreferences();
  get.mockReturnValueOnce(pending.promise);
  const sync = state().syncPreferences();
  state().togglePinBot('Alpha');
  await vi.advanceTimersByTimeAsync(500);
  expect(put).not.toHaveBeenCalled();
  pending.resolve(prefs(4, ['Bravo']));
  await sync;
  expect(state().pinnedBotIds).toEqual(['Alpha']);
  await vi.advanceTimersByTimeAsync(500);
  expect(put).toHaveBeenCalledWith({ expected_sidebar_revision: 4, sidebar: { sections: [], pinned_bot_ids: ['Alpha'] } });
});

it.each([false, true])('rebases newer edits after a conflict and stops if the retry also conflicts: %s', async repeat => {
  const { put } = startAccount();
  const pending = deferredPreferences();
  put.mockReturnValueOnce(pending.promise);
  if (repeat) put.mockRejectedValue(stale(6));
  await state().syncPreferences();
  state().togglePinBot('Alpha');
  await vi.advanceTimersByTimeAsync(250);
  state().setSidebarSections([{ id: 'team', name: 'Team', botIds: ['Bravo'] }]);
  pending.reject(stale(5));
  await vi.advanceTimersByTimeAsync(5000);
  expect(put).toHaveBeenCalledTimes(2);
  expect(put).toHaveBeenLastCalledWith({ expected_sidebar_revision: 5, sidebar: {
    pinned_bot_ids: ['Alpha'], sections: [{ id: 'team', name: 'Team', bot_ids: ['Bravo'], collapsed: false }],
  } });
  expect(state().pinnedBotIds).toEqual(repeat ? ['Charlie'] : ['Alpha']);
  expect(state().sidebarSections).toHaveLength(repeat ? 0 : 1);
});

it.each(['timer', 'GET', 'PUT', '409'])('retires pending %s work across logout or account switch', async phase => {
  const { get, put } = startAccount();
  const schedule = vi.spyOn(globalThis, 'setTimeout');
  const cancel = vi.spyOn(globalThis, 'clearTimeout');
  const pending = deferredPreferences();
  if (phase === 'GET') get.mockReturnValueOnce(pending.promise);
  else put.mockReturnValueOnce(pending.promise);
  const sync = state().syncPreferences();
  if (phase !== 'GET') {
    await sync;
    state().togglePinBot('Alpha');
    if (phase !== 'timer') {
      await vi.advanceTimersByTimeAsync(250);
      state().togglePinBot('Bravo');
    }
  }
  if (phase === 'timer' || phase === 'PUT') state().setAuthState(null);
  state().setAuthState({ ...account, user_id: 'next' });
  if (phase === 'timer') {
    const debounce = schedule.mock.calls.findIndex(([, delay]) => delay === 200);
    expect(cancel).toHaveBeenCalledWith(schedule.mock.results[debounce].value);
  }
  state().setBots(bots);
  get.mockResolvedValue(prefs(8, ['Bravo']));
  await state().syncPreferences();
  if (phase === '409') pending.reject(stale(10));
  else pending.resolve(prefs(10, ['Charlie']));
  await sync;
  await vi.advanceTimersByTimeAsync(1000);
  expect(schedule.mock.calls.filter(([, delay]) => delay === 200)).toHaveLength(phase === 'GET' ? 0 : 1);
  expect(state().pinnedBotIds).toEqual(['Bravo']);
  expect(put).toHaveBeenCalledTimes(phase === 'PUT' || phase === '409' ? 1 : 0);
});

it.each(['', 'other'])('never uploads foreign legacy pins across repeated logins (owner: %s)', async owner => {
  vi.useFakeTimers();
  localStorage.clear();
  if (owner) localStorage.setItem('lyon-bruv:speechAccount', owner);
  localStorage.setItem('lyon-bruv:pinnedBotIds', JSON.stringify(['foreign', 'Alpha']));
  vi.spyOn(api, 'getPreferences').mockResolvedValue(prefs(0));
  const put = vi.spyOn(api, 'updatePreferences').mockResolvedValue(prefs(1));
  for (let login = 0; login < 2; login++) {
    state().setAuthState(account);
    await state().syncPreferences();
    state().setBots([...accountBots, { ...bots[0], bot_id: 'foreign' }]);
    state().setSidebarSections([]);
    await vi.advanceTimersByTimeAsync(500);
    expect(put.mock.calls[login][0].sidebar?.pinned_bot_ids).toEqual(owner ? [] : ['Alpha']);
    state().setAuthState(null);
  }
});

it('migrates legacy sidebar once and serializes edits behind the returned revision', async () => {
  vi.useFakeTimers();
  localStorage.clear();
  localStorage.setItem('lyon-bruv:sidebarSections:sync-user', JSON.stringify([{ id: 'team', name: 'Team', botIds: ['Bravo'] }]));
  localStorage.setItem('lyon-bruv:pinnedBotIds', JSON.stringify(['Alpha']));
  state().setAuthState(account);
  state().setBots(accountBots);
  const get = vi.spyOn(api, 'getPreferences').mockResolvedValue(prefs(0));
  let finish!: (value: ReturnType<typeof prefs>) => void;
  const put = vi.spyOn(api, 'updatePreferences').mockImplementationOnce(() => new Promise(resolve => { finish = resolve; }))
    .mockResolvedValue(prefs(2));
  await state().syncPreferences();
  await vi.advanceTimersByTimeAsync(300);
  expect(put).toHaveBeenCalledWith({ expected_sidebar_revision: 0, sidebar: {
    sections: [{ id: 'team', name: 'Team', bot_ids: ['Bravo'], collapsed: false }], pinned_bot_ids: ['Alpha'],
  } });
  state().togglePinBot('Charlie');
  state().setSidebarSections([{ ...state().sidebarSections[0], collapsed: true }]);
  expect(state().pinnedBotIds).toEqual(['Alpha', 'Charlie']);
  expect(JSON.parse(localStorage.getItem('lyon-bruv:pinnedBotIds:sync-user')!)).toEqual(['Alpha', 'Charlie']);
  await vi.advanceTimersByTimeAsync(500);
  expect(put).toHaveBeenCalledOnce();
  finish(prefs(1));
  await vi.advanceTimersByTimeAsync(500);
  expect(put).toHaveBeenLastCalledWith({ expected_sidebar_revision: 1, sidebar: {
    sections: [{ id: 'team', name: 'Team', bot_ids: ['Bravo'], collapsed: true }], pinned_bot_ids: ['Alpha', 'Charlie'],
  } });
  get.mockResolvedValue(prefs(3));
  await state().syncPreferences();
  expect(state().pinnedBotIds).toEqual([]);
  expect(state().sidebarSections).toEqual([]);
  await vi.advanceTimersByTimeAsync(500);
  expect(put).toHaveBeenCalledTimes(2);
});

it('accepts authoritative sections and reconciles a real 409 response without a retry loop', async () => {
  vi.useFakeTimers();
  localStorage.clear();
  state().setAuthState(account);
  state().setBots(bots);
  const initial = prefs(4, ['Bravo']);
  const latest = prefs(6, ['Charlie']);
  const fetch = vi.fn().mockResolvedValueOnce(Response.json({ ...initial, sidebar: { ...initial.sidebar,
    sections: [{ id: 'remote', name: 'Shared', bot_ids: ['Delta'], collapsed: true }] } }))
    .mockResolvedValueOnce(Response.json({ code: 'STALE_REVISION', message: 'Conflict', preferences: latest }, { status: 409 }))
    .mockResolvedValueOnce(Response.json(prefs(7)));
  vi.stubGlobal('fetch', fetch);
  await state().syncPreferences();
  expect(state().sidebarSections).toEqual([{ id: 'remote', name: 'Shared', botIds: ['Delta'], collapsed: true }]);
  state().togglePinBot('Alpha');
  expect(state().pinnedBotIds).toEqual(['Bravo', 'Alpha']);
  await vi.advanceTimersByTimeAsync(2000);
  expect(fetch).toHaveBeenCalledTimes(2);
  expect(fetch.mock.calls[1][0]).toBe('/v1/me/preferences');
  expect(fetch.mock.calls[1][1].method).toBe('PUT');
  expect(JSON.parse(fetch.mock.calls[1][1].body)).toMatchObject({ expected_sidebar_revision: 4, request_id: expect.any(String) });
  expect(state().pinnedBotIds).toEqual(['Charlie']);
  expect(state().sidebarSections).toEqual([]);
  expect(localStorage.getItem('lyon-bruv:sidebarSections:sync-user')).toBe('[]');
  state().togglePinBot('Charlie');
  await vi.advanceTimersByTimeAsync(300);
  expect(JSON.parse(fetch.mock.calls[2][1].body).expected_sidebar_revision).toBe(6);
});
