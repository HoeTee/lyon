import { afterEach, expect, it, vi } from 'vitest';
import { api } from '../../api/client';
import type { SpeechCapabilities } from '../../api/types';
import { useAppStore } from '../../state/store';
import { audioSchedule, outputActive, playBlob, speakVoice, stopOutput, streamVoice, unlockAudio } from '../audioOutput';
import { markdownToSpeech, speechChunks } from '../markdownToSpeech';
import { resolveSpeech } from '../speechRoute';
import { toast } from 'sonner';

vi.mock('sonner', () => ({ toast: Object.assign(vi.fn(), { dismiss: vi.fn() }) }));
const initial = useAppStore.getState();
const blob = new Blob(['speech'], { type: 'audio/mpeg' });
const leg = { ready: true, effective_engine: 'local', active_provider_id: 'local', provider_name: 'local', reason: '' } as const;
const caps: SpeechCapabilities = {
  stt: { ...leg, active_model_id: 'sensevoice-small' },
  tts: { ...leg, active_model_id: 'kokoro-zh', voices: [], default_voice: '3' },
  local_sidecar: { configured: true, reachable: true, provider_device: 'cpu', models: {} },
};

afterEach(() => {
  stopOutput();
  useAppStore.setState(initial);
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

it('routes both ready local engines with zero chat providers, and falls back per leg only', async () => {
  const list = vi.spyOn(api, 'listProviders').mockResolvedValue([]);
  const probe = vi.spyOn(api, 'getSpeechCapabilities').mockResolvedValue(caps);
  expect(await resolveSpeech('stt')).toMatchObject({ model: 'sensevoice-small', params: { mode: 'local' } });
  expect(await resolveSpeech('tts')).toMatchObject({ model: 'kokoro-zh', params: { mode: 'local' } });
  probe.mockResolvedValue({ ...caps, stt: { ...caps.stt, ready: false } });
  expect((await resolveSpeech('stt')).browser).toBe(true);
  expect((await resolveSpeech('tts')).browser).toBe(false);
  useAppStore.setState({ browserTts: true, localStt: true });
  expect((await resolveSpeech('tts')).browser).toBe(true);
  expect((await resolveSpeech('stt')).browser).toBe(false);
  expect(list).not.toHaveBeenCalled();
});

it('keeps model-specific selections isolated and sends no implicit cloud defaults', async () => {
  const tts = { ...caps.tts, effective_engine: 'dedicated' as const, active_provider_id: 'p', active_model_id: 'one' };
  const probe = vi.spyOn(api, 'getSpeechCapabilities').mockResolvedValue({ ...caps, tts });
  const scope = (await resolveSpeech('tts')).scope;
  useAppStore.setState({ voiceSelections: { [scope]: 'selected' } });
  expect((await resolveSpeech('tts')).voice).toBe('selected');
  probe.mockResolvedValue({ ...caps, tts: { ...tts, active_model_id: 'two' } });
  const synth = vi.spyOn(api, 'synthesizeSpeech').mockRejectedValue(new Error('offline'));
  await expect(speakVoice('hello', new AbortController().signal)).rejects.toThrow('offline');
  expect(synth.mock.calls[0][0]).toMatchObject({ mode: 'cloud', speechProviderId: 'p', model: undefined, voice: undefined });
});

it('speaks Markdown labels and prose, skips fenced code and raw URLs, and preserves long graphemes', () => {
  expect(markdownToSpeech('# **Hello**\n\n```js\nsecret()\n```\n[World](https://test.com) https://test.com\n\n- 中文！')).toBe('Hello World 中文！');
  const emoji = '👩🏽‍🚀';
  const text = 'Simple. ' + '中'.repeat(3499) + emoji + '。' + 'More words. '.repeat(600);
  const chunks = speechChunks(text);
  expect(chunks.join('')).toBe(text);
  expect(chunks.every(chunk => chunk.length <= 3500)).toBe(true);
  expect(chunks.some(chunk => chunk.includes(emoji))).toBe(true);
});

function mockAudio() {
  const players: Player[] = [];
  const play = vi.fn().mockResolvedValue(undefined);
  const pause = vi.fn();
  class Player {
    constructor() { players.push(this); }
    play = play;
    pause = pause;
    captureStream = vi.fn();
    removeAttribute = vi.fn();
    onended: (() => void) | null = null;
  }
  vi.stubGlobal('Audio', Player);
  vi.stubGlobal('window', {});
  return { play, pause, players };
}

it.each(['local', 'dedicated'] as const)('uses resolved Auto %s concurrency for streaming synthesis', async engine => {
  const { players } = mockAudio();
  useAppStore.setState({ voiceEngine: 'auto', localTts: false, browserTts: false });
  vi.spyOn(api, 'getSpeechCapabilities').mockResolvedValue({ ...caps, tts: { ...caps.tts, effective_engine: engine } });
  let release!: () => void;
  const first = new Promise<void>(resolve => { release = resolve; });
  const synth = vi.spyOn(api, 'synthesizeSpeech').mockResolvedValue(blob).mockImplementationOnce(async () => { await first; return blob; });
  const queue = streamVoice(new AbortController().signal, {});
  void queue.finish('First!Second!');
  await new Promise(resolve => setTimeout(resolve));
  expect(synth).toHaveBeenCalledTimes(engine === 'local' ? 1 : 2);
  release();
  await vi.waitFor(() => expect(players).toHaveLength(1));
  expect(synth).toHaveBeenCalledTimes(2);
  players[0].onended!();
  await vi.waitFor(() => expect(players).toHaveLength(2));
  players[1].onended!();
  await queue.done;
});

function mockGraph() {
  const nodes: { start: ReturnType<typeof vi.fn>; onended: (() => void) | null }[] = [];
  const ctx = {
    state: 'running', currentTime: 0,
    createAnalyser: () => ({ getFloatTimeDomainData: vi.fn() }),
    decodeAudioData: async () => ({ duration: 6 }),
    createBufferSource() {
      const node = { playbackRate: { value: 1 }, connect: vi.fn(), disconnect: vi.fn(), start: vi.fn(), stop: vi.fn(), onended: null };
      nodes.push(node);
      return node;
    },
  };
  vi.stubGlobal('requestAnimationFrame', vi.fn());
  vi.stubGlobal('cancelAnimationFrame', vi.fn());
  return { ctx, nodes };
}

it('pre-rolls once for 80 ms and counts only played audio across contiguous chunks', () => {
  const { ctx, nodes } = mockGraph();
  const schedule = audioSchedule(ctx as unknown as AudioContext, vi.fn(), vi.fn());
  const buffer = { duration: .1 } as AudioBuffer;
  schedule.play(buffer);
  expect(nodes[0].start).toHaveBeenCalledWith(.08);
  ctx.currentTime = .06;
  schedule.play(buffer);
  expect(nodes[1].start).toHaveBeenCalledWith(.18);
  expect(schedule.playedMs).toBe(0);
  ctx.currentTime = .08;
  expect(schedule.playedMs).toBe(0);
  ctx.currentTime = .105;
  expect(schedule.playedMs).toBe(25);
  ctx.currentTime = .2;
  expect(schedule.playedMs).toBe(120);
  schedule.clear();
});

it('resyncs a late chunk with 50 ms of silence without losing previously played time', () => {
  const { ctx, nodes } = mockGraph();
  const schedule = audioSchedule(ctx as unknown as AudioContext, vi.fn(), vi.fn());
  const buffer = { duration: .1 } as AudioBuffer;
  schedule.play(buffer);
  ctx.currentTime = 1; // Audio clock passed the end before onended was dispatched.
  expect(schedule.playedMs).toBe(100);
  schedule.play(buffer);
  schedule.play(buffer);
  expect(nodes[1].start).toHaveBeenCalledWith(1.05);
  expect(nodes[2].start.mock.calls[0][0]).toBeCloseTo(1.15);
  ctx.currentTime = 1.04;
  expect(schedule.playedMs).toBe(100);
  ctx.currentTime = 1.07;
  expect(schedule.playedMs).toBe(120);
  schedule.clear();
});

it('accepts exactly twelve seconds at a fractional clock but rejects one extra sample', () => {
  const { ctx, nodes } = mockGraph();
  ctx.currentTime = 9.928;
  const schedule = audioSchedule(ctx as unknown as AudioContext, vi.fn(), vi.fn());
  const chunk = { duration: 6 } as AudioBuffer;
  schedule.play(chunk);
  schedule.play(chunk);
  expect(() => schedule.play({ duration: 1 / 48000 } as AudioBuffer)).toThrow('Audio schedule overflow');
  expect(nodes).toHaveLength(2);
  schedule.clear();
});

it('rejects realtime overflow before allocating a source and frees elapsed seconds', () => {
  const { ctx, nodes } = mockGraph();
  const schedule = audioSchedule(ctx as unknown as AudioContext, vi.fn(), vi.fn());
  const buffer = { duration: 12 } as AudioBuffer;
  schedule.play(buffer, 2);
  schedule.play(buffer, 2);
  expect(() => schedule.play(buffer, 2)).toThrow(/overflow/);
  expect(nodes).toHaveLength(2);
  ctx.currentTime = 6.08;
  schedule.play(buffer, 2);
  expect(nodes[2].start).toHaveBeenCalledWith(12.08);
  schedule.clear();
});

it('backpressures TTS at twelve seconds, resumes on end and interrupts a full schedule', async () => {
  const { ctx, nodes } = mockGraph();
  vi.stubGlobal('AudioContext', vi.fn(function () { return ctx; }));
  unlockAudio();
  useAppStore.setState({ localTts: true, voiceSpeed: 1 });
  const synth = vi.spyOn(api, 'synthesizeSpeech').mockResolvedValue(blob);
  const run = new AbortController();
  const queue = streamVoice(run.signal, {});
  queue.update('Sentence!'.repeat(100));
  await vi.waitFor(() => expect(synth).toHaveBeenCalledTimes(5));
  expect(nodes).toHaveLength(2);
  ctx.currentTime = 6.08;
  nodes[0].onended!();
  await vi.waitFor(() => expect(synth).toHaveBeenCalledTimes(6));
  expect(nodes).toHaveLength(3);
  expect(nodes[2].start).toHaveBeenCalledWith(12.08);
  run.abort();
  await expect(queue.done).rejects.toMatchObject({ name: 'AbortError' });
  ctx.state = 'closed';
});

it('unlocks on the gesture but never diverts speakers into a suspended graph', async () => {
  const { play, players, pause } = mockAudio();
  const resume = vi.fn().mockResolvedValue(undefined);
  const connect = vi.fn();
  vi.stubGlobal('AudioContext', class {
    state = 'suspended'; resume = resume; createMediaElementSource = connect; createAnalyser = connect;
  });
  unlockAudio();
  expect(resume).toHaveBeenCalledOnce();
  const ready = vi.fn();
  const done = playBlob(blob, new AbortController().signal, 1, ready, vi.fn());
  await Promise.resolve();
  expect(play).toHaveBeenCalledOnce();
  expect(ready).toHaveBeenCalledOnce();
  expect(connect).not.toHaveBeenCalled();
  expect(players[0].captureStream).not.toHaveBeenCalled();
  players[0].onended!();
  await done;
  expect(pause).toHaveBeenCalledOnce();
});

it('replays a blocked blob from the tap, without re-synthesizing or resubmitting', async () => {
  const { play, players } = mockAudio();
  play.mockRejectedValueOnce(new DOMException('blocked', 'NotAllowedError'));
  useAppStore.setState({ localTts: true, locale: 'en-US' });
  const synth = vi.spyOn(api, 'synthesizeSpeech').mockResolvedValue(blob);
  const submit = vi.spyOn(api, 'submitTurn');
  const result = speakVoice('hi', new AbortController().signal);
  await vi.waitFor(() => expect(toast).toHaveBeenCalledOnce());
  const { action } = vi.mocked(toast).mock.calls[0][1] as { action: { label: string; onClick(): void } };
  expect(action.label).toBe('Tap to play');
  action.onClick();
  expect(play).toHaveBeenCalledTimes(2);
  players[1].onended!();
  await result;
  expect(synth).toHaveBeenCalledOnce();
  expect(submit).not.toHaveBeenCalled();
});

it('plays chunks sequentially and replacement cancels the remaining text and player', async () => {
  const { players, pause } = mockAudio();
  useAppStore.setState({ localTts: true });
  const synth = vi.spyOn(api, 'synthesizeSpeech').mockResolvedValue(blob);
  const first = expect(speakVoice('One sentence. '.repeat(900), new AbortController().signal)).rejects.toMatchObject({ name: 'AbortError' });
  await vi.waitFor(() => expect(players).toHaveLength(1));
  expect(synth).toHaveBeenCalledOnce();
  players[0].onended!();
  await vi.waitFor(() => expect(players).toHaveLength(2));
  const second = speakVoice('replacement', new AbortController().signal);
  await first;
  await vi.waitFor(() => expect(players).toHaveLength(3));
  expect(pause).toHaveBeenCalledTimes(2);
  expect(synth.mock.calls[2][0].text).toBe('replacement');
  players[2].onended!();
  await second;
  expect(outputActive()).toBe(false);
});
