// @vitest-environment jsdom
import { act, createElement as h, useState } from 'react';
import { createRoot, type Root } from 'react-dom/client';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import type { Bot } from '../../../api/types';
import { api } from '../../../api/client';
import { createEmptyThreadProjection, useAppStore } from '../../../state/store';
import { RafDeltaBatcher } from '../../../state/rafBatcher';
import { enqueueDelta, resyncHistory, SidebarDivider } from '../../../views/WorkbenchView';
import { AssistantAvatar } from '../../common/Avatar';
import { botView, FloatingTaskBar } from '../FloatingTaskBar';
import { ToolProgressPill } from '../ToolProgressPill';

const state = useAppStore.getState;
const bot: Bot = { bot_id: 'a', thread_id: 'chat', main_thread_id: 'chat', slug: 'demo', hidden: false,
  user_id: 'user', session_id: 's', lifecycle_status: 'ACTIVE', created_at: '', is_primary: false };
let root: Root, host: HTMLDivElement;
beforeEach(() => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true);
  state().resetSessionState();
  state().setLocale('en-US');
  host = document.body.appendChild(document.createElement('div'));
  root = createRoot(host);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

it('tracks workspace-relative widths, snaps and reopens on one capture, and remembers the expanded size', () => {
  function Workspace() {
    const [drag, onDrag] = useState<number>();
    const stored = useAppStore(s => s.sidebarCollapsed ? 88 : s.sidebarWidth);
    return h('div', { className: 'grok-workspace' }, h(SidebarDivider, { width: drag ?? stored, onDrag }));
  }
  state().setSidebarWidth(364);
  act(() => root.render(h(Workspace)));
  const divider = host.querySelector<HTMLElement>('[role=separator]')!;
  divider.parentElement!.getBoundingClientRect = () => new DOMRect(40, 0, 1400, 800);
  divider.setPointerCapture = vi.fn();
  function pointer(type: string, width: number) {
    act(() => { divider.dispatchEvent(new MouseEvent(type, { clientX: width + 40, bubbles: true })); });
  }
  const size = () => Number(divider.getAttribute('aria-valuenow'));
  pointer('pointerdown', 364);
  for (const [input, expected] of [[205, 280], [144, 280], [143, 88], [168, 88], [169, 280]]) {
    pointer('pointermove', input);
    expect(size()).toBe(expected);
  }
  pointer('pointerup', 169);
  expect(size()).toBe(280);
  expect(state().sidebarWidth).toBe(280);
  pointer('pointerdown', 280);
  pointer('pointermove', 90);
  pointer('pointerup', 90);
  expect(size()).toBe(88);
  expect(host.querySelector('[role=separator]')).toBe(divider);
  pointer('pointerdown', 88);
  pointer('pointermove', 390);
  pointer('pointercancel', 390);
  expect(size()).toBe(88);
  const key = (key: string) => act(() => { divider.dispatchEvent(new KeyboardEvent('keydown', { bubbles: true, key })); });
  key('ArrowRight');
  expect(size()).toBe(280);
  key('ArrowLeft');
  expect(size()).toBe(88);
});

it('falls back to snapshot messages after a resync history error without losing pagination', async () => {
  state().hydrateThreadHistory('chat', [{ seq: 5, role: 'user', content: 'prompt' }], 5);
  const snap = { thread_id: 'chat', session_id: 's', status: 'IDLE', applied_seq: 7, last_seq: 7,
    delta_cursor: '0-0', messages: [{ seq: 6, role: 'assistant', content: 'recovered' }] };
  state().applyThreadSnapshot('chat', snap);
  vi.spyOn(api, 'getThreadHistory').mockRejectedValue(new Error('offline'));
  await resyncHistory('chat', snap, () => true);
  expect(state().threads.chat.messages).toHaveLength(1);
  await resyncHistory('chat', snap, () => false);
  expect(state().threads.chat).toMatchObject({ appliedSeq: 7, nextBeforeSeq: 5,
    messages: [{ content: 'prompt' }, { content: 'recovered' }] });
});

