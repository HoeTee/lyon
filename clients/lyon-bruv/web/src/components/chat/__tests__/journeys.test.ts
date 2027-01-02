// @vitest-environment jsdom
import { act, createElement as h, type ReactElement } from 'react';
import { createRoot, type Root } from 'react-dom/client';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { api } from '../../../api/client';
import { toast } from 'sonner';
import * as streams from '../../../sse/stream';
import * as audio from '../../../utils/audioOutput';
import * as store from '../../../state/store';
import * as realtime from '../../../utils/realtimeVoice';
import type { Bot, BotBundleView, InboxItem, VoiceCall } from '../../../api/types';
import { createEmptyThreadProjection, refreshInbox, setReplyTarget, useAppStore } from '../../../state/store';
import { RafDeltaBatcher } from '../../../state/rafBatcher';
import { enqueueDelta, navigateAssistant, VoiceCallHistory, WorkbenchView } from '../../../views/WorkbenchView';
import { NeedsYouModal } from '../../../views/NeedsYouModal';
import { CreateAssistantModal } from '../../../views/CreateAssistantModal';
import { FullscreenFileViewer } from '../../../views/FullscreenFileViewer';
import { SettingsModal } from '../../../views/SettingsModal';
import { PointSettings } from '../../../views/settings/PointSettings';
import { desktop, isDesktop, pointFile } from '../../../bridge/desktop';
import { Audio as WireAudio } from '../../../utils/__tests__/voiceWire';
import { PermissionsSettings } from '../../../views/settings/PermissionsSettings';
import { vaultItems } from '../../../views/settings/settingsHelpers';
import { FloatingTaskBar } from '../FloatingTaskBar';
import { Library } from '../../drawer/Library';
import { CaptureBadge, captureFile } from '../PointAndChat';
import { Composer } from '../Composer';
import { MessageStream } from '../MessageStream';
import { ArtifactCard, InboxItemCard } from '../InteractiveCards';
import { mentionQueryAt, mentions, NavigatePeer } from '../mentions';

vi.mock('@tanstack/react-virtual', () => ({
  useVirtualizer: ({ count, getItemKey }: { count: number; getItemKey: (index: number) => string }) => ({
    getTotalSize: () => count * 96, scrollToEnd: vi.fn(),
    getVirtualItems: () => Array.from({ length: count }, (_, index) => ({ index, key: getItemKey(index), start: index * 96 })),
  }),
}));
const state = useAppStore.getState;
const bot: Bot = { bot_id: 'a', thread_id: 'chat', main_thread_id: 'chat', slug: 'demo', hidden: false,
  user_id: 'user', session_id: 's', lifecycle_status: 'ACTIVE', created_at: '', is_primary: true };
const club = { ...bot, bot_id: 'b', main_thread_id: 'other', is_primary: false, slug: 'club', profile_json: { display_name: 'AI 俱乐部' } };
let host: HTMLDivElement, root: Root;
const render = async (node: ReactElement) => { await act(async () => root.render(node)); };
const button = (label: string) => Array.from(host.querySelectorAll('button')).find(b => b.textContent === label || b.title === label)!;
const click = async (label: string) => { await act(async () => button(label).click()); };
const input = (el: HTMLInputElement | HTMLTextAreaElement | HTMLSelectElement, text: string) => act(() => {
  Object.getOwnPropertyDescriptor(Object.getPrototypeOf(el), 'value')!.set!.call(el, text);
  el.dispatchEvent(new Event(el instanceof HTMLSelectElement ? 'change' : 'input', { bubbles: true }));
});
const editor = () => host.querySelector('textarea')!;
const key = (key: string) => act(() => { editor().dispatchEvent(new KeyboardEvent('keydown', { key, bubbles: true, cancelable: true })); });
function composer() {
  const thread = state().threads.chat;
  return h(Composer, { bot, threadId: 'chat', activeTurnId: thread?.activeTurnId ?? null, activeTurnRevision: thread?.activeTurnRevision ?? 0,
    activeTurnStatus: thread?.activeTurnStatus ?? 'IDLE', onOpenVoiceSession: vi.fn(), voiceSessionOpen: false });
}
beforeEach(() => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true);
  vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} });
  vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener() {}, removeEventListener() {} }));
  state().resetSessionState();
  state().setLocale('en-US');
  state().setBots([bot, club]);
  host = document.body.appendChild(document.createElement('div'));
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  api.setBearerToken(null);
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

it('steers the acknowledged turn with Send and shows no Stop control', async () => {
  vi.spyOn(api, 'submitTurn').mockResolvedValue({ turn_id: 'id', thread_id: 'chat', status: 'QUEUED', cursor: 0 });
  const control = vi.spyOn(api, 'controlTurn').mockImplementation(async (thread_id, turn_id, { kind }) => ({
    thread_id, turn_id, status: kind === 'CANCEL' ? 'CANCELLED' : 'RUNNING', kind, revision: 3, serial: 1,
  }));
  await render(composer());
  input(editor(), 'go');
  await click('Send');
  await render(composer());
  expect(button('Stop')).toBeUndefined();
  input(editor(), 'adjust');
  await click('Send');
  await render(h(FloatingTaskBar, { bot, thread: { ...state().threads.chat, activeTurnStatus: 'RUNNING' } }));
  expect(button('Stop')).toBeUndefined();
  expect(control).toHaveBeenNthCalledWith(1, 'chat', 'id', expect.objectContaining({ kind: 'STEER', text: 'adjust' }));
  expect(control).toHaveBeenCalledOnce();
});

it.each(['RUNNING', 'WAITING', 'PAUSED', 'QUEUED'] as const)('echoes repeated %s steers before HTTP without disturbing the stream', async activeTurnStatus => {
  const thread = { ...createEmptyThreadProjection('chat'), activeTurnStatus, activeTurnId: 'turn',
    activeTurnRevision: 4, deltaCursor: '9-1', streamingText: 'partial' };
  useAppStore.setState({ threads: { chat: thread } });
  const control = vi.spyOn(api, 'controlTurn').mockImplementation(() => new Promise(() => {}));
  await render(composer());
  expect(editor().disabled).toBe(false);
  await click('More actions');
  expect(button('Attach files')).toBeTruthy();
  await click('More actions');
  const slot = host.querySelector('[aria-label="Start voice chat"]');
  expect(slot?.querySelector('.lucide-audio-lines')).toBeTruthy();
  for (let i = 1; i <= 2; i++) {
    input(editor(), 'same');
    expect(button('Send')).toBe(slot);
    expect(slot?.querySelector('.lucide-arrow-up')).toBeTruthy();
    expect(host.querySelector('.lucide-mic')).toBeTruthy();
    key('Enter');
    expect(editor().value).toBe('');
    expect(state().threads.chat.messages).toHaveLength(i);
  }
  const [a, b] = control.mock.calls.map(call => call[2].requestId);
  expect(a).toBeTruthy();
  expect(a).not.toBe(b);
  expect(state().threads.chat).toMatchObject({ activeTurnRevision: 4, deltaCursor: '9-1', streamingText: 'partial',
    messages: [{ request_id: a, optimistic: true }, { request_id: b, optimistic: true }] });
  state().applyPlane2Durable({ thread_id: 'chat', turn_id: 'turn', seq: 12, kind: 'user_message', payload: { request_id: b, content: 'same' } });
  expect(state().threads.chat.messages.find(m => m.optimistic)?.request_id).toBe(a);
  state().hydrateThreadHistory('chat', [a, b].map((request_id, i) => ({ role: 'user', content: 'same', seq: 11 + i, request_id })), 0);
  state().applyPlane2Durable({ thread_id: 'chat', turn_id: 'turn', seq: 12, kind: 'user_message', payload: { client_request_id: b, content: 'same' } });
  expect(state().threads.chat.messages.map(m => m.request_id)).toEqual([a, b]);
});

it('preserves distinct durable steers sharing a legacy turn request ID across SSE and history', () => {
  const rows = [1, 2, 3].map(seq => ({ seq, role: 'user', content: `input ${seq}`, request_id: 'legacy' }));
  for (const payload of rows.slice(0, 2)) {
    state().applyPlane2Durable({ thread_id: 'chat', turn_id: 'turn', seq: payload.seq, kind: 'user_message', payload });
  }
  expect(state().threads.chat.messages.map(m => m.seq)).toEqual([1, 2]);
  state().hydrateThreadHistory('chat', rows, 0);
  expect(state().threads.chat.messages.map(m => m.seq)).toEqual([1, 2, 3]);
});

it.each(['reply', 'steer'])('keeps a newer quote draft intact when an earlier %s fails', async kind => {
  state().applyPlane2Durable({ seq: 1, kind: 'turn.started', thread_id: 'chat', turn_id: 't', payload: {} });
  const target = { threadId: 'chat', messageId: 'new', excerpt: 'new quote' };
  let fail!: () => void;
  const pending = new Promise<never>((_, reject) => { fail = () => reject(new Error('offline')); });
  if (kind === 'reply') {
    setReplyTarget('chat', { ...target, messageId: 'old' });
    vi.spyOn(api, 'submitTurn').mockReturnValue(pending);
  } else vi.spyOn(api, 'controlTurn').mockReturnValue(pending);
  await render(composer());
  input(editor(), 'first');
  key('Enter');
  act(() => setReplyTarget('chat', target));
  input(editor(), 'second');
  await act(async () => fail());
  expect(editor().value).toBe('second');
  expect(state().threads.chat.replyTarget).toEqual(target);
});

it('reuses the steer request ID when the turn finishes before control arrives', async () => {
  state().applyPlane2Durable({ seq: 1, kind: 'turn.started', thread_id: 'chat', turn_id: 't', payload: {} });
  const control = vi.spyOn(api, 'controlTurn').mockRejectedValue({ status: 409 });
  vi.spyOn(api, 'getThreadSnapshot').mockResolvedValue({ thread_id: 'chat', session_id: 's', turn_id: 't',
    status: 'SUCCEEDED', applied_seq: 2, last_seq: 2, delta_cursor: '0-0' });
  const history = vi.spyOn(api, 'getThreadHistory').mockImplementation(async () => {
    expect(state().threads.chat.appliedSeq).toBe(1);
    return { thread_id: 'chat', next_before_seq: 0, items: [{ seq: 2, role: 'assistant', content: 'final' }] };
  });
  const submit = vi.spyOn(api, 'submitTurn').mockResolvedValue({ turn_id: 'new', thread_id: 'chat', status: 'QUEUED', cursor: 2 });
  await render(composer());
  input(editor(), 'next');
  await click('Send');
  expect(history).toHaveBeenCalledBefore(submit);
  expect(submit.mock.calls[0][1]).toMatchObject({ text: 'next', requestId: control.mock.calls[0][2].requestId });
  expect(state().threads.chat.messages).toMatchObject([{ content: 'final' }, { content: 'next', turnId: 'new' }]);
});

