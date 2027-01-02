// @vitest-environment jsdom
import { act, createElement } from 'react';
import { createRoot } from 'react-dom/client';
import { afterEach, expect, it, vi } from 'vitest';
import * as realtime from '../../../utils/realtimeVoice';
import { VoiceSession } from '../VoiceSession';

vi.mock('../../../utils/voiceCall', () => ({
  createVoiceCall: () => ({ id: 'meter', markReady: Date.now, finish: vi.fn() }),
}));

afterEach(() => {
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

it('paints the latest level once per frame, reuses mounted bars and cancels on unmount', async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true);
  vi.stubGlobal('navigator', { mediaDevices: { getUserMedia: async () => ({}) } });
  const frames: FrameRequestCallback[] = [];
  vi.stubGlobal('requestAnimationFrame', (cb: FrameRequestCallback) => frames.push(cb) - 1);
  const cancel = vi.fn();
  vi.stubGlobal('cancelAnimationFrame', cancel);
  vi.spyOn(realtime, 'realtimeRoute').mockResolvedValue({ provider_id: 'p', model: 'gpt-realtime' });
  const native = vi.spyOn(realtime, 'realtimeVoice').mockImplementation(async (_, __, signal, call) => {
    call.connected(vi.fn(), vi.fn());
    await new Promise<void>(resolve => signal.addEventListener('abort', () => resolve()));
  });
  const host = document.createElement('div');
  const root = createRoot(host);
  const render = (compact: boolean) => act(async () => root.render(createElement(VoiceSession, {
    threadId: 't', onClose: vi.fn(), compact,
  })));
  try {
    await render(false);
    const { meter } = native.mock.calls[0][3];
    const wave = host.querySelector('.voice-wave')!;
    const bars = wave.querySelectorAll('i');
    const queries = vi.spyOn(wave, 'querySelectorAll');
    meter(.5);
    meter(1);
    expect(frames).toHaveLength(1);
    expect(bars[14].style.transform).toBe('');
    frames[0](0);
    expect(bars[14].style.transform).toBe('scaleY(1)');
    meter(0);
    frames[1](16);
    expect(bars[13].style.transform).toBe('scaleY(1)');
    expect(bars[14].style.opacity).toBe('0.32');
    expect(queries.mock.calls.length).toBeLessThanOrEqual(1);
    await render(true);
    await render(false);
    meter(1);
    frames[2](32);
    expect(host.querySelector<HTMLElement>('.voice-wave i:last-child')?.style.transform).toBe('scaleY(1)');
    meter(.25);
  } finally {
    await act(async () => root.unmount());
  }
  expect(cancel).toHaveBeenCalledWith(3);
});
