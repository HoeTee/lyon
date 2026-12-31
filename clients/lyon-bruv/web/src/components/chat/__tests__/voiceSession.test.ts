import { afterEach, describe, expect, it, vi } from 'vitest';
import { api, APIError } from '../../../api/client';
import { getMessages } from '../../../i18n';
import { createEmptyThreadProjection, useAppStore } from '../../../state/store';
import {
  captureVoice,
  submitVoice,
  speakVoice,
  finalReply,
  transition,
  voiceError,
  type VoiceState,
} from '../VoiceSession';

const idle: VoiceState = { phase: 'idle' };
const phases = ['idle', 'listening', 'transcribing', 'thinking', 'speaking'] as const;
const actions = ['start', 'recorded', 'transcribed', 'ready', 'ended'] as const;

describe('voice session', () => {
  it('records, submits, waits for a reply and returns to idle after playback', () => {
    let state = idle;
    const seen = actions.map((event) => (state = transition(state, event)).phase);
    expect(seen).toEqual(['listening', 'transcribing', 'thinking', 'speaking', 'idle']);
  });

  it.each(phases)('cancels, recovers and ignores out-of-order callbacks in %s', (phase) => {
    const state = { phase };
    expect(transition(state, 'cancel')).toEqual(idle);
    expect(transition(state, 'failed')).toEqual({ ...idle, error: 'failed' });
    for (const action of actions) {
      if (action !== actions[phases.indexOf(phase)]) expect(transition(state, action)).toBe(state);
    }
  });

  it.each([
    ['LOCAL_SIDECAR_UNCONFIGURED', 503, 'unconfigured', 'LYON_LOCAL_SPEECH_URL'],
    ['LOCAL_MODEL_NOT_ACTIVE', 503, 'inactive', 'download and activate'],
    ['LOCAL_SIDECAR_UNREACHABLE', 502, 'unreachable', 'temporarily unreachable'],
    ['UPSTREAM_ERROR', 502, 'upstream', 'speech provider'],
  ] as const)('retains the specific recovery guidance for %s', (code, status, key, hint) => {
    const error = voiceError(new APIError(status, { code }), 'audio');
    expect(transition({ phase: 'transcribing' }, error)).toEqual({ ...idle, error: key });
    expect(getMessages('en-US').voiceSession[error]).toContain(hint);
    expect(getMessages('zh-CN').voiceSession[error]).toBeTruthy();
  });

  it('allows retry after microphone access is denied', () => {
    const error = voiceError(new DOMException('Blocked', 'NotAllowedError'), 'capture');
    const denied = transition({ phase: 'listening' }, error);
    expect(voiceError(new DOMException('Blocked', 'NotAllowedError'), 'playback')).toBe('failed');
    expect(denied).toEqual({ ...idle, error: 'denied' });
    expect(transition(denied, 'start')).toEqual({ phase: 'listening' });
  });

  it.each(['transcribing', 'thinking'] as const)(
    'points to provider settings for audio 503 during %s',
    (phase) => {
      const unavailable = new APIError(503, { code: 'UNAVAILABLE' });
      const state = transition({ phase }, voiceError(unavailable, 'audio'));
      expect(state).toEqual({ ...idle, error: 'unavailable' });
      for (const locale of ['zh-CN', 'en-US'] as const) {
        const t = getMessages(locale);
        expect(t.voiceSession.unavailable).toContain(t.settings.tabModels);
      }
      expect(transition(state, 'start')).toEqual({ phase: 'listening' });
      expect(voiceError(unavailable, 'submit')).toBe('failed');
      expect(voiceError(new APIError(400, {}), 'audio')).toBe('failed');
    },
  );

  it('only speaks the submitted turn after its successful terminal frame', () => {
    const tid = 'voice-test';
    let seq = 0;
    const emit = (turn_id: string, kind: string, text = '') =>
      useAppStore.getState().applyPlane2Durable({
        thread_id: tid,
        seq: ++seq,
        kind,
        turn_id,
        payload: { text },
      });
    const reply = () => finalReply(useAppStore.getState().threads[tid], 'mine');
    emit('other', 'assistant.message', 'unrelated');
    emit('other', 'turn.completed');
    emit('mine', 'assistant.message', 'intermediate tool progress');
    emit('mine', 'assistant.message', 'hello');
    expect(reply()).toBeUndefined();
    emit('mine', 'turn.succeeded');
    expect(reply()).toBe('hello');
    emit('done', 'turn.completed', 'terminal reply');
    expect(finalReply(useAppStore.getState().threads[tid], 'done')).toBe('terminal reply');
    emit('next', 'turn.cancelled');
    expect(reply()).toBe('hello');
    expect(finalReply(useAppStore.getState().threads[tid], 'next')).toBeNull();
  });
});