it('keeps the original takeover before the steer through cancellation and history replay', async () => {
  const item: InboxItem = { kind: 'DESKTOP_TAKEOVER', item_id: 'need', status: 'OPEN', title: 'Sign in', priority: 0,
    created_at: '2026-01-01T01:00:00Z', thread_id: 'chat', session_id: 's', user_id: 'u', bot_id: 'a', payload_json: {} };
  state().setInboxItems([item]);
  state().hydrateThreadHistory('chat', [{ seq: 1, role: 'user', content: 'initial', created_at: '2026-01-01T00:59:00Z' }], 0);
  state().applyPlane2Durable({ seq: 2, kind: 'turn.waiting', thread_id: 'chat', turn_id: 't', payload: {} });
  vi.spyOn(Date.prototype, 'toISOString').mockReturnValueOnce(item.created_at);
  state().appendOptimisticUserMessage('chat', 'redirect', 't', undefined, undefined, { id: 'steer', preserveTurn: true });
  const stream = () => h(MessageStream, { bot, thread: state().threads.chat, threadInboxItems: [...state().inboxItems, ...state().settledTakeovers],
    onLoadOlder: vi.fn(), onStarterClick: vi.fn(), onLongPress: vi.fn(), onQuote: vi.fn() });
  await render(stream());
  expect(host.textContent).toMatch(/initial.*Action needed.*redirect/);
  expect(host.textContent).not.toContain('Waiting for your confirmation');
  const card = host.querySelector('section');
  state().applyPlane1Event({ feed_seq: 3, kind: 'inbox.cancelled', payload: { item_id: 'need' } });
  await render(stream());
  expect(host.textContent).toMatch(/initial.*Skipped.*redirect/);
  state().hydrateThreadHistory('chat', [{ seq: 3, role: 'user', content: 'redirect', client_request_id: 'steer', created_at: item.created_at }], 0);
  await render(stream());
  expect(host.querySelector('section')).toBe(card);
  expect(host.textContent).toMatch(/initial.*Skipped.*redirect/);
  expect(card?.querySelectorAll('button:disabled')).toHaveLength(3);
});

it('sends the optimistic ID on the control wire and leaves later edits intact on failure', async () => {
  state().applyPlane2Durable({ seq: 1, kind: 'turn.started', thread_id: 'chat', turn_id: 't', payload: {} });
  let fail!: () => void;
  const fetch = vi.fn((_url: string, _init: RequestInit) => new Promise<Response>(resolve => {
    fail = () => resolve(Response.json({ message: 'offline' }, { status: 503 }));
  }));
  vi.stubGlobal('fetch', fetch);
  await render(composer());
  input(editor(), 'first');
  key('Enter');
  const id = state().threads.chat.messages[0].request_id;
  expect(JSON.parse(String(fetch.mock.calls[0][1].body))).toMatchObject({ kind: 'STEER', text: 'first', request_id: id });
  input(editor(), 'second');
  await act(async () => fail());
  expect(editor().value).toBe('first\nsecond');
  expect(state().threads.chat.messages).toHaveLength(0);
});

it('drops duplicate and stale chunks and clears both pending buffers on retry', () => {
  const batch = new RafDeltaBatcher((id, chunk) => state().flushStreamingDelta(id, chunk.text, chunk.thinking));
  function send(id: number, kind: string, text = '', turn_id = 't') {
    enqueueDelta(batch, 'chat', { kind, delta_id: `${id}-0`, text, turn_id });
  }
  send(1, 'assistant.text.delta', 'old');
  batch.flushNow();
  send(2, 'assistant.thinking.delta', 'thinking');
  send(3, 'assistant.text.delta', 'pending');
  send(4, 'draft.reset');
  send(5, 'assistant.text.delta', 'new');
  send(5, 'assistant.text.delta', 'new');
  send(6, 'draft.reset', '', 'other');
  batch.flushNow();
  expect(state().threads.chat).toMatchObject({ streamingText: 'new', streamingThinking: '', deltaCursor: '5-0' });
});

it.each(['@', 'word @', 'line\n@', '请转告@', '请转告@俱乐部'])('triggers at %s', text => {
  expect(mentionQueryAt(text, text.length)?.start).toBe(text.indexOf('@'));
});

it('ignores email, double @, partial names and ambiguous display names', () => {
  for (const text of ['a@club', '请转告@@club']) expect(mentionQueryAt(text, text.length)).toBeNull();
  expect(mentions('a@club @@club @clubhouse @AI 俱乐部', [club, { ...club, bot_id: 'c', slug: 'other' }])).toEqual([]);
});

it('defers IME, excludes self, supports two atomic tokens and sends canonical UTF-16 spans', async () => {
  const submit = vi.spyOn(api, 'submitTurn').mockResolvedValue({ turn_id: 'id', thread_id: 'chat', status: 'QUEUED', cursor: 1 });
  await render(composer());
  act(() => { editor().dispatchEvent(new CompositionEvent('compositionstart', { bubbles: true })); });
  input(editor(), '请转告@');
  expect(host.querySelector('[role=listbox]')).toBeNull();
  await act(async () => { editor().dispatchEvent(new CompositionEvent('compositionend', { bubbles: true })); });
  expect(host.querySelectorAll('[role=option]')).toHaveLength(1);
  expect(host.querySelector('[role=option]')?.textContent).toBe('AI 俱乐部Bot');
  key('Enter');
  expect(host.querySelector('[data-mention=b]')?.textContent).toBe('AI 俱乐部');
  input(editor(), editor().value + '@俱乐');
  key('Enter');
  expect(host.querySelectorAll('[data-mention]')).toHaveLength(2);
  editor().setSelectionRange(editor().value.length - 1, editor().value.length - 1);
  key('ArrowLeft');
  expect(editor().selectionStart).toBe(11);
  key('Delete');
  expect(host.querySelectorAll('[data-mention]')).toHaveLength(1);
  input(editor(), editor().value.trimEnd() + ' @');
  key('Enter');
  await click('Send');
  expect(submit.mock.calls[0][1]).toMatchObject({ text: '请转告@club @club', options: { mentions: [
    { bot_id: 'b', slug: 'club', start: 3, end: 8 }, { bot_id: 'b', slug: 'club', start: 9, end: 14 },
  ] } });
});

it('keeps Retry visible when a failed snapshot precedes the acknowledgement history', async () => {
  state().applyThreadSnapshot('chat', { thread_id: 'chat', session_id: 's', status: 'FAILED', turn_id: 't',
    applied_seq: 2, last_seq: 2, delta_cursor: '0-0' });
  expect(state().threads.chat.messages).toMatchObject([{ failure: 'failed' }]);
  state().hydrateThreadHistory('chat', [
    { seq: 1, role: 'user', content: 'check this', turn_id: 't' },
    { seq: 2, role: 'assistant', content: 'Checking now', turn_id: 't' },
  ], 0);
  const thread = state().threads.chat;
  expect(thread.lastFinishedTurn).toEqual({ id: 't', reply: null });
  const retry = vi.fn();
  await render(h(MessageStream, { bot, thread, threadInboxItems: [],
    onLoadOlder: vi.fn(), onStarterClick: retry, onLongPress: vi.fn(), onQuote: vi.fn() }));
  expect(host.textContent).toContain('Checking now');
  expect(host.querySelector('[role=alert]')?.textContent).toContain('Reply failed');
  await click('Retry');
  expect(retry).toHaveBeenCalledWith('check this', undefined);
});

it('retries the original quoted prompt after reopening a failed turn', async () => {
  const reply_to = { message_id: '9007199254740993', excerpt: 'quoted text' };
  state().hydrateThreadHistory('chat', [{ seq: 2, role: 'user', content: 'answer', turn_id: 't', reply_to }], 0);
  state().applyThreadSnapshot('chat', { thread_id: 'chat', session_id: 's', status: 'FAILED', turn_id: 't',
    applied_seq: 2, last_seq: 3, delta_cursor: '0-0' });
  state().applyPlane2Durable({ seq: 3, thread_id: 'chat', turn_id: 't', kind: 'turn.failed', payload: { reason: 'timeout' } });
  const retry = vi.fn();
  await render(h(MessageStream, { bot, thread: state().threads.chat, threadInboxItems: [],
    onLoadOlder: vi.fn(), onStarterClick: retry, onLongPress: vi.fn(), onQuote: vi.fn() }));
  expect(host.querySelector('[role=alert]')?.textContent).toContain('timeout');
  await click('Retry');
  expect(retry).toHaveBeenCalledWith('answer', reply_to);
});

it('shows only assistant replies for completed tools and skips tool-only rows', async () => {
  const thread = createEmptyThreadProjection('chat');
  const tool = { stepId: '1', toolName: 'exec', status: 'completed' as const, durationMs: 8600 };
  const reply = { role: 'assistant' as const, tools: [tool] };
  thread.messages = [
    { ...reply, id: '1', seq: 1, content: 'First' },
    { ...reply, id: '2', seq: 2, content: '  ' },
    { ...reply, id: '3', seq: 3, content: 'Last', tools: [tool, { ...tool, stepId: '2' }] },
    { ...reply, id: '4', seq: 4, content: '', failed: true },
  ];
  await render(h(MessageStream, { bot, thread, threadInboxItems: [],
    onLoadOlder: vi.fn(), onStarterClick: vi.fn(), onLongPress: vi.fn(), onQuote: vi.fn() }));
  expect([...host.querySelectorAll('.message-bubble')].map(el => el.textContent?.trim())).toEqual(['First', 'Last', 'Reply interrupted']);
  expect(host.querySelectorAll('[data-index]')).toHaveLength(3);
  expect(host.querySelector('button[aria-expanded]:not([title]), .lucide-chevron-right, .lucide-check')).toBeNull();
});

it('opens the narrow message action sheet from a focusable button', async () => {
  state().hydrateThreadHistory('chat', [{ seq: 1, role: 'assistant', content: 'answer' }], 0);
  const open = vi.fn();
  await render(h(MessageStream, { bot, thread: state().threads.chat, threadInboxItems: [],
    onLoadOlder: vi.fn(), onStarterClick: vi.fn(), onLongPress: open, onQuote: vi.fn() }));
  const trigger = host.querySelector<HTMLButtonElement>('.message-bubble button[aria-haspopup="dialog"]')!;
  trigger.focus();
  expect(document.activeElement).toBe(trigger);
  expect(trigger.getAttribute('aria-label')).toBe('More');
  trigger.click();
  expect(open).toHaveBeenCalledWith(expect.objectContaining({ text: 'answer', reply: expect.any(Function), react: expect.any(Function) }));
});

