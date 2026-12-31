// @vitest-environment jsdom
import { act, createElement } from 'react';
import { createRoot } from 'react-dom/client';
import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it, vi } from 'vitest';
import type { Bot, VoiceCall } from '../../../api/types';
import { createEmptyThreadProjection, useAppStore } from '../../../state/store';
import { getMessages } from '../../../i18n';
import { MessageStream } from '../MessageStream';
import { api } from '../../../api/client';
import { createVoiceCall } from '../../../utils/voiceCall';
import { realtimeTasks } from '../../../utils/realtimeTasks';
import { submitVoice } from '../VoiceSession';

vi.mock('../ChunkedMarkdown', () => ({ ChunkedMarkdown: ({ content }: { content: string }) => content }));
const scrollToEnd = vi.fn();
vi.mock('@tanstack/react-virtual', () => ({
  useVirtualizer: ({ count, getItemKey }: { count: number; getItemKey: (index: number) => string }) => ({
    getTotalSize: () => count * 96,
    scrollToEnd, takeSnapshot: () => [],
    getVirtualItems: () => Array.from({ length: count }, (_, index) => ({ index, key: getItemKey(index), start: index * 96 })),
  }),
}));

const call: VoiceCall = {
  call_id: 'c', thread_id: 't', bot_id: 'bot', started_at: '2026-01-01T12:00:00Z', ended_at: '2026-01-01T12:00:31Z',
  duration_sec: 31, status: 'completed', title: 'Demo', summary: 'hidden summary', turn_ids: ['spoken'], feedback: 'up',
};

function stream(activeTurnId: string, title = call.title) {
  const thread = createEmptyThreadProjection('t');
  thread.voiceCalls = [{ ...call, title }];
  thread.messages = [
    { id: 'a', seq: 1, turnId: 'spoken', role: 'user', content: 'hidden question' },
    { id: 'b', seq: 2, turnId: 'typed', role: 'user', content: 'typed message' },
  ];
  thread.activeTurnId = activeTurnId;
  thread.streamingText = 'partial reply';
  return createElement(MessageStream, {
    bot: {} as Bot, thread, threadInboxItems: [], onLoadOlder: vi.fn(), onStarterClick: vi.fn(),
    onQuote: vi.fn(), onLongPress: vi.fn(),
  });
}

const render = (activeTurnId: string) => renderToStaticMarkup(stream(activeTurnId));