it('isolates unflushed tokens when the next turn starts with a delta', () => {
  const batch = new RafDeltaBatcher((id, chunk) => state().flushStreamingDelta(id, chunk.text, chunk.thinking));
  const send = (turn_id: string, text: string, delta_id: string) => enqueueDelta(batch, 'chat', { turn_id, text, delta_id, kind: 'assistant.text.delta' });
  send('old', 'discard', '9-0');
  send('next', 'new', '1-0');
  send('old', 'late', '10-0');
  send('next', ' answer', '2-0');
  batch.flushNow();
  expect(state().threads.chat).toMatchObject({ activeTurnId: 'next', streamingText: 'new answer' });
});

it('keeps public previews independent of live phases and suppresses stale terminal animation', () => {
  const thread = createEmptyThreadProjection('chat');
  thread.messages = [
    { id: '1', role: 'assistant', seq: 1, content: '**Done**\n [report](https://example.org)', createdAt: '2026-01-02' },
    { id: '2', role: 'assistant', seq: 2, content: 'private', toolOutput: true },
    { id: '3', role: 'system', seq: 3, content: 'relay', peer: { kind: 'message_from_bot' } },
    { id: '4', role: 'assistant', seq: 4, content: '  ' },
  ];
  const progress = { turn_id: 'current', current_action: 'synthesizing', status: 'RUNNING', summary: 'Summary', updated_at: '2026-01-01' };
  const live = { ...bot, progress_json: progress };
  expect(botView(live, thread, 'en-US')).toMatchObject({ indicator: 'dots', preview: 'Done report' });
  act(() => root.render(h(FloatingTaskBar, { bot: live, thread })));
  expect(host.querySelectorAll('.grok-dot')).toHaveLength(0);
  expect(host.querySelector('svg')).toBeTruthy();
  expect(host.querySelector('.grok-live-status')?.textContent).toBe('Putting it together');
  act(() => root.render(h(FloatingTaskBar, { bot: { ...bot, progress_json: { status: 'RUNNING' } }, thread })));
  expect(host.querySelectorAll('.grok-dot')).toHaveLength(3);
  expect(host.querySelector('.grok-live-status')?.textContent).toBe('Mulling it over');
  expect(host.querySelector('button, svg')).toBeNull();
  progress.updated_at = '2026-01-03';
  progress.current_action = 'writing_file';
  expect(botView(live, thread, 'zh-CN')).toMatchObject({ indicator: 'avatar', preview: 'Summary', label: '正在保存文件…' });
  thread.activeTurnId = 'current';
  thread.activeTurnStatus = 'RUNNING';
  progress.current_action = 'waiting_peers';
  expect(botView(live, thread, 'en-US')).toMatchObject({ indicator: 'dots', label: 'Waiting for other bots' });
  progress.status = 'IDLE';
  expect(botView(live, thread, 'en-US').indicator).toBe('static');
});

it('renders no progress line without a live turn', () => {
  act(() => root.render(h(ToolProgressPill, {})));
  expect(host.firstChild).toBeNull();
});

it('keeps Stop alongside the live avatar, phase and cloud badge during tool execution', () => {
  const thread = createEmptyThreadProjection('chat');
  thread.activeTurnId = 'current';
  thread.activeTurnStatus = 'RUNNING';
  thread.activeTools = [
    { stepId: '1', toolName: 'search', status: 'failed' },
    { stepId: '2', toolName: 'exec', status: 'running', executionKind: 'CLOUD' },
  ];
  act(() => root.render(h(FloatingTaskBar, { bot, thread })));
  expect(host.querySelector('svg')).toBeTruthy();
  expect(host.querySelector('.grok-live-status')?.textContent).toBe('Running a command on cloud computer…');
  expect(host.querySelector('.grok-cloud-badge')?.textContent).toBe('Cloud');
  expect(host.textContent).not.toMatch(/\bsteps?\b/i);
  expect(host.querySelector('button')?.textContent).toBe('Stop');
  expect(host.querySelector('[aria-expanded], [class*="chevron"], [class*="triangle"]')).toBeNull();
});

it('keeps body, gaze and blink independent and restarts the switch animation on identity change', () => {
  act(() => root.render(h(AssistantAvatar, { bot, switchKey: 'a' })));
  const svg = host.querySelector('svg.bot-switch');
  expect(svg?.querySelectorAll('.bot-body > .bot-gaze > .bot-eyes > rect')).toHaveLength(2);
  expect(svg?.querySelector('path')).not.toBeNull();
  act(() => root.render(h(AssistantAvatar, { bot, switchKey: 'b' })));
  expect(host.querySelector('svg')).not.toBe(svg);
});