it('renders clickable mentions in both bubbles, skips links/code and keeps centered relay rows body-free', async () => {
  state().hydrateThreadHistory('chat', [
    { seq: 1, role: 'user', content: '请转告@club' },
    { seq: 2, role: 'bot', kind: 'message_to_bot', peer_bot_id: 'b', delivery_id: 'out', content: 'PRIVATE' },
    { seq: 3, role: 'assistant', content: '@AI 俱乐部 `@club` [@club][ref]\n\n[ref]: https://example.org\n\n    @club' },
  ], 0);
  state().applyPlane2Durable({ seq: 4, thread_id: 'chat', kind: 'message_from_bot', payload: { peer_bot_id: 'b', delivery_id: 'in', content: 'PRIVATE' } });
  const select = vi.fn();
  await render(h(NavigatePeer.Provider, { value: select }, h(MessageStream, { bot, thread: state().threads.chat, threadInboxItems: [],
    onLoadOlder: vi.fn(), onStarterClick: vi.fn(), onLongPress: vi.fn(), onQuote: vi.fn() })));
  expect(host.textContent).not.toContain('PRIVATE');
  expect(host.querySelectorAll('.message-bubble')).toHaveLength(2);
  const peers = Array.from(host.querySelectorAll<HTMLButtonElement>('button[title="AI 俱乐部"]'));
  expect(peers).toHaveLength(4);
  for (const peer of peers) peer.click();
  expect(select).toHaveBeenCalledTimes(4);
  expect(select).toHaveBeenCalledWith(club);
  expect(peers[1].parentElement?.textContent).toContain('Messaged');
  expect(peers[3].parentElement?.textContent).toContain('Message from');
  expect(peers[1].parentElement?.className).toContain('justify-center');
  expect(host.querySelector('a')?.textContent).toBe('@club');
  expect(host.querySelectorAll('code button, a button')).toHaveLength(0);
});

it.each(['APPROVAL', 'QUESTION', 'MCP_TRUST'])('hydrates live %s before decisions and clears cancelled items', async kind => {
  const item = { item_id: 'i', kind, status: 'OPEN', thread_id: 'chat', turn_id: 't', title: 'Review',
    payload_json: { args: { command: 'echo check' }, question: 'Which one?', options: ['Choice'], config_sha256: 'digest' } } as unknown as InboxItem;
  const resolve = vi.spyOn(api, 'resolveInboxItem').mockResolvedValue();
  const fetch = vi.fn().mockResolvedValue(Response.json(item));
  vi.stubGlobal('fetch', fetch);
  state().applyPlane1Event({ feed_seq: 3, kind: 'inbox.opened', payload: { item_id: 'i', item_kind: kind } });
  const summary = state().inboxItems[0];
  expect(summary).toMatchObject({ hydration: 'pending', kind });
  await render(h(InboxItemCard, { item: summary }));
  expect(host.querySelector('button')).toBeNull();
  expect(fetch).toHaveBeenCalledWith('/v1/inbox/i', expect.objectContaining({ method: 'GET' }));
  await render(h(InboxItemCard, { item: state().inboxItems[0] }));
  if (kind === 'APPROVAL') expect(host.querySelector('code')?.textContent).toBe('echo check');
  if (kind === 'QUESTION') expect(host.textContent).toContain('Which one?');
  if (kind === 'MCP_TRUST') {
    await click('Trust & enable');
    expect(resolve).toHaveBeenCalledWith('i', { decision: 'TRUST', config_sha256: 'digest' });
  }
  state().applyPlane2Durable({ thread_id: 'chat', turn_id: 't', seq: 5, kind: 'turn.cancelled', payload: {} });
  expect(state().inboxItems).toHaveLength(0);
});

it('normalizes rel_path, falls back to requested path and tolerates a missing viewer path', async () => {
  vi.stubGlobal('fetch', vi.fn().mockResolvedValueOnce(Response.json({ rel_path: 'doc.md', content: '**ok**' }))
    .mockResolvedValueOnce(Response.json({ content: 'text' })));
  const file = await api.readWorkspaceFile('ws', 'requested.md');
  expect(file.path).toBe('doc.md');
  expect((await api.readWorkspaceFile('ws', 'requested.md')).path).toBe('requested.md');
  state().setFullscreenFile(file);
  await render(h(FullscreenFileViewer));
  expect(host.querySelector('strong')?.textContent).toBe('ok');
  act(() => state().setFullscreenFile({ path: undefined as unknown as string, content: 'visible' }));
  expect(host.textContent).toContain('visible');
});

it('loads bearer-only image previews through authenticated fetch and revokes the Blob', async () => {
  api.setBearerToken('fixture');
  const fetch = vi.fn().mockResolvedValue(new Response('image'));
  vi.stubGlobal('fetch', fetch);
  const revoke = vi.fn();
  vi.stubGlobal('URL', class extends URL { static createObjectURL = () => 'blob:preview'; static revokeObjectURL = revoke; });
  await render(h(ArtifactCard, { artifact: { artifactId: 'file', filename: 'file.png', mimeType: 'image/png' } }));
  await act(async () => host.querySelector('button')!.click());
  expect(fetch.mock.calls[0][1].headers.Authorization).toBe('Bearer fixture');
  expect(host.querySelector('img')?.src).toBe('blob:preview');
  expect(host.innerHTML).not.toContain('fixture');
  await act(async () => host.querySelector('button')!.click());
  expect(revoke).toHaveBeenCalledWith('blob:preview');
});

it('mounts inherited servers without a rules map, then reloads authoritative permissions', async () => {
  const server = { id: 'mcp:s', kind: 'mcp', display_name: 's', enabled: true, tool_names: ['read'], tool_permissions: {} } as BotBundleView;
  vi.spyOn(api, 'getBotBundles').mockResolvedValueOnce({ bot_id: 'a', mounted: [{ ...server, inherited: true }], available: [] })
    .mockResolvedValue({ bot_id: 'a', mounted: [{ ...server, tool_permissions: { read: 'DENY' } }], available: [] });
  const fetch = vi.fn().mockResolvedValue(Response.json({ enabled: true }));
  vi.stubGlobal('fetch', fetch);
  await render(h(PermissionsSettings, { zh: false }));
  expect(button('Add rule')).toBeUndefined();
  await click('Mount directly to edit rules');
  expect(fetch.mock.calls[0][0]).toBe('/v1/bots/a/mcp/s');
  expect(JSON.parse(fetch.mock.calls[0][1].body)).toEqual({ enabled: true });
  expect(host.textContent).toContain('Always deny');
  expect(button('Add rule')).toBeTruthy();
});

it('edits the first rule and removes the final rule with an explicit empty map', async () => {
  const server = { id: 'mcp:server', kind: 'mcp', display_name: 's', enabled: true, tool_names: ['read'], tool_permissions: {} } as BotBundleView;
  vi.spyOn(api, 'getBotBundles').mockImplementation(async () => ({ bot_id: 'a', mounted: [server], available: [] }));
  const put = vi.spyOn(api, 'upsertBotMcpBinding').mockImplementation(async (bot_id, server_id, body) => {
    server.tool_permissions = body.tool_permissions;
    return { bot_id, server_id, ...body };
  });
  await render(h(PermissionsSettings, { zh: false }));
  await click('Add rule');
  input(host.querySelector('select[aria-label=Tool]')!, 'read');
  await click('Save');
  await click('Edit');
  input(host.querySelector('select[aria-label=Permission]')!, 'DENY');
  await click('Save');
  await click('Remove');
  expect(put.mock.calls.map(c => c[2].tool_permissions)).toEqual([{ read: 'ASK' }, { read: 'DENY' }, {}]);
});

it.each([['Confirm completed', 'COMPLETED'], ['Mark failed & unblock', 'FAILED']])('lets an owner reconcile from page two: %s', async (label, outcome) => {
  const items = Array.from({ length: 50 }, (_, i) => ({ item_id: String(i), status: 'OPEN', kind: 'QUESTION' }));
  const step = { item_id: '50', status: 'OPEN', item_kind: 'UNKNOWN_RECONCILE', thread_id: 't/1',
    payload_json: { step_id: 's/1', tool_name: 'write_file', probes: 8 } };
  const fetch = vi.fn().mockResolvedValueOnce(Response.json({ items, next_cursor: 'a+/=' }))
    .mockResolvedValueOnce(Response.json({ items: [items[49], step] }))
    .mockResolvedValueOnce(Response.json({ outcome })).mockResolvedValueOnce(Response.json({ items: [] }));
  vi.stubGlobal('fetch', fetch);
  const bots = vi.spyOn(api, 'listBots').mockResolvedValue([bot]);
  await refreshInbox();
  state().setNeedsYouOpen(true);
  await render(h(NeedsYouModal));
  await click('Load more');
  expect(fetch.mock.calls[1][0]).toBe('/v1/inbox?status=OPEN&cursor=a%2B%2F%3D');
  expect(state().inboxItems).toHaveLength(51);
  expect(button('Load more')).toBeUndefined();
  expect(host.textContent).toMatch(/s\/1.*write_file.*Checks: 8/);
  await click(label);
  expect(fetch.mock.calls[2][0]).toBe('/v1/threads/t%2F1/steps/s%2F1/reconcile');
  expect(fetch.mock.calls[2][1].method).toBe('POST');
  expect(JSON.parse(fetch.mock.calls[2][1].body)).toEqual({ outcome, request_id: expect.any(String) });
  expect(bots).toHaveBeenCalledOnce();
  expect(state().inboxItems).toHaveLength(0);
});

async function contextMenu(target: Element, clientX = 140, clientY = 100, pointerType?: string) {
  const event = new MouseEvent('contextmenu', { bubbles: true, cancelable: true, button: 2, clientX, clientY });
  if (pointerType) Object.defineProperty(event, 'pointerType', { value: pointerType });
  await act(async () => { target.dispatchEvent(event); });
  return event.defaultPrevented;
}

async function renderContextChat() {
  vi.stubGlobal('innerWidth', 1440);
  vi.stubGlobal('fetch', vi.fn(async () => Response.json({ items: [], calls: [] })));
  vi.spyOn(api, 'listSessions').mockResolvedValue([{ session_id: 's', status: 'OPEN', user_id: 'user', created_at: '', last_feed_seq: 0 }]);
  vi.spyOn(api, 'listBots').mockResolvedValue([bot]);
  vi.spyOn(api, 'getThreadSnapshot').mockImplementation(() => new Promise(() => {}));
  state().setBots([bot]);
  state().hydrateThreadHistory('chat', [
    { role: 'user', seq: 1, content: 'hello' },
    { role: 'assistant', seq: 2, content: '[docs](https://example.org) answer', request_id: 'answer-id' },
  ], 0);
  await render(h(WorkbenchView));
  return host.querySelectorAll<HTMLElement>('.message-bubble');
}

