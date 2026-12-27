import { toast } from 'sonner';
import { api, APIError } from '../api/client';
import { useAppStore } from '../state/store';
import { speakWithBrowserTts } from './browserSpeech';
import { isDictating } from './localDictation';
import { markdownToSpeech, speechChunks } from './markdownToSpeech';
import { deadline, resolveSpeech, speechLocale } from './speechRoute';
import { streamingTtsQueue } from './streamingTtsQueue';

let context: AudioContext | undefined;
let output: AbortController | undefined;
const listeners = new Set<() => void>();

export function unlockAudio() {
  try {
    if (!context || context.state === 'closed') context = new AudioContext();
    if (context.state !== 'running') void context.resume().catch(() => {});
  } catch { /* HTMLAudioElement works without Web Audio. */ }
  if (globalThis.speechSynthesis?.paused) globalThis.speechSynthesis.resume();
}

export function audioContext() {
  unlockAudio();
  if (!context) throw new Error('Web Audio unavailable');
  return context;
}

export function audioSchedule(ctx: AudioContext, meter: (level: number) => void, idle: () => void) {
  const sources = new Set<AudioBufferSourceNode>();
  const analyser = ctx.createAnalyser();
  analyser.fftSize = 512;
  const samples = new Float32Array(analyser.fftSize);
  let frame = 0;
  let next = 0;
  function tick() {
    analyser.getFloatTimeDomainData(samples);
    meter(Math.min(1, 9 * Math.sqrt(samples.reduce((sum, n) => sum + n * n, 0) / samples.length)));
    frame = requestAnimationFrame(tick);
  }
  return {
    play(buffer: AudioBuffer, rate = 1) {
      const source = ctx.createBufferSource();
      source.buffer = buffer;
      source.playbackRate.value = rate;
      source.connect(ctx.destination);
      source.connect(analyser);
      source.onended = () => {
        source.disconnect();
        if (sources.delete(source) && !sources.size) {
          cancelAnimationFrame(frame);
          idle();
        }
      };
      const start = Math.max(ctx.currentTime, next);
      source.start(start);
      next = start + buffer.duration / rate;
      if (!sources.size) tick();
      sources.add(source);
    },
    clear() {
      cancelAnimationFrame(frame);
      for (const node of sources) { node.onended = null; node.stop(); node.disconnect(); }
      sources.clear();
      next = 0;
    },
    get playing() { return sources.size > 0; },
  };
}

export function subscribeOutput(listener: () => void) {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
}

export const outputActive = () => !!output;
export function stopOutput() { output?.abort(); }

// Meter a copy only. Even a later context suspension cannot disconnect the speaker.
function meterCopy(audio: HTMLAudioElement & { captureStream?: () => MediaStream }, level: (n: number) => void) {
  if (context?.state !== 'running' || !audio.captureStream) return;
  let source: MediaStreamAudioSourceNode | undefined;
  let frame = 0;
  const close = () => {
    if (frame) cancelAnimationFrame(frame);
    source?.disconnect();
  };
  try {
    const analyser = context.createAnalyser();
    source = context.createMediaStreamSource(audio.captureStream());
    source.connect(analyser);
    analyser.fftSize = 512;
    const samples = new Float32Array(analyser.fftSize);
    const tick = () => {
      analyser.getFloatTimeDomainData(samples);
      level(Math.min(1, 9 * Math.sqrt(samples.reduce((sum, n) => sum + n * n, 0) / samples.length)));
      frame = requestAnimationFrame(tick);
    };
    tick();
    return close;
  } catch { close(); }
}

export async function playBlob(blob: Blob, signal: AbortSignal, rate: number, ready?: () => void, meter?: (n: number) => void) {
  signal.throwIfAborted();
  const audio = new Audio();
  const url = URL.createObjectURL(blob);
  let close: (() => void) | undefined;
  let cancel: (() => void) | undefined;
  let timer: ReturnType<typeof setTimeout> | undefined;
  try {
    await new Promise<void>((resolve, reject) => {
      cancel = () => reject(signal.reason);
      signal.addEventListener('abort', cancel);
      audio.onended = () => resolve();
      audio.onerror = () => reject(new Error('Invalid speech audio'));
      audio.src = url;
      audio.playbackRate = rate;
      const expired = () => reject(new DOMException('Playback timed out', 'TimeoutError'));
      timer = setTimeout(expired, 15000);
      void audio.play().then(() => {
        if (signal.aborted || !audio.onended) return;
        clearTimeout(timer);
        timer = setTimeout(expired, (Number.isFinite(audio.duration) ? audio.duration : 900) * 1000 / rate + 15000);
        ready?.();
        if (meter) close = meterCopy(audio, meter);
      }, reject);
    });
  } finally {
    clearTimeout(timer);
    if (cancel) signal.removeEventListener('abort', cancel);
    audio.onended = audio.onerror = null;
    audio.pause();
    close?.();
    audio.removeAttribute('src');
    URL.revokeObjectURL(url);
  }
}

type Blocked = (retry?: () => void) => void;

