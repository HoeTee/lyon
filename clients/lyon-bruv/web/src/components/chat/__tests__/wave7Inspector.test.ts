/// <reference types="vite/client" />
// @vitest-environment jsdom
import { act, createElement as h, Fragment } from 'react';
import { createRoot, type Root } from 'react-dom/client';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { api, LyonClient } from '../../../api/client';
import type { Bot, BotBundleView, InstalledPackage, Reaction, ThreadArtifactsPage, UserMemory } from '../../../api/types';
import { classifyKnowledge } from '../../../state/botKnowledge';
import { setReplyTarget, toggleReaction, useAppStore, visibleReactions } from '../../../state/store';
import { KnowledgeCard } from '../../../views/KnowledgeCard';
import { BotManageModal } from '../../../views/BotManageModal';
import { messageGrouping } from '../../../utils/messageGrouping';
import { ErrorBoundary } from '../../common/ErrorBoundary';
import { Library } from '../../drawer/Library';
import { MessageBubble } from '../MessageStream';
import { Composer } from '../Composer';
import css from '../../../index.css?raw';

const state = useAppStore.getState;
const initial = state();
const bot = { bot_id: 'b', slug: 'test', thread_id: 'a' } as Bot;
let root: Root;
const find = (label: string) => [...document.querySelectorAll('button')].find(b => b.textContent === label || b.title === label || b.ariaLabel === label)!;
const click = (label: string) => act(async () => find(label).click());
beforeEach(() => {
  vi.spyOn(api, 'listMemories').mockResolvedValue([]);
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true);
  vi.stubGlobal('ResizeObserver', class { observe() {} disconnect() {} unobserve() {} });
  useAppStore.setState({ locale: 'en-US', user: { user_id: 'me', username: 'me', role: 'user' }, threads: {} });
  root = createRoot(document.body.appendChild(document.createElement('div')));
});
afterEach(async () => {
  await act(async () => root.unmount());
  document.body.replaceChildren();
  useAppStore.setState(initial);
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

it('offers Reload and a working independent close for a rejected drawer chunk; a new region recovers', async () => {
  vi.spyOn(console, 'error').mockImplementation(() => {});
  function Broken(): never { throw new Error('Failed to fetch dynamically imported module'); }
  const close = vi.fn();
  await act(async () => root.render(h(ErrorBoundary, { key: 'drawer:a', regionName: 'drawer', onDismiss: close, children: h(Broken) })));
  expect(find('Reload')).toBeTruthy();
  await click('Close');
  expect(close).toHaveBeenCalledOnce();
  await act(async () => root.render(h(ErrorBoundary, { key: 'drawer:b', children: 'restored' })));
  expect(document.body.textContent).toBe('restored');
});

it('renders no toolbar even transiently before the first output, paginates past uploads and resets on switch', async () => {
  const seen: Node[] = [];
  const observer = new MutationObserver(records => records.forEach(r => seen.push(...r.addedNodes)));
  observer.observe(document.body, { subtree: true, childList: true });
  let finish!: (page: ThreadArtifactsPage) => void;
  const page = { thread_id: 'a', has_more: true, next_before_seq: 4,
    items: [{ artifact_id: 'file', origin: 'user', seq: 5, created_at: '', turn_id: '' }] };
  const list = vi.spyOn(api, 'listThreadArtifacts').mockResolvedValueOnce(page).mockImplementationOnce(() => new Promise(resolve => { finish = resolve; }))
    .mockResolvedValue({ ...page, items: [], has_more: false });
  const workspaces = vi.spyOn(api, 'listWorkspaces');
  await act(async () => root.render(h(Library, { tid: 'a' })));
  expect(list).toHaveBeenCalledTimes(2);
  expect(document.body.textContent).toBe('Pages, files, and apps this Bot makes show up here');
  expect(seen.some(n => n instanceof Element && (n.matches('input,button') || n.querySelector('input,button')))).toBe(false);
  observer.disconnect();
  await act(async () => finish({ ...page, has_more: false, items: [{ ...page.items[0], origin: 'tool' }] }));
  expect(document.querySelector('[type=search]')).toBeTruthy();
  await act(async () => root.render(h(Library, { tid: 'b' })));
  expect(document.querySelector('input,button')).toBeNull();
  expect(workspaces).not.toHaveBeenCalled();
});

it('ignores late artifacts from another thread', async () => {
  let finish!: (page: ThreadArtifactsPage) => void;
  vi.spyOn(api, 'listThreadArtifacts').mockImplementationOnce(() => new Promise(resolve => { finish = resolve; }))
    .mockResolvedValue({ thread_id: 'b', items: [], has_more: false });
  await act(async () => root.render(h(Library, { tid: 'a' })));
  await act(async () => root.render(h(Library, { tid: 'b' })));
  await act(async () => finish({ thread_id: 'a', has_more: false, items: [{ artifact_id: 'old', origin: 'assistant', seq: 1, created_at: '', turn_id: '' }] }));
  expect(document.querySelector('input,button')).toBeNull();
});

it('shows only bound documents and bot rules, and creates, edits and deletes rules inline', async () => {
  const rule: UserMemory = { memory_id: 'r', user_id: 'me', scope: 'BOT', bot_id: 'b', kind: 'RULE',
    key: 'Style', content: 'Be brief', revision: 1, created_at: '', updated_at: 'noisy timestamp' };
  vi.mocked(api.listMemories).mockResolvedValueOnce([{ ...rule, kind: 'FACT', content: 'private fact' },
    { ...rule, bot_id: 'other', content: 'other rule' }]);
  const create = vi.spyOn(api, 'createMemory').mockResolvedValue(rule);
  const edit = vi.spyOn(api, 'updateMemory').mockResolvedValue({ ...rule, content: 'Use bullets' });
  const remove = vi.spyOn(api, 'deleteMemory').mockResolvedValue();
  const data = classifyKnowledge({ skills: [], servers: [], packages: [], presets: [] }, 'me', {
    bot_id: 'b', available: [], mounted: [{ id: 'doc', kind: 'document', display_name: 'Handbook' } as BotBundleView],
  });
  const knowledge = { data, busy: false, failed: false, update: vi.fn(), refresh: vi.fn() };
  await act(async () => root.render(h(KnowledgeCard, { bot, knowledge })));
  expect([...document.querySelectorAll('section')].map(s => s.querySelector('h3')?.textContent)).toEqual(['Skills', 'References', 'Rules']);
  expect(document.body.textContent).toContain('Handbook');
  expect(document.body.textContent).toContain('No rules yet');
  expect(document.body.textContent).not.toMatch(/other rule|private fact/);
  expect(api.listMemories).toHaveBeenCalledWith({ scope: 'BOT', botId: 'b' });
  function input(selector: string, value: string) {
    const field = document.querySelector(selector)!;
    Object.getOwnPropertyDescriptor(Object.getPrototypeOf(field), 'value')!.set!.call(field, value);
    act(() => { field.dispatchEvent(new Event('input', { bubbles: true })); });
  }
  await click('Add Rule');
  input('input', 'Style');
  input('textarea', 'Be brief');
  await click('Save');
  expect(create).toHaveBeenCalledWith({ scope: 'BOT', botId: 'b', kind: 'RULE', key: 'Style', content: 'Be brief' });
  expect(document.body.textContent).toContain('Be brief');
  expect(document.body.textContent).not.toContain(rule.updated_at);
  await click('Edit');
  input('textarea', 'Use bullets');
  await click('Save');
  expect(edit).toHaveBeenCalledWith('r', { key: 'Style', content: 'Use bullets', kind: 'RULE', expectedRevision: 1 });
  expect(document.body.textContent).toContain('Use bullets');
  await click('Delete');
  expect(remove).toHaveBeenCalledWith('r');
  expect(document.body.textContent).toContain('No rules yet');
  await act(async () => root.render(h(KnowledgeCard, { bot: { ...bot, bot_id: 'next' }, knowledge: { ...knowledge, data: undefined } })));
  expect(api.listMemories).toHaveBeenLastCalledWith({ scope: 'BOT', botId: 'next' });
  expect(document.body.textContent).not.toContain('No references yet');
});

it('distinguishes pending, failed and empty knowledge, and displays legacy Bot rules', async () => {
  let reject!: () => void;
  vi.mocked(api.listMemories).mockReturnValueOnce(new Promise((_, fail) => { reject = fail; }))
    .mockResolvedValueOnce([{ memory_id: 'legacy', scope: 'BOT', bot_id: 'b', key: 'Style', content: 'Keep it short' } as UserMemory]);
  const knowledge = { data: undefined, busy: true, failed: false, update: vi.fn(), refresh: vi.fn() };
  const emptyCopy = /No (skills|references|rules) yet/;
  await act(async () => root.render(h(KnowledgeCard, { bot, knowledge })));
  expect(document.body.textContent).not.toMatch(emptyCopy);
  expect(document.querySelectorAll('[role=status]')).toHaveLength(3);
  await act(async () => {
    reject();
    root.render(h(KnowledgeCard, { bot, knowledge: { ...knowledge, busy: false, failed: true } }));
  });
  expect(document.body.textContent).not.toMatch(emptyCopy);
  expect(document.querySelectorAll('[role=alert]')).toHaveLength(3);
  await act(async () => document.querySelector<HTMLButtonElement>('section:last-child [role=alert] button')!.click());
  expect(document.body.textContent).toContain('Keep it short');
  const data = classifyKnowledge({ skills: [], servers: [], packages: [], presets: [] }, 'me');
  await act(async () => root.render(h(KnowledgeCard, { bot, knowledge: { ...knowledge, busy: false, data } })));
  expect(document.body.textContent).toContain('No skills yet');
  expect(document.body.textContent).toContain('No references yet');
});

it('removes inherited skills through the package and restores disabled siblings individually', async () => {
  const data = classifyKnowledge({ skills: ['active', 'off', 'implicit'].map(name => ({ skill_id: name, name, package_id: 'p' })),
    servers: [], presets: [], packages: [{ package_id: 'p', display_name: 'Pack' } as InstalledPackage] }, 'me', {
    bot_id: 'b', mounted: [{ id: 'pkg:p', kind: 'package', enabled: true },
      { id: 'skill:active', kind: 'skill', enabled: true, inherited: true }] as BotBundleView[],
    available: [{ id: 'skill:off', kind: 'skill', enabled: false, mode: 'DISABLED' } as BotBundleView],
  });
  expect(data.own).toEqual(new Set(['skill:active', 'skill:implicit']));
  const update = vi.fn();
  await act(async () => root.render(h(KnowledgeCard, { bot, knowledge: { data, update, busy: false, failed: false, refresh: vi.fn() } })));
  const active = document.querySelector('p[title="active"]')!.parentElement!.parentElement!;
  expect(active.querySelector('small')?.textContent).toBe('Pack');
  expect(active.querySelector('button')?.textContent).toBe('Remove package');
  await act(async () => active.querySelector('button')!.click());
  expect(update).toHaveBeenCalledWith('pkg:p', { enabled: false });
  await click('Plugins 3Show');
  const restore = document.querySelector('p[title="off"]')!.parentElement!.parentElement!.querySelector('button')!;
  expect(restore.textContent).toBe('Add');
  await act(async () => restore.click());
  expect(update).toHaveBeenCalledWith('skill:off', { enabled: true, mode: 'ATTACHED' });
});

it('offers only package and standalone controls for inherited MCP tools', async () => {
  const data = classifyKnowledge({ skills: [], servers: [], presets: [], packages: [] }, 'me', {
    bot_id: 'b', available: [], mounted: [
      { id: 'pkg:p', kind: 'package', display_name: 'Pack', tools_count: 2, tool_names: ['read', 'write'], disabled_tools: ['write'], mode: 'PINNED_ALWAYS' },
      { id: 'mcp:child', kind: 'mcp', display_name: 'Inherited', inherited: true, tool_names: ['read'] },
      { id: 'mcp:direct', kind: 'mcp', display_name: 'Direct', tool_names: ['search'], mode: 'ATTACHED' },
    ] as BotBundleView[],
  });
  const update = vi.fn().mockResolvedValue(undefined);
  await act(async () => root.render(h(BotManageModal, { bot, knowledge: { data, update, busy: false, failed: false, refresh: vi.fn() } })));
  const tools = [...document.querySelectorAll<HTMLInputElement>('[data-disclosure] input[type=checkbox]')];
  expect(tools.map(input => input.parentElement?.textContent)).toEqual(['read', 'write', 'search']);
  await act(async () => tools[0].click());
  expect(update).toHaveBeenCalledWith('pkg:p', { enabled: true, mode: 'PINNED_ALWAYS', disabled_tools: ['write', 'read'] });
  await act(async () => tools[2].click());
  expect(update).toHaveBeenCalledWith('mcp:direct', { enabled: true, mode: 'ATTACHED', disabled_tools: ['search'] });
});

it('previews 8 actual skills independently per group and attaches package children via the parent', async () => {
  const skills = ['mine', 'builtin', 'plugin'].flatMap(kind => Array.from({ length: 9 }, (_, i) => ({
    skill_id: kind + i, name: kind + i, owner_user_id: 'me', source: kind === 'builtin' ? 'SYSTEM' : undefined,
    package_id: kind === 'plugin' ? 'pack' : undefined,
  })));
  const data = classifyKnowledge({ skills: [...skills, skills[0]], servers: [{ server_id: 'm', name: 'Connector' }], presets: [],
    packages: [{ package_id: 'pack' } as InstalledPackage] }, 'me', { bot_id: 'b',
    mounted: [{ id: 'mcp:m', kind: 'mcp' } as BotBundleView], available: [{ id: 'pkg:pack', kind: 'package' } as BotBundleView] });
  const update = vi.fn();
  await act(async () => root.render(h(KnowledgeCard, { bot, knowledge: { data, update, busy: false, failed: false, refresh: vi.fn() } })));
  expect(document.body.textContent).toContain('No skills yet');
  expect(document.body.textContent).not.toContain('Connector');
  const sections = [...document.querySelectorAll('[data-skill-group]')];
  expect(sections).toHaveLength(3);
  for (const section of sections) {
    expect(section.textContent).toContain('9');
    await act(async () => section.querySelector('button')!.click());
    expect(section.querySelectorAll('p[title]')).toHaveLength(8);
  }
  await click('Show all');
  expect(sections.map(section => section.querySelectorAll('p[title]').length)).toEqual([9, 8, 8]);
  await click('Add package');
  expect(update).toHaveBeenCalledWith('pkg:pack', { enabled: true, mode: 'ATTACHED' });
  Object.defineProperty(HTMLDialogElement.prototype, 'showModal', { configurable: true, value(this: HTMLDialogElement) { this.open = true; } });
  try {
    await click('Add');
    await click('New skill');
    expect([...document.querySelectorAll('dialog [name]')].map(el => el.getAttribute('name'))).toEqual(['name', 'body']);
    expect(find('Save skill').disabled).toBe(true);
    await click('Cancel');
    expect(document.querySelector('dialog')).toBeNull();
  } finally { Reflect.deleteProperty(HTMLDialogElement.prototype, 'showModal'); }
});

function history() {
  for (const tid of ['a', 'b']) state().hydrateThreadHistory(tid, [1, 2, 3].map(seq => ({
    seq, message_id: String(seq), content: 'same', role: seq === 3 ? 'user' : 'assistant',
  })), 0);
}

it('keeps role-specific side actions and links duplicate-text replies to the selected ID', async () => {
  history();
  const messages = state().threads.a.messages;
  const quote = vi.fn((target: Parameters<typeof setReplyTarget>[1]) => setReplyTarget('a', target));
  await act(async () => root.render(h(Fragment, {}, ...messages.map((message, i) => h(MessageBubble, { key: message.id, message,
    threadId: 'a', group: messageGrouping(messages)[i], streaming: false, entering: false, onLongPress: vi.fn(), onQuote: quote })))));
  const bars = [...document.querySelectorAll('.message-hover-actions')];
  expect(bars.map(bar => [...bar.querySelectorAll('button')].map(b => b.title))).toEqual([['React','Reply','More'], ['React','Reply','More'], ['More','Reply']]);
  expect(bars[1].classList.contains('left-full')).toBe(true);
  expect(bars[2].classList.contains('right-full')).toBe(true);
  await act(async () => bars[1].querySelector<HTMLButtonElement>('[title=Reply]')!.click());
  expect(quote).toHaveBeenCalledOnce();
  expect(state().threads.a.replyTarget).toEqual({ threadId: 'a', messageId: '2', excerpt: 'same' });
  expect(state().threads.b.replyTarget).toBeUndefined();
  await click('React');
  expect(find('👍')).toBeTruthy();
  await act(async () => { document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape' })); });
  expect(find('👍')).toBeUndefined();
});

it('retains the quoted target and clean draft on failure; clears on success', async () => {
  history();
  setReplyTarget('a', { threadId: 'a', messageId: '2', excerpt: 'same' });
  const submit = vi.spyOn(api, 'submitTurn').mockRejectedValueOnce(new Error()).mockResolvedValueOnce({ turn_id: 'turn' } as Awaited<ReturnType<typeof api.submitTurn>>);
  await act(async () => root.render(h(Composer, { threadId: 'a', bot, activeTurnId: null, activeTurnRevision: 0, activeTurnStatus: 'IDLE', onOpenVoiceSession: vi.fn(), voiceSessionOpen: false })));
  const input = document.querySelector('textarea')!;
  expect(input.value).toBe('');
  expect(input.placeholder).toBe('Reply...');
  expect(input.closest('.composer-shell')?.querySelector('.reply-preview')?.textContent).toBe('same');
  await act(async () => {
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value')!.set!.call(input, 'Answer');
    input.dispatchEvent(new Event('input', { bubbles: true }));
  });
  const send = () => act(async () => { input.dispatchEvent(new KeyboardEvent('keydown', { key: 'Enter', bubbles: true })); });
  await send();
  expect(submit).toHaveBeenCalledWith('a', expect.objectContaining({ text: 'Answer', reply_to: { message_id: '2', excerpt: 'same' } }));
  expect(input.value).toBe('Answer');
  expect(find('Cancel reply')).toBeTruthy();
  await send();
  expect(find('Cancel reply')).toBeUndefined();
  expect(state().threads.a.messages.at(-1)?.reply_to?.message_id).toBe('2');
});

it('reconciles SSE, late HTTP, undo and failed optimistic reactions by thread and ID', async () => {
  history();
  const reaction = { message_id: '2', user_id: 'me', emoji: '👍', active: true };
  let finish!: (r: Reaction) => void;
  vi.spyOn(api, 'toggleMessageReaction').mockImplementationOnce(() => new Promise(resolve => { finish = resolve; })).mockRejectedValueOnce(new Error('offline'));
  const pending = toggleReaction('a', '2', '👍');
  const current = () => visibleReactions(state().threads.a.messages[1]).map(r => r.emoji);
  expect(current()).toEqual(['👍']);
  const emit = (seq: number, payload: Reaction) => state().applyPlane2Durable({ thread_id: 'a', seq, kind: 'message.reaction', payload: { ...payload } });
  emit(4, reaction);
  emit(5, { ...reaction, emoji: '🔥' });
  expect(current()).toEqual(['👍', '🔥']);
  emit(6, { ...reaction, active: false });
  finish(reaction);
  await pending;
  expect(current()).toEqual(['🔥']);
  await expect(toggleReaction('a', '2', '🔥')).rejects.toThrow('offline');
  expect(current()).toEqual(['🔥']);
  expect(visibleReactions(state().threads.a.messages[0])).toEqual([]);
  expect(visibleReactions(state().threads.b.messages[1])).toEqual([]);
  expect(state().threads.a.appliedSeq).toBe(6);
  state().applyPlane2Durable({ thread_id: 'a', seq: 7, kind: 'user_message', payload: { message_id: '7', content: 'same', reply_to: { message_id: '2', excerpt: 'same' } } });
  expect(state().threads.a.messages.at(-1)?.reply_to?.message_id).toBe('2');
  expect(state().threads.a.messages[2].reply_to).toBeUndefined();
});

it('reserves red for hangup and uses a dim silence track', () => {
  expect(css).toMatch(/\.voice-actions button:last-child \{ background: #E5484D/);
  expect(css).not.toMatch(/aria-pressed[^{}]*\{[^}]*#E5484D/i);
  expect(css).toContain('.voice-wave i { opacity: .32');
});

it('uses the negotiated Plan 025 routes, encoded identifiers and exact wire fields', async () => {
  const client = new LyonClient();
  const fetch = vi.fn(async (_url: string, _init: RequestInit) => new Response(JSON.stringify({ features: { reply_to: true, message_reactions: true, speech_provider_patch: true } })));
  vi.stubGlobal('fetch', fetch);
  const reply_to = { message_id: '17', excerpt: 'a line' };
  await client.submitTurn('a/b', { text: 'answer', reply_to });
  await client.toggleMessageReaction('a/b', '17', '🔥');
  await client.patchSpeechProvider('p/q', { voice: 'Luna' });
  const calls = fetch.mock.calls.map(([url, init]) => [url, init.method, init.body && JSON.parse(String(init.body))]);
  expect(calls).toEqual([
    ['/v1/capabilities', 'GET', undefined],
    ['/v1/threads/a%2Fb/turns', 'POST', { input: 'answer', reply_to, request_id: expect.any(String), execution_hint: 'CLOUD' }],
    ['/v1/threads/a%2Fb/messages/17/reactions/toggle', 'POST', { emoji: '🔥', request_id: expect.any(String) }],
    ['/v1/speech/providers/p%2Fq', 'PATCH', { voice: 'Luna' }],
  ]);
});

it('preserves newer reaction events across a stale resync page, then accepts a fresh history snapshot', () => {
  history();
  const item = { seq: 2, role: 'assistant', message_id: '2', content: 'same', reactions: [] };
  state().applyPlane2Durable({ thread_id: 'a', seq: 8, kind: 'message.reaction', payload: { message_id: '2', user_id: 'me', active: true, emoji: '🎉' } });
  state().hydrateThreadHistory('a', [item], 0, false, 5);
  expect(visibleReactions(state().threads.a.messages[1])).toHaveLength(1);
  state().hydrateThreadHistory('a', [item], 0, false, 9);
  expect(visibleReactions(state().threads.a.messages[1])).toHaveLength(0);
});
