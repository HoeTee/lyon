import { useLayoutEffect, useReducer, useRef, useState } from 'react';
import { Mic, MicOff, Phone, Settings, MessageSquareText } from 'lucide-react';
import { api, APIError } from '../../api/client';
import { toast } from 'sonner';
import { getMessages } from '../../i18n';
import { useAppStore, type ThreadProjection } from '../../state/store';
import { startBrowserDictation, speakWithBrowserTts } from '../../utils/browserSpeech';

export type VoiceState = {
  phase: 'connecting' | 'idle' | 'listening' | 'transcribing' | 'thinking' | 'speaking';
  error?: 'denied' | 'unavailable' | 'failed' | 'unconfigured' | 'inactive' | 'unreachable' | 'upstream';
};
type VoiceEvent =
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
  if (event === 'cancel') return { phase: 'idle' };
  if (event === 'denied' || event === 'unavailable' || event === 'failed' || event === 'unconfigured' ||
      event === 'inactive' || event === 'unreachable' || event === 'upstream')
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
      case 'LOCAL_SIDECAR_UNCONFIGURED': return 'unconfigured';
      case 'LOCAL_MODEL_NOT_ACTIVE': return 'inactive';
      case 'LOCAL_SIDECAR_UNREACHABLE': return 'unreachable';
      case 'UPSTREAM_ERROR': return 'upstream';
      case 'UNAVAILABLE': return 'unavailable';
    }
    if (error.status === 503) return 'unavailable';
  }
  if (operation === 'capture' && error instanceof DOMException && error.name === 'NotAllowedError')
    return 'denied';
  return 'failed';
}

// Only durable messages from the submitted turn can be spoken. A terminal
// frame may have arrived before the HTTP receipt, so check immediately too.
export function finalReply(thread: ThreadProjection | undefined, id: string) {
  if (thread?.lastFinishedTurn?.id !== id) return undefined;
  return thread.lastFinishedTurn.reply;
}

function waitForReply(threadId: string, id: string, signal: AbortSignal) {
  return new Promise<string>((resolve, reject) => {
    const finish = (text?: string | null, timedOut = false) => {
      unsubscribe();
      clearTimeout(timeout);
      signal.removeEventListener('abort', cancel);
      if (text) resolve(text);
      else reject(timedOut ? new DOMException('Playback wait expired', 'TimeoutError') : new Error('No completed reply'));
    };
    const cancel = () => finish();
    const check = () => {
      const text = finalReply(useAppStore.getState().threads[threadId], id);
      if (text !== undefined) finish(text);
    };
    const timeout = setTimeout(() => finish(null, true), 180000);
    const unsubscribe = useAppStore.subscribe(check);
    signal.addEventListener('abort', cancel);
    check();
  });
}

export async function submitVoice(threadId: string, text: string, signal: AbortSignal) {
  const { selectedModelOverride, reasoningEffort } = useAppStore.getState();
  const options: Record<string, string> = {};
  if (selectedModelOverride) options.model = selectedModelOverride;
  if (reasoningEffort !== 'medium') options.reasoning_effort = reasoningEffort;
  const { turn_id } = await api.submitTurn(threadId, { text: text.trim(), options });
  const interrupt = () => {
    if (useAppStore.getState().threads[threadId]?.lastFinishedTurn?.id !== turn_id) {
      void api.controlTurn(threadId, turn_id, { kind: 'CANCEL' }).catch(() => {});
    }
  };
  if (signal.aborted) {
    interrupt();
    signal.throwIfAborted();
  }
  signal.addEventListener('abort', interrupt);
  try {
    const reply = await waitForReply(threadId, turn_id, signal);
    signal.throwIfAborted();
    return reply;
  } finally {
    signal.removeEventListener('abort', interrupt);
  }
}

export async function usesBrowserSpeech() {
  const { voiceEngine, voiceProviderId, speechProviderId } = useAppStore.getState();
  if (voiceEngine !== 'auto') return voiceEngine === 'browser';
  if (speechProviderId || voiceProviderId) return false;
  return !(await api.listProviders()).some(p => p.enabled);
}

