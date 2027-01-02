// @vitest-environment jsdom
import { act, createElement } from 'react';
import { createRoot } from 'react-dom/client';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { toast } from 'sonner';
import { api } from '../../api/client';
import type { Bot, SpeechCapabilities, SpeechProvider, VoiceCall } from '../../api/types';
import { finalReply, VoiceSession } from '../../components/chat/VoiceSession';
import { voiceTimeline } from '../../components/chat/voiceTimeline';
import { createEmptyThreadProjection, useAppStore } from '../../state/store';
import { selectVoice } from '../../components/chat/VoiceSpeedPicker';
import { resolveSpeech } from '../speechRoute';
import { callVoiceScope, realtimeRoute, realtimeVoice } from '../realtimeVoice';
import { audioContext, streamVoice, unlockAudio } from '../audioOutput';

const toolNames = ['run_bot_task', 'steer_bot_task', 'check_task_status', 'save_voice_rule'];
class Socket {
  static OPEN = 1;
  readyState = 1;
  bufferedAmount = 0;
  onopen = () => {};
  onclose = (_event?: { code: number; reason: string }) => {};
  onerror = () => {};
  onmessage = (_event: { data: string }) => {};
  close = vi.fn();
  sent: Record<string, unknown>[] = [];
  send(data: string) { this.sent.push(JSON.parse(data)); }
  receive(type: string, data = {}) { this.onmessage({ data: JSON.stringify({ type, ...data }) }); }
  // oxlint-disable-next-line typescript/no-this-alias -- test driver needs the latest provider socket
  constructor(public url: string, public protocols: string[]) { socket = this; }
}
let socket: Socket;
const stop = vi.fn();
const track = { stop, enabled: true };
const stream = { getTracks: () => [track] } as unknown as MediaStream;
const processor = { connect: vi.fn(), disconnect: vi.fn(), onaudioprocess: vi.fn() };
const sources: Source[] = [];
class Source {
  onended!: () => void;
  buffer!: AudioBuffer;
  playbackRate = { value: 1 };
  connect = vi.fn();
  disconnect = vi.fn();
  start = vi.fn();
  stop = vi.fn();
}
const notes: Array<{ frequency: { value: number }; start: ReturnType<typeof vi.fn>; stop: ReturnType<typeof vi.fn> }> = [];
class Context {
  resume = vi.fn(async () => {});
  createOscillator() {
    const node = { frequency: { value: 0 }, connect: vi.fn(), start: vi.fn(), stop: vi.fn(), disconnect: vi.fn() };
    notes.push(node);
    return node;
  }
  createGain() {
    return { connect: vi.fn(), disconnect: vi.fn(), gain: { setValueAtTime: vi.fn(), linearRampToValueAtTime: vi.fn(), exponentialRampToValueAtTime: vi.fn() } };
  }
  decodeAudioData = async () => this.createBuffer(1, 2400, 24000);
  currentTime = 3;
  sampleRate = 48000;
  state = 'running';
  createAnalyser() { return { getFloatTimeDomainData: (data: Float32Array) => data.fill(.05) }; }
  createMediaStreamSource() { return { connect: vi.fn(), disconnect: vi.fn() }; }
  createScriptProcessor() { return processor; }
  createBufferSource() { const node = new Source(); sources.push(node); return node; }
  createBuffer(_: number, length: number, rate: number) {
    const data = new Float32Array(length);
    return { duration: length / rate, getChannelData: () => data };
  }
}
const initial = useAppStore.getState();
const route = { provider_id: 'my provider', model: 'gpt-realtime', voice: 'alloy' };
const audio = { delta: btoa('\0\x40'.repeat(240)) };
beforeEach(() => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true);
  vi.stubGlobal('AudioContext', Context);
  vi.stubGlobal('WebSocket', Socket);
  vi.stubGlobal('requestAnimationFrame', vi.fn());
  vi.stubGlobal('cancelAnimationFrame', vi.fn());
  vi.stubGlobal('navigator', { mediaDevices: { getUserMedia: vi.fn(async () => stream) } });
});
afterEach(() => {
  api.setBearerToken(null);
  useAppStore.setState(initial);
  sources.length = 0;
  notes.length = 0;
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  vi.clearAllMocks();
});

it('schedules prefetched cascaded sentences at the selected speed and aborts while draining', async () => {
  unlockAudio();
  useAppStore.setState({ localTts: true, voiceSpeed: 2 });
  const synth = vi.spyOn(api, 'synthesizeSpeech').mockImplementation(async () => ({
    size: 4, type: 'audio/wav', arrayBuffer: async () => new ArrayBuffer(4),
  } as Blob));
  const run = new AbortController();
  const queue = streamVoice(run.signal, { meter: vi.fn() });
  queue.update('First!Second!');
  await vi.waitFor(() => expect(sources).toHaveLength(2));
  expect(synth.mock.calls.map(([body]) => body.text)).toEqual(['First!', 'Second!']);
  expect(sources[0].start).toHaveBeenCalledWith(3.08);
  expect(sources[1].start).toHaveBeenCalledWith(3.13);
  await queue.finish('First!Second!');
  run.abort();
  await expect(queue.done).rejects.toMatchObject({ name: 'AbortError' });
  for (const source of sources) expect(source.stop).toHaveBeenCalledOnce();
});

it('keeps early audio speaking across connection and brief PCM gaps, then settles once', async () => {
  vi.useFakeTimers();
  const run = new AbortController();
  const call = { meter: vi.fn(), connected: vi.fn(), speaking: vi.fn(), transcript: vi.fn() };
  const done = realtimeVoice(route, stream, run.signal, call);
  try {
    socket.onopen();
    socket.receive('session.updated');
    socket.receive('response.audio.delta', audio);
    await Promise.resolve();
    expect(call.connected.mock.invocationCallOrder[0]).toBeLessThan(call.speaking.mock.invocationCallOrder[0]);
    sources[0].onended();
    vi.advanceTimersByTime(249);
    socket.receive('response.audio.delta', audio);
    vi.advanceTimersByTime(200);
    expect(call.speaking.mock.calls).toEqual([[true]]);
    socket.receive('response.audio_transcript.delta', { delta: 'Answer' });
    socket.receive('response.audio_transcript.done', { transcript: '' });
    socket.receive('response.audio_transcript.done', { transcript: 'Answer' });
    expect(call.transcript).toHaveBeenCalledOnce();
    sources[1].onended();
    vi.advanceTimersByTime(250);
    expect(call.speaking.mock.calls).toEqual([[true], [false]]);
    socket.receive('response.done');
    socket.receive('input_audio_buffer.speech_started');
    expect(call.speaking.mock.calls).toEqual([[true], [false]]);
  } finally {
    run.abort();
    vi.useRealTimers();
    await expect(done).rejects.toMatchObject({ name: 'AbortError' });
  }
});

it('streams PCM16, meters both legs, schedules adjacent audio and cancels immediately', async () => {
  const run = new AbortController();
  const token = crypto.randomUUID();
  api.setBearerToken(token);
  const call = { meter: vi.fn(), connected: vi.fn(), speaking: vi.fn(), transcript: vi.fn() };
  const done = realtimeVoice(route, stream, run.signal, call);
  const url = new URL(socket.url);
  expect(url.host).toBe(location.host);
  expect(url.pathname).toBe('/v1/audio/realtime');
  expect([...url.searchParams.keys()]).toEqual(['provider_id']);
  expect(url.searchParams.get('provider_id')).toBe(route.provider_id);
  expect(url.href).not.toContain(token);
  expect(socket.protocols).toEqual(['bearer', token]);
  socket.onopen();
  await Promise.resolve();
  expect(call.connected).not.toHaveBeenCalled();
  expect(socket.sent[0]).toMatchObject({ type: 'session.update', session: { type: 'realtime', output_modalities: ['audio'],
    audio: { input: { format: { type: 'audio/pcm', rate: 24000 }, turn_detection: { type: 'server_vad' } }, output: { voice: 'alloy' } } } });
  expect(socket.sent[0].session).not.toHaveProperty('modalities');
  socket.receive('session.updated');
  await Promise.resolve();
  const send20ms = () => processor.onaudioprocess({ inputBuffer: { getChannelData: () => new Float32Array(960).fill(-.5) } });
  send20ms();
  send20ms();
  expect(socket.sent).toHaveLength(1);
  send20ms();
  expect(socket.sent[1]).toEqual({ type: 'input_audio_buffer.append', audio: btoa('\0\xc0'.repeat(1440)) });
  expect(call.meter).toHaveBeenCalledWith(1);
  socket.receive('input_audio_buffer.speech_started');
  for (let i = 0; i < 2; i++) socket.receive('response.audio.delta', { ...audio, response_id: 'a' });
  expect(sources[0].buffer.getChannelData(0)[0]).toBe(.5);
  expect(sources[0].start).toHaveBeenCalledWith(3.08);
  expect(sources[1].start).toHaveBeenCalledWith(3.09);
  expect(call.meter.mock.lastCall![0]).toBeCloseTo(.45);
  socket.receive('input_audio_buffer.speech_started');
  for (const source of sources) expect(source.stop).toHaveBeenCalledOnce();
  socket.receive('response.audio.delta', { ...audio, response_id: 'a' });
  expect(sources).toHaveLength(2);
  socket.receive('response.audio.delta', { ...audio, response_id: 'b' });
  expect(sources[2].start).toHaveBeenCalledWith(3.08);
  call.connected.mock.calls[0][0]();
  expect(socket.sent.at(-1)).toEqual({ type: 'response.cancel' });
  expect(sources[2].stop).toHaveBeenCalledOnce();
  run.abort();
  await expect(done).rejects.toMatchObject({ name: 'AbortError' });
  expect(stop).toHaveBeenCalledOnce();
  expect(socket.close).toHaveBeenCalledOnce();
  expect(processor.disconnect).toHaveBeenCalledOnce();
});

it('uses the advertised Plan 023 bearer handshake without putting credentials in the URL', () => {
  vi.spyOn(api, 'getCachedCapabilities').mockReturnValue({ api_major: 1, contract_version: '1', features: { realtime_ws: true } });
  const token = crypto.randomUUID();
  api.setBearerToken(token);
  const base = api.getBaseUrl();
  try {
    api.setBaseUrl('https://example.org/proxy/');
    api.realtimeSocket('rt');
    expect(socket.url).toBe('wss://example.org/proxy/v1/audio/realtime?provider_id=rt');
  } finally { api.setBaseUrl(base); }
  expect(socket.protocols).toEqual(['bearer', token]);
  expect(socket.url).not.toContain(token);
});