it('anchors one desktop copy portal at the cursor, switches bubbles and dismisses safely', async () => {
  const writeText = vi.fn();
  vi.stubGlobal('navigator', { ...navigator, clipboard: { writeText } });
  vi.spyOn(document.documentElement, 'clientWidth', 'get').mockReturnValue(1440);
  vi.spyOn(document.documentElement, 'clientHeight', 'get').mockReturnValue(900);
  const [user, assistant] = await renderContextChat();
  const popup = () => document.querySelector<HTMLElement>('body > [data-popover]');
  const actions = () => popup()!.querySelectorAll('button');
  expect(await contextMenu(user)).toBe(true);
  expect(popup()!.style.position).toBe('fixed');
  expect([...actions()].map(b => b.textContent)).toEqual(['👍', '❤️', '😂', '😮', '🙏', '', 'Reply', 'Copy', 'Copy request ID']);
  expect(actions()[8].disabled).toBe(true);
  expect(actions()[5].ariaLabel).toBe('More emoji');
  await act(async () => actions()[7].click());
  expect(writeText).toHaveBeenLastCalledWith('hello');
  expect(popup()).toBeNull();
  await contextMenu(user);
  expect(await contextMenu(assistant.querySelector('p')!, 320, 215)).toBe(true);
  expect(document.querySelectorAll('body > [data-popover]')).toHaveLength(1);
  expect(popup()!.style.transform).toContain('320px, 221px');
  expect([...actions()].map(b => b.textContent)).toEqual(['👍', '❤️', '😂', '😮', '🙏', '', 'Reply', 'Copy', 'Copy request ID', 'Read aloud']);
  expect(actions()[2].disabled).toBe(false);
  await contextMenu(assistant, 500, 400);
  expect(popup()!.style.transform).toContain('500px, 406px');
  expect(await contextMenu(actions()[0])).toBe(true);
  expect(popup()!.style.transform).toContain('500px, 406px');
  await act(async () => actions()[8].click());
  expect(writeText).toHaveBeenLastCalledWith('answer-id');
  expect(popup()).toBeNull();
  await contextMenu(user);
  key('Escape');
  expect(popup()).toBeNull();
  await contextMenu(assistant);
  act(() => { document.body.dispatchEvent(new MouseEvent('pointerdown', { bubbles: true })); });
  expect(popup()).toBeNull();
  for (const event of ['scroll', 'resize']) {
    await contextMenu(assistant);
    act(() => { popup()!.dispatchEvent(new Event('scroll')); });
    expect(popup()).toBeTruthy();
    act(() => { window.dispatchEvent(new Event(event)); });
    expect(popup()).toBeNull();
  }
  await act(async () => user.querySelector<HTMLButtonElement>('[title=More]')!.click());
  expect(actions()[1].disabled).toBe(true);
});

const reactionsOff = { api_major: 1, contract_version: '1', features: { message_reactions: false } };

it('blocks an already open picker and disables More emoji when reactions are revoked', async () => {
  const [, assistant] = await renderContextChat();
  const toggle = vi.spyOn(store, 'toggleReaction').mockResolvedValue(undefined);
  const more = () => document.querySelector<HTMLButtonElement>('[data-popover] [aria-label="More emoji"]')!;
  const { capabilities } = state();
  try {
    await contextMenu(assistant);
    await act(async () => { more().click(); await vi.dynamicImportSettled(); });
    act(() => useAppStore.setState({ capabilities: reactionsOff }));
    await act(async () => document.querySelector<HTMLButtonElement>('[data-popover] section button')!.click());
    expect.soft(toggle).not.toHaveBeenCalled();
    await contextMenu(assistant);
    expect(more().disabled).toBe(true);
    expect(document.querySelectorAll('[data-popover] div > button:disabled')).toHaveLength(6);
  } finally { act(() => useAppStore.setState({ capabilities })); }
});

it('starts and stops reading the bot response from the context menu', async () => {
  const speak = vi.spyOn(audio, 'speakVoice').mockImplementation(() => new Promise(() => {}));
  const [, assistant] = await renderContextChat();
  await contextMenu(assistant);
  const last = () => document.querySelector<HTMLButtonElement>('body > [data-popover] > button:last-child')!;
  await act(async () => last().click());
  expect(speak.mock.calls[0][0]).toContain('answer');
  await contextMenu(assistant);
  expect(last().textContent).toBe('Stop reading');
  await act(async () => last().click());
  expect(speak.mock.calls[0][1].aborted).toBe(true);
});

it('opens the message menu for a mouse right-click on a coarse-pointer device', async () => {
  const [user] = await renderContextChat();
  vi.stubGlobal('matchMedia', (query: string) => ({ matches: query === '(pointer: coarse)' }));
  expect(await contextMenu(user, 140, 100, 'mouse')).toBe(true);
  expect(document.querySelector('body > [data-popover]')?.textContent).toContain('Copy');
});

it('keeps native selection, link and editing menus and leaves coarse pointers to long press', async () => {
  const [user, assistant] = await renderContextChat();
  const selection = window.getSelection()!;
  selection.selectAllChildren(user.firstElementChild!);
  expect(await contextMenu(user)).toBe(false);
  expect(selection.toString()).toBe('hello');
  expect(await contextMenu(host.querySelector('aside nav')!)).toBe(true);
  expect(await contextMenu(assistant)).toBe(true);
  expect(document.querySelector('[data-popover]')?.textContent).toContain('Read aloud');
  selection.removeAllRanges();
  expect(await contextMenu(assistant.querySelector('a')!)).toBe(false);
  expect(await contextMenu(editor())).toBe(false);
  for (const container of [assistant, host.querySelector('aside')!]) {
    const editable = document.createElement('div');
    editable.setAttribute('contenteditable', 'plaintext-only');
    container.append(editable);
    expect(await contextMenu(editable.appendChild(document.createElement('span')))).toBe(false);
    expect(await contextMenu(container.appendChild(document.createElement('input')))).toBe(false);
  }
  vi.stubGlobal('matchMedia', (query: string) => ({ matches: query === '(pointer: coarse)' }));
  expect(await contextMenu(user)).toBe(true);
  expect(document.querySelector('body > [data-popover], dialog[open]')).toBeNull();
});

it('guards workbench chrome and sidebar gaps without swallowing full-width bot menus', async () => {
  await renderContextChat();
  for (const selector of ['.grok-workspace', 'main', '.voice-island', 'aside', 'aside nav', 'aside footer']) {
    expect(await contextMenu(host.querySelector(selector)!)).toBe(true);
  }
  expect(document.querySelector('[data-sidebar-menu]')).toBeNull();
  for (const sidebarCollapsed of [false, true]) {
    await act(async () => { useAppStore.setState({ sidebarCollapsed, pinnedBotIds: [] }); });
    const row = host.querySelector('[data-bot-entry]')!;
    expect(row.classList.contains('w-full')).toBe(true);
    expect(await contextMenu(row, 42)).toBe(true);
    expect(document.querySelector<HTMLElement>('[data-sidebar-menu]')!.style.left).toBe('42px');
    key('Escape');
  }
});

it.each([390, 1440])('opens an empty first chat directly at width %i', async width => {
  vi.stubGlobal('innerWidth', width);
  vi.stubGlobal('fetch', vi.fn(async () => Response.json({ items: [], calls: [] })));
  vi.spyOn(api, 'listSessions').mockResolvedValue([{ session_id: 's', status: 'OPEN', user_id: 'user', created_at: '', last_feed_seq: 0 }]);
  vi.spyOn(api, 'listBots').mockResolvedValue([bot]);
  vi.spyOn(api, 'getThreadSnapshot').mockImplementation(() => new Promise(() => {}));
  state().setBots([bot]);
  state().hydrateThreadHistory('chat', [], 0);
  await render(h(WorkbenchView));
  expect(host.textContent).toContain('Hi, I am Lyon');
  expect(host.querySelector('[role=dialog]')).toBeNull();
  expect(host.querySelector('h2')?.parentElement?.textContent).toBe('Hi, I am Lyon');
  expect(editor()).toBeTruthy();
});

it('retries failed voice history without changing threads', async () => {
  const calls = vi.spyOn(api, 'listVoiceCalls').mockRejectedValueOnce(new Error()).mockResolvedValue({ calls: [] });
  await render(h(VoiceCallHistory, { threadId: 'chat' }));
  expect(host.textContent).toContain('Could not load voice calls');
  await click('Retry');
  expect(calls).toHaveBeenCalledTimes(2);
  expect(host.querySelector('[role=alert]')).toBeNull();
  expect(state().threads.chat.voiceCalls).toEqual([]);
});

it('restores the selected mention node and wire identity after interim dictation and Escape', async () => {
  const submit = vi.spyOn(api, 'submitTurn').mockResolvedValue({ turn_id: 'id', thread_id: 'chat', status: 'QUEUED', cursor: 1 });
  class Recognition { onresult = vi.fn(); start() {} abort() {} }
  const mic = new Recognition();
  vi.stubGlobal('SpeechRecognition', vi.fn(() => mic));
  useAppStore.setState({ voiceEngine: 'browser' });
  await render(composer());
  input(editor(), 'Hi @');
  key('Enter');
  editor().setSelectionRange(3, editor().value.length - 1);
  await act(async () => host.querySelector<HTMLButtonElement>('button[aria-label="Start voice input"]')!.click());
  act(() => { mic.onresult({ results: [Object.assign([{ transcript: 'hello' }], { isFinal: false })] }); });
  expect(editor().value).toBe('Hi hello ');
  expect(host.querySelector('[data-mention]')).toBeNull();
  key('Escape');
  expect(host.querySelector('[data-mention=b]')?.textContent).toBe('AI 俱乐部');
  await click('Send');
  expect(submit.mock.calls[0][1]).toMatchObject({ text: 'Hi @club', options: { mentions: [{ bot_id: 'b', slug: 'club', start: 3, end: 8 }] } });
});

it('uses the new skill envelope and counts credential-presence-only MCP rows', async () => {
  const fetch = vi.fn().mockResolvedValue(Response.json({ skill: { skill_id: 'skill' }, revision: 1 }));
  vi.stubGlobal('fetch', fetch);
  expect((await api.createSkill({ name: '测试', description: '', body_md: 'steps' })).skill_id).toBe('skill');
  expect(JSON.parse(fetch.mock.calls[0][1].body)).toMatchObject({ request_id: expect.any(String), body_md: 'steps' });
  expect(vaultItems([], [], [{ name: 'MCP', server_id: 's', has_credentials: true }])).toMatchObject([{ hint: '••••' }]);
});

it('creates a Bot via the same overlay-replacing route as sidebar selection', async () => {
  history.replaceState({ lyonOverlay: true }, '', '/assistant/a');
  state().setCreateAssistantOpen(true);
  state().setManageBotId('a');
  vi.spyOn(api, 'createBot').mockResolvedValue({ ...club, bot_id: 'new' });
  await render(h(CreateAssistantModal, { select: bot => navigateAssistant(bot, (url, opts) => {
    expect(opts.replace).toBe(true);
    history.replaceState({}, '', url);
  }) }));
  input(host.querySelector('input')!, '项目1');
  await act(async () => { host.querySelector('form')!.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true })); });
  expect(location.pathname).toBe('/assistant/new');
  expect(state().selectedBotId).toBe('new');
  expect(state().manageBotId).toBeNull();
});

it('pairs accent colors on the selected model preset and gives disabled Save explicit contrast', async () => {
  state().setSettingsOpen(true, 'models');
  vi.spyOn(api, 'listWebhooks').mockResolvedValue([]);
  vi.spyOn(api, 'listModels').mockResolvedValue([]);
  vi.spyOn(api, 'listProviders').mockResolvedValue([]);
  const name = 'Custom OpenAI-Compatible';
  vi.spyOn(api, 'listProviderPresets').mockResolvedValue([{ id: 'custom', name, base_url: '' }]);
  const original = HTMLElement.prototype.scrollIntoView;
  HTMLElement.prototype.scrollIntoView = vi.fn();
  try {
    await render(h(SettingsModal));
    await click('Add provider');
    expect(button(name).getAttribute('aria-pressed')).toBe('true');
    const save = button('Save provider');
    for (const el of [button(name), save]) {
      expect(el.classList.contains('bg-[var(--accent)]')).toBe(true);
      expect(el.classList.contains('text-[var(--accent-fg)]')).toBe(true);
    }
    expect(save.disabled).toBe(true);
    expect(save.className).toContain('disabled:bg-neutral-600 disabled:text-white dark:disabled:bg-neutral-300 dark:disabled:text-neutral-900');
  } finally { HTMLElement.prototype.scrollIntoView = original; }
});

