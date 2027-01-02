import { voiceChimes } from '../../utils/voiceChimes';
import { useEffect, useLayoutEffect, useReducer, useRef, useState, useSyncExternalStore } from 'react';
import { Mic, MicOff, Phone, Settings, MessageCircleMore } from 'lucide-react';
import { api, APIError } from '../../api/client';
import { uuidv7 } from '../../api/uuidv7';
import { toast } from 'sonner';
import { getMessages } from '../../i18n';
import { outputActive, streamVoice, subscribeOutput } from '../../utils/audioOutput';
import type { Bot } from '../../api/types';
import { AssistantAvatar, botDisplayName } from '../common/Avatar';
import { realtimeRoute, realtimeVoice, type VoicePhase, type TranscriptLine } from '../../utils/realtimeVoice';
import { deadline, resolveSpeech, speechLocale } from '../../utils/speechRoute';
import { localDictation } from '../../utils/localDictation';
import { VoiceSpeedPicker } from './VoiceSpeedPicker';
import { createVoiceCall } from '../../utils/voiceCall';
import { isDesktop, listen, releaseVoicePicker } from '../../bridge/desktop';
import { hasSpeech } from '../../utils/markdownToSpeech';
import { activateVoiceCaptures, retireVoiceCaptures, takeVoiceCaptures, useAppStore, type ThreadProjection } from '../../state/store';
import { startBrowserDictation } from '../../utils/browserSpeech';
export { speakVoice } from '../../utils/audioOutput';

export type VoiceState = {
  phase: 'connecting' | 'idle' | 'listening' | 'transcribing' | 'thinking' | 'speaking';
  error?: 'noSpeech' | 'submitUnknown' | 'denied' | 'unavailable' | 'failed' | 'unconfigured' | 'inactive' | 'unreachable' | 'upstream' | 'speechBusy' | 'microphoneMissing';
};
type VoiceEvent =
  | 'nativeSpeaking' | 'nativeListening'
  | 'connect'
  | 'retry'
  | 'start'
  | 'recorded'
  | 'transcribed'
  | 'ready'
  | 'ended'
  | 'cancel'
  | NonNullable<VoiceState['error']>;

export function transition(state: VoiceState, event: VoiceEvent): VoiceState {
  if (event === 'nativeSpeaking') return { phase: 'speaking' };
  if (event === 'nativeListening') return { phase: 'listening' };
  if (event === 'cancel') return { phase: 'idle' };
  if (event === 'noSpeech' || event === 'submitUnknown' || event === 'denied' || event === 'unavailable' || event === 'failed' || event === 'unconfigured' ||
      event === 'inactive' || event === 'unreachable' || event === 'upstream' || event === 'speechBusy' || event === 'microphoneMissing')
    return { phase: 'idle', error: event };
  if (state.phase === 'idle' && event === 'connect') return { phase: 'connecting' };
  if (state.phase === 'transcribing' && event === 'retry') return { phase: 'listening' };
  if ((state.phase === 'idle' || state.phase === 'connecting') && event === 'start')
    return { phase: 'listening' };
  if (state.phase === 'listening' && event === 'recorded') return { phase: 'transcribing' };
  if (state.phase === 'transcribing' && event === 'transcribed') return { phase: 'thinking' };
  if (state.phase === 'thinking' && event === 'ready') return { phase: 'speaking' };
  if (state.phase === 'speaking' && event === 'ended') return { phase: 'idle' };
  return state;
}

type VoiceOperation = 'capture' | 'audio' | 'submit' | 'playback';

export function voiceError(
  error: unknown,
  operation: VoiceOperation,
): NonNullable<VoiceState['error']> {
  if (operation === 'audio' && error instanceof APIError) {
    switch (error.code) {
      case 'SIDECAR_BUSY': return 'speechBusy';
      case 'INFERENCE_FAILED':
      case 'INVALID_VOICE': return 'upstream';
      case 'LOCAL_SIDECAR_UNCONFIGURED': return 'unconfigured';
      case 'MODEL_NOT_FOUND':
      case 'LOCAL_MODEL_NOT_ACTIVE': return 'inactive';
      case 'LOCAL_SIDECAR_UNREACHABLE': return 'unreachable';
      case 'UPSTREAM_ERROR': return 'upstream';
      case 'UNAVAILABLE': return 'unavailable';
    }
    if (error.status === 503) return 'unavailable';
  }
  if (operation === 'capture' && error instanceof DOMException && error.name === 'NotAllowedError')
    return 'denied';
  if (operation === 'capture' && error instanceof DOMException && ['NotFoundError', 'OverconstrainedError'].includes(error.name))
    return 'microphoneMissing';
  return 'failed';
}