it('uses the explicitly selected provider and resamples worklet blocks to 16 kHz, closing on fatal errors', async () => {
  const run = new AbortController();
  useAppStore.setState({ realtimeProviderId: 'selected', speechProviderId: 'dictation', voiceEngine: 'browser' });
  const providers = vi.spyOn(api, 'listSpeechProviders').mockResolvedValue({ providers: [{ id: 'selected', protocol: 'realtime_ws',
    realtime_model: 'gpt-realtime', voice: 'alloy' } as SpeechProvider] });
  const probe = vi.spyOn(api, 'getSpeechCapabilities').mockResolvedValue({ realtime: { ready: true,
    provider_id: 'selected', model: 'qwen-omni-turbo-realtime', voice: 'Cherry' } } as SpeechCapabilities);
  const pending = realtimeRoute(run.signal);
  expect(providers).toHaveBeenCalledOnce();
  expect(probe).toHaveBeenCalledWith(expect.anything(), 'selected');
  const selected = await pending;
  expect(selected).toMatchObject({ provider_id: 'selected', voice: 'Cherry' });
  const addModule = vi.fn().mockResolvedValue(undefined);
  const port = { onmessage: vi.fn(), postMessage: vi.fn(), close: vi.fn() };
  Object.assign(Context.prototype, { audioWorklet: { addModule } });
  vi.stubGlobal('AudioWorkletNode', class { port = port; connect = vi.fn(); disconnect = vi.fn(); });
  const call = { meter: vi.fn(), connected: vi.fn(), speaking: vi.fn(), transcript: vi.fn() };
  try {
    const done = realtimeVoice(selected!, stream, run.signal, call);
    socket.onopen();
    socket.receive('session.created');
    expect(socket.sent[0].session).toMatchObject({ modalities: ['text', 'audio'], voice: 'Cherry', input_audio_transcription: { model: 'gummy-realtime-v1' } });
    await vi.waitFor(() => expect(call.connected).toHaveBeenCalledOnce());
    expect(addModule).toHaveBeenCalledWith('/voice-pcm.js?v=2');
    const batch = (generation: number) => port.onmessage({ data: { generation, pcm: new Float32Array(2048).fill(.5) } });
    for (let i = 0; i < 45; i++) batch(0);
    expect(socket.sent.slice(1)).toHaveLength(32);
    expect(socket.sent[1]).toEqual({ type: 'input_audio_buffer.append', audio: btoa('\0\x40'.repeat(960)) });
    const mute = call.connected.mock.calls[0][1];
    mute(true);
    mute(false);
    expect(port.postMessage.mock.calls).toEqual([[{ type: 'reset', generation: 1 }], [{ type: 'reset', generation: 2 }]]);
    const sent = socket.sent.length;
    batch(0);
    batch(1);
    expect(call.meter).toHaveBeenCalledTimes(45);
    expect(socket.sent).toHaveLength(sent);
    batch(2);
    batch(2);
    expect(socket.sent).toHaveLength(sent + 1);
    socket.receive('error', { error: { code: 'permission_denied' } });
    await expect(done).rejects.toThrow('disconnected');
    expect(port.close).toHaveBeenCalledOnce();
    expect(stop).toHaveBeenCalledOnce();
    expect(socket.close).toHaveBeenCalledOnce();
  } finally { Reflect.deleteProperty(Context.prototype, 'audioWorklet'); run.abort(); }
});

it('keeps GLM on flat PCM16 at 24 kHz and reconnects only after ten continuous seconds of pressure', async () => {
  const call = { meter: vi.fn(), connected: vi.fn(), speaking: vi.fn(), transcript: vi.fn() };
  const run = new AbortController();
  const done = realtimeVoice({ ...route, model: 'glm-realtime' }, stream, run.signal, call);
  socket.onopen();
  await Promise.resolve();
  expect(socket.sent[0].session).toMatchObject({ modalities: ['text', 'audio'], input_audio_format: 'pcm16' });
  expect(socket.sent[0].session).not.toHaveProperty('input_audio_transcription');
  const frame = () => processor.onaudioprocess({ inputBuffer: { getChannelData: () => new Float32Array(2880) } });
  frame();
  expect(socket.sent[1].audio).toBe(btoa('\0'.repeat(2880)));
  vi.useFakeTimers();
  try {
    const first = socket;
    socket.bufferedAmount = 64 * 1024;
    frame();
    expect(socket.sent).toHaveLength(2);
    expect(socket.close).not.toHaveBeenCalled();
    vi.advanceTimersByTime(5000);
    socket.bufferedAmount = 64 * 1024 - 1;
    frame();
    expect(socket.sent).toHaveLength(3);
    socket.bufferedAmount = 32 * 1024;
    frame();
    expect(socket.sent).toHaveLength(4);
    socket.bufferedAmount = 64 * 1024;
    frame();
    expect(socket.sent).toHaveLength(4);
    vi.advanceTimersByTime(9999);
    expect(socket.close).not.toHaveBeenCalled();
    vi.advanceTimersByTime(1);
    expect(first.close).toHaveBeenCalledOnce();
    vi.advanceTimersByTime(500);
    expect(socket).not.toBe(first);
    expect(stop).not.toHaveBeenCalled();
  } finally { run.abort(); vi.useRealTimers(); await expect(done).rejects.toThrow(); }
});

it('returns immediately when realtime is unavailable and provider discovery stays pending', async () => {
  useAppStore.setState({ realtimeProviderId: '' });
  vi.spyOn(api, 'getSpeechCapabilities').mockResolvedValue({ realtime: { ready: false } } as SpeechCapabilities);
  const list = vi.spyOn(api, 'listSpeechProviders').mockReturnValue(new Promise(() => {}));
  const result = realtimeRoute(new AbortController().signal);
  expect(list).toHaveBeenCalledOnce();
  await expect(result).resolves.toBeUndefined();
});

it('keeps Auto on the thread bot for non-default providers or active local speech', async () => {
  useAppStore.setState({ voiceEngine: 'auto', speechProviderId: '' });
  const provider = { id: route.provider_id, protocol: 'realtime_ws', is_default: false } as SpeechProvider;
  vi.spyOn(api, 'listSpeechProviders').mockResolvedValue({ providers: [provider] });
  const caps = { realtime: { ...route, ready: true } } as SpeechCapabilities;
  vi.spyOn(api, 'getSpeechCapabilities').mockResolvedValue(caps);
  const signal = new AbortController().signal;
  expect(await realtimeRoute(signal)).toBeUndefined();
  provider.is_default = true;
  Object.assign(caps, { tts: { ready: true, effective_engine: 'local' } });
  expect(await realtimeRoute(signal)).toBeUndefined();
});

it.each(['qwen3.8-omni-flash-realtime', 'gpt-realtime'])('sends Lyon identity, persona and bounded thread context to %s', async model => {
  const thread = createEmptyThreadProjection('t');
  thread.messages = ['obsolete', '🚀'.repeat(3000), 'one', 'two', 'three', 'Book Paris', 'For Friday', '  '].map((content, seq) =>
    ({ id: String(seq), seq, role: seq % 2 ? 'user' : 'assistant', content }));
  thread.messages.push({ id: 's', seq: 9, role: 'system', content: 'internal' });
  const bot = { bot_id: 'b', thread_id: 't', profile_json: { display_name: 'Nova', description: 'Travel guide', instructions: 'Ask about dates' } } as Bot;
  useAppStore.setState({ bots: [bot], selectedBotId: 'b', threads: { t: thread }, voiceEngine: 'auto' });
  vi.spyOn(api, 'getSpeechCapabilities').mockResolvedValue({ realtime: { ...route, model, ready: true } } as SpeechCapabilities);
  vi.spyOn(api, 'listSpeechProviders').mockResolvedValue({ providers: [{ id: route.provider_id, protocol: 'realtime_ws', is_default: true } as SpeechProvider] });
  const root = createRoot(document.createElement('div'));
  try {
    await act(async () => root.render(createElement(VoiceSession, { threadId: 't', onClose: vi.fn() })));
    socket.onopen();
    socket.receive('session.created');
    const session = socket.sent[0].session as Record<string, string>;
    expect(socket.sent[0].type).toBe('session.update');
    expect(session).toHaveProperty(model.startsWith('gpt') ? 'output_modalities' : 'modalities');
    for (const phrase of ['Nova in Lyon', 'independent AI assistant product', 'Never claim', 'Qwen', 'Tongyi Qianwen', '通义千问', 'Alibaba Cloud', '阿里云', 'OpenAI', 'ChatGPT', 'Zhipu', '智谱', 'third-party', 'Markdown', 'Travel guide', 'Ask about dates', 'user: Book Paris', 'assistant: For Friday']) {
      expect(session.instructions).toContain(phrase);
    }
    expect(session.instructions).not.toMatch(/obsolete|internal|[\uD800-\uDFFF]/u);
    expect(session.instructions.length).toBeLessThan(2200);
  } finally { await act(async () => root.unmount()); }
});

it('sends legacy Float32Array audio as PCM16 before and after mute', async () => {
  const addModule = vi.fn().mockResolvedValue(undefined);
  const port = { onmessage: vi.fn(), postMessage: vi.fn(), close: vi.fn() };
  Object.assign(Context.prototype, { audioWorklet: { addModule } });
  vi.stubGlobal('AudioWorkletNode', class { port = port; connect = vi.fn(); disconnect = vi.fn(); });
  const { run, call, done } = openQwen();
  try {
    await vi.waitFor(() => expect(call.connected).toHaveBeenCalledOnce());
    const mute = call.connected.mock.calls[0][1];
    const frame = () => port.onmessage({ data: new Float32Array(2880).fill(.5) });
    const append = { type: 'input_audio_buffer.append', audio: btoa('\0\x40'.repeat(960)) };
    frame();
    expect(socket.sent[1]).toEqual(append);
    mute(true);
    frame();
    expect(socket.sent).toHaveLength(2);
    mute(false);
    frame();
    expect(socket.sent[2]).toEqual(append);
  } finally {
    Reflect.deleteProperty(Context.prototype, 'audioWorklet');
    run.abort();
    await expect(done).rejects.toThrow();
  }
});

it('allows muting while the worklet is still loading without throwing', async () => {
  let resolve!: () => void;
  const addModule = vi.fn(() => new Promise<void>(ready => { resolve = ready; }));
  Object.assign(Context.prototype, { audioWorklet: { addModule } });
  useAppStore.setState({ voiceEngine: 'auto', locale: 'en-US', threads: { t: createEmptyThreadProjection('t') } });
  vi.spyOn(api, 'getSpeechCapabilities').mockResolvedValue({ realtime: { ...route, ready: true } } as SpeechCapabilities);
  vi.spyOn(api, 'listSpeechProviders').mockResolvedValue({ providers: [{ id: route.provider_id, protocol: 'realtime_ws', is_default: true } as SpeechProvider] });
  vi.spyOn(api, 'saveVoiceCall').mockImplementation(async (thread_id, body) => ({ thread_id, ...body } as VoiceCall));
  const host = document.createElement('div');
  const root = createRoot(host);
  const toggle = () => act(async () => host.querySelector<HTMLButtonElement>('.voice-actions button[aria-pressed]')!.click());
  try {
    await act(async () => root.render(createElement(VoiceSession, { threadId: 't', onClose: vi.fn() })));
    await act(async () => { socket.onopen(); socket.receive('session.updated'); });
    expect(addModule).toHaveBeenCalledOnce();
    await toggle();
    await act(async () => resolve());
    expect(host.querySelector('.voice-actions button[aria-pressed]')?.getAttribute('aria-pressed')).toBe('true');
    expect(stop).toHaveBeenCalled();
    expect(socket.sent.map(message => message.type)).toEqual(['session.update']);
  } finally {
    Reflect.deleteProperty(Context.prototype, 'audioWorklet');
    await act(async () => root.unmount());
  }
});