it('updates, disables, enables and deletes a webhook by ID with a fresh GET per mutation', async () => {
  state().setSettingsOpen(true, 'general');
  let hooks = [{ channel: 'news', url: 'https://example.org/a', webhook_id: 'id', enabled: true }];
  const fetch = vi.fn(async (_url: string, init: RequestInit) => {
    if (init.method === 'DELETE') { hooks = []; return new Response(null, { status: 204 }); }
    if (init.method === 'PUT') { hooks = [JSON.parse(String(init.body))]; return Response.json(hooks[0]); }
    return Response.json({ webhooks: hooks });
  });
  vi.stubGlobal('fetch', fetch);
  await render(h(SettingsModal));
  await click('Edit');
  const url = Array.from(host.querySelectorAll('input')).find(el => el.value === 'https://example.org/a')!;
  input(url, 'https://example.org/b');
  await act(async () => url.parentElement!.querySelector('button')!.click());
  expect(hooks[0]).toMatchObject({ webhook_id: 'id', url: 'https://example.org/b' });
  await click('Disable');
  expect(hooks[0].enabled).toBe(false);
  await click('Enable');
  await click('Delete');
  expect(fetch).toHaveBeenCalledWith('/v1/me/webhooks/id', expect.objectContaining({ method: 'DELETE' }));
  expect(fetch.mock.calls.filter(([url, init]) => url === '/v1/me/webhooks' && init.method === 'GET')).toHaveLength(5);
  expect(host.textContent).not.toContain('example.org');
});

async function mountVoiceWorkbench() {
  vi.stubGlobal('fetch', vi.fn(async () => Response.json({ items: [], calls: [] })));
  vi.spyOn(api, 'listSessions').mockResolvedValue([{ session_id: 's', status: 'OPEN', user_id: 'user', created_at: '', last_feed_seq: 0 }]);
  vi.spyOn(api, 'listBots').mockResolvedValue([bot, club]);
  const snapshots = vi.spyOn(api, 'getThreadSnapshot').mockImplementation(async thread_id => ({
    thread_id, session_id: 's', applied_seq: 0, last_seq: 0, status: 'IDLE', delta_cursor: '0-0',
  }));
  vi.spyOn(streams, 'startSSEStream').mockImplementation(() => vi.fn());
  state().hydrateThreadHistory('chat', [], 0);
  await render(h(WorkbenchView));
  return snapshots;
}

it('refreshes account sidebar on bootstrap, focus and visibility changes', async () => {
  state().setAuthState({ user_id: 'focus-test', username: 'test', role: 'user' });
  let revision = 1;
  const get = vi.spyOn(api, 'getPreferences').mockImplementation(async () => ({
    language: 'en-US', timezone: 'auto', accent: 'bot_color', spell_check: true,
    sidebar: { revision, sections: [], pinned_bot_ids: revision === 2 ? ['b'] : [] },
  }));
  await mountVoiceWorkbench();
  expect(state().pinnedBotIds).toEqual([]);
  revision++;
  await act(async () => { window.dispatchEvent(new Event('focus')); });
  expect(state().pinnedBotIds).toEqual(['b']);
  revision++;
  await act(async () => { document.dispatchEvent(new Event('visibilitychange')); });
  expect(state().pinnedBotIds).toEqual([]);
  expect(get).toHaveBeenCalledTimes(3);
});

it('limits the desktop sidebar on resize, locks the narrow rail and restores the preferred width', async () => {
  vi.stubGlobal('innerWidth', 1400);
  state().setSidebarWidth(440);
  state().setSidebarCollapsed(false);
  await mountVoiceWorkbench();
  const workspace = host.querySelector<HTMLElement>('.grok-workspace')!;
  for (const [width, expected] of [[1400, 440], [1100, 440], [960, 440], [850, 384], [760, 294], [734, 268], [732, 96], [650, 96], [640, 96], [1400, 440]]) {
    act(() => {
      window.innerWidth = width;
      window.dispatchEvent(new Event('resize'));
    });
    expect(workspace.style.getPropertyValue('--sidebar-width'), String(width)).toBe(`${expected}px`);
    const divider = workspace.querySelector('[role=separator]');
    if (expected === 96) {
      expect(divider).toBeNull();
      expect(button('Expand sidebar')).toBeTruthy();
      expect(localStorage.getItem('lyon-bruv:sidebarCollapsed')).toBe('false');
    }
    else expect(divider?.getAttribute('aria-valuemax')).toBe(String(expected));
  }
});

it('expands both manual and automatic rails from the top button', async () => {
  vi.stubGlobal('innerWidth', 1400);
  state().setSidebarCollapsed(true);
  await mountVoiceWorkbench();
  await click('Expand sidebar');
  expect(state().sidebarCollapsed).toBe(false);
  act(() => { window.innerWidth = 700; window.dispatchEvent(new Event('resize')); });
  await click('Expand sidebar');
  expect(button('Expand sidebar')).toBeUndefined();
  expect(host.querySelector('[role=separator]')?.getAttribute('aria-valuenow')).not.toBe('96');
});

it('clamps both desktop panels without transitions while resizing and releases the clamp for an overlay', async () => {
  vi.stubGlobal('innerWidth', 1400);
  state().setSidebarWidth(440);
  state().setSidebarCollapsed(false);
  await mountVoiceWorkbench();
  await act(async () => state().setDrawerOpen(true));
  const workspace = host.querySelector<HTMLElement>('.grok-workspace')!;
  const resize = (width: number) => act(() => {
    window.innerWidth = width;
    window.dispatchEvent(new Event('resize'));
  });
  vi.useFakeTimers();
  try {
    resize(1100);
    expect(workspace.dataset.resizing).toBe('true');
    expect(workspace.style.getPropertyValue('--sidebar-width')).toBe('314px');
    expect(workspace.querySelector('[role=separator]')?.getAttribute('aria-valuemax')).toBe('314');
    act(() => { vi.advanceTimersByTime(80); });
    resize(1024);
    expect(workspace.style.getPropertyValue('--sidebar-width')).toBe('96px');
    const divider = workspace.querySelector('.inspector-panel [role=separator]')!;
    for (let i = 0; i < 16; i++) act(() => { divider.dispatchEvent(new KeyboardEvent('keydown', { key: 'ArrowLeft', bubbles: true })); });
    expect(workspace.style.getPropertyValue('--drawer-width')).toBe('462px');
    act(() => { vi.advanceTimersByTime(80); });
    expect(workspace.dataset.resizing).toBe('true');
    act(() => { vi.advanceTimersByTime(20); });
    expect(workspace.dataset.resizing).toBe('false');
    resize(1023);
    expect(workspace.style.getPropertyValue('--sidebar-width')).toBe('440px');
  } finally { vi.useRealTimers(); act(() => state().setDrawerOpen(false)); }
});

