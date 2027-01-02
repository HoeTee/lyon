// @vitest-environment jsdom
import { act, createElement } from 'react';
import { createRoot } from 'react-dom/client';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import * as output from '../../../utils/audioOutput';
import { api } from '../../../api/client';
import type { VoiceCall } from '../../../api/types';
import { updateCaptures, useAppStore } from '../../../state/store';
import { VoiceSession } from '../VoiceSession';

const initial = useAppStore.getState();
beforeEach(() => {
  // No server speech legs: the default call uses the browser fallback.
  vi.spyOn(api, 'getSpeechCapabilities').mockResolvedValue({} as Awaited<ReturnType<typeof api.getSpeechCapabilities>>);
  vi.spyOn(api, 'listSpeechProviders').mockResolvedValue({ providers: [] });
});
afterEach(() => {
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  useAppStore.setState(initial);
});

it('dispatches a browser voice capture without waiting for microphone speech', async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true);
  const abort = vi.fn();
  vi.stubGlobal('SpeechRecognition', class { start() {} abort = abort; });
  const submit = vi.spyOn(api, 'submitTurn').mockImplementation(() => new Promise(() => {}));
  const root = createRoot(document.createElement('div'));
  try {
    await act(async () => root.render(createElement(VoiceSession, { threadId: 'test', onClose: vi.fn() })));
    const callId = useAppStore.getState().threads.test.activeVoiceCallId;
    await act(async () => updateCaptures('test', () => [{ callId, filename: 'point-and-chat-1.png', artifactId: 'screen',
      selectionId: 'selection', pending: true, createdAt: '', appName: 'Browser' }]));
    expect(abort).toHaveBeenCalled();
    expect(submit).toHaveBeenCalledWith('test', expect.objectContaining({ attachmentArtifactIds: ['screen'], text: expect.stringContaining('Browser') }), expect.any(AbortSignal));
  } finally { await act(async () => root.unmount()); }
});

it.each(['pagehide', 'code', 'hangup', 'deadline'])('handles voice session %s without a silent restart', async scenario => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true);
  useAppStore.setState({ voiceEngine: 'browser', locale: 'en-US' });
  const start = vi.fn();
  vi.stubGlobal('SpeechRecognition', class {
    start = start;
    onresult = vi.fn();
    onend = vi.fn();
    abort() {}
    stop() {
      this.onresult({ results: [Object.assign([{ transcript: 'question' }], { isFinal: true })] });
      this.onend();
    }
  });
  const timeout = new AbortController();
  if (scenario === 'deadline') vi.spyOn(AbortSignal, 'timeout').mockReturnValue(timeout.signal);
  const fetch = vi.fn(async (url: string, init: RequestInit) => {
    if (url.endsWith('/turns') && (scenario === 'hangup' || scenario === 'deadline')) {
      return new Promise<Response>((_, reject) => init.signal!.addEventListener('abort', () => reject(init.signal!.reason)));
    }
    if (url.endsWith('/turns')) {
      if (scenario === 'code') {
        ['assistant.message', 'turn.completed'].forEach((kind, i) => useAppStore.getState().applyPlane2Durable({
          thread_id: 'test', turn_id: 'turn', seq: i + 1, kind, payload: { text: '```js\nx()\n```' },
        }));
      }
      return Response.json({ turn_id: 'turn' });
    }
    if (url.endsWith('/voice-calls') && !init.keepalive) return new Promise<Response>(() => {});
    return Response.json({ ...JSON.parse(String(init.body)), thread_id: 'test' });
  });
  vi.stubGlobal('fetch', fetch);
  const host = document.createElement('div');
  const root = createRoot(host);
  try {
    await act(async () => root.render(createElement(VoiceSession, { threadId: 'test', onClose: vi.fn() })));
    await act(async () => host.querySelector<HTMLButtonElement>('.voice-wave')!.click());
    const signal = fetch.mock.calls[0][1].signal!;
    if (scenario === 'pagehide') {
      expect(fetch.mock.calls[1][1].keepalive).toBe(false);
      act(() => { window.dispatchEvent(new Event('pagehide')); });
      const close = fetch.mock.calls.find(([url, init]) => url.endsWith('/voice-calls') && init.keepalive);
      expect(JSON.parse(String(close?.[1].body))).toMatchObject({ turn_ids: ['turn'], ended_at: expect.any(String) });
    } else if (scenario === 'code') {
      expect(host.querySelector('[role=status]')?.textContent).toContain('No speakable text');
    } else if (scenario === 'deadline') {
      expect(AbortSignal.timeout).toHaveBeenCalledWith(30000);
      await act(async () => timeout.abort(new DOMException('Timeout', 'TimeoutError')));
      expect(host.textContent).toContain('Submission timed out');
    } else {
      expect(signal.aborted).toBe(false);
      await act(async () => host.querySelector<HTMLButtonElement>('.voice-actions button:last-child')!.click());
      expect(signal.aborted).toBe(true);
    }
    expect(start).toHaveBeenCalledOnce();
  } finally { await act(async () => root.unmount()); }
});