it('routes a default native call, keeps playback and conversation alive on mute and saves a summary-only row', async () => {
  useAppStore.setState({ voiceEngine: 'auto', locale: 'en-US', threads: { t: createEmptyThreadProjection('t') } });
  vi.spyOn(api, 'getSpeechCapabilities').mockResolvedValue({ realtime: { ...route, ready: true } } as SpeechCapabilities);
  vi.spyOn(api, 'listSpeechProviders').mockResolvedValue({ providers: [{ id: route.provider_id, protocol: 'realtime_ws', is_default: true } as SpeechProvider] });
  const save = vi.spyOn(api, 'saveVoiceCall').mockImplementation(async (thread_id, body) => ({ ...body, thread_id } as VoiceCall));
  const host = document.createElement('div');
  const root = createRoot(host);
  const onCollapse = vi.fn(), onClose = vi.fn();
  const click = (n: number) => act(async () => host.querySelectorAll<HTMLButtonElement>('.voice-actions button')[n].click());
  try {
    await act(async () => root.render(createElement(VoiceSession, { threadId: 't', onClose, onCollapse })));
    expect(socket.protocols).toEqual([]);
    expect(notes).toHaveLength(0);
    await act(async () => { socket.onopen(); socket.receive('session.updated'); });
    expect(notes.map(n => n.frequency.value)).toEqual([660, 988]);
    expect(notes[1].stop).toHaveBeenCalledWith(3.25);
    await click(1);
    await act(async () => {
      socket.receive('conversation.item.input_audio_transcription.completed', { transcript: 'Question' });
      socket.receive('response.audio_transcript.delta', { delta: 'First' });
      socket.receive('response.audio_transcript.delta', { delta: ' answer' });
      socket.receive('response.audio.delta', audio);
    });
    expect(host.textContent).toContain('First answer');
    expect(host.querySelectorAll('.voice-wave i')).toHaveLength(15);
    await act(async () => {
      socket.receive('response.audio_transcript.done', { transcript: 'Final answer' });
      socket.receive('response.done');
    });
    expect(host.querySelectorAll('.voice-bubble')).toHaveLength(2);
    await click(2);
    const frame = () => processor.onaudioprocess({ inputBuffer: { getChannelData: () => new Float32Array(2880) } });
    expect(track.enabled).toBe(false);
    frame();
    expect(socket.sent).toHaveLength(1);
    expect(socket.close).not.toHaveBeenCalled();
    expect(sources[0].stop).not.toHaveBeenCalled();
    await click(2);
    expect(track.enabled).toBe(true);
    frame();
    expect(socket.sent[1].type).toBe('input_audio_buffer.append');
    expect(navigator.mediaDevices.getUserMedia).toHaveBeenCalledOnce();
    expect(notes).toHaveLength(2);
    vi.useFakeTimers();
    await click(3);
    await click(3);
    expect(host.querySelector('.voice-wave .sliding')).toBeTruthy();
    expect(host.querySelector('.voice-actions[inert]')).toBeTruthy();
    expect(notes[1].start).toHaveBeenCalledWith(3.09);
    expect(notes[3].start).toHaveBeenCalledWith(3.09);
    vi.advanceTimersByTime(224);
    expect(onCollapse).not.toHaveBeenCalled();
    vi.advanceTimersByTime(1);
    expect(onCollapse).toHaveBeenCalledOnce();
    vi.advanceTimersByTime(239);
    expect(onClose).not.toHaveBeenCalled();
    vi.advanceTimersByTime(1);
    expect(onClose).toHaveBeenCalledOnce();
    expect(notes.map(n => n.frequency.value)).toEqual([660, 988, 988, 660]);
    expect(notes[3].stop.mock.calls[0][0]).toBeCloseTo(3.225);
    expect(notes[0].stop).toHaveBeenCalledTimes(2);
    expect(stop).toHaveBeenCalledOnce();
    expect(socket.close).toHaveBeenCalledOnce();
    expect(sources[0].stop).toHaveBeenCalledOnce();
    expect(save).toHaveBeenCalledWith('t', expect.objectContaining({ ended_at: expect.any(String), turn_ids: [], summary: 'user: Question\nassistant: Final answer' }));
    expect(voiceTimeline(useAppStore.getState().threads.t).rows).toHaveLength(1);
  } finally { vi.useRealTimers(); await act(async () => root.unmount()); }
});

it('configures Qwen once, streams ASR into locked slots and runs nested tool calls in chat', async () => {
  const host = document.createElement('div');
  const root = createRoot(host);
  const state = useAppStore.getState;
  useAppStore.setState({ voiceEngine: 'auto', locale: 'en-US', threads: { t: createEmptyThreadProjection('t') } });
  vi.spyOn(api, 'getSpeechCapabilities').mockResolvedValue({ realtime: { ...route, model: 'qwen3.8-omni-flash-realtime', ready: true } } as SpeechCapabilities);
  vi.spyOn(api, 'listSpeechProviders').mockResolvedValue({ providers: [{ id: route.provider_id, protocol: 'realtime_ws', is_default: true } as SpeechProvider] });
  const save = vi.spyOn(api, 'saveVoiceCall').mockImplementation(async (thread_id, body) => ({ ...body, thread_id, title: '', summary: body.summary ?? '' } as VoiceCall));
  const submit = vi.spyOn(api, 'submitTurn').mockResolvedValue({ thread_id: 't', turn_id: 'job', status: 'QUEUED', cursor: 0 });
  const bubbles = () => [...host.querySelectorAll('.voice-bubble')].map(el => el.textContent);
  try {
    await act(async () => root.render(createElement(VoiceSession, { threadId: 't', onClose: vi.fn() })));
    socket.onopen();
    expect(socket.sent).toHaveLength(0);
    await act(async () => { socket.receive('session.created'); socket.receive('session.updated'); });
    expect(socket.sent).toHaveLength(1);
    expect(socket.sent[0]).toMatchObject({ type: 'session.update', session: {
      input_audio_transcription: { model: 'qwen3-asr-flash-realtime' },
      tools: toolNames.map(name => ({ type: 'function', function: {
        name, description: expect.any(String), parameters: { type: 'object' },
      } })),
    } });
    expect(socket.sent[0].session).not.toHaveProperty('tool_choice');
    expect(socket.sent[0].session).not.toHaveProperty('parallel_tool_calls');
    await act(async () => host.querySelector<HTMLButtonElement>('[title="Show transcript"]')!.click());
    expect(host.textContent).toContain('No speech transcribed yet');
    const asr = 'conversation.item.input_audio_transcription.';
    act(() => {
      socket.receive('input_audio_buffer.speech_stopped');
      socket.receive('input_audio_buffer.committed', { item_id: 'u1' });
      socket.receive('response.created', { response: { id: 'a1' } });
      socket.receive('response.audio_transcript.delta', { delta: 'Checking' });
    });
    expect(bubbles()).toEqual(['Checking']);
    act(() => {
      socket.receive(asr + 'delta', { item_id: 'u1', delta: 'Wea' });
      socket.receive(asr + 'delta', { item_id: 'u1', delta: 'ther' });
    });
    expect(bubbles()).toEqual(['Weather', 'Checking']);
    act(() => {
      socket.receive('response.done');
      socket.receive('input_audio_buffer.speech_started');
      socket.receive('input_audio_buffer.speech_stopped', { item_id: 'u2' });
      socket.receive('response.created', { response: { id: 'a2' } });
      socket.receive('input_audio_buffer.committed', { item_id: 'u3' });
      socket.receive(asr + 'completed', { item_id: 'u3', transcript: 'Also Monday' });
      socket.receive('response.audio_transcript.delta', { delta: 'OK' });
      socket.receive(asr + 'completed', { item_id: 'u2', transcript: 'Tomorrow' });
      socket.receive(asr + 'completed', { item_id: 'u1', transcript: 'Weather?' });
    });
    expect(bubbles()).toEqual(['Weather?', 'Checking', 'Tomorrow', 'OK', 'Also Monday']);
    const item = { type: 'function_call', call_id: 'c', function: { name: 'run_bot_task', arguments: '{"instruction":"forecast","mode":"background"}' } };
    await act(async () => {
      socket.receive('response.output_item.done', { item });
      socket.receive('response.function_call_arguments.done', item);
    });
    expect(submit).toHaveBeenCalledExactlyOnceWith('t', { text: 'forecast', requestId: expect.any(String) });
    expect(state().threads.t).toMatchObject({ activeTurnStatus: 'QUEUED', activeTurnId: 'job' });
    expect(save.mock.calls.at(-1)?.[1].utterances?.map(u => u.text)).toEqual(bubbles());
    await act(async () => {
      state().applyPlane2Durable({ thread_id: 't', turn_id: 'job', seq: 1, kind: 'assistant.message', payload: { text: 'Sunny' } });
      state().applyPlane2Durable({ thread_id: 't', turn_id: 'job', seq: 2, kind: 'turn.completed', payload: {} });
      socket.receive('response.output_item.done', { item: { ...item, call_id: 'late' } });
    });
    expect(state().threads.t.activeTurnId).toBeNull();
    expect(voiceTimeline(state().threads.t).rows).toContainEqual(expect.objectContaining({ content: 'Sunny' }));
  } finally { await act(async () => root.unmount()); }
});

function openQwen() {
  const run = new AbortController();
  const call = { meter: vi.fn(), connected: vi.fn(), speaking: vi.fn(), transcript: vi.fn() };
  const done = realtimeVoice({ ...route, model: 'qwen3-omni' }, stream, run.signal, call);
  socket.onopen();
  socket.receive('session.created');
  return { run, call, done };
}

it.each(['session.turn_detection', 'silence_duration_ms', 'prefix_padding_ms', 'threshold'])('retries rejected Qwen %s once with bare VAD, preserving ASR and tools', async param => {
  vi.spyOn(console, 'warn').mockImplementation(() => {});
  const { run, done } = openQwen();
  try {
    const session = socket.sent[0].session as Record<string, unknown>;
    expect(session.turn_detection).toEqual({ type: 'server_vad', threshold: .5, prefix_padding_ms: 300, silence_duration_ms: 500 });
    const reject = () => socket.receive('error', { error: { param } });
    reject();
    expect(socket.sent[1]).toEqual({ type: 'session.update', event_id: 'session-config-2',
      session: { ...session, turn_detection: { type: 'server_vad' } } });
    reject();
    expect(socket.sent).toHaveLength(2);
    expect(socket.close).toHaveBeenCalledOnce();
  } finally { run.abort(); await expect(done).rejects.toThrow(); }
});

it('falls back to bare nested VAD on a correlated GA rejection', async () => {
  const run = new AbortController();
  const done = realtimeVoice(route, stream, run.signal, { meter: vi.fn(), connected: vi.fn(), speaking: vi.fn(), transcript: vi.fn() });
  try {
    socket.onopen();
    socket.receive('error', { error: { event_id: 'session-config-1', param: 'session.audio.input.turn_detection.threshold' } });
    expect(socket.sent[1].session).toHaveProperty('audio.input.turn_detection', { type: 'server_vad' });
  } finally { run.abort(); await expect(done).rejects.toThrow(); }
});