describe('REQ-UI-009/010 voice routing and cleanup', () => {
  const initial = useAppStore.getState();
  afterEach(() => {
    useAppStore.setState(initial);
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it.each(['browser', 'auto'] as const)(
    'uses native speech with no provider in %s',
    async (voiceEngine) => {
      useAppStore.setState({ voiceEngine, voiceProviderId: '' });
      const list = vi.spyOn(api, 'getSpeechCapabilities').mockRejectedValue(new APIError(503, { code: 'UNAVAILABLE' }));
      const cloud = vi.spyOn(api, 'synthesizeSpeech');
      const speak = vi.fn((u) => u.onend());
      vi.stubGlobal('window', {
        speechSynthesis: { speak, getVoices: () => [] },
        SpeechSynthesisUtterance: class {},
      });
      await speakVoice('hello', new AbortController().signal);
      expect(list).toHaveBeenCalledTimes(voiceEngine === 'auto' ? 1 : 0);
      expect(speak).toHaveBeenCalledOnce();
      expect(cloud).not.toHaveBeenCalled();
    },
  );

  it('selects a dedicated provider or explicit local playback without a legacy model override', async () => {
    useAppStore.setState({ voiceEngine: 'cloud', speechProviderId: 'dedicated', voiceProviderId: 'legacy', voiceTtsVoice: 'nova' });
    const cloud = vi.spyOn(api, 'synthesizeSpeech').mockRejectedValue(new APIError(503, {}));
    const { signal } = new AbortController();
    await expect(speakVoice('hello', signal)).rejects.toMatchObject({ status: 503 });
    expect(cloud).toHaveBeenLastCalledWith(expect.objectContaining({ text: 'hello', voice: undefined, mode: 'cloud', speechProviderId: 'dedicated', model: undefined, signal: expect.any(AbortSignal) }));
    useAppStore.setState({ localTts: true });
    await expect(speakVoice('hello', signal)).rejects.toMatchObject({ status: 503 });
    expect(cloud).toHaveBeenLastCalledWith(expect.objectContaining({ text: 'hello', voice: undefined, mode: 'local', model: undefined }));
  });

  it('preserves custom relay options and falls back only for auto 503', async () => {
    useAppStore.setState({
      voiceProviderId: 'relay',
      voiceTtsModel: 'custom/model',
      voiceTtsVoice: 'custom-voice',
      voiceEngine: 'auto',
    });
    const unavailable = new APIError(503, { code: 'UNAVAILABLE' });
    const cloud = vi.spyOn(api, 'synthesizeSpeech').mockRejectedValue(unavailable);
    const speak = vi.fn((u) => u.onend());
    vi.stubGlobal('window', {
      speechSynthesis: { speak, getVoices: () => [] },
      SpeechSynthesisUtterance: class {},
    });
    const { signal } = new AbortController();
    await speakVoice('hi', signal);
    expect(cloud).toHaveBeenCalledWith(expect.objectContaining({
      providerId: 'relay',
      model: 'custom/model',
      voice: 'custom-voice',
      text: 'hi',
    }));
    cloud.mockRejectedValueOnce(new APIError(400, {}));
    await expect(speakVoice('hi', signal)).rejects.toMatchObject({ status: 400 });
    useAppStore.setState({ voiceEngine: 'cloud' });
    await expect(speakVoice('hi', signal)).rejects.toBe(unavailable);
    expect(speak).toHaveBeenCalledOnce();
  });

  it('keeps metered dictation continuous until explicit finish', async () => {
    useAppStore.setState({ voiceEngine: 'browser' });
    const stop = vi.fn();
    vi.stubGlobal('window', {
      SpeechRecognition: class {
        continuous = false;
        onend = vi.fn();
        onresult = vi.fn();
        start() { expect(this.continuous).toBe(true); }
        stop() {
          stop();
          this.onresult({ results: [[{ transcript: 'draft' }]] });
          this.onend();
        }
      },
    });
    const result = await captureVoice(new AbortController().signal, {
      dictation: true, meter: vi.fn(), recorded: vi.fn(), listening: finish => finish(),
    });
    expect(result).toBe('draft');
    expect(stop).toHaveBeenCalledOnce();
  });

  it('mute aborts native listening and unmute can start a new capture', async () => {
    useAppStore.setState({ voiceEngine: 'browser' });
    const abort = vi.fn();
    const start = vi.fn();
    vi.stubGlobal('window', {
      SpeechRecognition: class {
        abort = abort;
        start = start;
      },
    });
    for (let i = 0; i < 2; i++) {
      const run = new AbortController();
      const capture = captureVoice(run.signal, { listening: vi.fn(), recorded: vi.fn() });
      run.abort();
      await expect(capture).rejects.toMatchObject({ name: 'AbortError' });
    }
    expect(start).toHaveBeenCalledTimes(2);
    expect(abort).toHaveBeenCalledTimes(2);
  });

  it('stops call recording after 480 ms of silence following speech', async () => {
    useAppStore.setState({ voiceEngine: 'cloud' });
    let tick: FrameRequestCallback;
    let rms = 0;
    vi.stubGlobal('requestAnimationFrame', (fn: FrameRequestCallback) => { tick = fn; return 1; });
    vi.stubGlobal('cancelAnimationFrame', vi.fn());
    vi.stubGlobal('navigator', { mediaDevices: { getUserMedia: async () => ({ getTracks: () => [] }) } });
    vi.stubGlobal('AudioContext', class {
      close() {}
      createAnalyser() { return { getFloatTimeDomainData: (data: Float32Array) => data.fill(rms) }; }
      createMediaStreamSource() { return { connect: vi.fn() }; }
    });
    const stopped = vi.fn();
    vi.stubGlobal('MediaRecorder', class {
      state = 'recording';
      onstop = vi.fn();
      ondataavailable = vi.fn();
      start() {}
      stop() { stopped(); this.ondataavailable({ data: new Blob(['speech']) }); this.onstop(); }
    });
    vi.spyOn(api, 'transcribeAudio').mockResolvedValue({ text: 'hello', model: 'test' });
    const input = captureVoice(new AbortController().signal, {
      meter: vi.fn(), recorded: vi.fn(), listening() {
        tick(5000);
        rms = .04;
        tick(5010);
        rms = 0;
        tick(5489);
        expect(stopped).not.toHaveBeenCalled();
        tick(5490);
      },
    });
    await expect(input).resolves.toBe('hello');
    expect(stopped).toHaveBeenCalledOnce();
  });

  it('hangup stops cloud recording, releases tracks and closes the analyser', async () => {
    useAppStore.setState({ voiceEngine: 'cloud' });
    const run = new AbortController();
    const stop = vi.fn();
    const close = vi.fn();
    const cancel = vi.fn();
    vi.stubGlobal('navigator', {
      mediaDevices: { getUserMedia: async () => ({ getTracks: () => [{ stop }] }) },
    });
    vi.stubGlobal(
      'MediaRecorder',
      class {
        state = 'recording';
        start() {}
        stop = cancel;
      },
    );
    vi.stubGlobal(
      'AudioContext',
      class {
        close = close;
        createAnalyser() {
          return {};
        }
        createMediaStreamSource() {
          return { connect: vi.fn() };
        }
      },
    );
    vi.stubGlobal('requestAnimationFrame', vi.fn());
    vi.stubGlobal('cancelAnimationFrame', vi.fn());
    const result = captureVoice(run.signal, {
      listening: () => run.abort(),
      recorded: vi.fn(),
      meter: vi.fn(),
    });
    await expect(result).rejects.toMatchObject({ name: 'AbortError' });
    for (const fn of [stop, close, cancel]) expect(fn).toHaveBeenCalledOnce();
  });

  it('restarts browser recognition on cloud transcription 503', async () => {
    useAppStore.setState({
      voiceEngine: 'auto',
      voiceProviderId: 'relay',
      voiceSttModel: 'doubao-custom',
    });
    vi.stubGlobal('navigator', {
      mediaDevices: { getUserMedia: async () => ({ getTracks: () => [] }) },
    });
    vi.stubGlobal(
      'MediaRecorder',
      class {
        state = 'recording';
        onstop = vi.fn();
        ondataavailable = vi.fn();
        start() {}
        stop() {
          this.ondataavailable({ data: new Blob(['sample']) });
          this.onstop();
        }
      },
    );
    vi.stubGlobal('window', {
      SpeechRecognition: class {
        onend = vi.fn();
        onresult = vi.fn();
        start() {}
        stop() {
          this.onresult({ results: [[{ transcript: 'repeat' }]] });
          this.onend();
        }
      },
    });
    const cloud = vi
      .spyOn(api, 'transcribeAudio')
      .mockRejectedValue(new APIError(503, { code: 'UNAVAILABLE' }));
    const listening = vi.fn((stop: () => void) => stop());
    const result = await captureVoice(new AbortController().signal, {
      listening,
      recorded: vi.fn(),
    });
    expect(cloud).toHaveBeenCalledWith(
      expect.any(Blob),
      expect.objectContaining({ providerId: 'relay', model: 'doubao-custom' }),
    );
    expect(result).toBe('repeat');
    expect(listening).toHaveBeenCalledTimes(2);
  });
});

it('stops waiting after three minutes without cancelling a pending voice turn during cleanup', async () => {
  vi.useFakeTimers();
  const run = new AbortController();
  try {
    vi.spyOn(api, 'submitTurn').mockResolvedValue({ thread_id: 'waiting', turn_id: 'pending', status: 'WAITING', cursor: 1 });
    const control = vi.spyOn(api, 'controlTurn').mockRejectedValue(new Error('unexpected control'));
    const result = expect(submitVoice('waiting', 'question', run.signal)).rejects.toMatchObject({ name: 'TimeoutError' });
    await vi.advanceTimersByTimeAsync(180000);
    await result;
    run.abort();
    expect(control).not.toHaveBeenCalled();
  } finally {
    vi.useRealTimers();
    vi.restoreAllMocks();
  }
});

it('offers cascade recovery after 25 seconds without progress and clears it on reply', async () => {
  vi.useFakeTimers();
  const threads = useAppStore.getState().threads;
  const phase = vi.fn();
  try {
    vi.spyOn(api, 'submitTurn').mockResolvedValue({ thread_id: 't', turn_id: 'job', status: 'QUEUED', cursor: 1 });
    const reply = submitVoice('t', 'question', new AbortController().signal, undefined, undefined, undefined, phase);
    await vi.advanceTimersByTimeAsync(24000);
    const t = { ...createEmptyThreadProjection('t'), activeTurnId: 'job', activeTurnStatus: 'RUNNING' as const, streamingText: 'partial' };
    useAppStore.setState({ threads: { t } });
    await vi.advanceTimersByTimeAsync(24999);
    expect(phase).not.toHaveBeenCalled();
    useAppStore.setState({ threads: { t: { ...t } } });
    await vi.advanceTimersByTimeAsync(1);
    expect(phase).toHaveBeenCalledWith('stalled');
    useAppStore.setState({ threads: { t: { ...t, activeTurnId: null, activeTurnStatus: 'IDLE', lastFinishedTurn: { id: 'job', reply: 'done' } } } });
    await expect(reply).resolves.toBe('done');
    expect(phase).toHaveBeenLastCalledWith('running');
  } finally {
    useAppStore.setState({ threads });
    vi.restoreAllMocks();
    vi.useRealTimers();
  }
});

it('signals receipt before the cascade starts waiting for speech', async () => {
  const run = new AbortController();
  const accepted = vi.fn();
  vi.spyOn(api, 'submitTurn').mockResolvedValue({ thread_id: 'test', turn_id: 'accepted', status: 'QUEUED', cursor: 1 });
  vi.spyOn(api, 'controlTurn').mockResolvedValue({ thread_id: 'test', turn_id: 'accepted', status: 'CANCELLED', kind: 'CANCEL', revision: 1, serial: 1 });
  const reply = submitVoice('test', '查天气', run.signal, undefined, undefined, accepted);
  await vi.waitFor(() => expect(accepted).toHaveBeenCalledOnce());
  run.abort();
  await expect(reply).rejects.toThrow();
  vi.restoreAllMocks();
});