it('keeps the installation preview open on Escape until the write settles', async () => {
  await mountVoiceWorkbench();
  const item = { id: 'scout', slug: 'scout', display_name: 'Scout', author: 'Lyon Team', category: 'research',
    featured: false, description: 'Find sources.', instructions: 'Check sources.' };
  vi.spyOn(api, 'listBotTemplates').mockResolvedValue({ templates: [item], categories: [] });
  vi.spyOn(api, 'getBotTemplate').mockResolvedValue(item);
  let fail!: () => void;
  vi.spyOn(api, 'installBotTemplate').mockImplementation(() => new Promise((_, reject) => { fail = reject; }));
  act(() => state().setCreateAssistantOpen(true));
  const dialog = host.querySelector('[role=dialog][aria-label="Create new Bot"]')!;
  const [shapes, colors] = dialog.querySelectorAll('[role=group]');
  expect([...shapes.querySelectorAll('button')].map(b => b.ariaLabel)).toEqual([
    'blob', 'cloud', 'square', 'sparkle', 'clover', 'heart', 'flower', 'teardrop', 'tablet', 'wedge', 'house', 'star', 'hex',
  ]);
  expect(colors.querySelectorAll('button')).toHaveLength(12);
  expect(dialog.querySelector('textarea, [data-disclosure]')).toBeNull();
  expect(dialog.querySelector('input[placeholder="Name your Bot"]')).toBeTruthy();
  expect(dialog.querySelector('button[type=submit]:disabled')).toBeTruthy();
  await click('From template');
  await click('Add');
  await click('Add Bot');
  const escape = () => act(() => { window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' })); });
  escape();
  expect(host.querySelector('.template-preview')).toBeTruthy();
  expect(state().createAssistantOpen).toBe(true);
  await act(async () => fail());
  escape();
  expect(host.querySelector('.template-preview')).toBeNull();
  act(() => history.replaceState(null, '', '/'));
});

it('Share retries a failed private copy and opens the new main chat', async () => {
  const error = vi.spyOn(toast, 'error');
  const success = vi.spyOn(toast, 'success');
  const copy = { ...club, bot_id: 'copy', main_thread_id: 'fresh', thread_id: 'fresh' };
  const snapshots = await mountVoiceWorkbench();
  vi.mocked(api.listBots).mockResolvedValue([bot, club, copy]);
  const receipt = { bot: { id: 'copy', display_name: 'Club (Copy)', main_thread_id: 'fresh', avatar_shape: 'hexagon',
    avatar_color: '#F07B32', accent_tint: '#F07B3226' }, thread_id: 'fresh' };
  const duplicate = vi.spyOn(api, 'duplicateBot').mockRejectedValueOnce(new Error()).mockResolvedValue(receipt);
  await click('Share');
  const menu = host.querySelector('[data-popover]')!;
  expect(menu.textContent).toContain('Copy conversation');
  const action = [...menu.querySelectorAll('button')].find(b => b.textContent?.startsWith('Create a copy of this Bot'))!;
  await act(async () => action.click());
  expect(error).toHaveBeenCalledWith('Couldn’t create a copy. Please try again.');
  expect(state().selectedBotId).toBe('a');
  await act(async () => action.click());
  expect(duplicate).toHaveBeenCalledWith('a', { request_id: expect.stringMatching(/^[\da-f]{8}-[\da-f]{4}-7[\da-f]{3}-[89ab][\da-f]{3}-[\da-f]{12}$/) });
  expect(api.listBots).toHaveBeenCalledTimes(2);
  expect(duplicate.mock.calls[1]).toEqual(duplicate.mock.calls[0]);
  expect(state().selectedBotId).toBe(receipt.bot.id);
  expect(state().bots.every(b => b.bot_id && b.slug)).toBe(true);
  expect(location.pathname).toBe('/assistant/copy');
  expect(snapshots.mock.calls.some(([id]) => id === receipt.thread_id)).toBe(true);
  expect(success).toHaveBeenCalledWith('Bot copied', undefined);
  expect(host.querySelector('[data-popover]')).toBeNull();
  act(() => history.replaceState(null, '', '/'));
});

it.each(['hangup', 'remove', 'session'])('keeps the owner connection across navigation until %s', async end => {
  vi.useFakeTimers();
  const media = { getTracks: () => [] } as unknown as MediaStream;
  vi.stubGlobal('navigator', { ...navigator, mediaDevices: { getUserMedia: async () => media } });
  vi.spyOn(realtime, 'realtimeRoute').mockResolvedValue({ provider_id: 'p', model: 'gpt-realtime' });
  const native = vi.spyOn(realtime, 'realtimeVoice').mockImplementation(async (_route, _stream, signal, call) => {
    call.connected(vi.fn(), vi.fn());
    await new Promise<void>(resolve => signal.addEventListener('abort', () => resolve()));
  });
  const save = vi.spyOn(api, 'saveVoiceCall').mockImplementation(async (thread_id, body) => ({ ...body, thread_id, title: '', summary: '', revision: 1 } as VoiceCall));
  try {
    const snapshots = await mountVoiceWorkbench();
    await click('Start voice chat');
    expect(native).toHaveBeenCalledOnce();
    const dock = host.querySelector('.voice-dock')!;
    expect(dock.nextElementSibling?.querySelector('.composer-shell')).toBeTruthy();
    await click('Show transcript');
    expect(dock.querySelector('.voice-transcript')).toBeTruthy();
    await click('Hide transcript');
    const signal = native.mock.calls[0][2];
    await act(async () => state().applyPlane2Durable({ thread_id: 'chat', turn_id: 'work', seq: 1, kind: 'user.message', payload: { text: 'work' } }));
    expect(state().threads.chat.activeTurnStatus).toBe('RUNNING');
    const events = vi.mocked(streams.startSSEStream);
    const owner = events.mock.calls[0][0];
    await act(async () => state().selectBot('b'));
    expect(events.mock.results[0].value).not.toHaveBeenCalled();
    await act(async () => owner.onEvent({ event: 'durable', id: '2', data: JSON.stringify({
      thread_id: 'chat', turn_id: 'work', seq: 2, kind: 'turn.completed', payload: { text: 'owner finished' },
    }) }));
    expect(state().threads.chat.lastFinishedTurn).toEqual({ id: 'work', reply: 'owner finished' });
    expect(host.querySelector('.voice-actions')).toBeNull();
    const pill = host.querySelector<HTMLButtonElement>('.voice-pill')!;
    expect(pill.textContent).toContain('00:00');
    await act(async () => vi.advanceTimersByTime(65000));
    expect(pill.textContent).toContain('01:05');
    expect(signal.aborted).toBe(false);
    if (end !== 'hangup') {
      await act(async () => {
        if (end === 'remove') state().setBots([club]);
        else useAppStore.setState({ sessionEpoch: state().sessionEpoch + 1 });
      });
      expect(signal.aborted).toBe(true);
      expect(events.mock.results[0].value).toHaveBeenCalledOnce();
      expect(host.querySelector('.voice-pill')).toBeNull();
      return;
    }
    await act(async () => pill.click());
    expect(state().selectedBotId).toBe('a');
    expect(host.querySelector('.voice-actions')).toBeTruthy();
    expect(snapshots.mock.calls.map(([id]) => id)).toEqual(['chat', 'other']);
    expect(native).toHaveBeenCalledOnce();
    expect(signal.aborted).toBe(false);
    await act(async () => host.querySelector<HTMLButtonElement>('.voice-actions button:last-child')!.click());
    expect(save).toHaveBeenCalledWith('chat', expect.objectContaining({ turn_ids: [], ended_at: expect.any(String) }));
  } finally { vi.useRealTimers(); act(() => history.replaceState(null, '', '/')); }
});

it('shows a disabled missing voice request ID and keeps standalone reactions local', async () => {
  vi.spyOn(api, 'listVoiceCalls').mockResolvedValue({ calls: [{ call_id: 'voice', thread_id: 'chat', bot_id: 'a',
    started_at: '2026-01-01T00:00:00Z', ended_at: '2026-01-01T00:00:23Z', duration_sec: 23, status: 'completed',
    title: 'Talk', summary: '', turn_ids: [], feedback: '', utterances: [{ role: 'assistant', id: 'a', text: 'Hi' }] }] });
  const toggle = vi.spyOn(store, 'toggleReaction').mockResolvedValue(undefined);
  const { capabilities } = state();
  try {
    useAppStore.setState({ capabilities: reactionsOff });
    await mountVoiceWorkbench();
    await act(async () => host.querySelector('.lucide-audio-lines')!.closest('button')!.click());
    await click('More actions');
    const actions = document.querySelectorAll<HTMLButtonElement>('[data-popover] button');
    expect(actions[1].textContent).toBe('Copy request ID');
    expect(actions[1].disabled).toBe(true);
    await click('More actions');
    await contextMenu(host.querySelector('.voice-archive [data-role=assistant]')!);
    expect(document.querySelector<HTMLButtonElement>('[aria-label="More emoji"]')!.disabled).toBe(false);
    await act(async () => document.querySelector<HTMLButtonElement>('[data-popover] button')!.click());
    expect(host.querySelector('.reaction-pill')?.textContent).toBe('👍');
    expect(toggle).not.toHaveBeenCalled();
  } finally { act(() => useAppStore.setState({ capabilities })); }
});

it('refreshes a pending title, dims interrupted speech, collects optional feedback and exposes scoped transcript actions', async () => {
  vi.useFakeTimers();
  const call: VoiceCall = { call_id: 'voice', thread_id: 'chat', bot_id: 'a', title: '', title_status: 'pending',
    started_at: '2026-01-01T00:00:00Z', ended_at: '2026-01-01T00:00:23Z', duration_sec: 23, status: 'completed',
    summary: 'Trip to Paris', request_id: 'call-request', turn_ids: [], feedback: '', utterances: [{ role: 'user', id: 'u', text: 'Hi' }, { role: 'assistant', id: 'a', text: 'Interrupted answer', interrupted: true }] };
  const ready = { ...call, title: 'Paris plans', title_status: 'ready' as const };
  const list = vi.spyOn(api, 'listVoiceCalls').mockResolvedValueOnce({ calls: [call] }).mockResolvedValue({ calls: [ready] });
  const patch = vi.spyOn(api, 'updateVoiceCall').mockImplementation(async (_thread, _call, body) => ({ ...ready, ...body }));
  const submit = vi.spyOn(api, 'submitTurn');
  try {
    await mountVoiceWorkbench();
    expect(host.textContent).toContain('Voice chat· 00:23');
    const toggle = host.querySelector<HTMLButtonElement>('.lucide-audio-lines')!.closest('button')!;
    expect(await contextMenu(toggle)).toBe(true);
    expect(document.querySelector('[data-popover]')).toBeNull();
    await act(async () => toggle.click());
    expect(host.querySelector('[data-interrupted=true]')?.textContent).toBe('Interrupted answer');
    await act(async () => { await vi.advanceTimersByTimeAsync(1000); });
    expect(toggle.textContent).toContain('Paris plans');
    expect(toggle.getAttribute('aria-expanded')).toBe('true');
    input(editor(), 'Existing');
    await act(async () => host.querySelector<HTMLButtonElement>('.voice-archive [title="More actions"]')!.click());
    const menu = document.body.querySelector<HTMLElement>(':scope > [data-popover]')!;
    expect(menu.style.position).toBe('fixed');
    expect([...menu.querySelectorAll('button')].map(b => b.textContent)).toEqual(['Copy', 'Copy request ID', 'Read aloud']);
    await act(async () => menu.querySelector('button')!.click());
    for (const role of ['user', 'assistant']) {
      await contextMenu(host.querySelector(`.voice-archive [data-role=${role}]`)!);
      const popup = document.querySelector('body > [data-popover]')!;
      expect(popup.textContent).toContain('👍❤️😂😮🙏ReplyCopyCopy request ID');
      expect(popup.textContent?.includes('Read aloud')).toBe(role === 'assistant');
      await act(async () => [...popup.querySelectorAll('button')].find(b => b.textContent === 'Reply')!.click());
      expect(state().threads.chat.replyTarget?.excerpt).toBe(role === 'user' ? 'Hi' : 'Interrupted answer');
    }
    expect(editor().value).toBe('Existing');
    expect(submit).not.toHaveBeenCalled();
    await click('Good');
    input(host.querySelector<HTMLTextAreaElement>('[placeholder="Optional comment"]')!, 'helpful');
    patch.mockRejectedValueOnce(new Error('offline'));
    await click('Send');
    expect(host.querySelector<HTMLTextAreaElement>('[placeholder="Optional comment"]')?.value).toBe('helpful');
    await click('Send');
    expect(patch).toHaveBeenCalledTimes(2);
    expect(host.querySelector('[placeholder="Optional comment"]')).toBeNull();
    expect(patch).toHaveBeenCalledWith('chat', 'voice', { feedback: 'up', feedback_comment: 'helpful' });
    await click('Bad');
    await click('Skip comment');
    expect(patch).toHaveBeenLastCalledWith('chat', 'voice', { feedback: 'down', feedback_comment: '' });
    await act(async () => { await vi.advanceTimersByTimeAsync(10000); });
    expect(list).toHaveBeenCalledTimes(2);
  } finally { vi.useRealTimers(); }
});

function display() {
  const stop = vi.fn();
  const track = Object.assign(new EventTarget(), { stop });
  const getDisplayMedia = vi.fn().mockResolvedValue({ getTracks: () => [track] });
  vi.stubGlobal('navigator', { mediaDevices: { getDisplayMedia } });
  const play = vi.spyOn(HTMLVideoElement.prototype, 'play').mockResolvedValue();
  vi.spyOn(HTMLVideoElement.prototype, 'videoWidth', 'get').mockReturnValue(1600);
  vi.spyOn(HTMLVideoElement.prototype, 'videoHeight', 'get').mockReturnValue(900);
  const drawImage = vi.fn();
  vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockReturnValue({ drawImage } as unknown as CanvasRenderingContext2D);
  vi.spyOn(HTMLCanvasElement.prototype, 'getBoundingClientRect').mockReturnValue(new DOMRect(10, 30, 800, 450));
  const encode = vi.spyOn(HTMLCanvasElement.prototype, 'toBlob').mockImplementation(cb => cb(new Blob(['png'])));
  const upload = vi.spyOn(api, 'uploadArtifact').mockResolvedValueOnce('one').mockResolvedValue('two');
  return { track, stop, getDisplayMedia, play, drawImage, encode, upload };
}
async function selectScreen() {
  await click('More actions');
  expect([...host.querySelectorAll('[data-popover] button')].map(el => el.textContent)).toEqual(['Attach files', 'Point and Chat', 'Teach a task']);
  await click('Point and Chat');
}
async function crop(x: number, y: number) {
  const frame = document.querySelector<HTMLElement>('[data-freeze-frame]')!;
  frame.setPointerCapture = vi.fn();
  frame.hasPointerCapture = () => true;
  for (const [type, clientX, clientY] of [['pointerdown', 110, 80], ['pointermove', x, y], ['pointerup', x, y]] as const) {
    await act(async () => { frame.dispatchEvent(new MouseEvent(type, { clientX, clientY, bubbles: true })); });
  }
}
function shell() {
  const handlers = new Map<string, (e: { payload: unknown }) => void>();
  const settings = { keyboard_shortcut_enabled: true, shortcut_keys: 'Alt+Space', show_on_desktop: true,
    open_at_login: false, auto_voice_on_pac: false, widget_bound_bot_id: 'a' };
  const invoke = vi.fn(async (name: string, args?: { request?: { requestId: string } }) => {
    if (name === 'desktop_get_settings') return settings;
    if (name === 'begin_point_pick') return args?.request;
  });
  vi.stubGlobal('__TAURI__', { core: { invoke }, event: { listen: async (name: string, callback: (e: { payload: unknown }) => void) => {
    handlers.set(name, callback);
    return () => handlers.delete(name);
  } } });
  return { invoke, emit: (name: string, payload: unknown) => act(async () => { handlers.get(name)!({ payload }); }) };
}

it('uses desktop IPC for all five General preferences and saves only the changed setting', async () => {
  expect(isDesktop()).toBe(false);
  const { invoke } = shell();
  expect(isDesktop()).toBe(true);
  await render(h(PointSettings, { zh: false }));
  expect([...host.querySelectorAll('kbd')].map(el => el.textContent)).toEqual(['Alt', 'Space']);
  const switches = host.querySelectorAll<HTMLButtonElement>('[role=switch]');
  expect(switches).toHaveLength(4);
  for (const el of switches) await act(async () => el.click());
  await click('Change shortcut'); input(host.querySelector('input')!, 'Ctrl+Space'); await click('Save');
  expect(invoke.mock.calls.filter(([name]) => name === 'desktop_update_settings').map(([, args]) => args)).toEqual([
    { settings: { keyboard_shortcut_enabled: false } }, { settings: { show_on_desktop: false } },
    { settings: { open_at_login: true } }, { settings: { auto_voice_on_pac: true } }, { settings: { shortcut_keys: 'Ctrl+Space' } },
  ]);
});

it.each([['snap', 'snap'], ['rectangle', 'rectangle'], ['control', 'snap'], ['visual', 'snap'],
  ['window', 'snap'], ['region', 'rectangle'], ['unknown', 'rectangle']])('normalizes native %s to %s', (mode, expected) => {
  const payload = { requestId: 'request', imageBytes: [1], context: { selection_mode: mode } };
  expect(pointFile(payload)).toMatchObject({ selectionId: 'request', context: { selection_mode: expected } });
  expect(pointFile({ ...payload, selectionId: 'capture' }).selectionId).toBe('capture');
});

it('clears failed native picks, accepts nullable cancellation and permits unscoped cancel', async () => {
  const { invoke, emit } = shell();
  const error = vi.spyOn(toast, 'error');
  await render(composer());
  await selectScreen();
  const requestId = invoke.mock.calls.at(-1)![1]!.request!.requestId;
  await emit('point://failed', { requestId, entry: 'Composer' });
  expect(error).toHaveBeenCalledWith('Could not capture the screen');
  await selectScreen();
  await emit('point://cancelled', { requestId: invoke.mock.calls.at(-1)![1]!.request!.requestId, entry: null });
  await desktop.cancelPointPick();
  expect(invoke).toHaveBeenLastCalledWith('cancel_point_pick', undefined);
  expect(error).toHaveBeenCalledOnce();
});

it('stages two same-title native selections, sends without typing and stacks both previews', async () => {
  const d = display();
  const { invoke, emit } = shell();
  const submit = vi.spyOn(api, 'submitTurn').mockResolvedValue({ thread_id: 'chat', turn_id: 'turn', status: 'QUEUED', cursor: 0 });
  await render(composer());
  for (const image of [{ pngBase64: 'AQID' }, { imageBytes: [1, 2, 3] }]) {
    await selectScreen();
    const request = invoke.mock.calls.at(-1)![1]!.request!;
    expect(request).toEqual({ requestId: expect.any(String), botId: 'a', entry: 'composer', accentColor: expect.any(String) });
    await emit('point://completed', { ...image, requestId: request.requestId, context: {
      selection_mode: 'snap', app_name: ' Editor ', window_title: 'Untitled', pid: 12, accessible_text: 'password=hidden',
    } });
  }
  expect(d.getDisplayMedia).not.toHaveBeenCalled();
  expect(d.upload).toHaveBeenCalledWith(expect.objectContaining({ type: 'image/png', size: 3 }), 's',
    { selection_mode: 'snap', app_name: 'Editor', window_title: 'Untitled' });
  expect(host.textContent?.match(/Untitled/g)).toHaveLength(2);
  expect(host.querySelector('[aria-keyshortcuts="Control+d"]')).toBeTruthy();
  await click('Send');
  expect(submit.mock.calls[0][1].attachmentArtifactIds).toEqual(['one', 'two']);
  await render(h(MessageStream, { bot, thread: state().threads.chat, threadInboxItems: [],
    onLoadOlder: vi.fn(), onStarterClick: vi.fn(), onLongPress: vi.fn(), onQuote: vi.fn() }));
  expect(host.querySelectorAll('.message-bubble .-space-x-2 img')).toHaveLength(2);
});

it('syncs the bound bot and accepts a widget-owned selection without opening a second picker', async () => {
  history.replaceState(null, '', '/assistant/a');
  const { invoke, emit } = shell();
  const upload = vi.spyOn(api, 'uploadArtifact').mockResolvedValue('native');
  await mountVoiceWorkbench();
  expect(invoke).toHaveBeenCalledWith('desktop_sync_bots', { bots: expect.arrayContaining([expect.objectContaining({ id: 'a', color: expect.any(String) })]) });
  act(() => useAppStore.setState(({ threads }) => ({ threads: { ...threads, chat: { ...threads.chat, activeTurnStatus: 'RUNNING' } } })));
  expect(invoke).toHaveBeenCalledWith('desktop_set_widget_expression', { expression: 'ThinkingDots' });
  await emit('desktop-pac', { botId: 'a', autoVoiceOnPac: false });
  await emit('point://completed', { botId: 'a', requestId: null, entry: 'Spotlight', pngBase64: 'AQID', context: { app_name: 'Editor', window_title: 'Draft' } });
  expect(invoke.mock.calls.some(([name]) => name === 'begin_point_pick')).toBe(false);
  expect(upload).toHaveBeenCalledOnce();
  expect(host.querySelector('.grok-composer')?.textContent).toContain('Draft');
});

it('correlates native cancellation and ignores a completion from a different request', async () => {
  const { invoke, emit } = shell();
  await render(composer());
  await selectScreen();
  const requestId = invoke.mock.calls.at(-1)![1]!.request!.requestId;
  await emit('point://completed', { requestId: 'other', pngBase64: 'AQID' });
  await act(async () => key('Escape'));
  expect(invoke).toHaveBeenCalledWith('cancel_point_pick', { requestId });
  expect(state().threads.chat?.captures).toBeUndefined();
});

it('freezes once, scales drag coordinates, and sends two independent Point and Chat turns with preview badges', async () => {
  const d = display();
  state().setSession({ session_id: 's', user_id: 'u', status: 'ACTIVE', last_feed_seq: 0, created_at: '' });
  const submit = vi.spyOn(api, 'submitTurn').mockResolvedValue({ thread_id: 'chat', turn_id: 'turn', status: 'QUEUED', cursor: 0 });
  vi.spyOn(api, 'listThreadArtifacts').mockResolvedValue({ thread_id: 'chat', items: [], has_more: false });
  await render(h('div', {}, composer(), h(Library, { tid: 'chat' })));
  await selectScreen();
  expect(d.getDisplayMedia).toHaveBeenCalledWith({ video: true, audio: false });
  expect(d.stop).toHaveBeenCalledOnce();
  expect(d.drawImage).toHaveBeenCalledBefore(d.stop);
  expect(document.body.textContent).toContain('Click to add · Esc to cancel');
  await crop(310, 230);
  expect(d.drawImage).toHaveBeenLastCalledWith(expect.any(HTMLCanvasElement), 200, 100, 400, 300, 0, 0, 400, 300);
  expect(document.querySelector('[data-freeze-frame]')).toBeNull();
  expect(document.activeElement).toBe(editor());
  expect(d.upload).toHaveBeenCalledExactlyOnceWith(expect.objectContaining({ name: expect.stringMatching(/^point-and-chat-\d+\.png$/), type: 'image/png' }), 's', { selection_mode: 'rectangle', app_name: 'Browser' });
  expect(host.querySelector('.grok-composer img[width="28"][height="28"]')).toBeTruthy();
  expect(host.querySelectorAll('button[title^="point-and-chat-"]')).toHaveLength(2);
  input(editor(), 'project A'); await click('Send');
  await selectScreen(); await crop(110, 80);
  expect(d.drawImage).toHaveBeenLastCalledWith(expect.any(HTMLCanvasElement), 0, 0, 640, 420, 0, 0, 640, 420);
  input(editor(), 'compare B'); await click('Send');
  expect(submit.mock.calls.map(([, body]) => body.attachmentArtifactIds)).toEqual([['one'], ['two']]);
  await render(h(MessageStream, { bot, thread: state().threads.chat, threadInboxItems: [],
    onLoadOlder: vi.fn(), onStarterClick: vi.fn(), onLongPress: vi.fn(), onQuote: vi.fn() }));
  const badges = host.querySelectorAll<HTMLImageElement>('img[width="28"][height="28"]');
  expect(badges).toHaveLength(2);
  act(() => badges[0].click());
  expect(state().fullscreenFile?.previewUrl).toBe(api.artifactInlineUrl('one'));
});

it.each(['escape', 'denied', 'ended', 'cancel', 'video error'])('tears down capture on %s without consuming subsequent Escape', async mode => {
  const d = display();
  if (mode === 'denied') d.getDisplayMedia.mockRejectedValueOnce(new DOMException('', 'NotAllowedError'));
  if (mode === 'video error') d.play.mockImplementationOnce(function (this: HTMLVideoElement) {
    this.dispatchEvent(new Event('error'));
    return new Promise(() => {});
  });
  if (mode === 'ended') d.play.mockReturnValueOnce(new Promise(() => {}));
  await render(composer());
  await selectScreen();
  if (mode === 'escape') key('Escape');
  if (mode === 'cancel') act(() => document.querySelector<HTMLButtonElement>('[role=dialog] button')!.click());
  if (mode === 'ended') await act(async () => { d.track.dispatchEvent(new Event('ended')); });
  expect(d.stop).toHaveBeenCalledTimes(mode === 'denied' ? 0 : 1);
  expect(document.querySelector('[data-freeze-frame], [data-popover]')).toBeNull();
  expect(document.activeElement).toBe(editor());
  expect(d.upload).not.toHaveBeenCalled();
  expect(window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', cancelable: true }))).toBe(true);
});

it('explains unsupported screen capture and keeps the composer usable', async () => {
  vi.stubGlobal('navigator', {});
  const error = vi.spyOn(toast, 'error');
  await render(composer()); await selectScreen();
  expect(error).toHaveBeenCalledWith(expect.stringContaining('HTTPS'));
  expect(document.activeElement).toBe(editor());
});

it('re-encodes noisy frames down to the PNG budget', async () => {
  const d = display();
  d.encode.mockImplementationOnce(cb => cb(new Blob([new Uint8Array(4 * 1024 * 1024)])));
  const file = await captureFile(document.createElement('canvas'), { x: 0, y: 0, width: 3840, height: 2160 });
  expect(d.drawImage.mock.calls.map(args => args.slice(-2))).toEqual([[1920, 1080], [1536, 864]]);
  expect(file.size).toBeLessThanOrEqual(3.5 * 1024 * 1024);
});

it('opens Library images on left click with Download and Escape, and still previews text', async () => {
  vi.spyOn(api, 'listThreadArtifacts').mockResolvedValue({ thread_id: 'chat', has_more: false,
    items: ['point-and-chat-1.png', 'note.txt'].map((filename, seq) => ({ artifact_id: String(seq), filename, seq,
      origin: seq ? 'assistant' : 'user', created_at: '', turn_id: 't' })) });
  vi.spyOn(api, 'fetchArtifactText').mockResolvedValue('text preview');
  await render(h('div', {}, h(Library, { tid: 'chat' }), h(FullscreenFileViewer)));
  const name = 'point-and-chat-1.png';
  expect(button(name).dispatchEvent(new MouseEvent('contextmenu', { bubbles: true, cancelable: true }))).toBe(false);
  expect(state().fullscreenFile).toBeNull();
  await click(name);
  expect(button(name).querySelector('img')).toBeTruthy();
  expect(host.querySelector('img[alt="point-and-chat-1.png"]')).toBeTruthy();
  expect(host.querySelector('a[download]')?.getAttribute('href')).toBe(api.artifactDownloadUrl('0'));
  act(() => { window.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' })); });
  expect(host.querySelector('img[alt="point-and-chat-1.png"]')).toBeNull();
  const submit = vi.spyOn(api, 'submitTurn').mockResolvedValue({ thread_id: 'chat', turn_id: 'turn', status: 'QUEUED', cursor: 0 });
  await click(name);
  const prompt = host.querySelector<HTMLInputElement>('form input')!;
  expect(prompt.placeholder).toBe(`Message about "${name}"`);
  input(prompt, 'Read this');
  await act(async () => prompt.form!.requestSubmit());
  expect(submit).toHaveBeenCalledWith('chat', expect.objectContaining({ text: 'Read this', attachmentArtifactIds: ['0'] }));
  expect(state().fullscreenFile).toBeNull();
  await click('note.txt');
  expect(host.textContent).toContain('text preview');
});

async function startScreenCall(realSocket = false) {
  vi.spyOn(FileReader.prototype, 'readAsDataURL').mockImplementation(function (this: FileReader) {
    Object.defineProperty(this, 'result', { value: 'data:image/png;base64,AQID' });
    this.dispatchEvent(new ProgressEvent('load'));
  });
  history.replaceState(null, '');
  const d = display();
  Object.assign(navigator.mediaDevices, { getUserMedia: async () => ({ getTracks: () => [] }) });
  vi.spyOn(realtime, 'realtimeRoute').mockResolvedValue({ provider_id: 'p', model: 'gpt-realtime' });
  const native = vi.spyOn(realtime, 'realtimeVoice');
  if (!realSocket) native.mockImplementation(async (_route, _stream, signal, call) => {
    call.connected(vi.fn(), vi.fn());
    await new Promise<void>(resolve => signal.addEventListener('abort', () => resolve()));
  });
  vi.spyOn(api, 'saveVoiceCall').mockImplementation(async (thread_id, body) => ({ ...body, thread_id, revision: 1 } as VoiceCall));
  const submit = vi.spyOn(api, 'submitTurn').mockResolvedValue({ thread_id: 'chat', turn_id: 'typed', status: 'QUEUED', cursor: 1 });
  await mountVoiceWorkbench();
  await click('Start voice chat');
  expect(state().threads.chat.activeVoiceCallId).toBeTruthy();
  return { d, native, submit };
}

it('releases the desktop picker immediately on Web hangup', async () => {
  const { invoke } = shell();
  await startScreenCall();
  invoke.mockClear();
  await click('Hang up');
  expect(invoke).toHaveBeenCalledWith('desktop_set_widget_capture_mode', { mode: 'None' });
});

it('uploads and proactively answers each native Voice selection once and releases the picker on disconnect', async () => {
  const { invoke, emit } = shell();
  vi.spyOn(audio, 'audioContext').mockReturnValue(new WireAudio() as unknown as AudioContext);
  const sent: string[] = [];
  const socket = { readyState: 1, close() {}, onopen() {}, onmessage(_event: { data: string }) {},
    onclose(_event: { code: number }) {}, send(data: string) { sent.push(JSON.parse(data).type); } };
  vi.spyOn(api, 'realtimeSocket').mockReturnValue(socket as unknown as WebSocket);
  const { d } = await startScreenCall(true);
  const frame = (type: string) => socket.onmessage({ data: JSON.stringify({ type }) });
  await act(async () => { socket.onopen(); frame('session.updated'); });
  const payload = { botId: 'a', entry: 'Voice', requestId: null, selectionId: 'sel-1-1', pngBase64: 'AQID' };
  await emit('point://completed', payload);
  await act(async () => { frame('response.created'); frame('response.done'); store.updateCaptures('chat', () => []); });
  await emit('point://completed', { ...payload });
  expect(d.upload).toHaveBeenCalledOnce();
  expect(sent.filter(type => type === 'response.create')).toHaveLength(1);
  await emit('point://completed', { ...payload, selectionId: 'sel-1-2' });
  expect(d.upload).toHaveBeenCalledTimes(2);
  expect(sent.filter(type => type === 'response.create')).toHaveLength(2);
  expect(state().threads.chat.captures?.[0].selectionId).toBe('sel-1-2');
  invoke.mockClear();
  await act(async () => socket.onclose({ code: 1006 }));
  expect(invoke).toHaveBeenCalledWith('desktop_set_widget_capture_mode', { mode: 'None' });
});

it('keeps the active call open on crop Escape and isolates voice captures from typed chat', async () => {
  const { d, native, submit } = await startScreenCall();
  await selectScreen(); key('Escape');
  const [, , signal, call] = native.mock.calls[0];
  expect(signal.aborted).toBe(false);
  await selectScreen(); await crop(110, 80);
  expect(d.upload).toHaveBeenCalledWith(expect.any(File), 's', { selection_mode: 'snap', app_name: 'Browser' });
  expect(host.querySelector('.grok-composer img[width="28"]')).toBeNull();
  expect(call).toMatchObject({ callId: expect.any(String) });
  expect(state().threads.chat.captures?.[0]).toMatchObject({ pending: true, callId: 'callId' in call && call.callId });
  input(host.querySelector('.grok-composer textarea')!, 'describe this'); await click('Send');
  expect(submit).toHaveBeenCalledWith('chat', expect.objectContaining({ text: 'describe this', attachmentArtifactIds: [] }));
  expect(state().threads.chat.captures?.[0].pending).toBe(true);
  expect(signal.aborted).toBe(false);
});

it('retires call A screens before call B or typed chat, keeping drafts and sent Library items', async () => {
  const { submit } = await startScreenCall();
  await selectScreen(); await crop(110, 80);
  const first = state().threads.chat.captures![0];
  expect(first.callId).toBeTruthy();
  act(() => store.updateCaptures('chat', files => [...files, { ...first, artifactId: 'draft', callId: undefined },
    { ...first, artifactId: 'sent', pending: false }]));
  await click('Hang up');
  expect(state().threads.chat.captures?.map(f => f.artifactId)).toEqual(['draft', 'sent']);
  await render(composer());
  act(() => store.activateVoiceCaptures('chat', 'B'));
  expect(store.takeVoiceCaptures('chat', 'task', 'B')).toBeUndefined();
  input(editor(), 'typed'); await click('Send');
  expect(submit.mock.calls[0][1].attachmentArtifactIds).toEqual(['draft']);
});

it('drops a screen upload resolving during the hangup animation', async () => {
  const { d } = await startScreenCall();
  let finish!: (id: string) => void;
  d.upload.mockReset().mockImplementation(() => new Promise(resolve => { finish = resolve; }));
  await selectScreen(); await crop(110, 80);
  expect(d.upload).toHaveBeenCalledOnce();
  await click('Hang up');
  await act(async () => finish('late'));
  expect(state().threads.chat.captures ?? []).toEqual([]);
});

it.each(['badge', 'close', 'switch'])('invalidates a slow Library text preview on %s', async mode => {
  vi.spyOn(api, 'listThreadArtifacts').mockResolvedValue({ thread_id: 'chat', has_more: false,
    items: [{ artifact_id: 'text', filename: 'slow.txt', seq: 1, origin: 'assistant', created_at: '', turn_id: 't' }] });
  let finish!: (text: string) => void;
  vi.spyOn(api, 'fetchArtifactText').mockImplementation(() => new Promise(resolve => { finish = resolve; }));
  const file = { filename: 'point-and-chat-2.png', artifactId: 'screen' };
  await render(h('div', {}, h(Library, { tid: 'chat' }), h(CaptureBadge, { file })));
  if (mode !== 'badge') await click(file.filename);
  await click('slow.txt');
  if (mode === 'badge') await click(file.filename);
  else if (mode === 'close') act(() => state().setFullscreenFile(null));
  else act(() => state().selectBot('b'));
  await act(async () => finish('stale'));
  if (mode === 'badge') expect(state().fullscreenFile?.previewUrl).toBe(api.artifactInlineUrl('screen'));
  else expect(state().fullscreenFile).toBeNull();
});

it('renders ordinary point-and-chat files as attachments, inferring only historical PNG captures', async () => {
  const thread = createEmptyThreadProjection('chat');
  thread.messages = [{ id: 'user', role: 'user', seq: 1, content: 'files', artifacts: [
    { artifactId: 'pdf', filename: 'point-and-chat-report.pdf' },
    { artifactId: 'text', filename: 'point-and-chat-1.txt' },
    { artifactId: 'fake', filename: 'point-and-chat-2.png', mimeType: 'text/plain' },
    { artifactId: 'old', filename: 'point-and-chat-3.PNG' },
    { artifactId: 'explicit', filename: 'renamed.png', source: 'point_and_chat' },
  ] }];
  await render(h(MessageStream, { bot, thread, threadInboxItems: [], onLoadOlder: vi.fn(), onStarterClick: vi.fn(),
    onLongPress: vi.fn(), onQuote: vi.fn() }));
  expect(host.textContent).toContain('point-and-chat-report.pdf');
  expect([...host.querySelectorAll<HTMLImageElement>('img[width="28"]')].map(img => img.alt)).toEqual(['point-and-chat-3.PNG', 'renamed.png']);
});