it('retries Qwen ASR rejection without dropping tools or restarting capture', async () => {
  const { run, call, done } = openQwen();
  try {
    expect(socket.sent[0].event_id).toBe('session-config-1');
    const { input_audio_transcription, ...rest } = socket.sent[0].session as Record<string, unknown>;
    expect(input_audio_transcription).toBeDefined();
    socket.receive('error', { error: { event_id: 'session-config-1', message: 'unsupported input_audio_transcription' } });
    expect(socket.sent[1]).toEqual({ type: 'session.update', event_id: 'session-config-2', session: rest });
    socket.receive('error', { error: { message: 'tools[0].name required' } });
    expect(socket.sent[2]).toMatchObject({ event_id: 'session-config-3', session: {
      tools: toolNames.map(name => ({ name })),
    } });
    expect(socket.sent[2].session).not.toHaveProperty('input_audio_transcription');
    socket.receive('session.updated');
    await Promise.resolve();
    processor.onaudioprocess({ inputBuffer: { getChannelData: () => new Float32Array(2880) } });
    expect(socket.sent.at(-1)?.type).toBe('input_audio_buffer.append');
    expect(call.connected).toHaveBeenCalledOnce();
    expect(socket.close).not.toHaveBeenCalled();
  } finally { run.abort(); await expect(done).rejects.toMatchObject({ name: 'AbortError' }); }
});

it('keeps ASR on a tool-only rejection and reconnects after one flat retry', async () => {
  vi.spyOn(console, 'warn').mockImplementation(() => {});
  const { done, run } = openQwen();
  const reject = () => socket.receive('error', { error: { param: 'session.tools[0].function' } });
  reject();
  expect(socket.sent[1].session).toMatchObject({ input_audio_transcription: { model: 'qwen3-asr-flash-realtime' },
    tools: toolNames.map(name => ({ name })) });
  reject();
  expect(socket.close).toHaveBeenCalledOnce();
  expect(socket.sent).toHaveLength(2);
  run.abort();
  await expect(done).rejects.toMatchObject({ name: 'AbortError' });
});

it('does not retry a config-tagged authentication failure', async () => {
  const { done } = openQwen();
  socket.receive('error', { error: { event_id: 'session-config-1', code: 'invalid_api_key' } });
  await expect(done).rejects.toThrow('disconnected');
  expect(socket.sent).toHaveLength(1);
});

const asr = 'conversation.item.input_audio_transcription.';
function answer(id: string, delta: string) {
  socket.receive('response.created', { response: { id } });
  socket.receive('response.audio_transcript.delta', { response_id: id, delta });
}

async function checkTranscript(events: (bubbles: () => string[]) => void, expected: string[]) {
  useAppStore.setState({ voiceEngine: 'auto', locale: 'en-US', threads: { t: createEmptyThreadProjection('t') } });
  vi.spyOn(api, 'getSpeechCapabilities').mockResolvedValue({ realtime: { ...route, ready: true } } as SpeechCapabilities);
  vi.spyOn(api, 'listSpeechProviders').mockResolvedValue({ providers: [{ id: route.provider_id, protocol: 'realtime_ws', is_default: true } as SpeechProvider] });
  const save = vi.spyOn(api, 'saveVoiceCall').mockImplementation(async (thread_id, body) => ({ ...body, thread_id, summary: body.summary ?? '' } as VoiceCall));
  const host = document.createElement('div');
  const root = createRoot(host);
  const bubbles = () => [...host.querySelectorAll('.voice-bubble')].map(el => el.textContent ?? '');
  try {
    await act(async () => root.render(createElement(VoiceSession, { threadId: 't', onClose: vi.fn() })));
    await act(async () => { socket.onopen(); socket.receive('session.updated'); });
    await act(async () => host.querySelector<HTMLButtonElement>('[title="Show transcript"]')!.click());
    events(bubbles);
    expect(bubbles()).toEqual(expected);
    await act(async () => host.querySelector<HTMLButtonElement>('.voice-actions button:last-child')!.click());
    const body = save.mock.calls.at(-1)![1];
    expect(body.utterances?.map(u => u.text)).toEqual(expected);
    expect(body.summary ?? '').toBe(body.utterances?.map(u => `${u.role}: ${u.text}`).join('\n'));
  } finally { await act(async () => root.unmount()); }
}

it('replaces ASR snapshots, trims and deduplicates adjacent answers only until the next user', () => checkTranscript(bubbles => {
  act(() => socket.receive(asr + 'delta', { item_id: 'u', text: '查', stash: '一' }));
  expect(bubbles()).toEqual(['查一']);
  act(() => socket.receive(asr + 'delta', { item_id: 'u', text: '查一下', stash: '天气' }));
  expect(bubbles()).toEqual(['查一下天气']);
  act(() => {
    answer('a', '我来查一下。\n\n');
    socket.receive('response.done');
    socket.receive('input_audio_buffer.speech_started');
    answer('b', ' 我来查一下。');
  });
  expect(bubbles()).toEqual(['查一下天气', '我来查一下。']);
  act(() => {
    socket.receive('input_audio_buffer.speech_started', { item_id: 'next' });
    socket.receive(asr + 'completed', { item_id: 'next', transcript: '还有呢' });
    answer('c', '我来查一下。');
  });
}, ['查一下天气', '我来查一下。', '还有呢', '我来查一下。']));

it('retires anonymous speech before the next generation commits', () => checkTranscript(() => act(() => {
  socket.receive('input_audio_buffer.speech_stopped');
  answer('r1', 'Hello');
  socket.receive('input_audio_buffer.speech_started');
  socket.receive('input_audio_buffer.speech_stopped');
  socket.receive('input_audio_buffer.committed', { item_id: 'u2' });
  socket.receive(asr + 'completed', { item_id: 'u2', transcript: 'Second question' });
  answer('r2', 'Reply 2');
}), ['Hello', 'Second question', 'Reply 2']));

it.each(['completed', 'delta'])('inserts late ASR %s before an unpaired answer', kind => checkTranscript(() => act(() => {
  answer('r1', 'Answer');
  socket.receive(asr + kind, { item_id: 'u1', [kind === 'delta' ? 'delta' : 'transcript']: 'Question' });
}), ['Question', 'Answer']));

it('reserves speech-start-only turns even when ASR finishes in reverse order', () => checkTranscript(() => act(() => {
  socket.receive('input_audio_buffer.speech_started', { item_id: 'u1' });
  answer('r1', 'First answer');
  socket.receive('input_audio_buffer.speech_started', { item_id: 'u2' });
  answer('r2', 'Second answer');
  socket.receive(asr + 'completed', { item_id: 'u2', transcript: 'Second' });
  socket.receive(asr + 'completed', { item_id: 'u1', transcript: 'First' });
}), ['First', 'First answer', 'Second', 'Second answer']));

it.each(['', '  '])('removes provisional ASR on an authoritative empty final (%j)', transcript => checkTranscript(bubbles => {
  act(() => socket.receive(asr + 'delta', { item_id: 'u1', delta: 'uh' }));
  expect(bubbles()).toEqual(['uh']);
  act(() => socket.receive(asr + 'completed', { item_id: 'u1', transcript }));
}, []));

it.each(['nested', 'earlier', 'later'])('merges outer arguments with a %s tool name before deduplicating', async source => {
  useAppStore.setState({ threads: { t: createEmptyThreadProjection('t') } });
  const submit = vi.spyOn(api, 'submitTurn').mockResolvedValue({ thread_id: 't', turn_id: 'job', status: 'QUEUED', cursor: 0 });
  const run = new AbortController();
  const done = realtimeVoice(route, stream, run.signal, { threadId: 't', job: vi.fn(), finalReply,
    meter: vi.fn(), connected: vi.fn(), speaking: vi.fn(), transcript: vi.fn() });
  try {
    socket.onopen(); socket.receive('session.updated');
    const item = { type: 'function_call', function: { name: 'run_bot_task' } };
    if (source === 'earlier') {
      socket.receive('response.output_item.added', { call_id: 'c', item });
      socket.receive('response.output_item.done', { call_id: 'c', item });
    }
    const args = JSON.stringify({ instruction: 'check Paris forecast', mode: 'background' });
    socket.receive('response.function_call_arguments.done', { call_id: 'c', arguments: args, item: source === 'nested' ? item : undefined });
    if (source === 'later') socket.receive('response.output_item.done', { call_id: 'c', item });
    await vi.waitFor(() => expect(socket.sent.some(e => e.item)).toBe(true));
    expect(submit).toHaveBeenCalledExactlyOnceWith('t', { text: 'check Paris forecast', requestId: expect.any(String) });
    socket.receive('response.output_item.done', { item: { ...item, call_id: 'c', arguments: args } });
    expect(submit).toHaveBeenCalledExactlyOnceWith('t', { text: 'check Paris forecast', requestId: expect.any(String) });
    expect(socket.sent.filter(e => e.item)).toHaveLength(1);
  } finally { run.abort(); await expect(done).rejects.toThrow(); }
});

it('falls back once for Qwen servers missing session.created', async () => {
  vi.useFakeTimers();
  const run = new AbortController();
  const done = realtimeVoice({ ...route, model: 'qwen3-omni' }, stream, run.signal,
    { meter: vi.fn(), connected: vi.fn(), speaking: vi.fn(), transcript: vi.fn() });
  try {
    socket.onopen();
    vi.advanceTimersByTime(1499);
    expect(socket.sent).toHaveLength(0);
    vi.advanceTimersByTime(1);
    socket.receive('session.created');
    expect(socket.sent.map(m => m.type)).toEqual(['session.update']);
  } finally {
    run.abort();
    vi.useRealTimers();
    await expect(done).rejects.toMatchObject({ name: 'AbortError' });
  }
});

it('supports 24 kHz Qwen MaaS PCM with input transcription', async () => {
  const run = new AbortController();
  const call = { meter: vi.fn(), connected: vi.fn(), speaking: vi.fn(), transcript: vi.fn() };
  const done = realtimeVoice({ ...route, model: 'qwen3.8-omni-flash-realtime' }, stream, run.signal, call);
  socket.onopen();
  socket.receive('session.updated', { session: { input_audio_sample_rate: 24000 } });
  await Promise.resolve();
  expect(socket.sent[0].session).toMatchObject({ input_audio_transcription: { model: 'qwen3-asr-flash-realtime' } });
  processor.onaudioprocess({ inputBuffer: { getChannelData: () => new Float32Array(2880) } });
  expect(socket.sent[1].audio).toBe(btoa('\0'.repeat(2880)));
  socket.receive('response.audio.delta', audio);
  socket.receive('response.done');
  expect(sources[0].buffer.duration).toBeCloseTo(.01);
  expect(call.transcript).not.toHaveBeenCalled();
  run.abort();
  await expect(done).rejects.toMatchObject({ name: 'AbortError' });
});


it.each(['qwen3.8-omni-flash-realtime', 'qwen-omni-turbo-realtime', 'gpt-realtime'])('sends picked voice and speed to %s independently of dictation', async model => {
  const run = new AbortController();
  useAppStore.setState({ selectedBotId: 'bot-a', realtimeProviderId: route.provider_id, voiceSpeed: 1.25, speechProviderId: 'rest' });
  const scope = callVoiceScope(useAppStore.getState(), { ...route, model });
  const voice = model.startsWith('gpt') ? 'ash' : 'Serena';
  useAppStore.setState({ voiceSelections: { [scope]: voice } });
  useAppStore.getState().setVoiceConfig({ browserStt: true, browserTts: true, speechProviderId: '' });
  useAppStore.setState({ selectedBotId: 'bot-b' });
  const done = realtimeVoice({ ...route, model }, stream, run.signal, { botId: 'bot-a', meter: vi.fn(), connected: vi.fn(), speaking: vi.fn(), transcript: vi.fn() });
  socket.onopen();
  socket.receive('session.created');
  const output = { voice, speed: 1.25 };
  expect(socket.sent[0].session).toMatchObject(model.startsWith('gpt') ? { audio: { output } } : output);
  run.abort();
  await expect(done).rejects.toMatchObject({ name: 'AbortError' });
});