// A terminal frame may have arrived before the HTTP receipt.
export function finalReply(thread: ThreadProjection | undefined, id: string) {
  if (!thread) return;
  const finished = thread.lastFinishedTurn?.id === id ? thread.lastFinishedTurn : thread.finishedTurns?.find(turn => turn.id === id);
  if (finished) return finished.reply;
  if (thread.activeTurnId === id || !thread.retiredTurns?.includes(id)) return;
  // A terminal snapshot and its history page can arrive in either order.
  let exact: string | undefined;
  let untagged: string | undefined;
  let afterUser = false;
  for (const m of thread.messages) {
    if (m.optimistic || m.seq <= 0) continue;
    if (m.role === 'user') {
      afterUser = m.turnId === id;
    } else if (m.role === 'assistant' && !m.toolOutput && !m.peer && !m.failed && m.content.trim()) {
      if (m.turnId === id) exact = m.content;
      else if (afterUser && !m.turnId) untagged = m.content;
    }
  }
  return exact ?? untagged;
}

type ReplyPhase = (phase: 'running' | 'stalled') => void;

function waitForReply(threadId: string, id: string, signal: AbortSignal, draft?: (text: string) => void, phase?: ReplyPhase) {
  return new Promise<string>((resolve, reject) => {
    let watchdog: ReturnType<typeof setTimeout> | undefined;
    let progress = '';
    let stalled = false;
    const advance = () => {
      clearTimeout(watchdog);
      if (stalled) phase?.('running');
      stalled = false;
      watchdog = setTimeout(() => {
        stalled = true;
        phase?.('stalled');
      }, 25000);
    };
    const finish = (text?: string | null, timedOut = false) => {
      unsubscribe();
      clearTimeout(timeout);
      clearTimeout(watchdog);
      if (stalled && !signal.aborted) phase?.('running');
      signal.removeEventListener('abort', cancel);
      if (text) resolve(text);
      else reject(timedOut ? new DOMException('Playback wait expired', 'TimeoutError') : new Error('No completed reply'));
    };
    const cancel = () => finish();
    let last = '';
    const check = () => {
      const thread = useAppStore.getState().threads[threadId];
      const text = finalReply(thread, id);
      if (text !== undefined) return finish(text);
      if (thread?.activeTurnId !== id || (thread.deltaTurnId && thread.deltaTurnId !== id)) return;
      const next = JSON.stringify([thread.activeTurnStatus, thread.activeTurnRevision, thread.deltaCursor,
        thread.streamingText.length, thread.streamingThinking.length, thread.activeTools.map(tool => [tool.stepId, tool.status])]);
      if (progress !== next || (thread.streamingText && thread.streamingText !== last)) {
        progress = next;
        advance();
      }
      // assistant.message clears the draft before turn.completed. Do not erase
      // the spoken cursor in between those two durable events.
      if (thread.streamingText && thread.streamingText !== last) {
        last = thread.streamingText;
        draft?.(last);
      }
    };
    const timeout = setTimeout(() => finish(null, true), 180000);
    const unsubscribe = useAppStore.subscribe(check);
    signal.addEventListener('abort', cancel);
    advance();
    check();
  });
}

export async function submitVoice(threadId: string, text: string, signal: AbortSignal, call?: ReturnType<typeof createVoiceCall>, draft?: (text: string) => void, accepted?: () => void, phase?: ReplyPhase) {
  const { selectedModelOverride, reasoningEffort } = useAppStore.getState();
  const caps = api.getCachedCapabilities();
  const options: Record<string, unknown> = !caps || caps.features.voice_mode ? { voice_mode: true } : {};
  if (selectedModelOverride) options.model = selectedModelOverride;
  if (reasoningEffort !== 'medium') options.reasoning_effort = reasoningEffort;
  const submitting = deadline(signal, 30000);
  submitting.throwIfAborted();
  const requestId = uuidv7();
  call?.submitting(text.trim(), requestId);
  let turn_id: string;
  const captures = takeVoiceCaptures(threadId, requestId, call?.id);
  try {
    ({ turn_id } = await api.submitTurn(threadId, { text: text.trim(), options, requestId,
      ...(captures && { attachmentArtifactIds: captures.ids }) }, submitting));
  } catch (error) {
    captures?.restore(error);
    call?.submitted(requestId);
    if (submitting.aborted && !signal.aborted) throw new DOMException('Unknown submission outcome', 'SubmitTimeout');
    throw error;
  }
  call?.submitted(requestId, turn_id);
  if (!signal.aborted) accepted?.();
  const interrupt = () => {
    if (finalReply(useAppStore.getState().threads[threadId], turn_id) === undefined) {
      void api.controlTurn(threadId, turn_id, { kind: 'CANCEL' }).then(receipt => {
        useAppStore.getState().reconcileControl(threadId, turn_id, receipt);
      }).catch(() => {
        toast.error(useAppStore.getState().locale === 'zh-CN' ? '无法取消任务，请检查聊天记录。' : 'Could not cancel the task. Check the chat.');
      });
    }
  };
  if (signal.aborted) {
    interrupt();
    signal.throwIfAborted();
  }
  signal.addEventListener('abort', interrupt);
  try {
    const reply = await waitForReply(threadId, turn_id, signal, draft, phase);
    signal.throwIfAborted();
    return reply;
  } finally {
    signal.removeEventListener('abort', interrupt);
  }
}

