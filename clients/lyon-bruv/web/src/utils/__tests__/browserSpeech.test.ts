import { afterEach, expect, it, vi } from 'vitest';
import {
  isBrowserSttSupported,
  isBrowserTtsSupported,
  speakWithBrowserTts,
  startBrowserDictation,
} from '../browserSpeech';

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

it('waits for voiceschanged, resumes a paused queue and reports only actual start', async () => {
  const voices: { voiceURI: string; lang: string }[] = [];
  const synth = Object.assign(new EventTarget(), {
    paused: true, resume: vi.fn(), getVoices: () => voices, speak: vi.fn(),
  });
  vi.stubGlobal('window', { speechSynthesis: synth, SpeechSynthesisUtterance: class {} });
  const ready = vi.fn();
  const result = speakWithBrowserTts('hey', 'en-US', new AbortController().signal, .85, 'selected', ready);
  expect(synth.resume).toHaveBeenCalledOnce();
  expect(synth.speak).not.toHaveBeenCalled();
  voices.push({ voiceURI: 'selected', lang: 'en-GB' });
  synth.dispatchEvent(new Event('voiceschanged'));
  await Promise.resolve();
  const u = synth.speak.mock.calls[0][0];
  expect(u).toMatchObject({ rate: .85, voice: voices[0], lang: 'en-GB' });
  expect(ready).not.toHaveBeenCalled();
  u.onstart();
  expect(ready).toHaveBeenCalledOnce();
  u.onend();
  await result;
});

it.each([false, true])('bounds empty voice lookup and stalled native queue, started=%s', async started => {
  vi.useFakeTimers();
  const synth = Object.assign(new EventTarget(), {
    getVoices: () => [], cancel: vi.fn(), speak: vi.fn(u => { if (started) u.onstart(); }),
  });
  vi.stubGlobal('window', { speechSynthesis: synth, SpeechSynthesisUtterance: class {} });
  const result = expect(speakWithBrowserTts('hello', 'en-US', new AbortController().signal)).rejects.toMatchObject({ name: 'TimeoutError' });
  await vi.advanceTimersByTimeAsync(25000);
  await result;
  expect(synth.speak).toHaveBeenCalledOnce();
  expect(synth.cancel).toHaveBeenCalledOnce();
});

it('shows revised interim snapshots but never submits an unconfirmed utterance', async () => {
  const mic = { start: vi.fn(), onresult: vi.fn(), onend: vi.fn() };
  vi.stubGlobal('window', { SpeechRecognition: class { constructor() { return mic; } } });
  const live = vi.fn();
  const speech = startBrowserDictation('en-US', new AbortController().signal, live);
  for (const transcript of ['he', 'hello']) mic.onresult({ results: [Object.assign([{ transcript }], { isFinal: false })] });
  expect(live.mock.calls).toEqual([['he', false], ['hello', false]]);
  mic.onend();
  await expect(speech.result).rejects.toMatchObject({ name: 'OperationError' });
});

it('detects absent speech APIs without a browser', () => {
  vi.stubGlobal('window', {});
  expect(isBrowserSttSupported()).toBe(false);
  expect(isBrowserTtsSupported()).toBe(false);
});

it.each(['SpeechRecognition', 'webkitSpeechRecognition'])(
  'stops %s gracefully and detaches on abort',
  async (key) => {
    const mic = {
      start: vi.fn(),
      stop: vi.fn(),
      abort: vi.fn(),
      lang: '',
      onresult: vi.fn(),
      onend: vi.fn(),
    };
    vi.stubGlobal('window', {
      [key]: class {
        constructor() {
          return mic;
        }
      },
    });
    expect(isBrowserSttSupported()).toBe(true);
    const run = new AbortController();
    const live = vi.fn();
    const first = startBrowserDictation('zh-CN', run.signal, live);
    expect(mic.lang).toBe('zh-CN');
    mic.onresult({ results: [[{ transcript: '你好' }]] });
    expect(live).toHaveBeenCalledWith('你好', true);
    first.stop();
    first.stop();
    expect(mic.stop).toHaveBeenCalledTimes(1);
    mic.onend();
    await expect(first.result).resolves.toBe('你好');
    const next = startBrowserDictation('en-US', run.signal);
    expect(mic.lang).toBe('en-US');
    run.abort();
    await expect(next.result).rejects.toMatchObject({ name: 'AbortError' });
    expect(mic.abort).toHaveBeenCalledTimes(1);
    expect(mic.onresult).toBeNull();
  },
);

it('prefers exact locale, falls back by language and cancels only the active utterance', async () => {
  const synth = {
    speak: vi.fn(),
    cancel: vi.fn(),
    getVoices: () => [{ lang: 'zh-TW' }, { lang: 'zh-CN' }, { lang: 'en-GB' }],
  };
  vi.stubGlobal('window', { speechSynthesis: synth, SpeechSynthesisUtterance: class {} });
  expect(isBrowserTtsSupported()).toBe(true);
  const run = new AbortController();
  const first = speakWithBrowserTts('你好', 'zh-CN', run.signal);
  expect(synth.speak.mock.calls[0][0].voice.lang).toBe('zh-CN');
  const next = speakWithBrowserTts('hello', 'en-US', run.signal);
  await expect(first).rejects.toMatchObject({ name: 'AbortError' });
  const utterance = synth.speak.mock.calls[1][0];
  expect(utterance.voice.lang).toBe('en-GB');
  utterance.onend();
  await next;
  const last = speakWithBrowserTts('bye', 'en-US', run.signal);
  run.abort();
  await expect(last).rejects.toMatchObject({ name: 'AbortError' });
  expect(synth.cancel).toHaveBeenCalledTimes(2);
});
