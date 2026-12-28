// @vitest-environment jsdom
import { act, createElement as h } from 'react';
import { createRoot, type Root } from 'react-dom/client';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { api, APIError } from '../../../api/client';
import type { Bot, CapabilitiesResp, InboxItem, InstalledPackage, Workspace } from '../../../api/types';
import { useAppStore } from '../../../state/store';
import type { Knowledge } from '../../../state/botKnowledge';
import { MarketplaceModal } from '../../../views/MarketplaceModal';
import { NeedsYouModal } from '../../../views/NeedsYouModal';
import { getMessages } from '../../../i18n';
import { messageGrouping } from '../../../utils/messageGrouping';
import { MessageActions, MessageBubble } from '../MessageStream';
import { readFileSync } from 'node:fs';
import css from '../../../index.css?raw';
import { voiceTimeline } from '../voiceTimeline';
import { InboxItemCard, OpenComputer } from '../InteractiveCards';
import ComputerWatchModal from '../../drawer/ComputerWatchModal';
import { ComputerTab } from '../../drawer/DetailsDrawer';

const viewers: Viewer[] = [];
class Viewer extends EventTarget {
  viewOnly = false;
  scaleViewport = false;
  disconnect = vi.fn();
  focus = vi.fn();
  constructor(public screen: HTMLElement, public url: string, public options: { wsProtocols: string[] }) {
    super();
    viewers.push(this);
  }
}
vi.mock('@novnc/novnc', () => ({ get default() { return Viewer; } }));
const bot = { slug: 'demo', bot_id: 'bot', thread_id: 't', session_id: 's' } as Bot;
const cloud = { workspace_id: 'w', session_id: '', execution_kind: 'CLOUD', status: 'RUNNING' } as Workspace;
const item: InboxItem = { priority: 1, title: 'Take control', created_at: new Date().toISOString(), kind: 'DESKTOP_TAKEOVER', item_id: 'need', thread_id: 't', user_id: 'me', session_id: 's', status: 'OPEN', payload_json: { workspace_id: 'w', bot_id: 'bot', reason: 'Sign in' } };
const state = useAppStore.getState;
const initial = state();
let root: Root;
const button = (text: string) => [...document.querySelectorAll('button')].find(b => b.title === text || b.textContent === text || b.ariaLabel === text);
const click = (text: string) => act(async () => button(text)!.click());
beforeEach(() => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true);
  vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} });
  useAppStore.setState({ threads: {}, locale: 'en-US', bots: [bot], workspaces: [cloud], inboxItems: [item],
    capabilities: { features: { cloud_desktop: true, message_request_id: true, message_reactions: true } } as CapabilitiesResp });
  root = createRoot(document.body.appendChild(document.createElement('div')));
});
afterEach(async () => {
  await act(async () => root.unmount());
  vi.useRealTimers();
  api.setBearerToken(null);
  useAppStore.setState(initial);
  viewers.length = 0;
  document.body.replaceChildren();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

it('keeps voice deltas, commits the answer once and copies authoritative history, snapshot and SSE IDs', async () => {
  const writeText = vi.fn();
  vi.stubGlobal('navigator', { ...navigator, clipboard: { writeText } });
  state().hydrateThreadHistory('t', [{ role: 'user', seq: 1, content: 'first', request_id: 'history' },
    { role: 'assistant', seq: 2, content: 'second' }], 0);
  state().applyThreadSnapshot('t', { thread_id: 't', session_id: 's', applied_seq: 2, last_seq: 2, status: 'IDLE', delta_cursor: '0-0',
    messages: [{ seq: 2, role: 'assistant', content: 'second', request_id: 'snapshot' }] });
  state().applyPlane2Durable({ thread_id: 't', turn_id: 'turn', kind: 'user_message', seq: 3, payload: { content: 'prompt', request_id: 'user' } });
  state().flushStreamingDelta('t', 'draft', 'thinking');
  expect(voiceTimeline(state().threads.t).rows).toHaveLength(3);
  expect(state().threads.t.streamingText).toBe('draft');
  const final = { thread_id: 't', turn_id: 'turn', kind: 'assistant_message', seq: 4, payload: { content: 'whole', request_id: 'assistant' } };
  state().applyPlane2Durable(final);
  state().applyPlane2Durable(final);
  const { messages } = state().threads.t;
  expect(messages.map(m => m.request_id)).toEqual(['history', 'snapshot', 'user', 'assistant']);
  expect(messages[3]).toMatchObject({ content: 'whole', liveAppend: true });
  for (const message of messages) {
    await act(async () => root.render(h(MessageBubble, { key: message.id, message, threadId: 't', streaming: false,
      entering: false, group: messageGrouping([message])[0], onQuote: vi.fn(), onLongPress: vi.fn() })));
    const more = document.querySelector<HTMLButtonElement>('.message-hover-actions [title=More]')!;
    await act(async () => more.click());
    expect([...document.querySelectorAll('[data-popover] button')].map(b => b.textContent)).toEqual(['Copy', 'Copy request ID']);
    await click('Copy request ID');
    expect(writeText).toHaveBeenLastCalledWith(message.request_id);
    await act(async () => more.click());
    await click('Copy');
    expect(writeText).toHaveBeenLastCalledWith(message.content);
  }
});

it('offers compact Reply and React alongside a copy-only More on narrow fine pointers', async () => {
  const message = { id: 'm', seq: 1, role: 'assistant' as const, message_id: '1', content: 'hello' };
  useAppStore.setState({ capabilities: { features: { reply_to: true, message_reactions: true } } as CapabilitiesResp });
  const onQuote = vi.fn(), onLongPress = vi.fn();
  await act(async () => root.render(h(MessageBubble, { message, threadId: 't', streaming: false,
    entering: false, group: messageGrouping([message])[0], onQuote, onLongPress })));
  expect(css).toMatch(/@media \(width < 768px\) and \(pointer: fine\)\s*\{[^@]*?\.message-compact-actions\s*\{\s*display: flex/);
  const bar = document.querySelector('.message-compact-actions')!;
  const compact = (label: string) => act(async () => bar.querySelector<HTMLButtonElement>(`[title="${label}"], [aria-label="${label}"]`)!.click());
  await compact('Reply');
  expect(onQuote).toHaveBeenCalledWith({ threadId: 't', messageId: '1', excerpt: 'hello' });
  await compact('React');
  expect(button('More emoji')).toBeTruthy();
  await compact('More');
  HTMLDialogElement.prototype.showModal = vi.fn();
  HTMLDialogElement.prototype.close = vi.fn();
  try {
    await act(async () => root.render(h(MessageActions, { ...onLongPress.mock.calls[0][0], onClose: vi.fn() })));
    expect([...document.querySelectorAll('dialog button')].map(b => b.textContent)).toEqual(['Copy', 'Copy request ID']);
  } finally {
    await act(async () => root.render(null));
    Reflect.deleteProperty(HTMLDialogElement.prototype, 'showModal');
    Reflect.deleteProperty(HTMLDialogElement.prototype, 'close');
  }
});

it('renders only reactions accepted by the gateway UTF-8 cap and exact Go sequence pattern', async () => {
  const { default: Picker } = await import('../EmojiPicker');
  await act(async () => root.render(h(Picker, { choose: vi.fn() })));
  const gateway = readFileSync('../../../runtime/internal/gateway/message_interactions.go', 'utf8');
  const base = gateway.split('const emojiBase = ')[1].split('var emojiSequence')[0].split('`').filter((_, i) => i % 2).join('');
  const pattern = gateway.split('var emojiSequence = regexp.MustCompile(')[1].split('\n')[0].slice(0, -1);
  const sequence = new RegExp(pattern.replaceAll('` + emojiBase + `', base).replaceAll('`', '').replaceAll('\\x{', '\\u{'), 'u');
  const rendered = [...document.querySelectorAll('section button')].map(b => b.textContent!);
  expect(rendered.length).toBeGreaterThan(1500);
  const encoder = new TextEncoder();
  expect(rendered.filter(e => encoder.encode(e).length > 32 || !sequence.test(e))).toEqual([]);
});

it('replaces the quick strip with seven rows of eight smileys and searches across groups', async () => {
  await import('../EmojiPicker');
  const message = { id: 'm', seq: 1, role: 'assistant' as const, message_id: '1', content: 'hello' };
  await act(async () => root.render(h(MessageBubble, { message, threadId: 't', streaming: false,
    entering: false, group: messageGrouping([message])[0], onQuote: vi.fn(), onLongPress: vi.fn() })));
  await click('React');
  expect([...document.querySelectorAll('[data-popover] button')].map(b => b.textContent)).toEqual(['👍','😀','👎','❤️','😂','']);
  await click('More emoji');
  const input = document.querySelector<HTMLInputElement>('[placeholder="Search emoji"]')!;
  expect(document.activeElement).toBe(input);
  const grid = document.querySelector('[data-popover] section .grid')!;
  expect(grid.classList.contains('grid-cols-8')).toBe(true);
  expect(grid.children[55].textContent).toBe('🤤');
  expect(grid.previousElementSibling?.textContent).toBe('Smileys & emotion');
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(input, 'rocket');
    input.dispatchEvent(new Event('input', { bubbles: true }));
  });
  expect(button('🚀')).toBeTruthy();
  expect(button('😀')).toBeUndefined();
});

it('shows a failed package sync with a decorative dot and the Sync issue label', async () => {
  const pkg = { package_id: 'demo', workspace_syncs: [{ status: 'FAILED' }] } as InstalledPackage;
  useAppStore.setState({ packages: [pkg] });
  await act(async () => root.render(h(MarketplaceModal, { knowledge: {} as Knowledge })));
  await click('Installed (1)');
  const chip = [...document.querySelectorAll('span')].find(s => s.textContent === 'Sync issue')!;
  expect(chip.querySelector('svg')).toBeNull();
  expect(chip.querySelector('[aria-hidden="true"].rounded-full.bg-current')).toBeTruthy();
});

it.each(['ADMIN','admin','USER'])('uploads the selected library scope for %s', async role => {
  useAppStore.setState({ user: { user_id: 'me', username: 'me', role } });
  const fetch = vi.fn(async (_url: string, _init: RequestInit) => new Response('{}'));
  vi.stubGlobal('fetch', fetch);
  const knowledge = { refresh: vi.fn().mockResolvedValue(true) } as unknown as Knowledge;
  await act(async () => root.render(h(MarketplaceModal, { knowledge })));
  expect(document.querySelector('[role=dialog]')?.ariaLabel).toBe('Install plugins');
  expect(getMessages('zh-CN').marketplace.title).toBe('安装插件');
  await click('Upload package');
  const global = 'Global public library (all users)';
  if (role.toUpperCase() === 'ADMIN') {
    expect(button('Personal library (this account)')?.getAttribute('aria-pressed')).toBe('true');
    await click(global);
  } else expect(button(global)).toBeUndefined();
  const input = document.querySelector('input[type=file]')!;
  Object.defineProperty(input, 'files', { value: [new File(['plugin'], 'plugin.md')] });
  await act(async () => { input.dispatchEvent(new Event('change', { bubbles: true })); });
  await click('Upload & install');
  expect((fetch.mock.calls[0][1].body as FormData).get('scope')).toBe(role.toUpperCase() === 'ADMIN' ? 'GLOBAL' : 'USER');
});

it('shares the takeover decision between the timeline and Needs You', async () => {
  useAppStore.setState({ needsYouOpen: true });
  vi.spyOn(api, 'desktopThumbnail').mockResolvedValue(null);
  let finish!: () => void;
  const resolve = vi.spyOn(api, 'resolveInboxItem').mockImplementation(() => new Promise<void>(done => { finish = done; }));
  await act(async () => root.render(h('div', null, h(InboxItemCard, { item }), h(NeedsYouModal))));
  const confirm = [...document.querySelectorAll<HTMLButtonElement>('[role=dialog] button')].find(b => b.textContent === "I'm done")!;
  act(() => { button('Skip')!.click(); confirm.click(); });
  expect(resolve).toHaveBeenCalledTimes(1);
  await act(async () => finish());
  expect(state().settledTakeovers[0].decision).toBe('REJECT');
});

it.each([['en-US', 'Closed'], ['zh-CN', '已处理']] as const)('shows a neutral resolved takeover on reload in %s', async (locale, label) => {
  await state().setLocale(locale);
  await act(async () => root.render(h(InboxItemCard, { item: { ...item, status: 'RESOLVED' } })));
  expect(document.querySelector('h3')?.textContent).toBe(label);
});

it('never wakes for thumbnails, silently handles 204, refreshes an awake preview and revokes it', async () => {
  vi.useFakeTimers();
  const wake = vi.spyOn(api, 'wakeCloudComputer');
  const sleeping = { ...cloud, status: 'SLEEPING' };
  useAppStore.setState({ workspaces: [sleeping] });
  vi.spyOn(api, 'listWorkspaces').mockResolvedValue([sleeping]);
  const fetch = vi.fn().mockResolvedValueOnce(new Response(null, { status: 204 })).mockResolvedValueOnce(new Response('image'));
  vi.stubGlobal('fetch', fetch);
  const revoke = vi.fn();
  vi.stubGlobal('URL', class extends URL { static createObjectURL = () => 'blob:frame'; static revokeObjectURL = revoke; });
  await act(async () => root.render(h(ComputerTab, { bot, onPreview: vi.fn() })));
  expect(fetch).not.toHaveBeenCalled();
  await act(async () => state().setWorkspaces([cloud]));
  expect(fetch).toHaveBeenCalledWith('/v1/workspaces/w/desktop/thumbnail?bot_id=bot', expect.objectContaining({ cache: 'no-store' }));
  expect(document.querySelector('img')).toBeNull();
  await act(async () => vi.advanceTimersByTimeAsync(10000).then(() => {}));
  expect(document.querySelector('img')?.src).toBe('blob:frame');
  await act(async () => root.render(null));
  expect(revoke).toHaveBeenCalledWith('blob:frame');
  expect(wake).not.toHaveBeenCalled();
});

it.each([
  ['en-US', 'Computer', 'Action needed', 'Skip', 'REJECT', 'Skipped'],
  ['zh-CN', '电脑', '需要你操作', '我已完成', 'CONFIRM', '已完成'],
] as const)('shows a cold preview and settles the three-button takeover in %s', async (locale, computer, heading, label, decision, status) => {
  vi.useFakeTimers();
  await state().setLocale(locale);
  const thumbnail = vi.spyOn(api, 'desktopThumbnail').mockResolvedValue(null);
  const resolve = vi.spyOn(api, 'resolveInboxItem').mockResolvedValue();
  const card = { ...item, payload_json: { ...item.payload_json, reason: 'Take control: example.com' } };
  await act(async () => root.render(h(OpenComputer.Provider, { value: vi.fn() }, h(InboxItemCard, { item: card }))));
  const section = document.querySelector('section')!;
  expect(section.textContent).toContain(computer + heading + 'example.com');
  expect(section.textContent).not.toContain('Take control');
  expect(section.querySelector('[role=img]')).toBeTruthy();
  expect(section.querySelector('.lucide-laptop')).toBeTruthy();
  expect(section.querySelectorAll('button')).toHaveLength(3);
  expect(section.querySelector('button svg, [class*=triangle]')).toBeNull();
  expect(thumbnail).toHaveBeenCalledWith('w', 'bot', expect.any(AbortSignal));
  await act(async () => vi.advanceTimersByTimeAsync(10000));
  expect(thumbnail).toHaveBeenCalledTimes(2);
  await click(label);
  expect(resolve).toHaveBeenCalledWith('need', { decision });
  expect(state().inboxItems).toHaveLength(0);
  expect(state().settledTakeovers).toMatchObject([{ item_id: 'need', decision }]);
  expect(section.querySelector('h3')?.textContent).toBe(status);
  expect(section.querySelectorAll('button:disabled')).toHaveLength(3);
  await act(async () => vi.advanceTimersByTimeAsync(10000));
  expect(thumbnail).toHaveBeenCalledTimes(2);
});

it.each(['close', 'heartbeat failure', 'hand back', 'release', 'disconnect'])('wakes only on open, fences input and releases on %s', async scenario => {
  vi.useFakeTimers();
  const token = crypto.randomUUID();
  api.setBearerToken(token);
  useAppStore.setState({ workspaces: [{ ...cloud, status: 'SLEEPING' }] });
  const wake = vi.spyOn(api, 'wakeCloudComputer').mockResolvedValue(cloud);
  const resolve = vi.spyOn(api, 'resolveInboxItem').mockResolvedValue();
  vi.spyOn(api, 'desktopThumbnail').mockResolvedValue(null);
  const open = vi.fn();
  const onClose = vi.fn();
  const actions: string[] = [];
  const fetch = vi.fn(async (url: string, init: RequestInit) => {
    const body = JSON.parse(String(init.body));
    actions.push(body.action);
    if (scenario === 'heartbeat failure' && body.action === 'heartbeat') return new Response('{}', { status: 409 });
    return Response.json({ active: body.action !== 'release', holder_session_id: body.session_id, expires_at: new Date(Date.now() + 15000).toISOString(), url });
  });
  vi.stubGlobal('fetch', fetch);
  await act(async () => root.render(h(OpenComputer.Provider, { value: open }, h(InboxItemCard, { item }))));
  await click('Take over');
  expect(open).toHaveBeenCalledWith(item);
  const modal = () => h(ComputerWatchModal, { bot, workspaceId: 'w', onClose, takeover: scenario === 'hand back' ? item : undefined });
  await act(async () => root.render(modal()));
  expect(wake).toHaveBeenCalledOnce();
  expect(document.body.textContent).toContain('Connecting');
  const viewer = viewers[0];
  const url = new URL(viewer.url);
  const session_id = url.searchParams.get('session_id');
  expect(session_id).toBeTruthy();
  expect(url.pathname).toBe('/v1/workspaces/w/desktop/ws');
  expect(url.searchParams.get('bot_id')).toBe('bot');
  expect(viewer.url).not.toContain(token);
  expect(viewer.options.wsProtocols).toEqual(['bearer', token]);
  expect(viewer.viewOnly && viewer.scaleViewport).toBe(true);
  act(() => { viewer.dispatchEvent(new Event('connect')); });
  expect(document.body.textContent).toContain('Watching');
  await click('Take control');
  expect(fetch.mock.calls[0][0]).toBe('/v1/workspaces/w/desktop/control');
  expect(JSON.parse(String(fetch.mock.calls[0][1].body))).toEqual({ bot_id: 'bot', session_id, action: 'take' });
  expect(viewer.viewOnly).toBe(false);
  await act(async () => { await vi.advanceTimersByTimeAsync(5000); });
  if (scenario === 'hand back') {
    await click('Done & hand back');
    expect(resolve).toHaveBeenCalledWith('need', { decision: 'CONFIRM' });
    expect(resolve.mock.invocationCallOrder[0]).toBeGreaterThan(fetch.mock.invocationCallOrder[2]);
    expect(state().inboxItems).toHaveLength(0);
    expect(onClose).toHaveBeenCalledOnce();
  } else expect(resolve).not.toHaveBeenCalled();
  if (scenario === 'release') {
    await click('Release control');
    expect(document.body.textContent).toContain('Watching');
  }
  if (scenario === 'disconnect') act(() => { viewer.dispatchEvent(new Event('disconnect')); });
  if (scenario !== 'close') expect(viewer.viewOnly).toBe(true);
  await act(async () => root.render(null));
  expect(viewer.disconnect).toHaveBeenCalledOnce();
  expect(viewer.viewOnly).toBe(true);
  await vi.advanceTimersByTimeAsync(15000);
  expect(actions).toEqual(['take','heartbeat','release']);
  await act(async () => root.render(modal()));
  expect(new URL(viewers[1].url).searchParams.get('session_id')).not.toBe(session_id);
});


async function openViewer() {
  await act(async () => root.render(h(ComputerWatchModal, { bot, workspaceId: 'w', onClose: vi.fn() })));
  act(() => { viewers[0].dispatchEvent(new Event('connect')); });
}

it('blocks native desktop menus while delivering right-button events to the viewer canvas', async () => {
  await openViewer();
  const { screen } = viewers[0];
  const canvas = screen.appendChild(document.createElement('canvas'));
  const received: [string, number][] = [];
  for (const type of ['pointerdown', 'mousedown', 'mouseup'] as const) {
    canvas.addEventListener(type, e => received.push([e.type, e.buttons]));
    canvas.dispatchEvent(new MouseEvent(type, { bubbles: true, button: 2, buttons: type === 'mouseup' ? 0 : 2 }));
  }
  expect(received).toEqual([['pointerdown', 2], ['mousedown', 2], ['mouseup', 0]]);
  canvas.addEventListener('contextmenu', e => e.stopPropagation());
  for (const target of [screen.parentElement!, screen, canvas]) {
    const event = new MouseEvent('contextmenu', { bubbles: true, cancelable: true });
    target.dispatchEvent(event);
    expect(event.defaultPrevented).toBe(true);
  }
});

it('blocks retake until heartbeat recovery release has settled', async () => {
  vi.useFakeTimers();
  let finish!: () => void;
  const pending = new Promise<void>(resolve => { finish = resolve; });
  let holder = '';
  const control = vi.spyOn(api, 'desktopControl').mockImplementation(async (_, _bot, id, action) => {
    if (action === 'heartbeat') throw new APIError(409, {});
    if (action === 'release') await pending;
    holder = action === 'release' ? '' : id;
    return { active: !!holder, holder_session_id: holder, expires_at: '' };
  });
  await openViewer();
  await click('Take control');
  await act(async () => { await vi.advanceTimersByTimeAsync(5000); });
  expect(viewers[0].viewOnly).toBe(true);
  expect(button('Take control')?.disabled).toBe(true);
  await click('Take control');
  expect(control.mock.calls.map(c => c[3])).toEqual(['take', 'heartbeat', 'release']);
  await act(async () => finish());
  await click('Take control');
  expect(holder).toBe(control.mock.calls[0][2]);
  expect(viewers[0].viewOnly).toBe(false);
});

it.each(['take', 'release', 'heartbeat', 'BFCache'])('reconnects with a fresh watching session after %s timeout or restore', async scenario => {
  vi.useFakeTimers();
  const control = vi.spyOn(api, 'desktopControl').mockImplementation(async (_, _bot, id, action) => {
    if (action === scenario) throw new DOMException('timeout', 'TimeoutError');
    return { active: action !== 'release', holder_session_id: id, expires_at: '' };
  });
  await openViewer();
  await click('Take control');
  if (scenario === 'release') await click('Release control');
  if (scenario === 'heartbeat') await act(async () => { await vi.advanceTimersByTimeAsync(5000); });
  if (scenario === 'BFCache') {
    act(() => { window.dispatchEvent(new PageTransitionEvent('pageshow')); });
    expect(viewers).toHaveLength(1);
    act(() => { window.dispatchEvent(new PageTransitionEvent('pagehide', { persisted: true })); });
    await act(async () => { window.dispatchEvent(new PageTransitionEvent('pageshow', { persisted: true })); });
  }
  expect(viewers[0].disconnect).toHaveBeenCalledOnce();
  expect(viewers[0].viewOnly).toBe(true);
  expect(viewers).toHaveLength(2);
  const id = new URL(viewers[1].url).searchParams.get('session_id');
  expect(id).not.toBe(control.mock.calls[0][2]);
  act(() => { viewers[1].dispatchEvent(new Event('connect')); });
  expect(viewers[1].viewOnly).toBe(true);
  expect(button('Take control')?.disabled).toBe(false);
  if (scenario !== 'take') {
    await click('Take control');
    expect(control).toHaveBeenLastCalledWith('w', 'bot', id, 'take');
  }
});

it('keeps watching on a busy lease and releases a late grant after close', async () => {
  type Lease = Awaited<ReturnType<typeof api.desktopControl>>;
  let grant!: (lease: Lease) => void;
  const pending = new Promise<Lease>(resolve => { grant = resolve; });
  const control = vi.spyOn(api, 'desktopControl')
    .mockResolvedValueOnce({ active: true, holder_session_id: 'someone-else', expires_at: '' })
    .mockImplementationOnce(() => pending)
    .mockResolvedValue({ active: false, holder_session_id: '', expires_at: '' });
  await act(async () => root.render(h(ComputerWatchModal, { bot, workspaceId: 'w', onClose: vi.fn() })));
  const viewer = viewers[0];
  act(() => { viewer.dispatchEvent(new Event('connect')); });
  await click('Take control');
  expect(viewer.viewOnly).toBe(true);
  await click('Take control');
  await act(async () => root.render(null));
  const id = control.mock.calls[1][2];
  await act(async () => grant({ active: true, holder_session_id: id, expires_at: '' }));
  expect(control).toHaveBeenLastCalledWith('w', 'bot', id, 'release');
  expect(viewer.focus).not.toHaveBeenCalled();
});


it.each(['assistant', 'user'] as const)('animates a new %s reaction once, never on history mount', async role => {
  const animate = vi.fn();
  Object.defineProperty(HTMLElement.prototype, 'animate', { configurable: true, value: animate });
  const reaction = { user_id: 'me', active: true, message_id: '1', emoji: '👍' };
  function bubble(added: boolean) {
    const message = { id: 'm', seq: 1, role, message_id: '1', content: 'hello',
      reactions: added ? [reaction, { ...reaction, emoji: '😀' }] : [reaction] };
    return h(MessageBubble, { message, threadId: 't', streaming: false, entering: false,
      group: messageGrouping([message])[0], onQuote: vi.fn(), onLongPress: vi.fn() });
  }
  try {
    await act(async () => root.render(bubble(false)));
    const pills = document.querySelector('.message-bubble .reaction-pill')!.parentElement!;
    expect(pills.classList.contains(role === 'user' ? '-left-4' : '-right-4')).toBe(true);
    expect(animate).not.toHaveBeenCalled();
    await act(async () => root.render(bubble(true)));
    await act(async () => root.render(bubble(true)));
    expect(animate).toHaveBeenCalledOnce();
  } finally { Reflect.deleteProperty(HTMLElement.prototype, 'animate'); }
});