async function withEngine<T>(
  signal: AbortSignal,
  cloud: () => Promise<T>,
  browser: () => Promise<T>,
) {
  const { voiceEngine } = useAppStore.getState();
  signal.throwIfAborted();
  if (voiceEngine === 'browser') return browser();
  if (voiceEngine === 'cloud') return cloud();
  try {
    const configured = !(await usesBrowserSpeech());
    signal.throwIfAborted();
    if (configured) return await cloud();
  } catch (error) {
    signal.throwIfAborted();
    if (!(error instanceof APIError && error.status === 503) || error.code.startsWith('LOCAL_')) throw error;
  }
  return browser();
}

type Meter = (level: number) => void;
function monitor(input: MediaStream | HTMLAudioElement, level: Meter, stop?: () => void) {
  if (typeof AudioContext === 'undefined') return;
  const context = new AudioContext();
  let frame = 0;
  let lastSound = 0;
  const close = () => {
    cancelAnimationFrame(frame);
    void context.close();
  };
  try {
    const analyser = context.createAnalyser();
    analyser.fftSize = 512;
    if ('getTracks' in input) context.createMediaStreamSource(input).connect(analyser);
    else context.createMediaElementSource(input).connect(analyser).connect(context.destination);
    const samples = new Float32Array(analyser.fftSize);
    const sample = (now: number) => {
      analyser.getFloatTimeDomainData(samples);
      const rms = Math.sqrt(samples.reduce((sum, x) => sum + x * x, 0) / samples.length);
      level(Math.min(1, rms * 9));
      if (rms > 0.025) lastSound = now;
      if (stop && lastSound && now - lastSound > 950) return stop();
      frame = requestAnimationFrame(sample);
    };
    frame = requestAnimationFrame(sample);
    return close;
  } catch (error) {
    close();
    throw error;
  }
}

type Capture = {
  listening: (stop: () => void) => void;
  recorded: () => void;
  text?: (text: string) => void;
  meter?: Meter;
  dictation?: boolean;
};

async function record(signal: AbortSignal, capture: Capture) {
  const stream = await openMicrophone();
  let close: (() => void) | undefined;
  try {
    signal.throwIfAborted();
    const mic = new MediaRecorder(stream);
    const chunks: Blob[] = [];
    const stop = () => {
      if (mic.state === 'recording') mic.stop();
    };
    if (capture.meter) close = monitor(stream, capture.meter, capture.dictation ? undefined : stop);
    await new Promise<void>((resolve, reject) => {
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
      mic.start();
      capture.listening(stop);
    });
    signal.throwIfAborted();
    if (!chunks.length) throw new Error('Empty recording');
    return new Blob(chunks, { type: mic.mimeType || chunks[0].type });
  } finally {
    stream.getTracks().forEach((track) => track.stop());
    close?.();
  }
}

function speechLocale(locale: string, language: string) {
  return ({ zh: 'zh-CN', en: 'en-US', ja: 'ja-JP', ko: 'ko-KR' } as Record<string, string>)[language] || locale;
}