it.each(['complete', 'barge', 'no AEC', 'playback failure'])('starts speech before the terminal event and handles %s', async scenario => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true);
  useAppStore.setState({ voiceEngine: 'browser', locale: 'en-US', selectedModelOverride: 'voice-model', reasoningEffort: 'high' });
  const start = vi.fn();
  vi.stubGlobal('SpeechRecognition', class {
    onresult = vi.fn();
    onend = vi.fn();
    start = start;
    abort() {}
    stop() {
      this.onresult({ results: [Object.assign([{ transcript: 'question' }], { isFinal: true })] });
      this.onend();
    }
  });
  vi.stubGlobal('SpeechSynthesisUtterance', class { constructor(public text: string) {} });
  const cancel = vi.fn();
  const speak = vi.fn(u => u.onstart());
  vi.stubGlobal('speechSynthesis', { getVoices: () => [{ lang: 'en-US' }], speak, cancel });
  let tick: FrameRequestCallback;
  let rms = .2;
  vi.stubGlobal('requestAnimationFrame', (fn: FrameRequestCallback) => { tick = fn; return 1; });
  vi.stubGlobal('cancelAnimationFrame', vi.fn());
  vi.stubGlobal('AudioContext', class {
    close() {}
    createAnalyser() { return { getFloatTimeDomainData: (data: Float32Array) => data.fill(rms) }; }
    createMediaStreamSource() { return { connect: vi.fn() }; }
  });
  const mic = vi.fn(async () => ({ getTracks: () => [{ stop: vi.fn() }],
    getAudioTracks: () => [{ getSettings: () => ({ echoCancellation: scenario !== 'no AEC' }) }] }));
  vi.stubGlobal('navigator', { mediaDevices: { getUserMedia: mic } });
  const submit = vi.spyOn(api, 'submitTurn').mockResolvedValue({ thread_id: 't', turn_id: 'mine', status: 'RUNNING', cursor: 0 });
  const control = vi.spyOn(api, 'controlTurn').mockResolvedValue({ thread_id: 't', turn_id: 'mine', kind: 'CANCEL', status: 'CANCELLING', revision: 1, serial: 1 });
  vi.spyOn(api, 'saveVoiceCall').mockImplementation(async (thread_id, body) => ({ ...body, thread_id } as VoiceCall));
  const host = document.createElement('div');
  const root = createRoot(host);
  const state = useAppStore.getState;
  try {
    await act(async () => root.render(createElement(VoiceSession, { threadId: 't', onClose: vi.fn() })));
    await act(async () => host.querySelector<HTMLButtonElement>('.voice-wave')!.click());
    expect(submit.mock.calls[0][1].options).toEqual({ voice_mode: true, model: 'voice-model', reasoning_effort: 'high' });
    await act(async () => {
      state().appendOptimisticUserMessage('t', 'other', 'other');
      state().flushStreamingDelta('t', 'unrelated!', '');
      state().appendOptimisticUserMessage('t', 'question', 'mine');
      state().flushStreamingDelta('t', 'First', 'thinking!');
    });
    expect(speak).not.toHaveBeenCalled();
    const recognitionMeter = tick!;
    await act(async () => state().flushStreamingDelta('t', '! Last', ''));
    expect(speak.mock.calls[0][0].text).toBe('First!');
    expect(state().threads.t.lastFinishedTurn).toBeFalsy();
    expect(mic).toHaveBeenLastCalledWith({ audio: { echoCancellation: true, noiseSuppression: true, autoGainControl: true } });
    if (scenario === 'barge' || scenario === 'playback failure') {
      if (scenario === 'barge') {
        await act(async () => {
          tick(1); tick(61); tick(121);
          rms = .002;
          tick(181);
          rms = .2;
          tick(241); tick(301); tick(361);
        });
        expect(cancel).not.toHaveBeenCalled();
        await act(async () => tick(421));
        expect(cancel).toHaveBeenCalledOnce();
      } else {
        await act(async () => speak.mock.calls[0][0].onerror({ error: 'synthesis-failed' }));
        expect(host.querySelector('[role=status]')).toBeTruthy();
      }
      expect(control).not.toHaveBeenCalled();
      expect(start).toHaveBeenCalledOnce();
      await act(async () => {
        state().applyPlane2Durable({ thread_id: 't', turn_id: 'mine', seq: 1, kind: 'assistant.message', payload: { text: 'First! Full tool result' } });
        state().applyPlane2Durable({ thread_id: 't', turn_id: 'mine', seq: 2, kind: 'turn.completed', payload: {} });
      });
      expect(control).not.toHaveBeenCalled();
      if (scenario === 'playback failure') {
        expect(host.textContent).toContain('First! Full tool result');
        return;
      }
    } else {
      if (scenario === 'no AEC') expect(tick!).toBe(recognitionMeter);
      await act(async () => {
        state().applyPlane2Durable({ thread_id: 't', turn_id: 'mine', seq: 1, kind: 'assistant.message', payload: { text: 'First! Last' } });
        state().applyPlane2Durable({ thread_id: 't', turn_id: 'mine', seq: 2, kind: 'turn.completed', payload: {} });
        speak.mock.calls[0][0].onend();
      });
      expect(speak.mock.calls.map(([u]) => u.text)).toEqual(['First!', 'Last']);
      await act(async () => speak.mock.calls[1][0].onend());
      expect(control).not.toHaveBeenCalled();
    }
    expect(start).toHaveBeenCalledTimes(2);
  } finally { await act(async () => root.unmount()); }
});