it.each(['gpt-realtime', 'qwen-omni-turbo-realtime', 'glm-realtime'])('keeps Kokoro speakers out of %s sessions', async model => {
  const run = new AbortController();
  const legacy = JSON.stringify([initial.user?.user_id, 'realtime', route.provider_id, 'bot']);
  useAppStore.setState({ selectedBotId: 'bot', realtimeProviderId: route.provider_id, localTts: true, voiceSelections: { [legacy]: '3' } });
  selectVoice(await resolveSpeech('tts'), { id: '3', name: 'Kokoro' });
  const voice = model.startsWith('gpt') ? 'alloy' : model.startsWith('glm') ? 'tongtong' : 'Cherry';
  const done = realtimeVoice({ ...route, model, voice }, stream, run.signal, { botId: 'bot', meter: vi.fn(), connected: vi.fn(), speaking: vi.fn(), transcript: vi.fn() });
  socket.onopen();
  socket.receive('session.created');
  const { session } = socket.sent[0];
  run.abort();
  await expect(done).rejects.toMatchObject({ name: 'AbortError' });
  expect(session).toMatchObject(model.startsWith('gpt') ? { audio: { output: { voice } } } : { voice });
});

it('counts completed PCM and the current fraction, excluding gaps and queued chunks', async () => {
  const ctx = audioContext() as unknown as Context;
  const run = new AbortController();
  const transcript = vi.fn();
  const done = realtimeVoice(route, stream, run.signal, { meter: vi.fn(), connected: vi.fn(), speaking: vi.fn(), transcript });
  try {
    socket.receive('response.audio_transcript.delta', { delta: 'Answer' });
    socket.receive('response.audio.delta', audio);
    ctx.currentTime = 3.09;
    sources[0].onended();
    ctx.currentTime = 4;
    socket.receive('response.audio.delta', audio);
    socket.receive('response.audio.delta', audio);
    ctx.currentTime = 4.084;
    socket.receive('input_audio_buffer.speech_started');
    expect(transcript.mock.lastCall?.[0]).toMatchObject({ interrupted: true, played_ms: 14 });
  } finally { ctx.currentTime = 3; run.abort(); await expect(done).rejects.toThrow(); }
});

it.each(['reuse', 'wait'])('handles tool calls across a replacement socket: %s', async scenario => {
  vi.useFakeTimers();
  useAppStore.setState({ threads: { t: createEmptyThreadProjection('t') } });
  const submit = vi.spyOn(api, 'submitTurn').mockImplementation(async (thread_id, { text }) =>
    ({ thread_id, turn_id: text, status: 'QUEUED', cursor: 0 }));
  const run = new AbortController();
  const done = realtimeVoice(route, stream, run.signal, { threadId: 't', job: vi.fn(), finalReply,
    meter: vi.fn(), connected: vi.fn(), speaking: vi.fn(), transcript: vi.fn() });
  const invoke = (instruction: string) => socket.receive('response.function_call_arguments.done', {
    call_id: 'repeated', name: 'run_bot_task', arguments: { instruction, mode: scenario === 'wait' ? 'wait' : 'background' },
  });
  try {
    socket.onopen(); socket.receive('session.updated');
    invoke('first'); invoke('first');
    await vi.advanceTimersByTimeAsync(0);
    expect(submit).toHaveBeenCalledOnce();
    socket.onclose();
    await vi.advanceTimersByTimeAsync(500);
    socket.onopen(); socket.receive('session.updated');
    if (scenario === 'reuse') {
      invoke('second'); invoke('second');
      expect(submit.mock.calls.map(([, body]) => body.text)).toEqual(['first', 'second']);
    } else {
      useAppStore.setState(({ threads }) => ({ threads: { t: { ...threads.t, activeTurnStatus: 'IDLE', activeTurnId: null,
        lastFinishedTurn: { id: 'first', reply: 'lookup finished' } } } }));
      await vi.advanceTimersByTimeAsync(1000);
      expect(submit).toHaveBeenCalledOnce();
      expect(socket.sent.map(e => e.type)).toEqual(['session.update', 'response.create']);
      expect(JSON.stringify(socket.sent[1].response)).toContain('lookup finished');
    }
  } finally { run.abort(); vi.useRealTimers(); await expect(done).rejects.toThrow(); }
});

it('silently reconnects without a second chime, microphone, or transcript reset', async () => {
  vi.useFakeTimers();
  const error = vi.spyOn(toast, 'error').mockReturnValue(1);
  useAppStore.setState({ locale: 'en-US', threads: { t: createEmptyThreadProjection('t') } });
  vi.spyOn(api, 'getSpeechCapabilities').mockResolvedValue({ realtime: { ...route, ready: true } } as SpeechCapabilities);
  vi.spyOn(api, 'listSpeechProviders').mockResolvedValue({ providers: [{ id: route.provider_id, protocol: 'realtime_ws', is_default: true } as SpeechProvider] });
  const save = vi.spyOn(api, 'saveVoiceCall').mockImplementation(async (thread_id, body) => ({ ...body, thread_id } as VoiceCall));
  const host = document.createElement('div');
  const root = createRoot(host);
  try {
    await act(async () => root.render(createElement(VoiceSession, { threadId: 't', onClose: vi.fn() })));
    for (const delta of ['first', 'second']) {
      await act(async () => { socket.onopen(); socket.receive('session.updated'); });
      await act(async () => {
        socket.receive('response.created', { response: { id: 'reused' } });
        socket.receive('response.audio_transcript.delta', { delta });
        socket.receive('response.audio_transcript.delta', { delta: '!' });
        if (delta === 'first') {
          socket.receive('response.audio.delta', audio);
          socket.onclose();
        }
      });
      if (delta === 'first') {
        const old = socket;
        await act(async () => vi.advanceTimersByTimeAsync(500));
        expect(socket).not.toBe(old);
        expect(stop).not.toHaveBeenCalled();
        expect(processor.disconnect).not.toHaveBeenCalled();
      }
    }
    expect(error).not.toHaveBeenCalled();
    expect(notes).toHaveLength(2);
    expect(navigator.mediaDevices.getUserMedia).toHaveBeenCalledOnce();
    expect(host.querySelector('.voice-transcript')).toBeNull();
    await act(async () => socket.receive('error', { error: { code: 'invalid_api_key' } }));
    expect(error).toHaveBeenCalledOnce();
    expect(host.querySelector('.voice-transcript')).toBeNull();
    await act(async () => host.querySelector<HTMLButtonElement>('.voice-actions button:nth-child(2)')!.click());
    const panel = host.querySelector('.voice-transcript')!;
    expect(panel.textContent).toBe('first!second!');
    expect(panel.querySelectorAll('button,a')).toHaveLength(0);
    expect(panel.textContent).not.toMatch(/Start talking|Open Speech Settings/);
    await act(async () => host.querySelector<HTMLButtonElement>('.voice-actions button:last-child')!.click());
    expect(save.mock.calls.at(-1)?.[1].utterances?.map(u => u.text)).toEqual(['first!', 'second!']);
    expect(save.mock.calls.at(-1)?.[1].utterances?.[0]).toMatchObject({ interrupted: true, played_ms: 0 });
  } finally { vi.useRealTimers(); await act(async () => root.unmount()); }
});

it.each(['response.audio.delta', 'response.output_audio.delta'])('skips malformed frames and resumes playback for %s', async type => {
  const warn = vi.spyOn(console, 'warn').mockImplementation(() => {});
  const { run, call, done } = openQwen();
  try {
    await Promise.resolve();
    for (const delta of [undefined, '', '  ', 42]) socket.receive(type, { delta });
    expect(warn).not.toHaveBeenCalled();
    socket.receive(type, { delta: btoa('x') });
    socket.receive(type, { delta: '!!' });
    const marker = 'SECRET_MARKER';
    socket.onmessage({ data: `{"k":${marker}}` });
    expect(JSON.stringify(warn.mock.calls)).not.toContain(marker);
    expect(warn).toHaveBeenLastCalledWith('Realtime voice frame ignored');
    expect(warn).toHaveBeenCalledTimes(3);
    expect(call.speaking).not.toHaveBeenCalled();
    socket.receive(type, audio);
    expect(sources).toHaveLength(1);
    expect(call.speaking).toHaveBeenCalledWith(true);
    expect(socket.close).not.toHaveBeenCalled();
  } finally { run.abort(); await expect(done).rejects.toMatchObject({ name: 'AbortError' }); }
});

it('ignores audio and cancellation races reported by code or message', async () => {
  const { run, done } = openQwen();
  try {
    await Promise.resolve();
    for (const code of ['response_cancel_not_active', 'input_audio_buffer_commit_empty', 'item_truncate_invalid_item_id', 'invalid_audio_buffer']) {
      socket.receive('error', { error: { code } });
      socket.receive('error', { error: { message: `Race: ${code}` } });
      expect(socket.close).not.toHaveBeenCalled();
    }
    socket.receive('response.audio.delta', audio);
    expect(sources).toHaveLength(1);
  } finally { run.abort(); await expect(done).rejects.toMatchObject({ name: 'AbortError' }); }
});

it.each(['server_error', 'session_expired', 'rate_limit_exceeded'])('silently reconnects on %s', async code => {
  vi.useFakeTimers();
  const warn = vi.spyOn(console, 'warn').mockImplementation(() => {});
  const { run, call, done } = openQwen();
  try {
    await Promise.resolve();
    const first = socket;
    socket.receive('error', { error: { code, message: 'private detail' } });
    expect(warn).toHaveBeenCalledExactlyOnceWith('Realtime voice reconnecting:', code);
    expect(first.close).toHaveBeenCalledOnce();
    vi.advanceTimersByTime(500);
    expect(socket).not.toBe(first);
    socket.onopen(); socket.receive('session.updated');
    await Promise.resolve();
    expect(call.connected).toHaveBeenCalledOnce();
    expect(stop).not.toHaveBeenCalled();
    socket.receive('response.audio.delta', audio);
    expect(call.speaking).toHaveBeenCalledWith(true);
  } finally { run.abort(); vi.useRealTimers(); await expect(done).rejects.toMatchObject({ name: 'AbortError' }); }
});

it('recovers from a transient error before the initial handshake', async () => {
  vi.useFakeTimers();
  const run = new AbortController();
  const connected = vi.fn();
  const done = realtimeVoice(route, stream, run.signal, { connected, meter: vi.fn(), speaking: vi.fn(), transcript: vi.fn() });
  try {
    const first = socket;
    socket.onerror();
    vi.advanceTimersByTime(500);
    expect(socket).not.toBe(first);
    socket.onopen(); socket.receive('session.updated');
    await Promise.resolve();
    expect(connected).toHaveBeenCalledOnce();
  } finally { run.abort(); vi.useRealTimers(); await expect(done).rejects.toMatchObject({ name: 'AbortError' }); }
});

