import { afterEach, expect, it, vi } from 'vitest';
import { api } from '../../api/client';
import type { SpeechCapabilities } from '../../api/types';
import { useAppStore } from '../../state/store';
import { outputActive, playBlob, speakVoice, stopOutput, unlockAudio } from '../audioOutput';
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