export function captureVoice(signal: AbortSignal, capture: Capture) {
  const { locale, voiceProviderId, voiceSttModel, speechLanguage, localStt, speechProviderId } = useAppStore.getState();
  let retry = false;
  return withEngine(
    signal,
    async () => {
      const blob = await record(signal, capture);
      signal.throwIfAborted();
      capture.recorded();
      retry = true;
      const result = await api.transcribeAudio(blob, {
        language: speechLanguage === 'auto' ? undefined : speechLanguage || locale.slice(0, 2),
        ...(localStt ? { mode: 'local' } : speechProviderId ? { speechProviderId, mode: 'cloud' }
          : { model: voiceSttModel, providerId: voiceProviderId || undefined }),
      });
      signal.throwIfAborted();
      return result.text.trim();
    },
    async () => {
      if (retry) toast.info(getMessages(locale).voiceSession.repeat);
      const mic = startBrowserDictation(speechLocale(locale, speechLanguage), signal, capture.text, capture.dictation ?? !capture.meter);
      capture.listening(mic.stop);
      // Recognition owns its input; tap a separate stream only for the live meter.
      let done = false;
      let cleanup: (() => void) | undefined;
      if (capture.meter && typeof AudioContext !== 'undefined' && typeof navigator.mediaDevices?.getUserMedia === 'function') {
        const meter = capture.meter;
        void openMicrophone()
          .then((stream) => {
            const release = () => stream.getTracks().forEach((track) => track.stop());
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
    },
  );
}

export function speakVoice(text: string, signal: AbortSignal, ready?: () => void, meter?: Meter) {
  const { locale, voiceProviderId, voiceTtsModel, voiceTtsVoice, browserVoice, voiceSpeed, localTts, speechProviderId, speechLanguage } = useAppStore.getState();
  return withEngine(
    signal,
    async () => {
      const speech = await api.synthesizeSpeech({
        text,
        voice: voiceTtsVoice || undefined,
        ...(localTts ? { mode: 'local' } : speechProviderId ? { speechProviderId, mode: 'cloud' }
          : { model: voiceTtsModel, providerId: voiceProviderId || undefined }),
      });
      signal.throwIfAborted();
      const audio = new Audio();
      const url = URL.createObjectURL(speech);
      let close: (() => void) | undefined;
      try {
        if (meter) close = monitor(audio, meter);
        await new Promise<void>((resolve, reject) => {
          signal.addEventListener('abort', () => reject(signal.reason), { once: true });
          audio.onended = () => resolve();
          audio.onerror = reject;
          audio.src = url;
          audio.playbackRate = voiceSpeed;
          void audio.play().then(() => {
            if (!signal.aborted) ready?.();
          }, reject);
        });
      } finally {
        audio.onended = audio.onerror = null;
        audio.pause();
        audio.removeAttribute('src');
        URL.revokeObjectURL(url);
        close?.();
      }
    },
    () => {
      ready?.();
      return speakWithBrowserTts(text, speechLocale(locale, speechLanguage), signal, voiceSpeed, browserVoice);
    },
  );
}

export function SpeechRecovery({ onSwitch }: { onSwitch: () => void }) {
  const labels = getMessages(useAppStore(s => s.locale)).voiceSession;
  const browser = useAppStore(s => s.voiceEngine === 'browser');
  const settings = useAppStore(s => s.settingsOpen);
  return <>
    {!browser && <button onClick={() => {
      useAppStore.getState().setVoiceConfig({ voiceEngine: 'browser' });
      onSwitch();
    }}>{labels.switchBrowser}</button>}
    {!settings && <button onClick={() => useAppStore.getState().setSettingsOpen(true, 'voice')}>{labels.openSettings}</button>}
  </>;
}

export function VoiceSession({ threadId, onClose }: { threadId: string; onClose: () => void }) {
  const [state, dispatch] = useReducer(transition, { phase: 'idle' });
  const [leg, setLeg] = useState<'recognition' | 'playback'>('recognition');
  const [muted, setMuted] = useState(false);
  const [show, setShow] = useState(false);
  const [text, setText] = useState('');
  const [reply, setReply] = useState('');
  const wave = useRef<HTMLButtonElement>(null);
  const stop = useRef<() => void>(undefined);
  const current = useRef<AbortController | null>(null);
  const status = useAppStore((s) => s.threads[threadId]?.activeTurnStatus);
  const busy = !!status && status !== 'IDLE' && status !== 'FAILED';
  const t = getMessages(useAppStore((s) => s.locale));
  const labels = t.voiceSession;
  const settings = useAppStore((s) => s.settingsOpen);
  const listening = state.phase === 'listening';
  const speaking = state.phase === 'speaking';
  const capturing = listening || state.phase === 'connecting' || state.phase === 'transcribing';
  const meter = (level: number) => wave.current?.style.setProperty('--level', String(level));

  useLayoutEffect(
    () => () => {
      current.current?.abort();
      current.current = null;
    },
    [threadId],
  );
  useLayoutEffect(() => {
    if ((muted || settings || busy) && capturing) {
      current.current?.abort();
      current.current = null;
      dispatch('cancel');
    }
    if (muted || settings || busy || current.current || state.phase !== 'idle' || state.error)
      return;
    const run = new AbortController();
    current.current = run;
    const { signal } = run;
    dispatch('connect');
    void (async () => {
      let operation: VoiceOperation = 'capture';
      try {
        await Promise.resolve();
        signal.throwIfAborted();
        setLeg('recognition');
        meter(0);
        const input = await captureVoice(signal, {
          meter,
          text: setText,
          listening: (finish) => {
            stop.current = finish;
            dispatch(operation === 'audio' ? 'retry' : 'start');
            operation = 'capture';
          },
          recorded: () => {
            operation = 'audio';
            dispatch('recorded');
          },
        });
        signal.throwIfAborted();
        if (!input) throw new Error('Empty transcript');
        setText(input);
        setReply('');
        operation = 'submit';
        dispatch('transcribed');
        const response = await submitVoice(threadId, input, signal);
        signal.throwIfAborted();
        setLeg('playback');
        setReply(response);
        operation = 'audio';
        wave.current?.style.removeProperty('--level');
        await speakVoice(response, signal, () => dispatch('ready'), meter);
        if (!signal.aborted) dispatch('ended');
      } catch (error) {
        if (signal.aborted) return;
        if (operation === 'submit' && error instanceof DOMException && error.name === 'TimeoutError') {
          toast.info(useAppStore.getState().locale === 'zh-CN' ? '语音等待超时，任务仍在后台继续。' : 'Stopped waiting for speech. Your task can continue in the background.');
          setMuted(true);
          dispatch('cancel');
          setShow(true);
          return;
        }
        dispatch(voiceError(error, operation));
        setShow(true);
      } finally {
        if (current.current === run) current.current = null;
        run.abort();
      }
    })();
  }, [muted, settings, busy, state, threadId, capturing]);

  const statusText = state.error
    ? `${labels[leg]} · ${labels[state.error]}`
    : muted && state.phase === 'idle'
      ? labels.mute
      : labels[state.phase];
  return (
    <>
      <button
        ref={wave}
        className="voice-wave"
        title={listening ? labels.send : statusText}
        disabled={!listening && !state.error}
        onClick={() => (listening ? stop.current?.() : dispatch('cancel'))}
      >
        {listening || speaking ? (
          Array.from({ length: 14 }, (_, i) => {
            const distance = Math.abs(i - 6.5);
            return (
              <i
                key={i}
                style={{
                  height: `${30 - distance * 3.6}px`,
                  animationDelay: `${-distance * 0.15}s`,
                }}
              />
            );
          })
        ) : (
          <span className={muted || state.error ? '' : 'sliding'} />
        )}
      </button>
      <div className="voice-actions">
        <button
          title={t.settings.tabVoice}
          onClick={() => useAppStore.getState().setSettingsOpen(true, 'voice')}
        >
          <Settings />
        </button>
        <button title={labels.transcript} aria-expanded={show} onClick={() => setShow(!show)}>
          <MessageSquareText />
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
        <button title={labels.hangup} onClick={onClose}>
          <Phone className="rotate-[135deg] fill-current" />
        </button>
      </div>
      {show && (
        <div className="grok-dialog absolute inset-x-0 top-14 max-h-[50vh] overflow-auto rounded-2xl bg-[#1c1c1c] p-4 text-sm break-words shadow-xl ring-1 ring-white/10">
          <p role="status" className="text-white/60">
            {statusText}
          </p>
          {text && <p className="mt-2">{text}</p>}
          {reply && <p className="mt-2 text-white/80">{reply}</p>}
          {state.error && (
            <div className="mt-3 flex flex-wrap gap-3 text-left text-xs underline">
              <button onClick={() => dispatch('cancel')}>{labels.start}</button>
              <SpeechRecovery onSwitch={() => dispatch('cancel')} />
            </div>
          )}
        </div>
      )}
    </>
  );
}

async function openMicrophone() {
  const id = useAppStore.getState().preferredMicrophoneId;
  // An ideal constraint lets the browser fall back if a device is unplugged.
  return navigator.mediaDevices.getUserMedia({ audio: id ? { deviceId: { ideal: id } } : true });
}