async function withActivation(play: () => Promise<void>, signal: AbortSignal, blocked?: Blocked) {
  try { await play(); } catch (error) {
    if ((error as Error)?.name !== 'NotAllowedError') throw error;
    signal.throwIfAborted();
    const zh = useAppStore.getState().locale === 'zh-CN';
    await new Promise<void>((resolve, reject) => {
      let id: string | number | undefined;
      const clear = () => {
        signal.removeEventListener('abort', cancel);
        if (id !== undefined) toast.dismiss(id);
        blocked?.();
      };
      const cancel = () => { clear(); reject(signal.reason ?? new DOMException('Dismissed', 'AbortError')); };
      const retry = () => {
        if (signal.aborted) return;
        clear();
        unlockAudio();
        void play().then(resolve, reject);
      };
      signal.addEventListener('abort', cancel);
      if (blocked) blocked(retry);
      else id = toast(zh ? '播放已被阻止' : 'Playback blocked', {
        duration: Infinity, onDismiss: cancel,
        action: { label: zh ? '点击播放' : 'Tap to play', onClick: retry },
      });
    });
  }
}

type PlaybackOptions = {
  ready?: () => void;
  meter?: (level: number) => void;
  candidate?: string;
  scope?: string;
  blocked?: Blocked;
};

function claimOutput(parent: AbortSignal) {
  parent.throwIfAborted();
  if (isDictating()) throw new DOMException('Microphone in use', 'InvalidStateError');
  stopOutput();
  const run = new AbortController();
  const signal = AbortSignal.any([run.signal, parent]);
  output = run;
  listeners.forEach(listener => listener());
  return { signal, release() {
    if (output === run) {
      output = undefined;
      listeners.forEach(listener => listener());
    }
  } };
}

async function speechPlayer(signal: AbortSignal, options: PlaybackOptions, streaming = false) {
  const { ready, meter, candidate, scope, blocked } = options;
  const { locale, speechLanguage, voiceSpeed, browserVoice, voiceEngine } = useAppStore.getState();
  const route = await resolveSpeech('tts', signal);
  if (scope && route.scope !== scope) throw new Error('Speech route changed');
  const speed = Math.max(.5, Math.min(2, voiceSpeed));
  const voice = candidate ?? route.voice;
  let browser = route.browser;
  let drained: (() => void) | undefined;
  const schedule = streaming && context?.state === 'running' && typeof context.decodeAudioData === 'function'
    ? audioSchedule(context, meter ?? (() => {}), () => drained?.()) : undefined;
  const drain = async () => {
    if (schedule?.playing) await new Promise<void>(resolve => { drained = resolve; });
    signal.throwIfAborted();
  };
  signal.addEventListener('abort', () => { schedule?.clear(); drained?.(); }, { once: true });
  async function prepare(chunk: string) {
    signal.throwIfAborted();
    let blob: Blob | undefined;
    if (!browser) {
      try {
        blob = await api.synthesizeSpeech({ ...route.params, model: route.override || undefined,
          text: chunk, voice: voice || undefined, language: speechLanguage || 'auto', signal: deadline(signal) });
        if (!blob.size || !blob.type.startsWith('audio/')) throw new Error('Invalid speech response');
      } catch (error) {
        if (candidate || voiceEngine !== 'auto' || route.params.mode === 'local' ||
          !(error instanceof APIError && error.status === 503 && error.code === 'UNAVAILABLE')) throw error;
        browser = true;
      }
    }
    signal.throwIfAborted();
    const buffer = schedule && blob ? await context!.decodeAudioData(await blob.arrayBuffer()).catch(() => undefined) : undefined;
    return async () => {
      signal.throwIfAborted();
      if (schedule && buffer && context?.state === 'running') {
        schedule.play(buffer, speed);
        ready?.();
        return;
      }
      await drain();
      if (blob) await withActivation(() => playBlob(blob, signal, speed, ready, meter), signal, blocked);
      else for (const part of speechChunks(chunk, 240)) {
        signal.throwIfAborted();
        if (part.trim()) await withActivation(() => speakWithBrowserTts(part, speechLocale(locale, speechLanguage), signal,
          speed, route.browser ? voice : browserVoice, ready), signal, blocked);
      }
    };
  }
  return { prepare, drain };
}

export function streamVoice(parent: AbortSignal, options: PlaybackOptions) {
  const session = claimOutput(parent);
  let player: ReturnType<typeof speechPlayer> | undefined;
  const queue = streamingTtsQueue(session.signal, async (text, signal) => {
    player ??= speechPlayer(signal, options, true);
    return (await player).prepare(text);
  });
  const done = queue.done.then(async () => (await player)?.drain()).finally(session.release);
  return { update: queue.update, finish: queue.finish, done };
}

export async function speakVoice(text: string, parent: AbortSignal, options: PlaybackOptions = {}) {
  const session = claimOutput(parent);
  try {
    const player = await speechPlayer(session.signal, options);
    for (const chunk of speechChunks(markdownToSpeech(text))) {
      if (chunk.trim()) await (await player.prepare(chunk))();
    }
  } finally { session.release(); }
}