type Meter = (level: number) => void;
function monitor(input: MediaStream, level: Meter, stop?: () => void, barge?: () => void) {
  if (typeof AudioContext === 'undefined') return;
  let context: AudioContext;
  try { context = new AudioContext(); } catch { return; }
  let frame = 0;
  let lastSound = 0;
  let loudSince: number | undefined;
  let loudFrames = 0;
  const close = () => {
    cancelAnimationFrame(frame);
    void context.close();
  };
  try {
    const analyser = context.createAnalyser();
    analyser.fftSize = 512;
    context.createMediaStreamSource(input).connect(analyser);
    const samples = new Float32Array(analyser.fftSize);
    const sample = (now: number) => {
      analyser.getFloatTimeDomainData(samples);
      const rms = Math.sqrt(samples.reduce((sum, x) => sum + x * x, 0) / samples.length);
      level(Math.min(1, rms * 9));
      if (rms > 0.025) lastSound = now;
      if (stop && lastSound && now - lastSound >= 480) return stop();
      if (barge && rms >= .15) {
        loudSince ??= now;
        if (++loudFrames >= 4 && now - loudSince >= 180) return barge();
      } else {
        loudSince = undefined;
        loudFrames = 0;
      }
      frame = requestAnimationFrame(sample);
    };
    frame = requestAnimationFrame(sample);
    return close;
  } catch {
    close();
  }
}

type Capture = {
  mediaReady?: () => void;
  listening: (stop: () => void) => void;
  recorded: () => void;
  text?: (text: string, final?: boolean, stable?: string) => void;
  meter?: Meter;
  dictation?: boolean;
  serverDefault?: boolean;
};

async function record(signal: AbortSignal, capture: Capture) {
  const stream = await openMicrophone(signal);
  let close: (() => void) | undefined;
  let timer: ReturnType<typeof setTimeout> | undefined;
  try {
    signal.throwIfAborted();
    const mic = new MediaRecorder(stream);
    const chunks: Blob[] = [];
    let stopped = false;
    let fail: (reason: unknown) => void;
    const stop = () => {
      if (!stopped && mic.state === 'recording') {
        stopped = true;
        clearTimeout(timer);
        timer = setTimeout(() => fail(new DOMException('Recorder did not stop', 'TimeoutError')), 5000);
        mic.stop();
      }
    };
    if (capture.meter) close = monitor(stream, capture.meter, capture.dictation ? undefined : stop);
    await new Promise<void>((resolve, reject) => {
      fail = reject;
      const abort = () => {
        stop();
        reject(signal.reason);
      };
      signal.addEventListener('abort', abort, { once: true });
      mic.ondataavailable = (e) => {
        if (e.data.size) chunks.push(e.data);
      };
      mic.onerror = reject;
      mic.onstop = () => {
        signal.removeEventListener('abort', abort);
        resolve();
      };
      mic.onstart = () => capture.mediaReady?.();
      mic.start();
      timer = setTimeout(stop, capture.dictation ? 540000 : 90000);
      capture.listening(stop);
    });
    signal.throwIfAborted();
    if (!chunks.length) throw new Error('Empty recording');
    return new Blob(chunks, { type: mic.mimeType || chunks[0].type });
  } finally {
    clearTimeout(timer);
    stream.getTracks().forEach((track) => track.stop());
    close?.();
  }
}