it('pauses recognition for the preview only and resumes without submitting its audio', async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true);
  useAppStore.setState({ voiceEngine: 'browser', locale: 'en-US' });
  const start = vi.fn();
  const abort = vi.fn();
  vi.stubGlobal('SpeechRecognition', class { start = start; abort = abort; });
  vi.stubGlobal('SpeechSynthesisUtterance', class {});
  const speak = vi.fn(u => { expect(abort).toHaveBeenCalledOnce(); u.onstart(); });
  vi.stubGlobal('speechSynthesis', Object.assign(new EventTarget(), {
    getVoices: () => [{ name: 'English', voiceURI: 'en', lang: 'en-US' }], speak, cancel: vi.fn(),
  }));
  const submit = vi.spyOn(api, 'submitTurn');
  const save = vi.spyOn(api, 'saveVoiceCall');
  const host = document.createElement('div');
  const root = createRoot(host);
  try {
    await act(async () => root.render(createElement(VoiceSession, { threadId: 'preview', onClose: vi.fn() })));
    await act(async () => host.querySelector<HTMLButtonElement>('.voice-actions button')!.click());
    expect(abort).not.toHaveBeenCalled();
    await act(async () => host.querySelector<HTMLButtonElement>('[aria-label="Preview English"]')!.click());
    expect(speak).toHaveBeenCalledOnce();
    expect(start).toHaveBeenCalledOnce();
    expect(abort).toHaveBeenCalledOnce();
    await act(async () => { speak.mock.calls[0][0].onend(); });
    expect(start).toHaveBeenCalledTimes(2);
    expect(submit).not.toHaveBeenCalled();
    expect(save).not.toHaveBeenCalled();
  } finally { await act(async () => root.unmount()); }
});

