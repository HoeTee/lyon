import { Blob, mentionQueryAt, tokenStyle, type Mention } from './mentions';
import { rebaseTokens, serializeDraft, shiftTokens } from './mentionDraft';
import React, { useEffect, useLayoutEffect, useRef, useState } from 'react';
import { ArrowUp, Plus, X, Crosshair, Paperclip, CircleDot, Loader2, AudioLines, Mic, Square } from 'lucide-react';
import { stopOutput, unlockAudio } from '../../utils/audioOutput';
import { isDictating, setDictating } from '../../utils/localDictation';
import { DictationDraft, type Selection } from '../../utils/dictationDraft';
import { toast } from 'sonner';
import { uuidv7 } from '../../api/uuidv7';
import { api } from '../../api/client';
import type { Bot, PointContext } from '../../api/types';
import { isDesktop, pickPoint, pointFile, type PointSelection } from '../../bridge/desktop';
import { botAppearance } from '../../utils/botAppearance';
import { type ChatArtifactRef, reserveCaptures, updateCaptures, setReplyTarget, submitChatTurn, useAppStore } from '../../state/store';
import { formatMsg, getMessages } from '../../i18n';
import { botDisplayName } from '../common/Avatar';
import { usePopover } from '../common/usePopover';
import { captureVoice, SpeechRecovery, voiceError } from './VoiceSession';
import { MentionPopover, type MentionOption } from './MentionPopover';
import { CaptureBadge, CropOverlay, captureFile, freezeScreen, voicePreview } from './PointAndChat';

interface UploadedAttachment extends ChatArtifactRef {
  file: File;
}

type Run = {
  controller: AbortController;
  draft: DictationDraft;
  replaced: Mention[];
  held: boolean;
  timer?: ReturnType<typeof setTimeout>;
  stop?: () => void;
  intent?: 'send' | 'keep';
  deferred?: () => void;
};

function Thumbnail({ file }: { file: File }) {
  const [url, setUrl] = useState('');
  useEffect(() => {
    const preview = URL.createObjectURL(file);
    setUrl(preview);
    return () => URL.revokeObjectURL(preview);
  }, [file]);
  return url ? <img src={url} alt="" className="size-8 rounded-md object-cover" /> : null;
}