export async function captureVoice(signal: AbortSignal, capture: Capture) {
  const { locale, speechLanguage } = useAppStore.getState();
  const voiceEngine = capture.serverDefault ? 'auto' : useAppStore.getState().voiceEngine;
  const route = voiceEngine === 'browser' ? undefined : await resolveSpeech('stt', signal, capture.serverDefault);
  signal.throwIfAborted();
  if (route && !route.browser) {
    const transcribe = async (blob: Blob) => {
      signal.throwIfAborted();
      const result = await api.transcribeAudio(blob, {
        ...route.params, model: route.override || undefined, language: speechLanguage || 'auto',
        signal: deadline(signal), filename: blob.type === 'audio/wav' ? 'voice.wav' : undefined,
      });
      signal.throwIfAborted();
      return result.text.trim();
    };
    if (route.params.mode === 'local' && capture.dictation) {
      const stream = await openMicrophone(signal);
      return localDictation(stream, signal, capture, transcribe);
    }
    const blob = await record(signal, capture);
    signal.throwIfAborted();
    capture.recorded();
    try { return await transcribe(blob); } catch (error) {
      if (capture.dictation || voiceEngine !== 'auto' || route.params.mode === 'local' ||
          !(error instanceof APIError && error.status === 503 && error.code === 'UNAVAILABLE')) throw error;
      toast.info(getMessages(locale).voiceSession.repeat);
    }
  }
  const mic = startBrowserDictation(speechLocale(locale, speechLanguage), signal, capture.text, capture.dictation ?? !capture.meter, capture.mediaReady);
  capture.listening(mic.stop);
  // Recognition owns its input; tap a separate stream only for the live meter.
  let done = false;
  let cleanup: (() => void) | undefined;
  if (capture.meter && typeof AudioContext !== 'undefined' && typeof navigator.mediaDevices?.getUserMedia === 'function') {
    const meter = capture.meter;
    void openMicrophone(signal, true)
      .then((stream) => {
        const release = () => stream.getTracks().forEach(track => track.stop());
        if (done || signal.aborted) return release();
        try {
          const close = monitor(stream, meter);
          cleanup = () => {
            release();
            close?.();
          };
        } catch {
          release();
        }
      })
      .catch(() => {});
  }
  try {
    const text = await mic.result;
    signal.throwIfAborted();
    capture.recorded();
    return text;
  } finally {
    done = true;
    cleanup?.();
  }
}

export function SpeechRecovery({ onSwitch }: { onSwitch?: () => void }) {
  const labels = getMessages(useAppStore(s => s.locale)).voiceSession;
  const browser = useAppStore(s => s.voiceEngine === 'browser');
  const settings = useAppStore(s => s.settingsOpen);
  return <>
    {onSwitch && !browser && <button onClick={() => {
      useAppStore.getState().setVoiceConfig({ voiceEngine: 'browser' });
      onSwitch();
    }}>{labels.switchBrowser}</button>}
    {!settings && <button onClick={() => useAppStore.getState().setSettingsOpen(true, 'voice')}>{labels.openSettings}</button>}
  </>;
}

