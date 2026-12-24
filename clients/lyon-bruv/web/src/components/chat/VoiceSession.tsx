import { useLayoutEffect, useReducer, useRef } from 'react';
import { Mic, Square, X } from 'lucide-react';
import { api, APIError } from '../../api/client';
import type { Bot } from '../../api/types';
import { getMessages } from '../../i18n';
import { useAppStore, type ThreadProjection } from '../../state/store';
import { AssistantAvatar, botDisplayName } from '../common/Avatar';

export type VoiceState = {
  phase: 'idle' | 'listening' | 'transcribing' | 'thinking' | 'speaking';
  error?: 'denied' | 'unavailable' | 'failed';
};
type VoiceEvent =
  'start' | 'recorded' | 'transcribed' | 'ready' | 'ended' | 'cancel' | NonNullable<VoiceState['error']>;

export function transition(state: VoiceState, event: VoiceEvent): VoiceState {
  if (event === 'cancel') return { phase: 'idle' };
  if (event === 'denied' || event === 'unavailable' || event === 'failed')
    return { phase: 'idle', error: event };
  if (state.phase === 'idle' && event === 'start') return { phase: 'listening' };
  if (state.phase === 'listening' && event === 'recorded') return { phase: 'transcribing' };
  if (state.phase === 'transcribing' && event === 'transcribed') return { phase: 'thinking' };
  if (state.phase === 'thinking' && event === 'ready') return { phase: 'speaking' };
  if (state.phase === 'speaking' && event === 'ended') return { phase: 'idle' };
  return state;
}

type VoiceOperation = 'capture' | 'audio' | 'submit' | 'playback';

export function voiceError(error: unknown, operation: VoiceOperation): NonNullable<VoiceState['error']> {
  if (operation === 'audio' && error instanceof APIError && error.status === 503) return 'unavailable';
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
    const finish = (text?: string | null) => {
      unsubscribe();
      clearTimeout(timeout);
      signal.removeEventListener('abort', cancel);
      if (text) resolve(text);
      else reject(new Error('No completed reply'));
    };
    const cancel = () => finish();
    const check = () => {
      const text = finalReply(useAppStore.getState().threads[threadId], id);
      if (text !== undefined) finish(text);
    };
    const timeout = setTimeout(cancel, 180000);
    const unsubscribe = useAppStore.subscribe(check);
    signal.addEventListener('abort', cancel);
    check();
  });
}

function release(stream: MediaStream) {
  stream.getTracks().forEach((track) => track.stop());
}