export function Composer({
  bot,
  threadId,
  activeTurnId,
  activeTurnRevision,
  activeTurnStatus,
  onOpenVoiceSession,
  voiceSessionOpen,
  voiceCallId,
  desktopPick,
  onSent,
}: {
  bot: Bot;
  threadId: string;
  activeTurnId: string | null;
  activeTurnRevision: number;
  activeTurnStatus: 'IDLE' | 'QUEUED' | 'RUNNING' | 'WAITING' | 'PAUSED' | 'FAILED';
  onOpenVoiceSession: () => void;
  voiceSessionOpen: boolean;
  voiceCallId?: string;
  desktopPick?: { selection: PointSelection; consume: () => void };
  onSent?: () => void;
}) {
  const [text, setText] = useState('');
  const [uploading, setUploading] = useState(false);
  const [recording, setRecording] = useState(false);
  const [transcribing, setTranscribing] = useState(false);
  const [uploads, setUploads] = useState<UploadedAttachment[]>([]);
  const captures = useAppStore(s => s.threads?.[threadId]?.captures);
  const pending = captures?.filter(f => f.pending && !f.callId) ?? [];
  const attachments = [...uploads, ...pending];
  const [frame, setFrame] = useState<{ image: HTMLCanvasElement; callId?: string } | null>();
  const capture = useRef<AbortController | null>(null);
  const dictation = useRef<Run | null>(null);
  const draft = useRef('');
  const upload = useRef<symbol | null>(null);
  const composing = useRef(false);
  const restore = useRef<Selection | null>(null);
  const before = useRef<Selection | undefined>(undefined);
  const menu = usePopover();
  const level = useRef<HTMLSpanElement>(null);
  const [diagnostic, setDiagnostic] = useState('');
  const [seconds, setSeconds] = useState(0);

  // @ mention state
  const [mentionOpen, setMentionOpen] = useState(false);
  const [mentionQuery, setMentionQuery] = useState('');
  const [mentionStart, setMentionStart] = useState(-1);
  const [mentionIndex, setMentionIndex] = useState(0);
  const tokens = useRef<Mention[]>([]);
  const mirror = useRef<HTMLDivElement>(null);
  const [anchor, setAnchor] = useState<HTMLSpanElement | null>(null);
  const mentionOptionsRef = useRef<MentionOption[]>([]);

  const textareaRef = useRef<HTMLTextAreaElement | null>(null);
  const fileInputRef = useRef<HTMLInputElement | null>(null);
  const containerRef = useRef<HTMLDivElement | null>(null);

  const session = useAppStore((s) => s.session);
  const selectedModelOverride = useAppStore((s) => s.selectedModelOverride);
  const reasoningEffort = useAppStore((s) => s.reasoningEffort);
  const spellCheck = useAppStore(s => s.spellCheck);
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);
  const reply = useAppStore(s => s.threads?.[threadId]?.replyTarget);
  useEffect(() => { if (reply) textareaRef.current?.focus({ preventScroll: true }); }, [reply]);
  const zh = locale === 'zh-CN';

  function selection(): Selection {
    const el = textareaRef.current;
    return restore.current ?? { start: el?.selectionStart ?? draft.current.length,
      end: el?.selectionEnd ?? draft.current.length, direction: el?.selectionDirection };
  }

  function edit(value: string, caret = value.length, previous?: Selection) {
    const run = dictation.current;
    run?.draft.edit(value, caret, previous);
    if (run?.intent === 'send') run.intent = 'keep';
    restore.current = null;
    tokens.current = rebaseTokens(tokens.current, draft.current, value, caret);
    draft.current = value;
    setText(value);
  }

  function renderSpeech(run: Run, caret: Selection) {
    if (draft.current === run.draft.value) return;
    restore.current = caret;
    tokens.current = rebaseTokens(tokens.current, draft.current, run.draft.value, caret.start);
    const start = run.draft.originalStart;
    if (start !== undefined && run.replaced.length) {
      tokens.current.push(...shiftTokens(run.replaced, start));
      tokens.current.sort((a, b) => a.start - b.start);
    }
    draft.current = run.draft.value;
    setText(draft.current);
  }

  function release(run: Run) {
    clearTimeout(run.timer);
    dictation.current = null;
    setDictating(false);
    run.controller.abort();
    setRecording(false);
    setTranscribing(false);
  }

  function cancel() {
    const run = dictation.current;
    if (!run) return;
    renderSpeech(run, run.draft.cancel(selection()));
    release(run);
  }

  useLayoutEffect(() => {
    edit('');
    setUploads([]);
    setUploading(false);
    setDiagnostic('');
    composing.current = false;
    setFrame(undefined);
    return () => { upload.current = null; capture.current?.abort(); capture.current = null; };
  }, [threadId, session?.session_id]);

  useLayoutEffect(() => {
    setRecording(false);
    setTranscribing(false);
    return () => {
      if (dictation.current) release(dictation.current);
    };
  }, [voiceSessionOpen, threadId]);

  useEffect(() => {
    if (!recording) return;
    const start = Date.now();
    const timer = setInterval(() => setSeconds(Math.floor((Date.now() - start) / 1000)), 1000);
    return () => clearInterval(timer);
  }, [recording]);

  const isRunning =
    activeTurnStatus === 'RUNNING' ||
    activeTurnStatus === 'QUEUED' ||
    activeTurnStatus === 'WAITING' ||
    activeTurnStatus === 'PAUSED';

  useLayoutEffect(() => {
    const el = textareaRef.current;
    if (!el) return;
    el.style.height = 'auto';
    el.style.height = `${Math.min(el.scrollHeight, 180)}px`;
    if (mirror.current) mirror.current.scrollTop = el.scrollTop;
    if (restore.current) {
      const { start, end, direction } = restore.current;
      el.setSelectionRange(start, end, direction);
      restore.current = null;
    }
  }, [text, recording, reply]);

  const updateMentionState = (val: string, caret: number) => {
    const match = !composing.current && mentionQueryAt(val, caret);
    if (match) {
      setMentionOpen(true);
      setMentionQuery(match.query);
      setMentionStart(match.start);
      setMentionIndex(0);
    } else {
      setMentionOpen(false);
      setMentionQuery('');
      setMentionStart(-1);
    }
  };

  const handleSelectMention = (opt: MentionOption) => {
    const el = textareaRef.current;
    const caret = el?.selectionStart ?? text.length;
    const start = mentionStart >= 0 ? mentionStart : text.lastIndexOf('@');
    if (start >= 0) {
      const insert = opt.bot ? `\u2003${opt.label} ` : opt.insertText;
      const next = text.slice(0, start) + insert + text.slice(caret);
      edit(next, start + insert.length, { start, end: caret });
      if (opt.bot) {
        tokens.current.push({ start, end: start + insert.length - 1, bot: opt.bot });
        tokens.current.sort((a,b) => a.start - b.start);
      }
      setMentionOpen(false);
      setMentionStart(-1);
      const pos = start + insert.length;
      restore.current = { start: pos, end: pos };
      el?.focus();
    }
  };

  const target = JSON.stringify([threadId, activeTurnId, activeTurnRevision, activeTurnStatus, attachments.map(a => a.artifactId)]);
  const latest = useRef({ target, submit: handleSubmit, threadId, attachments });
  useLayoutEffect(() => { latest.current = { target, submit: handleSubmit, threadId, attachments }; });

  function deadline(run: Run, ms: number) {
    clearTimeout(run.timer);
    run.timer = setTimeout(() => {
      if (dictation.current !== run) return;
      release(run);
      setDiagnostic(t.chat.dictationFailed);
    }, ms);
  }

  function draining(run: Run) {
    run.intent ??= 'keep';
    run.stop = undefined;
    setRecording(false);
    setTranscribing(true);
    deadline(run, 30000);
  }

  function finish(intent: 'send' | 'keep') {
    const run = dictation.current;
    if (!run || run.intent) return;
    if (!run.stop) return cancel();
    const stop = run.stop;
    run.intent = intent;
    draining(run);
    try { stop(); } catch {
      release(run);
      setDiagnostic(t.chat.dictationFailed);
    }
  }

  const startVoice = async (held: boolean) => {
    if (isDictating() || voiceSessionOpen || upload.current || composing.current) return;
    const range = selection();
    const selected = tokens.current.filter(t => t.start >= range.start && t.end <= range.end);
    const run: Run = { controller: new AbortController(), draft: new DictationDraft(draft.current, range), held,
      replaced: shiftTokens(selected, -range.start) };
    dictation.current = run;
    setDictating(true);
    setDiagnostic('');
    menu.setOpen(false);
    setMentionOpen(false);
    setTranscribing(true);
    textareaRef.current?.focus({ preventScroll: true });
    deadline(run, 20000);
    try {
      stopOutput();
      unlockAudio();
      const transcript = await captureVoice(run.controller.signal, {
        dictation: true,
        meter: value => {
          if (dictation.current === run) level.current?.style.setProperty('--level', String(value));
        },
        text: (snapshot, final = false, stable) => {
          if (dictation.current !== run) return;
          const apply = () => {
            const caret = stable ? run.draft.apply(stable, true, selection()) : selection();
            renderSpeech(run, run.draft.apply(snapshot, final, caret));
          };
          if (composing.current) run.deferred = apply;
          else apply();
        },
        listening: (stop) => {
          if (dictation.current !== run || run.intent) return;
          run.stop = stop;
          deadline(run, 610000);
          setSeconds(0);
          setTranscribing(false);
          setRecording(true);
        },
        recorded: () => {
          if (dictation.current === run) draining(run);
        },
      });
      if (dictation.current !== run) return;
      if (!transcript.trim()) throw new DOMException('No speech', 'NoSpeechError');
      draining(run);
      const complete = () => {
        renderSpeech(run, run.draft.apply(transcript, true, selection()));
        release(run);
        if (run.intent === 'send' && latest.current.target === target) void latest.current.submit(run.draft.value);
      };
      if (composing.current) run.deferred = complete;
      else complete();
    } catch (error) {
      if (dictation.current !== run) return;
      release(run);
      setDiagnostic(error instanceof DOMException && error.name === 'NotSupportedError'
        ? t.chat.voiceUnsupported : error instanceof DOMException && ['NoSpeechError', 'TimeoutError'].includes(error.name)
          ? t.chat.dictationFailed : t.voiceSession[voiceError(error, error instanceof DOMException ? 'capture' : 'audio')]);
    }
  };

  useEffect(() => {
    const down = (e: KeyboardEvent) => {
      if (e.defaultPrevented || e.isComposing || composing.current || e.keyCode === 229) return;
      const el = e.target instanceof Element ? e.target : document.activeElement;
      if (el?.closest('[role="dialog"],dialog,[contenteditable],input,select') ||
        (el?.matches('textarea') && el !== textareaRef.current) || document.querySelector('[aria-modal="true"],dialog[open]')) return;
      if (e.key === 'Escape' && dictation.current) {
        e.preventDefault();
        cancel();
      }
      if (!e.ctrlKey || e.shiftKey || e.altKey || e.metaKey || e.key.toLowerCase() !== 'd') return;
      if (dictation.current?.held) return e.preventDefault();
      if (e.repeat || isDictating() || voiceSessionOpen || uploading) return;
      e.preventDefault();
      void startVoice(true);
    };
    const up = (e: KeyboardEvent) => {
      if (dictation.current?.held && (e.key === 'Control' || e.key.toLowerCase() === 'd')) finish('keep');
    };
    const blur = () => { if (dictation.current?.held || dictation.current?.stop) finish('keep'); };
    const visibility = () => { if (document.hidden) blur(); };
    window.addEventListener('keydown', down);
    window.addEventListener('keyup', up);
    window.addEventListener('blur', blur);
    document.addEventListener('visibilitychange', visibility);
    return () => {
      window.removeEventListener('keydown', down);
      window.removeEventListener('keyup', up);
      window.removeEventListener('blur', blur);
      document.removeEventListener('visibilitychange', visibility);
    };
  });

  function closeCapture() {
    capture.current?.abort();
    capture.current = null;
    setFrame(undefined);
    setUploading(false);
    textareaRef.current?.focus();
  }

  useEffect(() => {
    if (!desktopPick || uploading || recording || transcribing) return;
    desktopPick.consume();
    try {
      const { file, context, selectionId } = pointFile(desktopPick.selection);
      void stageFiles(Promise.resolve(file), context, voiceCallId, selectionId);
    } catch { toast.error(t.chat.uploadFailed); }
  }, [desktopPick, uploading, recording, transcribing]);

  async function pointAndChat() {
    menu.setOpen(false);
    if (capture.current || upload.current || dictation.current) return;
    if (!isDesktop() && !navigator.mediaDevices?.getDisplayMedia) {
      toast.error(zh ? '屏幕捕获需要 HTTPS 和现代桌面浏览器。' : 'Screen capture requires HTTPS and a modern desktop browser.');
      textareaRef.current?.focus();
      return;
    }
    const run = new AbortController();
    capture.current = run;
    setFrame(null);
    setUploading(true);
    window.addEventListener('keydown', e => {
      if (e.key !== 'Escape') return;
      e.preventDefault();
      e.stopPropagation();
      closeCapture();
    }, { capture: true, signal: run.signal });
    try {
      if (isDesktop()) {
        const { accentMode, threads } = useAppStore.getState();
        const callId = threads[threadId]?.activeVoiceCallId ?? voiceCallId;
        const result = await pickPoint({ requestId: uuidv7(), entry: callId ? 'voice' : 'composer',
          conversationId: threadId, voiceSessionId: callId,
          accentColor: accentMode === 'bot_color' ? botAppearance(bot).accent : accentMode }, run.signal);
        if (run.signal.aborted) return;
        closeCapture();
        await stageFiles(Promise.resolve(result.file), result.context, callId, result.selectionId);
        return;
      }
      const image = await freezeScreen(run.signal);
      if (!run.signal.aborted) setFrame({ image, callId: voiceCallId });
    } catch (error) {
      if (run.signal.aborted) return;
      closeCapture();
      if (!(error instanceof DOMException && ['AbortError', 'NotAllowedError'].includes(error.name))) {
        toast.error(zh ? '无法捕获屏幕' : 'Could not capture the screen');
      }
    }
  }

  const stageFiles = async (files: File[] | Promise<File>, context?: PointContext, callId?: string, selectionId?: string) => {
    if (dictation.current || upload.current || capture.current || (Array.isArray(files) && !files.length)) return;
    const id = Symbol();
    upload.current = id;
    setUploading(true);
    try {
      for (const file of Array.isArray(files) ? files : [await files]) {
        if (upload.current !== id || !textareaRef.current) break;
        const thread = useAppStore.getState().threads[threadId];
        if (selectionId && thread?.captures?.some(f => f.selectionId === selectionId)) return;
        const voice = context && (callId ?? thread?.activeVoiceCallId);
        if (voice && voice !== thread?.activeVoiceCallId) return;
        const [artifactId, voiceImage] = await Promise.all([
          context ? api.uploadArtifact(file, session?.session_id || bot.session_id, context) : api.uploadFile(file, session?.session_id),
          voice ? voicePreview(file).catch(() => undefined) : undefined,
        ]);
        if (upload.current !== id) return;
        const ref = { artifactId, filename: file.name, mimeType: file.type, sizeBytes: file.size };
        if (context) {
          if (voice && useAppStore.getState().threads[threadId]?.activeVoiceCallId !== voice) return;
          updateCaptures(threadId, prev => [...prev, { ...ref, source: 'point_and_chat', pending: true,
            selectionId: selectionId ?? uuidv7(), windowTitle: context.window_title, appName: context.app_name,
            controlType: context.control_type, voiceImage, createdAt: new Date().toISOString(), callId: voice }]);
        } else setUploads(prev => [...prev, { ...ref, file }]);
      }
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.chat.uploadFailed);
    } finally {
      if (upload.current === id) {
        upload.current = null;
        setUploading(false);
      }
    }
  };

  async function steer(text: string) {
    const requestId = uuidv7();
    const state = useAppStore.getState();
    const thread = state.threads[threadId];
    if (!activeTurnId || (thread && ['IDLE', 'FAILED'].includes(thread.activeTurnStatus))) {
      return submitChatTurn(threadId, { text, requestId });
    }
    const current = () => useAppStore.getState().threads[threadId];
    const pending = () => current()?.messages.some(m => m.optimistic && m.request_id === requestId);
    const removePending = () => useAppStore.setState(({ threads }) => {
      const thread = threads[threadId];
      const messages = thread.messages.filter(m => !m.optimistic || m.request_id !== requestId);
      return { threads: { ...threads, [threadId]: { ...thread, messages } } };
    });
    state.appendOptimisticUserMessage(threadId, text, activeTurnId, undefined, undefined, { id: requestId, preserveTurn: true });
    try {
      const receipt = await api.controlTurn(threadId, activeTurnId, {
        kind: 'STEER', text, requestId, expectedRevision: activeTurnRevision || undefined,
      });
      if (receipt && useAppStore.getState().sessionEpoch === state.sessionEpoch) state.reconcileControl(threadId, activeTurnId, receipt);
    } catch (error) {
      if (!pending()) return;
      try {
        if ((error as { status?: number }).status !== 409) throw error;
        if (current().activeTurnId === activeTurnId) {
          const snap = await api.getThreadSnapshot(threadId);
          if (!pending()) return;
          if (snap.messages?.some(m => m.role === 'user' && (m.client_request_id || m.request_id) === requestId)) {
            state.hydrateThreadHistory(threadId, snap.messages, current().nextBeforeSeq);
            return;
          }
          if (current().activeTurnId === activeTurnId && (!snap.turn_id || snap.turn_id === activeTurnId)) {
            if (['RUNNING', 'QUEUED', 'WAITING', 'PAUSED'].includes(snap.turn_status || snap.status)) {
              state.reconcileControl(threadId, activeTurnId, snap);
              throw error;
            }
            // Recover the final reply before the terminal cursor skips its SSE frame.
            const page = await api.getThreadHistory(threadId, { limit: 60 });
            if (!pending()) return;
            const items = snap.messages ? [...snap.messages, ...page.items] : page.items;
            state.hydrateThreadHistory(threadId, items, page.next_before_seq, false, snap.applied_seq);
            if (current().activeTurnId === activeTurnId) state.applyThreadSnapshot(threadId, snap);
            if (!pending()) return;
          }
        }
      } finally {
        if (pending()) removePending();
      }
      await submitChatTurn(threadId, { text, requestId });
    }
  }

  async function handleSubmit(finalized?: string) {
    if (dictation.current) return finish('send');
    const value = finalized ?? draft.current;
    const serialized = serializeDraft(value, tokens.current, useAppStore.getState().bots ?? [], bot.bot_id);
    const content = finalized === undefined ? serialized.text.trim() : serialized.text;
    if (!content.trim() && (finalized !== undefined || attachments.length === 0)) return;
    if (upload.current || capture.current) return;

    const plainSteer = isRunning && !reply && !attachments.length && !serialized.mentions.length;
    const sentTokens = tokens.current;
    const epoch = useAppStore.getState().sessionEpoch;
    setMentionOpen(false);
    edit('');
    if (uploads.length) setUploads([]);
    const requestId = pending.length ? uuidv7() : undefined;
    const reservation = requestId ? reserveCaptures(threadId, requestId, f => pending.includes(f)) : undefined;
    const sent = [...uploads, ...pending.filter(f => reservation?.ids.includes(f.artifactId))];
    if (reply) setReplyTarget(threadId);
    try {
      if (plainSteer) {
        await steer(content);
      } else {
        // Control accepts text only. Queue rich messages intact through SUBMIT.
        // Standalone voice lines have no durable chat message ID for reply_to.
        const quote = reply && !reply.messageId ? `> ${reply.excerpt}\n\n` : '';
        const options: Record<string, unknown> = {};
        if (serialized.mentions.length) {
          const shift = serialized.text.indexOf(content) - quote.length;
          options.mentions = serialized.mentions.map(m => ({ ...m, start: m.start - shift, end: m.end - shift }));
        }
        if (selectedModelOverride) options.model = selectedModelOverride;
        if (reasoningEffort !== 'medium') options.reasoning_effort = reasoningEffort;
        await submitChatTurn(threadId, {
          ...(requestId && { requestId }),
          text: quote + (content || sent.map(a => `[${a.filename}]`).join(' ')),
          ...(reply?.messageId && { reply_to: { message_id: reply.messageId, excerpt: reply.excerpt } }),
          attachmentArtifactIds: sent.map(a => a.artifactId),
          options,
        }, sent.map(({ artifactId, filename, mimeType, sizeBytes, source }) => ({
          artifactId, filename, mimeType, sizeBytes, source,
        })));
      }
      onSent?.();
    } catch (err) {
      if (epoch !== useAppStore.getState().sessionEpoch) return;
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
      reservation?.restore(err);
      const currentReply = useAppStore.getState().threads[threadId]?.replyTarget;
      if (latest.current.threadId !== threadId || currentReply ||
          (reply && (draft.current || latest.current.attachments.length || upload.current))) return;
      const prefix = draft.current ? `${value}\n` : value;
      edit(prefix + draft.current, prefix.length);
      tokens.current = [...sentTokens, ...tokens.current];
      if (uploads.length) setUploads(files => [...uploads, ...files]);
      if (reply) setReplyTarget(threadId, reply);
    }
  };

  const handleKeyDown = (e: React.KeyboardEvent<HTMLTextAreaElement>) => {
    if (composing.current || e.nativeEvent.isComposing || e.keyCode === 229) return;
    const el = e.currentTarget;
    if (el.selectionStart === el.selectionEnd && !e.shiftKey && !e.ctrlKey && !e.metaKey &&
        ['ArrowLeft', 'ArrowRight', 'Backspace', 'Delete'].includes(e.key)) {
      const left = e.key === 'ArrowLeft' || e.key === 'Backspace';
      const token = tokens.current.find(t => (left ? t.end : t.start) === el.selectionStart);
      if (token) {
        e.preventDefault();
        setMentionOpen(false);
        if (e.key.startsWith('Arrow')) {
          const pos = left ? token.start : token.end;
          el.setSelectionRange(pos, pos);
        } else {
          edit(text.slice(0, token.start) + text.slice(token.end), token.start, token);
          restore.current = { start: token.start, end: token.start };
        }
        return;
      }
    }
    if (mentionOpen) {
      const opts = mentionOptionsRef.current;
      if (e.key === 'ArrowDown' && opts.length > 0) {
        e.preventDefault();
        setMentionIndex((i) => (i + 1) % opts.length);
        return;
      }
      if (e.key === 'ArrowUp' && opts.length > 0) {
        e.preventDefault();
        setMentionIndex((i) => (i - 1 + opts.length) % opts.length);
        return;
      }
      if (e.key === 'Enter' && !e.shiftKey && opts.length > 0) {
        e.preventDefault();
        const picked = opts[mentionIndex] || opts[0];
        if (picked) handleSelectMention(picked);
        return;
      }
      if (e.key === 'Escape') {
        e.preventDefault();
        setMentionOpen(false);
        return;
      }
    }

    if (e.key === 'Enter' && !e.shiftKey && (!useAppStore.getState().requireCtrlEnter || e.ctrlKey)) {
      e.preventDefault();
      if (!e.repeat && !transcribing) void handleSubmit();
    }
  };

  const hasInput = Boolean(text.trim()) || attachments.length > 0 || recording || transcribing;
  const actionTitle = !hasInput ? t.chat.startVoiceChat : t.chat.send;
  const icon = (visible: boolean) => `absolute transition-[opacity,scale] duration-100 ease-out motion-reduce:transition-none ${visible ? 'opacity-100 scale-100' : 'opacity-0 scale-70'}`;
  const circle = 'group relative grid size-[31px] pointer-coarse:size-11 shrink-0 place-items-center rounded-full disabled:opacity-50';
  const iconButton = `${circle} bg-[#272727] text-[#9c9c9c] hover:text-white`;
  const accentButton = `${circle} bg-[var(--bot-accent)] text-white hover:brightness-110`;
  const tip = 'pointer-events-none absolute right-0 bottom-full z-20 mb-2 hidden whitespace-nowrap rounded-lg bg-neutral-800 px-2 py-1 text-xs text-white shadow-lg group-hover:block group-focus-visible:block';

  return (
    <div
      ref={containerRef}
      className="grok-chat-column grok-composer relative pb-safe shrink-0"
      onDragOver={(e) => {
        if (e.dataTransfer.types.includes('Files')) e.preventDefault();
      }}
      onDrop={(e) => {
        if (!e.dataTransfer.files.length) return;
        e.preventDefault();
        void stageFiles(Array.from(e.dataTransfer.files));
      }}
      onPaste={(e) => {
        const images = Array.from(e.clipboardData.files).filter((file) =>
          file.type.startsWith('image/'),
        );
        if (!images.length) return;
        e.preventDefault();
        void stageFiles(images);
      }}
    >
      {frame === null && <span hidden data-popover />}
      {frame && <CropOverlay frame={frame.image} zh={zh} cancel={closeCapture} confirm={region => {
        closeCapture();
        void stageFiles(captureFile(frame.image, region), { app_name: 'Browser', selection_mode: region.snap ? 'snap' : 'rectangle' }, frame.callId);
      }} />}
      {diagnostic && <div className="mb-2 rounded-xl bg-[var(--bg-subtle)] p-3 text-sm" role="alert">
        <button className="float-right" title={t.common.close} onClick={() => setDiagnostic('')}><X size={15} /></button>
        {t.voiceSession.recognition} · {diagnostic}
        <div className="mt-2 flex flex-wrap gap-3 text-xs underline"><SpeechRecovery onSwitch={() => setDiagnostic('')} /></div>
      </div>}
      <MentionPopover
        currentId={bot.bot_id}
        anchorEl={anchor}
        query={mentionQuery}
        open={mentionOpen}
        activeIndex={mentionIndex}
        onSelect={handleSelectMention}
        onOptionsChange={(opts) => {
          mentionOptionsRef.current = opts;
        }}
      />

      {attachments.length > 0 && (
        <div className="mb-1.5 flex max-h-28 flex-wrap overflow-y-auto gap-1.5 px-2 pt-1">
          {attachments.map((att) => (
            <span
              key={att.artifactId}
              className="inline-flex items-center gap-1.5 rounded-lg border border-[var(--border-hairline)] bg-[var(--bg-subtle)] px-2 py-0.5 text-xs text-[var(--text-primary)]"
            >
              {'file' in att ? att.file.type.startsWith('image/') && <Thumbnail file={att.file} /> : <CaptureBadge file={att} />}
              <span className="max-w-40 truncate">{att.windowTitle || att.filename}</span>
              <button
                type="button"
                title={t.chat.removeAttachment}
                onClick={() =>
                  'file' in att ? setUploads((prev) => prev.filter((x) => x.artifactId !== att.artifactId))
                    : updateCaptures(threadId, all => all.filter(f => f !== att))
                }
                className="text-[var(--text-muted)] hover:text-[var(--text-primary)]"
              >
                <X className="h-3 w-3" />
              </button>
            </span>
          ))}
        </div>
      )}

      <div data-reply={!!reply} className="composer-shell mx-auto flex min-h-[42px] max-w-[720px] items-center gap-2 rounded-[21px] bg-[#202020] p-2 text-[#a0a0a0] shadow-[inset_0_0_0_1px_rgba(255,255,255,0.08)]">
        {reply && <div className="reply-preview flex items-center gap-2 rounded-xl border border-current/10 px-3 py-1 text-xs text-[var(--text-muted)]">
          <span className="flex-1 truncate">{reply.excerpt}</span>
          <button aria-label={zh ? '取消回复' : 'Cancel reply'} onClick={() => setReplyTarget(threadId)}><X size={16} /></button>
        </div>}
        <input
          ref={fileInputRef}
          type="file"
          multiple
          className="hidden"
          onChange={(e) => {
            void stageFiles(Array.from(e.target.files ?? []));
            e.target.value = '';
          }}
        />
        <div ref={menu.ref} className="relative shrink-0">
          <button type="button" disabled={uploading || recording || transcribing}
            aria-expanded={menu.open} onClick={() => { setMentionOpen(false); menu.setOpen(!menu.open); }}
            aria-label={zh ? '输入框操作' : 'Composer actions'} title={zh ? '更多操作' : 'More actions'} className={iconButton}>
            {uploading ? <Loader2 size={16} className="animate-spin" /> : <Plus size={20} />}
          </button>
          {menu.open && <div data-popover className="absolute bottom-full -left-2 z-20 mb-2 w-48 rounded-[14px] border border-white/10 bg-[#202020] p-1 text-sm text-white shadow-xl">
            <button className="flex w-full items-center gap-2 rounded-xl px-3 py-2 hover:bg-white/5"
              onClick={() => { menu.setOpen(false); fileInputRef.current?.click(); }}>
              <Paperclip size={15} />{zh ? '添加文件' : 'Attach files'}
            </button>
            <button className="flex w-full items-center gap-2 rounded-xl px-3 py-2 hover:bg-white/5" onClick={() => void pointAndChat()}>
              <Crosshair size={15} />{zh ? '指向并对话' : 'Point and Chat'}
            </button>
            <button className="flex w-full items-center gap-2 rounded-xl px-3 py-2 hover:bg-white/5" onClick={() => {
              menu.setOpen(false);
              const starter = zh ? '请帮我整理一个可重复执行的任务。提交前请先让我确认。\n目标：\n步骤：\n执行时间：'
                : 'Help me plan a repeatable task. Ask for confirmation before scheduling it.\nGoal: \nSteps: \nSchedule: ';
              edit(draft.current ? `${draft.current}\n\n${starter}` : starter);
              textareaRef.current?.focus();
            }}><CircleDot size={15} className="text-red-400" />{zh ? '教助手执行任务' : 'Teach a task'}</button>
          </div>}
        </div>
        <div className="relative min-w-0 flex-1 text-sm leading-6 pointer-coarse:text-base">
          <div ref={mirror} aria-hidden className="draft-mirror pointer-events-none absolute inset-0 overflow-hidden whitespace-pre-wrap text-white [overflow-wrap:break-word]">
            {(() => {
              const nodes: React.ReactNode[] = [];
              let offset = 0;
              function plain(end: number) {
                if (mentionOpen && mentionStart >= offset && mentionStart < end) {
                  nodes.push(text.slice(offset, mentionStart), <span key="anchor" ref={setAnchor}>@</span>, text.slice(mentionStart + 1, end));
                } else nodes.push(text.slice(offset, end));
              }
              for (const token of tokens.current) {
                plain(token.start);
                nodes.push(<span key={token.start} data-mention={token.bot.bot_id} style={tokenStyle(token.bot)}>
                  <span className="relative inline-block w-[1em] align-middle [&_svg]:absolute [&_svg]:top-1/2 [&_svg]:-translate-y-1/2"><Blob bot={token.bot} /></span>{text.slice(token.start + 1, token.end)}
                </span>);
                offset = token.end;
              }
              plain(text.length);
              return nodes;
            })()}
          </div>
        <textarea spellCheck={spellCheck}
          onScroll={e => { if (mirror.current) mirror.current.scrollTop = e.currentTarget.scrollTop; }}
          onSelect={e => {
            if (composing.current) return;
            const el = e.currentTarget;
            let start = el.selectionStart, end = el.selectionEnd;
            for (const token of tokens.current) {
              if (start > token.start && start < token.end) start = start === end ? token.end : token.start;
              if (end > token.start && end < token.end) end = token.end;
            }
            if (start !== el.selectionStart || end !== el.selectionEnd) el.setSelectionRange(start, end);
            if (mentionOpen && start !== mentionStart + mentionQuery.length + 1) setMentionOpen(false);
          }}
          ref={textareaRef}
          rows={1}
          value={text}
          onBeforeInput={() => { before.current = selection(); }}
          onCompositionStart={() => { composing.current = true; setMentionOpen(false); }}
          onCompositionEnd={e => {
            composing.current = false;
            if (draft.current !== e.currentTarget.value) edit(e.currentTarget.value, e.currentTarget.selectionStart);
            updateMentionState(e.currentTarget.value, e.currentTarget.selectionStart);
            const run = dictation.current;
            if (run?.deferred) {
              run.deferred();
              run.deferred = undefined;
            }
          }}
          onChange={(e) => {
            edit(e.target.value, e.target.selectionStart, before.current);
            before.current = undefined;
            updateMentionState(e.target.value, e.target.selectionStart);
          }}
          onKeyDown={handleKeyDown}
          placeholder={recording ? t.voiceSession.listening : reply ? (zh ? '回复…' : 'Reply...') : formatMsg(t.chat.placeholder, { name: botDisplayName(bot) })}
          className="relative block w-full resize-none bg-transparent text-transparent caret-white outline-none placeholder:text-[#898989] [scrollbar-width:none]"
        />
        </div>
        {recording ? <button type="button" title={t.chat.finishDictation} aria-label={t.chat.finishDictation}
          onMouseDown={e => e.preventDefault()} onClick={() => finish('keep')}
          className="flex h-[26px] pointer-coarse:h-11 shrink-0 items-center justify-center gap-1.5 rounded-full bg-white/10 px-2 text-sm text-white hover:bg-white/15">
          <Square size={10} className="fill-current" />
          <span className="min-w-[5ch] tabular-nums">{Math.floor(seconds / 60)}:{String(seconds % 60).padStart(2, '0')}</span>
          <span ref={level} aria-hidden className="flex items-center gap-0.5">
            {[5, 10, 14, 9, 6].map(height => <i key={height} className="w-0.5 rounded-full bg-white/70" style={{ height: `calc(3px + var(--level, 0) * ${height}px)` }} />)}
          </span>
        </button> : transcribing ? <button type="button" title={t.common.cancel} aria-label={t.common.cancel} className={iconButton} onClick={cancel}><X size={16} /></button>
          : !voiceSessionOpen && <button type="button" disabled={uploading} onClick={() => void startVoice(false)}
            onMouseDown={e => e.preventDefault()} aria-label={t.chat.voiceStart} aria-keyshortcuts="Control+d" className={iconButton}>
            <Mic size={16} /><span className={tip}>{t.chat.dictateHint} <kbd>Ctrl</kbd>+<kbd>D</kbd>{t.chat.dictateSuffix}</span>
          </button>}
        {(!voiceSessionOpen || hasInput) && <button type="button" disabled={transcribing || uploading}
          onMouseDown={e => e.preventDefault()} onClick={hasInput ? () => void handleSubmit() : onOpenVoiceSession}
          title={transcribing ? t.chat.voiceTranscribing : actionTitle} aria-label={actionTitle} className={accentButton}>
          <AudioLines aria-hidden size={18} className={icon(!hasInput)} />
          <ArrowUp aria-hidden size={19} className={icon(hasInput)} />
        </button>}
      </div>
    </div>
  );
}