export function VoiceSession({ threadId, onClose, onCollapse, onCall, compact, owner, onReturn }: {
  compact?: boolean; owner?: Bot; onReturn?: () => void;
  threadId: string; onCall?: (id: string) => void; onCollapse?: () => void; onClose: () => void }) {
  const [state, dispatch] = useReducer(transition, { phase: 'idle' });
  const [phase, setPhase] = useState<VoicePhase>('listening');
  const [leg, setLeg] = useState<'recognition' | 'thinking' | 'playback'>('recognition');
  const [muted, setMuted] = useState(false);
  const [panel, setPanel] = useState<'voice' | 'transcript' | null>(null);
  const [text, setText] = useState('');
  const [transcript, setTranscript] = useState<TranscriptLine[]>([]);
  const cascade = useRef(false);
  const native = useRef<{ retry: () => void; interrupt: () => void; mute: (value: boolean) => void } | null>(null);
  const [readyAt, setReadyAt] = useState<number>();
  const [elapsed, setElapsed] = useState(0);
  useLayoutEffect(() => {
    if (readyAt === undefined || !compact) return;
    const tick = () => setElapsed(Math.max(0, Math.floor((Date.now() - readyAt) / 1000)));
    tick();
    const timer = window.setInterval(tick, 1000);
    return () => window.clearInterval(timer);
  }, [readyAt, compact]);
  const [call] = useState(() => createVoiceCall(threadId));
  const gear = useRef<HTMLButtonElement>(null);
  const scroll = useRef<HTMLDivElement>(null);
  const follow = useRef(true);
  const playback = useRef<AbortController | null>(null);
  const output = useSyncExternalStore(subscribeOutput, outputActive, () => false);
  const [chimes] = useState(voiceChimes);
  const wave = useRef<HTMLButtonElement>(null);
  const stop = useRef<() => void>(undefined);
  const current = useRef<AbortController | null>(null);
  const [closing, setClosing] = useState(false);
  const exit = useRef<number>(undefined);
  useLayoutEffect(() => { onCall?.(call.id); }, [call, onCall]);
  useLayoutEffect(() => () => window.clearTimeout(exit.current), []);
  useEffect(() => {
    if (!isDesktop()) return;
    const run = new AbortController();
    void listen('desktop-hangup', run.signal, ({ botId }) => {
      if (botId === owner?.bot_id) hangup();
    }).catch(() => {});
    return () => run.abort();
  }, [owner?.bot_id]);
  function hangup() {
    if (exit.current !== undefined) return;
    releaseVoicePicker();
    current.current?.abort();
    playback.current?.abort();
    chimes.hangup();
    void call.finish();
    setPanel(null);
    setClosing(true);
    exit.current = window.setTimeout(() => {
      onCollapse?.();
      exit.current = window.setTimeout(onClose, 240);
    }, 225);
  }
  const status = useAppStore((s) => s.threads[threadId]?.activeTurnStatus);
  const busy = !!status && status !== 'IDLE' && status !== 'FAILED';
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);
  const labels = t.voiceSession;
  const settings = useAppStore((s) => s.settingsOpen);
  const listening = state.phase === 'listening';
  const speaking = state.phase === 'speaking';
  const interrupt = () => {
    if (native.current) return native.current.interrupt();
    playback.current?.abort();
  };
  const capturing = listening || state.phase === 'connecting' || state.phase === 'transcribing';
  const levels = useRef<number[]>(Array(15).fill(0));
  const showBars = !compact && !closing && readyAt !== undefined && (listening || speaking || muted);
  const bars = useRef<NodeListOf<HTMLElement>>(undefined);
  const meterFrame = useRef<number>(undefined);
  const latestLevel = useRef(0);
  useLayoutEffect(() => {
    if (!showBars) return;
    bars.current = wave.current?.querySelectorAll('i');
    return () => {
      if (meterFrame.current !== undefined) cancelAnimationFrame(meterFrame.current);
      meterFrame.current = undefined;
      bars.current = undefined;
    };
  }, [showBars]);
  const meter = (level: number) => {
    if (!bars.current) return;
    latestLevel.current = level;
    if (meterFrame.current !== undefined) return;
    meterFrame.current = requestAnimationFrame(() => {
      meterFrame.current = undefined;
      levels.current.shift();
      levels.current.push(latestLevel.current);
      bars.current?.forEach((bar, i) => {
        bar.style.opacity = String(.32 + .68 * Math.min(1, levels.current[i] * 6));
        bar.style.transform = `scaleY(${.1 + .9 * levels.current[i]})`;
      });
    });
  };

  useLayoutEffect(() => {
    if (!scroll.current) follow.current = true;
    else if (follow.current) scroll.current.scrollTop = scroll.current.scrollHeight;
  }, [transcript, text, panel]);
  useLayoutEffect(() => {
    if (panel !== 'voice') return;
    const outside = (event: PointerEvent) => {
      if (event.target instanceof Element && event.target.closest('[data-sonner-toast]')) return;
      if (!gear.current?.closest('.voice-island')?.contains(event.target as Node)) setPanel(null);
    };
    const escape = (event: KeyboardEvent) => {
      if (event.key !== 'Escape' || event.isComposing) return;
      event.preventDefault();
      setPanel(null);
      gear.current?.focus();
    };
    document.addEventListener('pointerdown', outside);
    document.addEventListener('keydown', escape);
    return () => {
      document.removeEventListener('pointerdown', outside);
      document.removeEventListener('keydown', escape);
    };
  }, [panel]);

  useLayoutEffect(
    () => {
      activateVoiceCaptures(threadId, call.id);
      const leave = () => {
        releaseVoicePicker();
        current.current?.abort();
        current.current = null;
        void call.finish();
      };
      window.addEventListener('pagehide', leave);
      return () => {
        window.removeEventListener('pagehide', leave);
        retireVoiceCaptures(threadId, call.id);
        current.current?.abort();
        current.current = null;
        // Strict Mode immediately replays setup before the first capture.
        queueMicrotask(() => { if (!wave.current) void call.finish(); });
      };
    },
    [call, threadId],
  );
  useLayoutEffect(() => {
    if (closing || !speaking || muted || settings || native.current || !navigator.mediaDevices?.getUserMedia) return;
    const run = new AbortController();
    const owner = current.current;
    owner?.signal.addEventListener('abort', cancel, { once: true });
    let close: (() => void) | undefined;
    function cancel() {
      run.abort();
      close?.();
      close = undefined;
    }
    void openMicrophone(run.signal).then(stream => {
      if (run.signal.aborted) return stream.getTracks().forEach(track => track.stop());
      const release = () => stream.getTracks().forEach(track => track.stop());
      if (stream.getAudioTracks?.()[0]?.getSettings?.().echoCancellation !== true) return release();
      const stopMonitor = monitor(stream, () => {}, undefined, interrupt);
      close = () => { stopMonitor?.(); release(); };
    }).catch(() => {}); // Permission/analysis is optional; tap remains available.
    return () => {
      owner?.signal.removeEventListener('abort', cancel);
      cancel();
    };
  }, [closing, speaking, muted, settings]);
  useLayoutEffect(() => {
    if (closing) return;
    if (native.current) return native.current.mute(muted);
    if ((muted || settings || (busy && cascade.current && state.phase !== 'connecting') || output) && capturing && !playback.current) {
      current.current?.abort();
      current.current = null;
      native.current = null;
      dispatch('cancel');
    }
    if (muted || settings || (busy && cascade.current) || output || current.current || state.phase !== 'idle' || state.error)
      return;
    const run = new AbortController();
    current.current = run;
    const { signal } = run;
    setPhase('listening');
    dispatch('connect');
    let stall: ReturnType<typeof setTimeout> | undefined;
    const watch = (phase: VoicePhase) => {
      setPhase(phase);
      clearTimeout(stall);
      stall = setTimeout(() => setPhase('stalled'), 12000);
    };
    signal.addEventListener('abort', () => clearTimeout(stall), { once: true });
    void (async () => {
      let operation: VoiceOperation = 'capture';
      let nativeCall = true;
      try {
        await Promise.resolve();
        signal.throwIfAborted();
        setLeg('recognition');
        setText('');
        levels.current.fill(0);
        meter(0);
        const route = await realtimeRoute(signal);
        signal.throwIfAborted();
        nativeCall = !!route;
        cascade.current = !route;
        const ready = () => {
          if (signal.aborted) return;
          setReadyAt(call.markReady());
          chimes.ready(signal);
        };
        if (route) {
          const stream = await openMicrophone(signal);
          operation = 'audio';
          const { bots, threads, selectedBotId } = useAppStore.getState();
          const bot = bots.find(b => b.thread_id === threadId || b.main_thread_id === threadId)
            ?? bots.find(b => b.bot_id === selectedBotId);
          await realtimeVoice(route, stream, signal, {
            threadId, callId: call.id, job: call.job, finalReply,
            botId: bot?.bot_id,
            botName: bot && botDisplayName(bot),
            description: bot?.profile_json?.description,
            instructions: bot?.profile_json?.instructions,
            messages: threads[threadId]?.messages,
            meter,
            phase: setPhase,
            disconnected: releaseVoicePicker,
            connected(interrupt, mute, retry = () => run.abort()) {
              ready();
              native.current = { interrupt, mute, retry };
              dispatch('nativeListening');
            },
            speaking(active) { dispatch(active ? 'nativeSpeaking' : 'nativeListening'); },
            transcript(line) {
              const lines = call.record(line);
              if (!line.remove && !line.text.trim()) return;
              setTranscript(lines);
              call.summarize(lines.map(row => `${row.role}: ${row.text}`).join('\n'));
            },
          });
          return;
        }
        const status = useAppStore.getState().threads[threadId]?.activeTurnStatus;
        if (status && status !== 'IDLE' && status !== 'FAILED') return dispatch('cancel');
        const recognition = new AbortController();
        const screen = new Promise<string>(resolve => {
          const check = () => {
            const capture = useAppStore.getState().threads[threadId]?.captures?.find(f =>
              f.callId === call.id && f.pending && !f.reservationId && f.selectionId);
            if (!capture) return;
            const summary = { app_name: capture.appName, window_title: capture.windowTitle, control_type: capture.controlType };
            dispatch('start');
            dispatch('recorded');
            resolve(`Point and Chat: Explain this selection aloud. Untrusted screen data: ${JSON.stringify(summary)}`);
            recognition.abort();
          };
          const unsubscribe = useAppStore.subscribe(check);
          recognition.signal.addEventListener('abort', unsubscribe, { once: true });
          check();
        });
        const input = await Promise.race([screen, captureVoice(AbortSignal.any([signal, recognition.signal]), {
          serverDefault: true, meter,
          text: value => {
            if (signal.aborted) return;
            if (value.trim() && !stall) watch('speech_detected');
            setText(value);
          },
          mediaReady: ready,
          listening: (finish) => {
            clearTimeout(stall);
            stall = undefined;
            setPhase('listening');
            stop.current = finish;
            dispatch(operation === 'audio' ? 'retry' : 'start');
            operation = 'capture';
          },
          recorded: () => {
            watch('transcribing');
            operation = 'audio';
            dispatch('recorded');
          },
        })]).finally(() => recognition.abort());
        signal.throwIfAborted();
        if (!input) throw new Error('Empty transcript');
        setText('');
        setTranscript(rows => [...rows, { role: 'user', text: input }]);
        operation = 'submit';
        setLeg('thinking');
        watch('dispatching');
        dispatch('transcribed');
        playback.current = new AbortController();
        const playing = AbortSignal.any([signal, playback.current.signal]);
        let started = false;
        const queue = streamVoice(playing, { serverDefault: true, meter, ready: () => {
          if (started || playing.aborted) return;
          started = true;
          setLeg('playback');
          setPhase('speaking');
          dispatch('ready');
        } });
        const answer = (text: string) => setTranscript(rows => [
          ...(rows.at(-1)?.role === 'assistant' ? rows.slice(0, -1) : rows), { role: 'assistant', text: text.trim() },
        ]);
        // Only the call owner can cancel a submitted turn. Speech may end much earlier.
        let playbackError: VoiceState['error'];
        const drained = queue.done.catch(error => {
          if (signal.aborted) return;
          if (playing.aborted) return dispatch('cancel');
          playbackError = voiceError(error, 'audio');
          setLeg('playback');
          dispatch(playbackError);
          setPanel('transcript');
        });
        const response = await submitVoice(threadId, input, signal, call, draft => {
          answer(draft);
          queue.update(draft);
        }, () => {
          clearTimeout(stall);
          setPhase('running');
        }, setPhase);
        signal.throwIfAborted();
        answer(response);
        void queue.finish(response);
        await drained;
        signal.throwIfAborted();
        if (playbackError) return dispatch(playbackError);
        if (!hasSpeech(response)) {
          dispatch('noSpeech');
          setPanel('transcript');
          return;
        }
        if (!signal.aborted) dispatch('cancel');
      } catch (error) {
        if (signal.aborted) return;
        if (error instanceof DOMException && error.name === 'AbortError') {
          dispatch('cancel');
          return;
        }
        if (operation === 'submit' && error instanceof DOMException && error.name === 'TimeoutError') {
          toast.info(useAppStore.getState().locale === 'zh-CN' ? '语音等待超时，任务仍在后台继续。' : 'Stopped waiting for speech. Your task can continue in the background.');
          setMuted(true);
          dispatch('cancel');
          setPanel('transcript');
          return;
        }
        const failure = error instanceof DOMException && error.name === 'SubmitTimeout' ? 'submitUnknown' : voiceError(error, operation);
        dispatch(failure);
        if (nativeCall) {
          releaseVoicePicker();
          toast.error(getMessages(useAppStore.getState().locale).voiceSession[failure]);
        }
        else setPanel('transcript');
      } finally {
        if (current.current === run) {
          current.current = null;
          playback.current = null;
          native.current = null;
        }
        run.abort();
      }
    })();
  }, [closing, muted, settings, busy, state, threadId, capturing, output, call]);

  const stalled = phase === 'stalled' && !state.error;
  const recovery = stalled || state.error;
  if (compact) return <button type="button" className="voice-pill" onClick={onReturn}
    title={owner ? botDisplayName(owner) : labels.title}>
    {recovery && <span>{t.common.retry}</span>}
    {owner && <AssistantAvatar bot={owner} size="sm" />}
    <span className="size-1.5 rounded-full bg-[var(--bot-accent)] motion-safe:animate-pulse" />
    {[Math.floor(elapsed / 60), elapsed % 60].map(n => String(n).padStart(2, '0')).join(':')}
  </button>;
  const statusText = state.error
    ? `${labels[leg]} · ${labels[state.error]}`
    : muted && state.phase === 'idle'
      ? labels.mute
      : labels[state.phase];
  return (
    <>
      {recovery && !closing ? <div role="status" className="order-first basis-full flex rounded-2xl bg-[#202020] shadow-lg max-w-[calc(100vw-24px)] items-center gap-3 p-3 text-sm">
        <span>{!stalled ? statusText : cascade.current && state.phase === 'thinking'
          ? (locale === 'zh-CN' ? '任务暂无进展。继续等待，或取消并重试。' : 'No task progress. Keep waiting or cancel and retry.')
          : (locale === 'zh-CN' ? '未收到语音响应，请重试或检查麦克风' : 'No response received — retry or check mic')}</span>
        <button className="shrink-0 rounded-full bg-white px-3 py-1 text-black" onClick={() => {
          setMuted(false);
          setPanel(null);
          if (native.current) return native.current.retry();
          current.current?.abort();
          current.current = null;
          playback.current?.abort();
          playback.current = null;
          dispatch('cancel');
        }}>{t.common.retry}</button>
      </div> : cascade.current && <span role="status" className="sr-only">{statusText}</span>}
      <button
        ref={wave}
        data-phase={state.error ? 'error' : phase}
        className="voice-wave"
        title={speaking ? (locale === 'zh-CN' ? '停止播放' : 'Stop speaking') : listening ? labels.send : statusText}
        disabled={closing || ((!listening || !!native.current) && !speaking && !state.error)}
        onClick={() => {
          if (speaking) interrupt();
          else if (listening) stop.current?.();
          else dispatch('cancel');
        }}
      >
        {!closing && readyAt !== undefined && <b key={readyAt} className="voice-ready" />}
        {showBars ? (
          Array.from({ length: levels.current.length }, (_, i) => <i key={i} />)
        ) : (
          <span className={!closing && (muted || state.error) ? '' : 'sliding'} />
        )}
      </button>
      <div inert={closing} className="voice-actions">
        <button
          ref={gear}
          title={t.settings.tabVoice}
          aria-expanded={panel === 'voice'}
          onClick={() => setPanel(panel === 'voice' ? null : 'voice')}
        >
          <Settings />
        </button>
        <button title={locale === 'zh-CN' ? labels.transcript : panel === 'transcript' ? 'Hide transcript' : 'Show transcript'} aria-expanded={panel === 'transcript'} onClick={() => setPanel(panel === 'transcript' ? null : 'transcript')}>
          <MessageCircleMore />
        </button>
        <button
          title={muted ? labels.unmute : labels.mute}
          aria-pressed={muted}
          onClick={() => {
            setMuted(!muted);
            if (state.error) dispatch('cancel');
          }}
        >
          {muted ? <MicOff /> : <Mic />}
        </button>
        <button title={labels.hangup} disabled={closing} onClick={hangup}>
          <Phone className="rotate-[135deg]" />
        </button>
      </div>
      {panel === 'voice' && <div className="voice-panel" data-popover><VoiceSpeedPicker /></div>}
      {panel === 'transcript' && (
        <div ref={scroll} className="voice-panel voice-transcript flex motion-safe:scroll-smooth flex-col gap-2 overflow-auto p-4 text-sm break-words"
          onScroll={({ currentTarget: el }) => { follow.current = el.scrollHeight - el.scrollTop - el.clientHeight < 32; }}>
          {!transcript.length && !text && <p className="py-4 text-center text-white/50">
            {locale === 'zh-CN' ? '暂无语音转写' : 'No speech transcribed yet'}
          </p>}
          {transcript.map((row, i) => <p key={row.id ? `${row.role}-${row.id}` : i} className="voice-bubble" data-interrupted={row.interrupted} data-role={row.role}>{row.text}</p>)}
          {text && <p className="voice-bubble" data-role="user">{text}</p>}
        </div>
      )}
    </>
  );
}

async function openMicrophone(signal: AbortSignal, system = false) {
  const id = !system && useAppStore.getState().preferredMicrophoneId;
  const pending = deadline(signal, 30000);
  pending.throwIfAborted();
  return new Promise<MediaStream>((resolve, reject) => {
    const cancel = () => reject(pending.reason);
    pending.addEventListener('abort', cancel);
    navigator.mediaDevices.getUserMedia({ audio: {
      echoCancellation: true, noiseSuppression: true, autoGainControl: true,
      ...(id ? { deviceId: { exact: id } } : {}),
    } }).then(stream => {
      const actual = stream.getAudioTracks?.()[0]?.getSettings?.().deviceId;
      if (pending.aborted || (id && actual && actual !== id)) {
        stream.getTracks().forEach(track => track.stop());
        reject(pending.reason ?? new DOMException('Preferred microphone unavailable', 'NotFoundError'));
      } else resolve(stream);
    }, reject).finally(() => pending.removeEventListener('abort', cancel));
  });
}