describe('voice rows in MessageStream', () => {
  it('shows progress before a voice job receipt even in an empty timeline', () => {
    const thread = createEmptyThreadProjection('t');
    thread.activeTurnStatus = 'QUEUED';
    expect(renderToStaticMarkup(createElement(MessageStream, { ...stream('').props, thread }))).toContain('grok-dot');
  });
  it.each(['submit', 'save', 'hangup', 'abort', 'late'] as const)('keeps SSE inside the call while waiting for %s', async stage => {
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true);
    vi.stubGlobal('ResizeObserver', class { observe() {} disconnect() {} });
    const original = useAppStore.getState().threads;
    const thread = createEmptyThreadProjection('t');
    thread.historyLoaded = true;
    thread.messages = [{ id: 'prior', seq: 1, role: 'user', content: 'typed message' }];
    thread.appliedSeq = 1;
    useAppStore.setState({ threads: { t: thread } });
    const session = createVoiceCall('t');
    const screen = { artifactId: 'img', filename: 'point-and-chat-1.png', pending: true, callId: session.id, createdAt: '' };
    useAppStore.setState({ threads: { t: { ...thread, activeVoiceCallId: session.id, captures: [screen] } } });
    const run = new AbortController();
    let accept!: () => void, saved!: () => void;
    const submit = vi.spyOn(api, 'submitTurn').mockImplementation((_, __, signal) => new Promise((resolve, reject) => {
      signal?.addEventListener('abort', () => reject(signal.reason));
      accept = () => resolve({ thread_id: 't', turn_id: 'spoken', status: 'RUNNING', cursor: 2 });
    }));
    vi.spyOn(api, 'saveVoiceCall').mockImplementation((_, body) => new Promise(resolve => {
      saved = () => resolve({ ...call, ...body, ended_at: body.ended_at ?? null });
    }));
    const host = document.createElement('div');
    const root = createRoot(host);
    const state = useAppStore.getState;
    const draw = (open = true) => {
      act(() => root.render(createElement(MessageStream, { ...stream('').props, thread: state().threads.t,
        hiddenCall: open ? session.id : undefined })));
      expect(host.textContent).toContain('typed message');
      expect(host.textContent).not.toMatch(/spoken question|private thought|spoken answer/);
      expect(host.querySelector('.grok-dot, .task-tail')).toBeNull();
      expect(host.querySelectorAll('.lucide-audio-lines')).toHaveLength(open ? 0 : 1);
    };
    try {
      const reply = submitVoice('t', 'spoken question', run.signal, session);
      expect(submit.mock.calls[0][1].attachmentArtifactIds).toEqual(['img']);
      expect(state().threads.t.captures?.[0].pending).toBe(false);
      if (stage === 'save') {
        accept();
        await vi.waitFor(() => expect(api.saveVoiceCall).toHaveBeenCalledOnce());
        expect(state().threads.t.voiceSubmission).toBeUndefined();
      }
      const frame = (seq: number, kind: string, text = '') => state().applyPlane2Durable({ thread_id: 't', turn_id: 'spoken',
        seq, kind, payload: { text, client_request_id: submit.mock.calls[0][1].requestId } });
      if (stage === 'late') {
        run.abort();
        await expect(reply).rejects.toMatchObject({ name: 'AbortError' });
        await session.finish();
        expect(state().threads.t.voiceSubmission).toBeUndefined();
      }
      frame(2, 'user_message', 'spoken question');
      draw();
      frame(3, 'turn.started');
      state().flushStreamingDelta('t', '', 'private thought');
      draw();
      if (stage === 'submit') { accept(); await Promise.resolve(); draw(); }
      if (stage === 'late') {
        frame(4, 'assistant.message', 'spoken answer');
      } else if (stage === 'abort') {
        run.abort();
        void session.finish();
        await expect(reply).rejects.toMatchObject({ name: 'AbortError' });
        expect(state().threads.t.voiceSubmission).toBeUndefined();
      } else {
        frame(4, 'assistant.message', 'spoken answer');
        frame(5, 'turn.completed');
        draw();
        void session.finish();
        if (stage === 'hangup') accept();
        await expect(reply).resolves.toBe('spoken answer');
      }
      draw();
      draw(false);
      const row = host.querySelector('.grok-msg-enter .lucide-audio-lines');
      expect(row).toBeTruthy();
      expect(state().threads.t.voiceCalls).toMatchObject([{ ended_at: expect.any(String), turn_ids: ['spoken'] }]);
      await Promise.resolve();
      saved();
      await session.finish();
      draw(false);
      expect(host.querySelector('.lucide-audio-lines')).toBe(row);
    } finally {
      act(() => root.unmount());
      run.abort();
      useAppStore.setState({ threads: original });
      vi.restoreAllMocks();
      vi.unstubAllGlobals();
    }
  });

  it('keeps the task bar for a typed turn alongside a hidden call', () => {
    const node = stream('typed');
    node.props.thread.activeTurnStatus = 'RUNNING';
    expect(renderToStaticMarkup(createElement(MessageStream, { ...node.props, hiddenCall: call.call_id }))).toContain('grok-dot');
  });
  it('hides a voice tool echo before and after receipt while showing progress, answers and Composer steers', async () => {
    const state = useAppStore.getState;
    const original = state().threads;
    useAppStore.setState({ threads: { t: createEmptyThreadProjection('t') } });
    const run = new AbortController();
    const job = vi.fn();
    const task = realtimeTasks({ threadId: 't', job, finalReply: () => undefined }, run.signal, vi.fn(), vi.fn());
    const draw = () => renderToStaticMarkup(createElement(MessageStream, { ...stream('').props, thread: state().threads.t }));
    const instruction = '列出时间、内容摘要和链接';
    const frame = (seq: number, kind: string, text: string, client_request_id?: string) => state().applyPlane2Durable({
      thread_id: 't', turn_id: 'job', seq, kind, payload: { text, client_request_id },
    });
    let accept!: () => void;
    const submit = vi.spyOn(api, 'submitTurn').mockImplementation((thread_id, { requestId }) => new Promise(resolve => {
      frame(1, 'user.message', instruction, requestId);
      accept = () => resolve({ thread_id, turn_id: 'job', status: 'QUEUED', cursor: 0 });
    }));
    try {
      const result = task('run_bot_task', { instruction, mode: 'background' });
      expect(submit.mock.calls[0][1].requestId).toBeTruthy();
      expect(draw()).not.toContain(instruction);
      expect(draw()).toContain('grok-dot');
      frame(2, 'assistant.message', 'Checking sources');
      expect(draw()).toContain('Checking sources');
      accept();
      await result;
      expect(job).toHaveBeenCalledWith('job');
      expect(draw()).not.toContain(instruction);
      expect(draw()).toContain('grok-dot');
      state().appendOptimisticUserMessage('t', 'Also Monday', undefined, undefined, undefined, { id: 'typed', preserveTurn: true });
      expect(draw()).toContain('Also Monday');
      frame(3, 'user.message', 'Also Monday', 'typed');
      frame(4, 'user.message', 'Legacy steer', submit.mock.calls[0][1].requestId);
      frame(5, 'assistant.message', 'Final results');
      expect(draw()).toContain('Legacy steer');
      expect(draw()).toContain('Also Monday');
      expect(draw()).toContain('Final results');
      expect(draw()).not.toContain(instruction);
    } finally {
      run.abort();
      submit.mockRestore();
      useAppStore.setState({ threads: original });
    }
  });

  it('keeps Brain job progress and its durable result visible even with overlapping voice membership', () => {
    const node = stream('spoken');
    const { thread } = node.props;
    thread.voiceCalls = [{ ...call, job_turn_ids: ['spoken'] }];
    thread.activeTurnStatus = 'RUNNING';
    thread.activeTools = [{ stepId: 's', toolName: 'web_search', status: 'running' }];
    const renderJob = () => renderToStaticMarkup(createElement(MessageStream, { ...node.props, hiddenCall: call.call_id }));
    expect(renderJob()).toContain('grok-live-status');
    thread.messages.push({ id: 'c', seq: 3, role: 'assistant', turnId: 'spoken', content: 'Fresh results' });
    thread.activeTurnId = null;
    thread.activeTurnStatus = 'IDLE';
    thread.activeTools = [];
    thread.streamingText = '';
    thread.messages.push({ id: 'd', seq: 4, role: 'user', turnId: 'spoken', content: 'Typed follow-up' });
    const archive = renderToStaticMarkup(node);
    expect(archive).not.toContain('hidden question');
    expect(archive).toContain('Typed follow-up');
    expect(archive.match(/Fresh results/g)).toHaveLength(1);
  });
  it.each([false, true])('offers only Copy and disabled Copy request ID without an ID (user: %s)', async user => {
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true);
    vi.stubGlobal('ResizeObserver', class { observe() {} disconnect() {} unobserve() {} });
    const node = stream(user ? 'typed' : '');
    if (!user) node.props.thread.messages.push({ id: 'code', seq: 3, role: 'assistant', content: '```ts\nx()\n```' });
    const host = document.createElement('div');
    const root = createRoot(host);
    try {
      await act(async () => root.render(node));
      const bar = [...host.querySelectorAll('.message-hover-actions')].find(el => user || el.parentElement?.textContent?.includes('x()'))!;
      await act(async () => bar.querySelector<HTMLButtonElement>('button[title][aria-expanded]')!.click());
      const t = getMessages(useAppStore.getState().locale);
      const buttons = document.querySelectorAll<HTMLButtonElement>('[data-popover] button');
      expect(buttons).toHaveLength(2);
      expect(buttons[0].textContent).toBe(t.common.copy);
      expect(buttons[1].textContent).toMatch(/Copy request ID|复制请求 ID/);
      expect(buttons[1].disabled).toBe(true);
      expect(host.textContent).not.toContain('partial reply');
    } finally {
      await act(async () => root.unmount());
      vi.unstubAllGlobals();
    }
  });
  it('toggles a timed row without disturbing typed messages', async () => {
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true);
    vi.stubGlobal('ResizeObserver', class { observe() {} disconnect() {} });
    const host = document.createElement('div');
    const root = createRoot(host);
    try {
      await act(async () => root.render(stream('spoken', '')));
      const disclosure = host.querySelector<HTMLButtonElement>('button[aria-expanded]')!;
      expect(disclosure.textContent).toBe(`${getMessages(useAppStore.getState().locale).voiceSession.title}· 00:31`);
      expect(host.textContent).not.toContain('hidden question');
      await act(async () => disclosure.click());
      expect(disclosure.getAttribute('aria-expanded')).toBe('true');
      for (const title of ['Voice chat', 'user: Check the weather\nassistant: Certainly', 'user: Check the weather assistant: Certainly']) {
        await act(async () => root.render(stream('spoken', title)));
        expect(disclosure.textContent).toContain(title === 'Voice chat' ? getMessages(useAppStore.getState().locale).voiceSession.title : 'Check the weather');
        expect(disclosure.textContent).not.toMatch(/user:|assistant:/);
      }
      expect(host.textContent).toMatch(/hidden summary.*hidden question.*partial reply.*typed message/);
      await act(async () => disclosure.click());
      expect(host.textContent).not.toContain('hidden question');
      expect(host.textContent).toContain('typed message');
      await act(async () => disclosure.click());
      const collapse = host.querySelector<HTMLButtonElement>('button[aria-label="Collapse"], button[aria-label="收起"]')!;
      expect(host.querySelector('.voice-archive-body')?.contains(collapse)).toBe(false);
      await act(async () => collapse.click());
      expect(disclosure.getAttribute('aria-expanded')).toBe('false');
      expect(host.querySelector('.voice-archive')).toBeNull();
    } finally {
      await act(async () => root.unmount());
      vi.unstubAllGlobals();
    }
  });
  it.each([true, false])('negotiates rating clears and comment entry with voice_call_v2=%s', async enabled => {
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true);
    vi.stubGlobal('ResizeObserver', class { observe() {} disconnect() {} });
    const host = document.body.appendChild(document.createElement('div'));
    const root = createRoot(host);
    vi.spyOn(api, 'getCachedCapabilities').mockReturnValue({ api_major: 1, contract_version: '1', features: { voice_call_v2: enabled } });
    const patch = vi.spyOn(api, 'updateVoiceCall').mockResolvedValue(call);
    try {
      const node = stream('spoken');
      node.props.thread.voiceCalls = [{ ...call, feedback_comment: 'old' }];
      await act(async () => root.render(node));
      const [up, down] = host.querySelectorAll<HTMLButtonElement>('button[aria-pressed]');
      await act(async () => up.click());
      expect(patch).toHaveBeenCalledWith('t', 'c', enabled ? { feedback: '', feedback_comment: '' } : { feedback: '' });
      await act(async () => down.click());
      expect(!!host.querySelector('textarea')).toBe(enabled);
      expect(patch).toHaveBeenCalledTimes(enabled ? 1 : 2);
      if (!enabled) expect(patch).toHaveBeenLastCalledWith('t', 'c', { feedback: 'down' });
    } finally {
      act(() => root.unmount());
      host.remove();
      vi.restoreAllMocks();
      vi.unstubAllGlobals();
    }
  });

  it('focuses pending feedback, toggles cleanly and keeps the draft through switches and retry', async () => {
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true);
    vi.stubGlobal('ResizeObserver', class { observe() {} disconnect() {} });
    const host = document.body.appendChild(document.createElement('div'));
    const root = createRoot(host);
    const patch = vi.spyOn(api, 'updateVoiceCall').mockRejectedValueOnce(new Error('offline')).mockResolvedValue(call);
    try {
      const node = stream('spoken');
      node.props.thread.voiceCalls = [{ ...call, feedback: '' }];
      await act(async () => root.render(node));
      const [up, down] = host.querySelectorAll<HTMLButtonElement>('button[aria-pressed]');
      const box = () => host.querySelector('textarea')!;
      await act(async () => up.click());
      expect(document.activeElement).toBe(box());
      await act(async () => up.click());
      expect(box()).toBeNull();
      expect(up.ariaPressed).toBe('false');
      await act(async () => down.click());
      expect(document.activeElement).toBe(box());
      act(() => {
        Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value')!.set!.call(box(), 'draft');
        box().dispatchEvent(new Event('input', { bubbles: true }));
      });
      await act(async () => up.click());
      expect(up.ariaPressed).toBe('true');
      expect(down.ariaPressed).toBe('false');
      await act(async () => host.querySelector<HTMLButtonElement>('button[aria-expanded]')!.click());
      expect(box().value).toBe('draft');
      const send = [...host.querySelectorAll('button')].find(b => /^(Send|发送)$/.test(b.textContent || ''))!;
      await act(async () => send.click());
      expect(box().value).toBe('draft');
      expect(up.ariaPressed).toBe('true');
      await act(async () => send.click());
      expect(patch).toHaveBeenLastCalledWith('t', 'c', { feedback: 'up', feedback_comment: 'draft' });
      expect(box()).toBeNull();
    } finally {
      act(() => root.unmount());
      host.remove();
      vi.restoreAllMocks();
      vi.unstubAllGlobals();
    }
  });

  it('renders one collapsed call with independent feedback and suppresses only its own stream', () => {
    const html = render('spoken');
    expect(html).toContain('aria-expanded="false"');
    expect(html).toContain('Demo');
    expect(html).toContain('00:31');
    expect(html).toMatch(/<\/button><button [^>]*aria-pressed="true"/);
    expect(html).toContain('aria-pressed="false"');
    expect(html).toContain('typed message');
    expect(html).not.toMatch(/hidden question|hidden summary|partial reply/);
  });

});


