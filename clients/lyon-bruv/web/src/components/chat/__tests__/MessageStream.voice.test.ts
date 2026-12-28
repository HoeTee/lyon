// @vitest-environment jsdom
import { act, createElement } from 'react';
import { createRoot } from 'react-dom/client';
import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it, vi } from 'vitest';
import type { Bot, VoiceCall } from '../../../api/types';
import { createEmptyThreadProjection, useAppStore } from '../../../state/store';
import { getMessages } from '../../../i18n';
import { MessageStream } from '../MessageStream';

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
      expect(host.textContent).toMatch(/hidden summary.*hidden question.*partial reply.*typed message/);
      await act(async () => disclosure.click());
      expect(host.textContent).not.toContain('hidden question');
      expect(host.textContent).toContain('typed message');
    } finally {
      await act(async () => root.unmount());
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
  try {
    act(() => root.render(initial));
    expect(host.textContent).not.toContain('partial reply');
    expect(host.querySelectorAll('.grok-dot')).toHaveLength(3);
    const list = host.firstElementChild!;
    Object.defineProperties(list, { scrollHeight: { value: 1800 }, clientHeight: { value: 600 } });
    list.scrollTop = pinned ? 1200 : 100;
    act(() => { list.dispatchEvent(new Event('scroll')); });
    scrollToEnd.mockClear();
    const final = createElement(MessageStream, { ...initial.props, thread: { ...thread, activeTurnStatus: 'IDLE', activeTurnId: null,
      streamingText: '', messages: [...thread.messages, { id: 'commit', role: 'assistant', seq: 3, liveAppend: true, content: 'complete '.repeat(1000) }] } });
    act(() => root.render(final));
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