it('interrupts only playback, resumes listening unless muted and persists both turns under one identity', async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true);
  useAppStore.setState({ voiceEngine: 'browser', locale: 'en-US' });
  const abort = vi.fn();
  const started: SpeechRecognitionMock[] = [];
  class SpeechRecognitionMock {
    onresult = vi.fn();
    onend = vi.fn();
    start() { started.push(this); }
    abort = abort;
    stop() {
      this.onresult({ results: [Object.assign([{ transcript: 'question' }], { isFinal: true })] });
      this.onend();
    }
  }
  vi.stubGlobal('SpeechRecognition', SpeechRecognitionMock);
  vi.stubGlobal('SpeechSynthesisUtterance', class {});
  const cancel = vi.fn();
  vi.stubGlobal('speechSynthesis', Object.assign(new EventTarget(), {
    getVoices: () => [{ name: 'English', voiceURI: 'en', lang: 'en-US' }],
    speak: (u: SpeechSynthesisUtterance) => u.onstart?.(new Event('start') as SpeechSynthesisEvent), cancel,
  }));
  let seq = 0;
  const submit = vi.spyOn(api, 'submitTurn').mockImplementation(async thread_id => {
    const turn_id = `turn-${seq}`;
    for (const [kind, text] of [['user.message', 'question'], ['assistant.message', `answer ${seq}`], ['turn.completed', '']]) {
      useAppStore.getState().applyPlane2Durable({ thread_id, turn_id, kind, seq: ++seq, payload: { text } });
    }
    return { thread_id, turn_id, status: 'IDLE', cursor: seq };
  });
  const save = vi.spyOn(api, 'saveVoiceCall').mockImplementation(async (thread_id, body) => ({ ...body, thread_id } as VoiceCall));
  const control = vi.spyOn(api, 'controlTurn');
  const host = document.createElement('div');
  host.className = 'voice-island';
  document.body.append(host);
  const root = createRoot(host);
  const click = (selector: string) => act(async () => { host.querySelector<HTMLButtonElement>(selector)!.click(); });
  const wave = '.voice-wave';
  const action = (n: number) => `.voice-actions button:nth-child(${n})`;
  try {
    await act(async () => root.render(createElement(VoiceSession, { threadId: 't', onClose: () => root.unmount() })));
    const first = started.at(-1)!;
    await click(action(1));
    expect(host.querySelector('input[type=range]')).toBeTruthy();
    expect(abort).not.toHaveBeenCalled();
    await click(action(2));
    await act(async () => { first.onresult({ results: [Object.assign([{ transcript: 'provisional' }], { isFinal: false })] }); });
    expect(host.textContent).toContain('provisional');
    await click(wave);
    expect(host.textContent).not.toContain('provisional');
    expect(host.querySelector(wave)?.getAttribute('title')).toBe('Stop speaking');
    await click(wave);
    expect(cancel).toHaveBeenCalledOnce();
    expect(started.at(-1)).not.toBe(first);
    expect(host.textContent).toContain('answer 0');
    await click(wave);
    await click(action(3));
    expect(cancel).toHaveBeenCalledOnce();
    const second = started.at(-1)!;
    await click(wave);
    expect(cancel).toHaveBeenCalledTimes(2);
    expect(started.at(-1)).toBe(second);
    await click(action(1));
    await click(action(2));
    expect(host.querySelectorAll('.voice-bubble')).toHaveLength(4);
    await click(action(3));
    expect(started.at(-1)).not.toBe(second);
    await click(action(4));
    expect(submit).toHaveBeenCalledTimes(2);
    expect(control).not.toHaveBeenCalled();
    expect(save).toHaveBeenCalledTimes(3);
    expect(save.mock.calls[2][1]).toMatchObject({ call_id: save.mock.calls[0][1].call_id, ended_at: expect.any(String), turn_ids: ['turn-0', 'turn-3'] });
    expect(useAppStore.getState().threads.t.messages.map(m => m.turnId)).toEqual(['turn-0', 'turn-0', 'turn-3', 'turn-3']);
  } finally {
    if (host.firstChild) await act(async () => root.unmount());
    host.remove();
  }
});

it('waits for actual browser audio capture and never replays the chime on unmute', async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true);
  const notes: number[] = [];
  vi.spyOn(output, 'audioContext').mockReturnValue(new class {
    state = 'running';
    currentTime = 0;
    createOscillator() {
      const frequency = { value: 0 };
      return { frequency, connect: vi.fn(), start: () => notes.push(frequency.value), stop: vi.fn() };
    }
    createGain() { return { connect: vi.fn(), gain: { setValueAtTime: vi.fn(), linearRampToValueAtTime: vi.fn(), exponentialRampToValueAtTime: vi.fn() } }; }
  } as unknown as AudioContext);
  let ready!: () => void;
  vi.stubGlobal('SpeechRecognition', class {
    onaudiostart!: () => void;
    start() { ready = this.onaudiostart; }
    abort() {}
  });
  useAppStore.setState({ voiceEngine: 'browser', locale: 'en-US' });
  const host = document.createElement('div');
  const root = createRoot(host);
  try {
    await act(async () => root.render(createElement(VoiceSession, { threadId: 'test', onClose: vi.fn() })));
    expect(notes).toEqual([]);
    act(() => ready());
    expect(notes).toEqual([660, 988]);
    const mute = host.querySelector<HTMLButtonElement>('.voice-actions button[aria-pressed]')!;
    await act(async () => mute.click());
    expect(mute.querySelector('.lucide-mic-off')).toBeTruthy();
    await act(async () => mute.click());
    act(() => ready());
    expect(notes).toEqual([660, 988]);
  } finally { await act(async () => root.unmount()); }
});