it.each([true, false])('commits a long answer once and follows only a pinned reader (pinned: %s)', async pinned => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true);
  vi.stubGlobal('ResizeObserver', class { observe() {} disconnect() {} });
  vi.useFakeTimers();
  const host = document.createElement('div');
  const root = createRoot(host);
  const initial = stream('typed');
  const thread = initial.props.thread;
  thread.activeTurnStatus = 'RUNNING';
  thread.voiceSubmission = { requestId: 'voice', callId: 'c', afterSeq: 1, text: 'typed message' };
  thread.messages[1].request_id = 'typed';
  try {
    act(() => root.render(initial));
    expect(host.textContent).toContain('typed message');
    expect(host.textContent).not.toContain('partial reply');
    expect(host.querySelectorAll('.grok-dot')).toHaveLength(3);
    const list = host.firstElementChild!;
    Object.defineProperties(list, { scrollHeight: { value: 1800 }, clientHeight: { value: 600 } });
    list.scrollTop = pinned ? 1200 : 100;
    act(() => { list.dispatchEvent(new Event('scroll')); });
    scrollToEnd.mockClear();
    const final = createElement(MessageStream, { ...initial.props, thread: { ...thread, activeTurnStatus: 'IDLE', activeTurnId: null,
      streamingText: '', messages: [...thread.messages, { id: 'commit', turnId: 'typed', role: 'assistant', seq: 3, liveAppend: true, content: 'complete '.repeat(1000) }] } });
    act(() => root.render(final));
    expect(host.textContent).toContain('complete ');
    expect(host.querySelectorAll('.message-bubble.grok-msg-enter')).toHaveLength(1);
    expect(host.querySelector('.task-tail')).toBeTruthy();
    if (pinned) expect(scrollToEnd).toHaveBeenCalledWith({ behavior: 'auto' });
    else {
      expect(scrollToEnd).not.toHaveBeenCalled();
      expect(list.scrollTop).toBe(100);
      expect(host.querySelector('.jump-latest')).toBeTruthy();
    }
    act(() => { vi.advanceTimersByTime(100); });
    expect(host.querySelector('.task-tail')).toBeNull();
    act(() => root.render(null));
    act(() => root.render(final));
    expect(host.querySelector('.grok-msg-enter')).toBeNull();
  } finally {
    act(() => root.unmount());
    vi.useRealTimers();
    vi.unstubAllGlobals();
  }
});

it('holds the completed row through collapse and inserts it without a chevron', () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true);
  vi.stubGlobal('ResizeObserver', class { observe() {} disconnect() {} });
  const host = document.createElement('div');
  const root = createRoot(host);
  const node = stream('spoken');
  try {
    act(() => root.render(createElement(MessageStream, { ...node.props, hiddenCall: call.call_id })));
    expect(host.textContent).not.toContain('00:31');
    act(() => root.render(node));
    expect(host.querySelector('.grok-msg-enter')?.textContent).toContain('00:31');
    expect(host.querySelector('.grok-msg-enter .lucide-chevron-down')).toBeNull();
  } finally {
    act(() => root.unmount());
    vi.unstubAllGlobals();
  }
});
