// @vitest-environment jsdom
import { act, createElement as h, type ReactElement } from 'react';
import { createRoot, type Root } from 'react-dom/client';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { api } from '../../../api/client';
import type { Bot, BotBundleView, InboxItem } from '../../../api/types';
import { createEmptyThreadProjection, refreshInbox, useAppStore } from '../../../state/store';
import { RafDeltaBatcher } from '../../../state/rafBatcher';
import { enqueueDelta, navigateAssistant, VoiceCallHistory } from '../../../views/WorkbenchView';
import { NeedsYouModal } from '../../../views/NeedsYouModal';
import { CreateAssistantModal } from '../../../views/CreateAssistantModal';
import { FullscreenFileViewer } from '../../../views/FullscreenFileViewer';
import { SettingsModal } from '../../../views/SettingsModal';
import { PermissionsSettings } from '../../../views/settings/PermissionsSettings';
import { vaultItems } from '../../../views/settings/settingsHelpers';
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

it('routes first-send Guide and Stop to the acknowledged turn, including cancellation without an SSE echo', async () => {
  vi.spyOn(api, 'submitTurn').mockResolvedValue({ turn_id: 'id', thread_id: 'chat', status: 'QUEUED', cursor: 0 });
  const control = vi.spyOn(api, 'controlTurn').mockImplementation(async (thread_id, turn_id, { kind }) => ({
    thread_id, turn_id, status: kind === 'CANCEL' ? 'CANCELLED' : 'RUNNING', kind, revision: 3, serial: 1,
  }));
  await render(composer());
  input(editor(), 'go');
  await click('Send');
  await render(composer());
  expect(button('Stop').disabled).toBe(false);
  input(editor(), 'adjust');
  await click('Guide');
  await render(composer());
  await click('Stop');
  expect(control).toHaveBeenNthCalledWith(1, 'chat', 'id', expect.objectContaining({ kind: 'STEER', text: 'adjust' }));
  expect(control).toHaveBeenNthCalledWith(2, 'chat', 'id', { kind: 'CANCEL', expectedRevision: 3 });
  expect(state().threads.chat.activeTurnId).toBeNull();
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
  expect(host.querySelector('button[aria-expanded]:not([title]), .lucide-chevron-right, .lucide-triangle-alert, .lucide-check')).toBeNull();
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
  let mic: Recognition;
  class Recognition { onresult = vi.fn(); start() { mic = this; } abort() {} }
  vi.stubGlobal('SpeechRecognition', Recognition);
  useAppStore.setState({ voiceEngine: 'browser' });
  await render(composer());
  input(editor(), 'Hi @');
  key('Enter');
  editor().setSelectionRange(3, editor().value.length - 1);
  await act(async () => host.querySelector<HTMLButtonElement>('button[aria-label="Dictate"]')!.click());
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