for (const type of ['error', 'response.done']) {
  it.each(['invalid_token', 'token_expired', 'invalid_auth', 'authorization_failed', 'access_denied'])(`disconnects on ${type} with %s`, async code => {
    vi.spyOn(console, 'warn').mockImplementation(() => {});
    const { run, done } = openQwen();
    await Promise.resolve();
    const error = { code };
    socket.receive(type, type === 'error' ? { error } : { response: { status: 'failed', status_details: { error } } });
    run.abort();
    await expect(done).rejects.toThrow('disconnected');
  });
}

it('resets a failed turn on the same socket but stops on fatal status details', async () => {
  const warn = vi.spyOn(console, 'warn').mockImplementation(() => {});
  const { call, done } = openQwen();
  await Promise.resolve();
  answer('a', 'partial');
  socket.receive('response.audio.delta', audio);
  socket.receive('response.audio.delta', audio);
  const failed = (code: string) => socket.receive('response.done', { response: {
    status: 'failed', status_details: { error: { code, message: 'private detail' } },
  } });
  failed('server_error');
  expect(sources).toHaveLength(2);
  for (const source of sources) expect(source.stop).toHaveBeenCalledOnce();
  expect(call.speaking.mock.calls).toEqual([[true], [false]]);
  expect(socket.close).not.toHaveBeenCalled();
  socket.receive('response.audio_transcript.delta', { delta: 'next' });
  expect(call.transcript.mock.lastCall?.[0].text).toBe('next');
  failed('invalid_api_key');
  await expect(done).rejects.toThrow('disconnected');
  expect(JSON.stringify(warn.mock.calls)).not.toContain('private detail');
});

it('parks hidden disconnects, resets backoff on foreground and cancels parked retries on abort', async () => {
  vi.useFakeTimers();
  const visibility = vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('visible');
  const { run, call, done } = openQwen();
  const resume = vi.spyOn(audioContext(), 'resume');
  try {
    await Promise.resolve();
    socket.onclose();
    vi.advanceTimersByTime(500);
    const hidden = socket;
    visibility.mockReturnValue('hidden');
    socket.onclose();
    vi.advanceTimersByTime(180000);
    expect(socket).toBe(hidden);
    expect(stop).not.toHaveBeenCalled();
    visibility.mockReturnValue('visible');
    document.dispatchEvent(new Event('visibilitychange'));
    expect(resume).toHaveBeenCalledOnce();
    expect(socket).not.toBe(hidden);
    socket.onopen(); socket.receive('session.updated');
    await Promise.resolve();
    expect(call.connected).toHaveBeenCalledOnce();
    const foreground = socket;
    socket.onclose();
    vi.advanceTimersByTime(500);
    expect(socket).not.toBe(foreground);
    const last = socket;
    visibility.mockReturnValue('hidden');
    socket.onclose();
    run.abort();
    await expect(done).rejects.toMatchObject({ name: 'AbortError' });
    visibility.mockReturnValue('visible');
    document.dispatchEvent(new Event('visibilitychange'));
    expect(socket).toBe(last);
    expect(resume).toHaveBeenCalledOnce();
    expect(vi.getTimerCount()).toBe(0);
  } finally { run.abort(); vi.useRealTimers(); }
});

it('resumes on foreground, resets healthy retries and bounds repeated transport failures', async () => {
  vi.useFakeTimers();
  const { done, call, run } = openQwen();
  const first = socket;
  const resume = vi.spyOn(audioContext(), 'resume');
  try {
    await Promise.resolve();
    document.dispatchEvent(new Event('visibilitychange'));
    expect(resume).toHaveBeenCalledOnce();
    for (const delay of [500, 500, 1000, 2000, 4000, 6000]) {
      const old = socket;
      old.onerror();
      vi.advanceTimersByTime(delay - 1);
      expect(socket).toBe(old);
      vi.advanceTimersByTime(1);
      expect(socket).not.toBe(old);
      socket.onopen();
      socket.receive('session.created');
      await Promise.resolve();
      if (delay === 500 && old === first) vi.advanceTimersByTime(15000);
    }
    socket.onclose();
    await expect(done).rejects.toThrow('disconnected');
    expect(call.connected).toHaveBeenCalledOnce();
    document.dispatchEvent(new Event('visibilitychange'));
    expect(resume).toHaveBeenCalledOnce();
    expect(stop).toHaveBeenCalledOnce();
  } finally { run.abort(); vi.useRealTimers(); }
});

it.each(['401', '403', 'NotAllowedError', 'invalid api key', 'quota', 'forbidden'])('stops on fatal close: %s', async reason => {
  const { done } = openQwen();
  await Promise.resolve();
  socket.onclose({ code: 4000, reason });
  await expect(done).rejects.toThrow('disconnected');
  expect(stop).toHaveBeenCalledOnce();
});

it.each([
  ['instruction', undefined], ['instruction', 'wait'], ['instruction', null], ['query', ''], ['prompt', 'sync'], ['task', 'background'],
] as const)('keeps %s through Qwen echo and defers speech until results (mode %j)', async (key, mode) => {
  vi.useFakeTimers();
  const state = useAppStore.getState;
  useAppStore.setState({ threads: { t: createEmptyThreadProjection('t') } });
  const submit = vi.spyOn(api, 'submitTurn').mockResolvedValue({ thread_id: 't', turn_id: 'job', status: 'QUEUED', cursor: 0 });
  const run = new AbortController();
  const connected = vi.fn();
  const done = realtimeVoice({ ...route, model: 'qwen3.8-omni-flash-realtime' }, stream, run.signal,
    { threadId: 't', job: vi.fn(), finalReply, meter: vi.fn(), connected, speaking: vi.fn(), transcript: vi.fn() });
  try {
    socket.onopen(); socket.receive('session.updated');
    await vi.advanceTimersByTimeAsync(0);
    answer('r', '我来查一下。\n\n');
    socket.receive('input_audio_buffer.speech_started');
    const item = { type: 'function_call', call_id: 'c', name: 'run_bot_task' };
    socket.receive('response.output_item.added', { response_id: 'r', item });
    const args = { [key]: ' forecast ', mode };
    if (mode === 'sync') socket.receive('response.output_item.done', { response_id: 'r', item: { ...item, arguments: args } });
    else socket.receive('response.function_call_arguments.done', { response_id: 'r', call_id: 'c', arguments: args });
    expect(submit).toHaveBeenCalledExactlyOnceWith('t', { text: 'forecast', requestId: expect.any(String) });
    expect(state().threads.t).toMatchObject({ activeTurnStatus: 'QUEUED', activeTurnId: null, turnStartedAt: Date.now() });
    socket.receive('input_audio_buffer.speech_stopped');
    socket.receive('response.done', { response_id: 'r' });
    await vi.advanceTimersByTimeAsync(0);
    expect(state().threads.t.activeTurnId).toBe('job');
    const outputs = socket.sent.filter(e => e.item);
    expect(outputs).toHaveLength(1);
    expect(outputs[0].item).toMatchObject({ type: 'function_call_output', call_id: 'c' });
    expect(JSON.parse((outputs[0].item as { output: string }).output)).toMatchObject({ status: 'started', turn_id: 'job' });
    expect(socket.sent.some(e => e.type === 'response.create')).toBe(false);
    answer('manual', 'Stop');
    connected.mock.calls[0][0]();
    socket.receive('response.function_call_arguments.done', { response_id: 'manual', name: item.name, call_id: 'stop', arguments: args });
    expect(submit).toHaveBeenCalledOnce();
  } finally { run.abort(); vi.useRealTimers(); await expect(done).rejects.toThrow(); }
});

it.each(['第一句。第二句。', null])('keeps Qwen open for a steer and waits for quiet before announcing %j', async reply => {
  vi.useFakeTimers();
  useAppStore.setState({ threads: { t: createEmptyThreadProjection('t') } });
  const submit = vi.spyOn(api, 'submitTurn').mockResolvedValue({ thread_id: 't', turn_id: 'job', status: 'QUEUED', cursor: 0 });
  const run = new AbortController();
  const transcript = vi.fn();
  const done = realtimeVoice({ ...route, model: 'qwen3.8-omni-flash-realtime' }, stream, run.signal,
    { threadId: 't', job: vi.fn(), finalReply, meter: vi.fn(), connected: vi.fn(), speaking: vi.fn(), transcript });
  const creates = () => socket.sent.filter(e => e.type === 'response.create');
  const invoke = async (call_id: string, instruction: string) => {
    socket.receive('response.created', { response: { id: call_id } });
    socket.receive('response.function_call_arguments.done', { call_id, name: 'run_bot_task', arguments: { instruction } });
    await vi.advanceTimersByTimeAsync(0);
    expect(socket.sent.at(-1)?.item).toMatchObject({ type: 'function_call_output', call_id, output: expect.stringContaining('"status":"started"') });
    socket.receive('response.done', { response_id: call_id });
  };
  try {
    socket.onopen(); socket.receive('session.updated');
    await vi.advanceTimersByTimeAsync(0);
    await invoke('first', '查一下最近的推文');
    useAppStore.getState().applyPlane2Durable({ thread_id: 't', turn_id: 'job', seq: 1, kind: 'turn.started', payload: {} });
    processor.onaudioprocess({ inputBuffer: { getChannelData: () => new Float32Array(2880).fill(.5) } });
    expect(socket.sent.at(-1)?.type).toBe('input_audio_buffer.append');
    socket.receive('input_audio_buffer.speech_started');
    socket.receive('input_audio_buffer.speech_stopped');
    socket.receive(asr + 'completed', { transcript: '总结成两句话' });
    expect(transcript).toHaveBeenCalledWith(expect.objectContaining({ role: 'user', text: '总结成两句话' }));
    await invoke('steer', '总结成两句话');
    expect(submit.mock.calls.map(([, body]) => body.text)).toEqual(['查一下最近的推文', '总结成两句话']);
    expect(useAppStore.getState().threads.t.activeTurnStatus).toBe('RUNNING');
    socket.receive('input_audio_buffer.speech_started');
    useAppStore.setState(({ threads }) => ({ threads: { t: { ...threads.t, activeTurnStatus: reply ? 'IDLE' : 'FAILED',
      activeTurnId: null, lastFinishedTurn: { id: 'job', reply } } } }));
    vi.advanceTimersByTime(1000);
    expect(creates()).toHaveLength(0);
    socket.receive('input_audio_buffer.speech_stopped');
    vi.advanceTimersByTime(12000);
    expect(creates()).toHaveLength(0);
    socket.receive('response.created', { response: { id: 'delayed' } });
    socket.receive('response.done', { response_id: 'delayed' });
    expect(creates()).toHaveLength(1);
    expect(JSON.stringify(creates()[0].response)).toContain(reply ?? 'Task failed. Check chat');
    socket.receive('response.created'); socket.receive('response.done');
    vi.advanceTimersByTime(1000);
    expect(creates()).toHaveLength(1);
  } finally { run.abort(); vi.useRealTimers(); await expect(done).rejects.toThrow(); }
});

