// @vitest-environment jsdom
import { act, createElement } from 'react';
import { createRoot } from 'react-dom/client';
import { renderToStaticMarkup } from 'react-dom/server';
import { describe, expect, it, vi } from 'vitest';
import type { Bot, VoiceCall } from '../../../api/types';
import { createEmptyThreadProjection, useAppStore } from '../../../state/store';
import { getMessages } from '../../../i18n';
import { MessageStream } from '../MessageStream';

vi.mock('../VoiceSession', () => ({ speakVoice: vi.fn(), voiceError: vi.fn() }));
vi.mock('../../../utils/audioOutput', () => ({ unlockAudio: vi.fn() }));
vi.mock('../ChunkedMarkdown', () => ({ ChunkedMarkdown: ({ content }: { content: string }) => content }));
vi.mock('@tanstack/react-virtual', () => ({
  useVirtualizer: ({ count, getItemKey }: { count: number; getItemKey: (index: number) => string }) => ({
    getTotalSize: () => count * 96,
    scrollToEnd: vi.fn(),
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
  it.each([false, true])('explains disabled read aloud under More (streaming: %s)', async streaming => {
    vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true);
    vi.stubGlobal('ResizeObserver', class { observe() {} disconnect() {} unobserve() {} });
    const node = stream(streaming ? 'typed' : '');
    if (!streaming) node.props.thread.messages.push({ id: 'code', seq: 3, role: 'assistant', content: '```ts\nx()\n```' });
    const host = document.createElement('div');
    const root = createRoot(host);
    try {
      await act(async () => root.render(node));
      const bar = [...host.querySelectorAll('.message-hover-actions.left-full')].find(el => streaming || el.parentElement?.textContent?.includes('x()'))!;
      await act(async () => bar.querySelector<HTMLButtonElement>('button:last-child')!.click());
      const t = getMessages(useAppStore.getState().locale);
      const hint = streaming ? t.chat.voicePlay : t.voiceSession.noSpeech;
      expect(document.querySelector(`[data-popover] button[disabled][title="${hint}"]`)).toBeTruthy();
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