export function VoiceSession({
  bot,
  threadId,
  onClose,
}: {
  bot: Bot;
  threadId: string;
  onClose: () => void;
}) {
  const [state, dispatch] = useReducer(transition, { phase: 'idle' });
  const dialog = useRef<HTMLDialogElement>(null);
  const current = useRef<AbortController | null>(null);
  const recorder = useRef<MediaRecorder | null>(null);
  const t = getMessages(useAppStore((s) => s.locale));
  const labels = t.voiceSession;
  const status = useAppStore((s) => s.threads[threadId]?.activeTurnStatus);
  const busy = status && status !== 'IDLE' && status !== 'FAILED';

  useLayoutEffect(() => {
    const element = dialog.current!;
    element.showModal();
    return () => {
      current.current?.abort();
      element.close();
    };
  }, [threadId, bot.bot_id]);

  const start = async () => {
    if (current.current || busy) return;
    const run = new AbortController();
    current.current = run;
    const { signal } = run;
    const { voiceSttModel, voiceTtsModel, voiceTtsVoice, voiceProviderId } = useAppStore.getState();
    const providerId = voiceProviderId || undefined;
    let operation: VoiceOperation = 'capture';
    const finish = (event: VoiceEvent) => {
      if (signal.aborted) return;
      run.abort();
      recorder.current = null;
      current.current = null;
      dispatch(event);
    };
    dispatch('start');
    try {
      const stream = await navigator.mediaDevices.getUserMedia({ audio: true });
      if (signal.aborted) return release(stream);
      const stopTracks = () => release(stream);
      signal.addEventListener('abort', stopTracks);
      const mic = new MediaRecorder(stream);
      recorder.current = mic;
      const chunks: Blob[] = [];
      await new Promise<void>((resolve, reject) => {
        signal.addEventListener(
          'abort',
          () => {
            if (mic.state !== 'inactive') mic.stop();
            reject(signal.reason);
          },
          { once: true },
        );
        mic.ondataavailable = (e) => {
          if (e.data.size) chunks.push(e.data);
        };
        mic.onerror = reject;
        mic.onstop = () => resolve();
        mic.start();
      });
      signal.throwIfAborted();
      stopTracks();
      signal.removeEventListener('abort', stopTracks);
      recorder.current = null;
      if (!chunks.length) return finish('failed');
      dispatch('recorded');
      operation = 'audio';
      const recording = new Blob(chunks, { type: mic.mimeType || chunks[0].type });
      const { text } = await api.transcribeAudio(recording, { model: voiceSttModel, providerId });
      signal.throwIfAborted();
      if (!text.trim()) return finish('failed');
      operation = 'submit';
      dispatch('transcribed');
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
      if (signal.aborted) return interrupt();
      signal.addEventListener('abort', interrupt);
      const reply = await waitForReply(threadId, turn_id, signal);
      signal.removeEventListener('abort', interrupt);
      signal.throwIfAborted();
      operation = 'audio';
      const speech = await api.synthesizeSpeech({
        text: reply,
        model: voiceTtsModel,
        voice: voiceTtsVoice,
        providerId,
      });
      signal.throwIfAborted();
      operation = 'playback';
      const audio = new Audio();
      const url = URL.createObjectURL(speech);
      signal.addEventListener('abort', () => {
        audio.onended = audio.onerror = null;
        audio.pause();
        audio.removeAttribute('src');
        URL.revokeObjectURL(url);
      });
      audio.onended = () => finish('ended');
      audio.onerror = () => finish('failed');
      audio.src = url;
      await audio.play();
      if (!signal.aborted) dispatch('ready');
    } catch (error) {
      finish(voiceError(error, operation));
    }
  };

  const cancel = () => {
    current.current?.abort();
    recorder.current = null;
    current.current = null;
    dispatch('cancel');
  };
  const idle = state.phase === 'idle';
  const listening = state.phase === 'listening';
  return (
    <dialog
      ref={dialog}
      aria-label={labels.title}
      onCancel={onClose}
      onClick={onClose}
      className="fixed inset-0 m-auto w-full max-w-sm overflow-visible bg-transparent p-4 backdrop:bg-black/45"
    >
      <div
        onClick={(e) => e.stopPropagation()}
        className="relative flex w-full max-w-sm flex-col items-center gap-4 rounded-[20px] bg-white p-8 text-center text-sm text-[var(--text-primary)] ring-1 ring-black/10 dark:bg-[#1C1C1C] dark:ring-white/[0.08]"
      >
        <button
          autoFocus
          aria-label={t.common.close}
          onClick={onClose}
          className="absolute top-4 right-4 p-1"
        >
          <X size={18} />
        </button>
        <AssistantAvatar bot={bot} size="xl" working={!idle} />
        <h2 className="font-semibold">
          {botDisplayName(bot)} · {labels.title}
        </h2>
        <p role="status" className="text-[var(--text-secondary)]">
          {labels[state.error ?? state.phase]}
        </p>
        {state.error === 'unavailable' && (
          <button
            className="underline"
            onClick={() => {
              onClose();
              useAppStore.getState().setSettingsOpen(true, 'models');
            }}
          >
            {t.settings.tabModels}
          </button>
        )}
        {listening && (
          <button
            className="rounded-full bg-[var(--bot-bubble-bg)] px-5 py-2 text-white"
            onClick={() => {
              if (recorder.current?.state === 'recording') recorder.current.stop();
            }}
          >
            {labels.send}
          </button>
        )}
        <button
          disabled={!!(idle && busy)}
          onClick={idle ? start : cancel}
          className="flex items-center gap-2 rounded-full bg-[var(--bg-active)] px-5 py-2 disabled:opacity-50"
        >
          {idle ? <Mic size={16} /> : <Square size={14} />}
          {idle ? labels.start : listening ? t.common.cancel : t.chat.stop}
        </button>
      </div>
    </dialog>
  );
}