it.each(['Done', null])('announces %j once when the same-turn steer receipt arrives after completion', async reply => {
  vi.useFakeTimers();
  useAppStore.setState({ threads: { t: createEmptyThreadProjection('t') } });
  const receipt = { thread_id: 't', turn_id: 'job', status: 'QUEUED', cursor: 0 } as const;
  let resolveSteer!: () => void;
  vi.spyOn(api, 'submitTurn').mockResolvedValueOnce(receipt)
    .mockImplementationOnce(() => new Promise(resolve => { resolveSteer = () => resolve(receipt); }));
  const run = new AbortController();
  const done = realtimeVoice(route, stream, run.signal, { threadId: 't', job: vi.fn(), finalReply,
    meter: vi.fn(), connected: vi.fn(), speaking: vi.fn(), transcript: vi.fn() });
  const invoke = (call_id: string) => socket.receive('response.function_call_arguments.done', {
    call_id, name: 'run_bot_task', arguments: { instruction: call_id },
  });
  try {
    socket.onopen(); socket.receive('session.updated');
    invoke('first');
    await vi.advanceTimersByTimeAsync(0);
    useAppStore.getState().applyPlane2Durable({ thread_id: 't', turn_id: 'job', seq: 1, kind: 'turn.started', payload: {} });
    invoke('steer');
    useAppStore.setState(({ threads }) => ({ threads: { t: { ...threads.t, activeTurnStatus: reply ? 'IDLE' : 'FAILED',
      activeTurnId: null, lastFinishedTurn: { id: 'job', reply } } } }));
    resolveSteer();
    await vi.advanceTimersByTimeAsync(0);
    socket.receive('response.created'); socket.receive('response.done');
    await vi.advanceTimersByTimeAsync(1000);
    const creates = socket.sent.filter(e => e.type === 'response.create');
    expect(creates).toHaveLength(1);
    expect(JSON.stringify(creates[0].response)).toContain(reply ?? 'Task failed. Check chat');
    expect(socket.sent.map(e => e.item)).toContainEqual(expect.objectContaining({
      type: 'function_call_output', call_id: 'steer', output: expect.stringContaining('"status":"already_reported"'),
    }));
  } finally { run.abort(); vi.useRealTimers(); await expect(done).rejects.toThrow(); }
});

it('returns a result that beat its receipt without a second announcement', async () => {
  vi.useFakeTimers();
  useAppStore.setState({ threads: { t: createEmptyThreadProjection('t') } });
  vi.spyOn(api, 'submitTurn').mockImplementation(async thread_id => {
    useAppStore.setState(({ threads }) => ({ threads: { t: { ...threads.t, activeTurnStatus: 'IDLE',
      lastFinishedTurn: { id: 'job', reply: 'done search' } } } }));
    return { thread_id, turn_id: 'job', status: 'QUEUED', cursor: 0 };
  });
  const run = new AbortController();
  const done = realtimeVoice(route, stream, run.signal, { threadId: 't', job: vi.fn(), finalReply,
    meter: vi.fn(), connected: vi.fn(), speaking: vi.fn(), transcript: vi.fn() });
  try {
    socket.onopen(); socket.receive('session.updated');
    socket.receive('response.function_call_arguments.done', { call_id: 'c', name: 'run_bot_task', arguments: { instruction: 'search' } });
    await vi.advanceTimersByTimeAsync(0);
    const item = socket.sent.find(e => e.item)?.item as { output: string };
    expect(JSON.parse(item.output)).toEqual({ status: 'completed', turn_id: 'job', result: 'done search' });
    socket.receive('response.created'); socket.receive('response.done');
    vi.advanceTimersByTime(1000);
    expect(socket.sent.filter(e => e.type === 'response.create')).toHaveLength(1);
  } finally { run.abort(); vi.useRealTimers(); await expect(done).rejects.toThrow(); }
});

it('returns tool output without a follow-up when cancelled during submission', async () => {
  useAppStore.setState({ threads: { t: createEmptyThreadProjection('t') } });
  let rejectSubmission!: (error: Error) => void;
  const submit = vi.spyOn(api, 'submitTurn').mockImplementation(() => new Promise((_, reject) => { rejectSubmission = reject; }));
  vi.spyOn(console, 'warn').mockImplementation(() => {});
  vi.spyOn(toast, 'error').mockReturnValue(1);
  const run = new AbortController();
  const connected = vi.fn();
  const done = realtimeVoice(route, stream, run.signal, { threadId: 't', job: vi.fn(), finalReply,
    meter: vi.fn(), connected, speaking: vi.fn(), transcript: vi.fn() });
  try {
    socket.onopen(); socket.receive('session.updated');
    await vi.waitFor(() => expect(connected).toHaveBeenCalledOnce());
    socket.receive('response.created', { response_id: 'r' });
    socket.receive('response.function_call_arguments.done', { response_id: 'r', call_id: 'c', name: 'run_bot_task', arguments: { instruction: 'work' } });
    expect(submit).toHaveBeenCalledOnce();
    connected.mock.calls[0][0]();
    socket.receive('response.done', { response_id: 'r' });
    socket.receive('response.created', { response_id: 'next' });
    socket.receive('response.done', { response_id: 'next' });
    rejectSubmission(new Error('offline'));
    await vi.waitFor(() => expect(socket.sent).toContainEqual(expect.objectContaining({
      type: 'conversation.item.create', item: expect.objectContaining({ type: 'function_call_output', call_id: 'c' }),
    })));
    expect(socket.sent.some(e => e.type === 'response.create')).toBe(false);
  } finally { run.abort(); await expect(done).rejects.toThrow(); }
});

it.each([true, false])('reports submission errors without overwriting newer progress (SSE: %s)', async newer => {
  const state = useAppStore.getState;
  useAppStore.setState({ threads: { t: createEmptyThreadProjection('t') } });
  vi.spyOn(api, 'submitTurn').mockRejectedValue(new Error('offline'));
  const warn = vi.spyOn(console, 'warn').mockImplementation(() => {});
  const error = vi.spyOn(toast, 'error').mockReturnValue(1);
  const run = new AbortController();
  const done = realtimeVoice(route, stream, run.signal, { threadId: 't', job: vi.fn(), finalReply,
    meter: vi.fn(), connected: vi.fn(), speaking: vi.fn(), transcript: vi.fn() });
  try {
    socket.onopen(); socket.receive('session.updated');
    socket.receive('response.function_call_arguments.done', { call_id: 'c', name: 'run_bot_task', arguments: { instruction: 'work' } });
    expect(state().threads.t.activeTurnStatus).toBe('QUEUED');
    if (newer) state().applyPlane2Durable({ thread_id: 't', turn_id: 'other', seq: 1, kind: 'turn.started', payload: {} });
    await vi.waitFor(() => expect(socket.sent.at(-1)?.type).toBe('response.create'));
    expect(JSON.stringify(socket.sent)).toContain('Briefly tell the caller the requested task could not start right now; do NOT repeat that you are about to start it.');
    expect(warn).toHaveBeenCalledOnce();
    expect(error).toHaveBeenCalledOnce();
    expect(state().threads.t.activeTurnStatus).toBe(newer ? 'RUNNING' : 'IDLE');
    if (!newer) expect(state().threads.t.turnStartedAt).toBeUndefined();
  } finally { run.abort(); await expect(done).rejects.toThrow(); }
});

it('does not resend a failed background announcement after the quiet period', async () => {
  vi.useFakeTimers();
  vi.spyOn(console, 'warn').mockImplementation(() => {});
  useAppStore.setState({ threads: { t: createEmptyThreadProjection('t') } });
  vi.spyOn(api, 'submitTurn').mockResolvedValue({ thread_id: 't', turn_id: 'job', status: 'QUEUED', cursor: 0 });
  const run = new AbortController();
  const done = realtimeVoice(route, stream, run.signal, { threadId: 't', job: vi.fn(), finalReply,
    meter: vi.fn(), connected: vi.fn(), speaking: vi.fn(), transcript: vi.fn() });
  const creates = () => socket.sent.filter(e => e.type === 'response.create');
  try {
    socket.onopen(); socket.receive('session.updated');
    socket.receive('response.function_call_arguments.done', { call_id: 'c', name: 'run_bot_task', arguments: { instruction: 'work', mode: 'background' } });
    await vi.advanceTimersByTimeAsync(0);
    useAppStore.setState(({ threads }) => ({ threads: { t: { ...threads.t, activeTurnStatus: 'IDLE', activeTurnId: null,
      lastFinishedTurn: { id: 'job', reply: 'work finished' } } } }));
    await vi.advanceTimersByTimeAsync(1000);
    expect(creates()).toHaveLength(1);
    expect(JSON.stringify(creates()[0].response)).toContain('work finished');
    socket.receive('response.created');
    socket.receive('response.done', { response: { status: 'failed', status_details: { error: { code: 'server_error' } } } });
    await vi.advanceTimersByTimeAsync(3000);
    expect(creates()).toHaveLength(1);
    expect(socket.close).not.toHaveBeenCalled();
  } finally { run.abort(); vi.useRealTimers(); await expect(done).rejects.toThrow(); }
});

it.each([true, false])('retries busy follow-ups but dispatches snapshot results once (tagged: %s)', async tagged => {
  vi.useFakeTimers();
  const state = useAppStore.getState;
  useAppStore.setState({ threads: { t: createEmptyThreadProjection('t') } });
  vi.spyOn(api, 'submitTurn').mockResolvedValue({ thread_id: 't', turn_id: 'job', status: 'QUEUED', cursor: 0 });
  const run = new AbortController();
  const done = realtimeVoice(route, stream, run.signal, { threadId: 't', job: vi.fn(), finalReply,
    meter: vi.fn(), connected: vi.fn(), speaking: vi.fn(), transcript: vi.fn() });
  const creates = () => socket.sent.filter(e => e.type === 'response.create');
  const busy = () => socket.receive('error', { error: { code: 'conversation_already_has_active_response' } });
  try {
    socket.onopen(); socket.receive('session.updated');
    socket.receive('response.function_call_arguments.done', { call_id: 'c', name: 'run_bot_task', arguments: { instruction: 'work', mode: 'background' } });
    await vi.advanceTimersByTimeAsync(0);
    expect(creates()).toHaveLength(0);
    socket.receive('response.function_call_arguments.done', { call_id: 'initial-status', name: 'check_task_status', arguments: {} });
    await vi.advanceTimersByTimeAsync(0);
    expect(creates()).toHaveLength(1);
    socket.receive('response.created', { response: { id: 'competing' } });
    busy();
    socket.receive('response.done');
    expect(creates()).toHaveLength(2);
    socket.receive('response.created'); socket.receive('response.done');
    const snap = { thread_id: 't', session_id: 's', applied_seq: 3, last_seq: 3, turn_id: 'job', delta_cursor: '0-0' };
    state().applyThreadSnapshot('t', { ...snap, status: 'RUNNING' });
    const history = [{ role: 'user', seq: 1, turn_id: 'job', content: 'work' },
      { role: 'assistant', seq: 2, turn_id: tagged ? 'job' : undefined, content: 'snapshot result' },
      { role: 'user', seq: 3, turn_id: 'other', content: 'next' }, { role: 'assistant', seq: 4, content: 'unrelated' }];
    if (tagged) state().hydrateThreadHistory('t', history, 0);
    vi.advanceTimersByTime(1000);
    expect(creates()).toHaveLength(2);
    state().applyThreadSnapshot('t', { ...snap, status: 'IDLE' });
    if (!tagged) state().hydrateThreadHistory('t', history, 0);
    vi.advanceTimersByTime(1000);
    expect(JSON.stringify(creates()[2])).toContain('snapshot result');
    busy(); vi.advanceTimersByTime(1000);
    expect(creates()).toHaveLength(3);
    socket.receive('response.done'); vi.advanceTimersByTime(1000);
    socket.receive('response.created'); socket.receive('response.done'); vi.advanceTimersByTime(1000);
    expect(creates()).toHaveLength(3);
    socket.receive('response.function_call_arguments.done', { call_id: 'status', name: 'check_task_status', arguments: {} });
    await vi.advanceTimersByTimeAsync(0);
    const item = socket.sent.find(e => (e.item as { call_id?: string })?.call_id === 'status')?.item as { output: string };
    expect(JSON.parse(item.output).latest).toEqual({ turn_id: 'job', result: 'snapshot result' });
  } finally { run.abort(); vi.useRealTimers(); await expect(done).rejects.toThrow(); }
});

it('co-executes once per call_id, keeps jobs in chat and waits for silence before reporting background results', async () => {
  vi.useFakeTimers();
  const host = document.createElement('div');
  const root = createRoot(host);
  useAppStore.setState({ threads: { t: createEmptyThreadProjection('t') }, locale: 'en-US' });
  vi.spyOn(api, 'getSpeechCapabilities').mockResolvedValue({ realtime: { ...route, ready: true } } as SpeechCapabilities);
  vi.spyOn(api, 'listSpeechProviders').mockResolvedValue({ providers: [{ id: route.provider_id, protocol: 'realtime_ws', is_default: true } as SpeechProvider] });
  const save = vi.spyOn(api, 'saveVoiceCall').mockImplementation(async (thread_id, body) => ({ ...body, thread_id, title: '', summary: body.summary ?? '' } as VoiceCall));
  const submit = vi.spyOn(api, 'submitTurn').mockImplementation(async (thread_id, { text }) => ({ thread_id, turn_id: text, status: 'QUEUED', cursor: 0 }));
  const control = vi.spyOn(api, 'controlTurn');
  const thread = () => useAppStore.getState().threads.t;
  const invoke = (call_id: string, args: string, name = 'run_bot_task') => {
    const item = { type: 'function_call', name, call_id, arguments: args };
    socket.receive('response.output_item.done', { item });
    socket.receive('response.function_call_arguments.done', item);
  };
  const outputs = () => socket.sent.flatMap(({ item }) => {
    const result = item as { output?: string };
    return result?.output ? [JSON.parse(result.output)] : [];
  });
  const finish = (id: string) => useAppStore.setState({ threads: { t: { ...thread(), activeTurnStatus: 'IDLE', activeTurnId: null,
    lastFinishedTurn: { id, reply: `done ${id}` } } } });
  try {
    await act(async () => root.render(createElement(VoiceSession, { threadId: 't', onClose: vi.fn() })));
    vi.advanceTimersByTime(5000);
    await act(async () => { socket.onopen(); socket.receive('session.updated'); });
    const start = new Date().toISOString();
    expect(socket.sent[0].session).toMatchObject({ tools: toolNames.map(name => ({ name })) });
    await act(async () => {
      socket.receive('response.created', { response: { id: 'r' } });
      invoke('a', JSON.stringify({ instruction: 'search', mode: 'wait' }));
      invoke('b', JSON.stringify({ instruction: 'build', mode: 'background' }));
      useAppStore.getState().applyPlane2Durable({ thread_id: 't', kind: 'user.message', seq: 1, turn_id: 'build', payload: { text: 'build', client_request_id: submit.mock.calls[1][1].requestId } });
    });
    expect(thread().activeTurnStatus).toBe('RUNNING');
    expect(socket.close).not.toHaveBeenCalled();
    expect(submit).toHaveBeenCalledTimes(2);
    expect(outputs()).toMatchObject([{ status: 'started', turn_id: 'search' }, { status: 'started', turn_id: 'build' }]);
    processor.onaudioprocess({ inputBuffer: { getChannelData: () => new Float32Array(2880) } });
    expect(socket.sent.at(-1)?.type).toBe('input_audio_buffer.append');
    expect(stop).not.toHaveBeenCalled();
    expect(socket.sent.some(e => e.type === 'response.create')).toBe(false);
    await act(async () => { invoke('c', '{}', 'check_task_status'); });
    expect(outputs()[2]).toMatchObject({ status: 'RUNNING', turn_id: 'build' });
    const warn = vi.spyOn(console, 'warn').mockImplementation(() => {});
    await act(async () => { invoke('bad', '{'); });
    expect(warn).toHaveBeenCalledWith('Voice task failed:', 'Invalid JSON');
    warn.mockRestore();
    expect(outputs()).toHaveLength(4);
    expect(outputs()[3].status).toBe('error');
    await act(async () => {
      socket.receive('response.done');
      socket.receive('response.created', { response: { id: 'second' } });
      socket.receive('response.audio_transcript.delta', { delta: 'partial', item_id: 'line' });
      socket.receive('response.audio.delta', audio);
      socket.receive('input_audio_buffer.speech_started');
      socket.receive('response.done', { response: { id: 'second' } });
      finish('build');
      vi.advanceTimersByTime(2000);
    });
    const announcements = () => socket.sent.filter(e => e.type === 'response.create' && e.response);
    expect(announcements()).toHaveLength(0);
    await act(async () => {
      socket.receive('input_audio_buffer.speech_stopped');
      vi.advanceTimersByTime(1000);
      finish('build');
      socket.receive('response.done');
      vi.advanceTimersByTime(1000);
    });
    expect(announcements()).toHaveLength(1);
    expect(JSON.stringify(announcements())).toContain('done build');
    await act(async () => {
      useAppStore.getState().appendOptimisticUserMessage('t', 'typed', undefined, undefined, undefined, { id: 'req', preserveTurn: false });
      expect(JSON.stringify(socket.sent)).not.toContain('Typed in chat');
      for (let i = 0; i < 2; i++) useAppStore.getState().applyPlane2Durable({ thread_id: 't', kind: 'user.message', seq: 2, turn_id: 'typed', payload: { text: 'typed', request_id: 'req' } });
    });
    expect(socket.sent.filter(e => JSON.stringify(e).includes('Typed in chat'))).toHaveLength(1);
    expect(submit).toHaveBeenCalledTimes(2);
    await act(async () => { invoke('slow', '{"instruction":"slow"}'); });
    expect(outputs().at(-1)).toMatchObject({ status: 'started', turn_id: 'slow' });
    await act(async () => { invoke('pending', '{"instruction":"pending"}'); });
    await act(async () => host.querySelector<HTMLButtonElement>('.voice-actions button:last-child')!.click());
    expect(control).not.toHaveBeenCalled();
    expect(socket.close).toHaveBeenCalledOnce();
    const saved = save.mock.calls.at(-1)?.[1];
    expect(saved?.job_turn_ids?.slice().sort()).toEqual(['build', 'pending', 'search', 'slow']);
    expect(saved).toMatchObject({ started_at: start, turn_ids: [],
      utterances: [{ role: 'assistant', text: 'partial', interrupted: true, played_ms: 0 }] });
    const visible = voiceTimeline(thread()).rows.map(row => row.id);
    expect(visible).not.toContain('seq-1');
    expect(visible).toContain('seq-2');
  } finally { await act(async () => root.unmount()); vi.useRealTimers(); }
});

it('renders a visible speech stall and retries the socket without duplicating capture', async () => {
  vi.useFakeTimers();
  useAppStore.setState({ locale: 'en-US', threads: { t: createEmptyThreadProjection('t') } });
  vi.spyOn(api, 'getSpeechCapabilities').mockResolvedValue({ realtime: { ...route, ready: true } } as SpeechCapabilities);
  vi.spyOn(api, 'listSpeechProviders').mockResolvedValue({ providers: [{ id: route.provider_id, protocol: 'realtime_ws', is_default: true } as SpeechProvider] });
  const host = document.createElement('div');
  const root = createRoot(host);
  try {
    await act(async () => root.render(createElement(VoiceSession, { threadId: 't', onClose: vi.fn() })));
    vi.spyOn(api, 'saveVoiceCall').mockImplementation(async (thread_id, body) => ({ ...body, thread_id } as VoiceCall));
    await act(async () => { socket.onopen(); socket.receive('session.updated'); });
    await act(async () => vi.advanceTimersByTimeAsync(75000));
    expect(host.querySelector('[role=status]')).toBeNull();
    await act(async () => {
      socket.receive(asr + 'completed', { item_id: 'u1', transcript: 'hello' });
      await vi.advanceTimersByTimeAsync(12000);
    });
    expect(host.querySelector('.voice-wave')?.getAttribute('data-phase')).toBe('stalled');
    const notice = host.querySelector('[role=status]:not(.sr-only)')!;
    expect(notice.textContent).toContain('No response received');
    const first = socket;
    await act(async () => { notice.querySelector('button')!.click(); await vi.advanceTimersByTimeAsync(500); });
    expect(socket).not.toBe(first);
    expect(host.querySelector('[role=status]')).toBeNull();
    expect(navigator.mediaDevices.getUserMedia).toHaveBeenCalledOnce();
  } finally { await act(async () => root.unmount()); vi.useRealTimers(); }
});

it('stops buffered audio on a late steer without dispatching the same turn again', async () => {
  vi.useFakeTimers();
  useAppStore.setState({ threads: { t: createEmptyThreadProjection('t') } });
  vi.spyOn(api, 'submitTurn').mockResolvedValue({ thread_id: 't', turn_id: 'job', status: 'QUEUED', cursor: 0 });
  const run = new AbortController();
  const done = realtimeVoice(route, stream, run.signal, { threadId: 't', job: vi.fn(), finalReply,
    meter: vi.fn(), connected: vi.fn(), speaking: vi.fn(), transcript: vi.fn() });
  try {
    socket.onopen(); socket.receive('session.updated');
    socket.receive('response.function_call_arguments.done', { call_id: 'c', name: 'run_bot_task', arguments: { instruction: 'search' } });
    await vi.advanceTimersByTimeAsync(0);
    useAppStore.setState(({ threads }) => ({ threads: { t: { ...threads.t, activeTurnStatus: 'IDLE', activeTurnId: null,
      lastFinishedTurn: { id: 'job', reply: '1. First. Extra.\n2. Second.' } } } }));
    socket.receive('response.created', { response_id: 'stale' });
    socket.receive('response.audio.delta', { response_id: 'stale', ...audio });
    socket.receive('response.function_call_arguments.done', { call_id: 's', name: 'steer_bot_task', arguments: { instruction: '', speech_constraint: '只说第一条，一句话' } });
    expect(sources[0].stop).toHaveBeenCalledOnce();
    socket.receive('response.done', { response_id: 'stale' });
    socket.receive('response.audio.delta', { response_id: 'stale', ...audio });
    await vi.advanceTimersByTimeAsync(0);
    expect(sources).toHaveLength(1);
    expect(socket.sent.filter(e => e.type === 'response.create' && e.response)).toHaveLength(1);
  } finally { run.abort(); vi.useRealTimers(); await expect(done).rejects.toThrow(); }
});
