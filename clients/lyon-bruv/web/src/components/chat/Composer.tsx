import React, { useEffect, useImperativeHandle, useLayoutEffect, useRef, useState } from 'react';
import { ArrowUp, Plus, X, Loader2, CornerDownRight, AudioLines, Mic, Square } from 'lucide-react';
import { toast } from 'sonner';
import { api } from '../../api/client';
import type { Bot } from '../../api/types';
import { submitChatTurn, useAppStore } from '../../state/store';
import { formatMsg, getMessages } from '../../i18n';
import { botDisplayName } from '../common/Avatar';
import { captureVoice, voiceError } from './VoiceSession';
import { MentionPopover, type MentionOption } from './MentionPopover';

interface UploadedAttachment {
  artifactId: string;
  file: File;
}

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
  quoteRef,
  onOpenVoiceSession,
  voiceSessionOpen,
  onSent,
}: {
  bot: Bot;
  threadId: string;
  activeTurnId: string | null;
  activeTurnRevision: number;
  activeTurnStatus: 'IDLE' | 'QUEUED' | 'RUNNING' | 'WAITING' | 'PAUSED' | 'FAILED';
  quoteRef?: React.Ref<(text: string) => void>;
  onOpenVoiceSession: () => void;
  voiceSessionOpen: boolean;
  onSent?: () => void;
}) {
  const [text, setText] = useState('');
  const [sending, setSending] = useState(false);
  const [stopping, setStopping] = useState(false);
  const [uploading, setUploading] = useState(false);
  const [recording, setRecording] = useState(false);
  const [transcribing, setTranscribing] = useState(false);
  const [attachments, setAttachments] = useState<UploadedAttachment[]>([]);
  const dictation = useRef<AbortController | null>(null);
  const finish = useRef<() => void>(undefined);
  const [seconds, setSeconds] = useState(0);

  // @ mention state
  const [mentionOpen, setMentionOpen] = useState(false);
  const [mentionQuery, setMentionQuery] = useState('');
  const [mentionStart, setMentionStart] = useState(-1);
  const [mentionIndex, setMentionIndex] = useState(0);
  const mentionOptionsRef = useRef<MentionOption[]>([]);

  const textareaRef = useRef<HTMLTextAreaElement | null>(null);
  const fileInputRef = useRef<HTMLInputElement | null>(null);
  const containerRef = useRef<HTMLDivElement | null>(null);

  const session = useAppStore((s) => s.session);
  const selectedModelOverride = useAppStore((s) => s.selectedModelOverride);
  const reasoningEffort = useAppStore((s) => s.reasoningEffort);
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);

  useLayoutEffect(() => {
    setRecording(false);
    setTranscribing(false);
    return () => {
      dictation.current?.abort();
      dictation.current = null;
    };
  }, [voiceSessionOpen, threadId]);

  useEffect(() => {
    if (!recording) return;
    const start = Date.now();
    const timer = setInterval(() => setSeconds(Math.floor((Date.now() - start) / 1000)), 1000);
    return () => clearInterval(timer);
  }, [recording]);

  useImperativeHandle(
    quoteRef,
    () => (content: string) => {
      setText((draft) => `${content.replace(/^/gm, '> ')}\n\n${draft}`);
      setMentionOpen(false);
      textareaRef.current?.focus();
    },
    [],
  );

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
  }, [text, recording]);

  const updateMentionState = (val: string, caret: number) => {
    const before = val.slice(0, caret);
    const match = before.match(/(^|\s)@([^\s@]*)$/);
    if (match) {
      setMentionOpen(true);
      setMentionQuery(match[2] || '');
      setMentionStart(caret - (match[2]?.length || 0) - 1);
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
      const next = text.slice(0, start) + opt.insertText + text.slice(caret);
      setText(next);
      setMentionOpen(false);
      setMentionStart(-1);
      requestAnimationFrame(() => {
        if (el) {
          const pos = start + opt.insertText.length;
          el.focus();
          el.setSelectionRange(pos, pos);
        }
      });
    }
  };

  const handleToggleVoice = async () => {
    if (recording) return finish.current?.();
    if (dictation.current || voiceSessionOpen) return;
    const run = new AbortController();
    dictation.current = run;
    setMentionOpen(false);
    setTranscribing(true);
    try {
      const transcript = await captureVoice(run.signal, {
        listening: (stop) => {
          finish.current = stop;
          setSeconds(0);
          setTranscribing(false);
          setRecording(true);
        },
        recorded: () => {
          setRecording(false);
          setTranscribing(true);
        },
      });
      if (!run.signal.aborted && transcript) {
        setText(prev => prev.trimEnd() ? `${prev.trimEnd()} ${transcript}` : transcript);
        requestAnimationFrame(() => textareaRef.current?.focus());
      }
    } catch (error) {
      if (!run.signal.aborted) toast.error(error instanceof DOMException && error.name === 'NotSupportedError'
        ? t.chat.voiceUnsupported : t.voiceSession[voiceError(error, error instanceof DOMException ? 'capture' : 'audio')]);
    } finally {
      if (dictation.current === run) {
        dictation.current = null;
        setRecording(false);
        setTranscribing(false);
      }
    }
  };

  const stageFiles = async (files: File[]) => {
    if (uploading || isRunning || !files.length) return;
    setUploading(true);
    try {
      for (const file of files) {
        if (!textareaRef.current) break;
        const artifactId = await api.uploadFile(file, session?.session_id);
        setAttachments((prev) => [...prev, { artifactId, file }]);
      }
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.chat.uploadFailed);
    } finally {
      setUploading(false);
    }
  };

  const handleStop = async () => {
    if (!activeTurnId) return;
    setStopping(true);
    try {
      await api.controlTurn(threadId, activeTurnId, {
        kind: 'CANCEL',
        expectedRevision: activeTurnRevision || undefined,
      });
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
    } finally {
      setStopping(false);
    }
  };

  const handleSubmit = async () => {
    const content = text.trim();
    if (!content && attachments.length === 0) return;
    if (dictation.current || recording || transcribing || sending || stopping || uploading || (isRunning && (!activeTurnId || !content))) return;

    setSending(true);
    setMentionOpen(false);
    try {
      if (isRunning && activeTurnId) {
        await api.controlTurn(threadId, activeTurnId, {
          kind: 'STEER',
          text: content,
          expectedRevision: activeTurnRevision || undefined,
        });
        setText(draft => draft === text ? '' : draft);
        onSent?.();
      } else {
        const attachmentIds = attachments.map((a) => a.artifactId);
        const options: Record<string, unknown> = {};
        if (selectedModelOverride) options.model = selectedModelOverride;
        if (reasoningEffort !== 'medium') options.reasoning_effort = reasoningEffort;
        const sentText = content || attachments.map((a) => `[${a.file.name}]`).join(' ');
        await submitChatTurn(threadId, {
          text: sentText,
          attachmentArtifactIds: attachmentIds,
          options,
        }, attachments.map(({ artifactId, file }) => ({
          artifactId, filename: file.name, mimeType: file.type, sizeBytes: file.size,
        })));
        setText(draft => draft === text ? '' : draft);
        setAttachments(files => files.filter(file => !attachmentIds.includes(file.artifactId)));
        onSent?.();
      }
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
    } finally {
      setSending(false);
    }
  };

  const handleKeyDown = (e: React.KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.key === 'Enter' && (dictation.current || recording || transcribing)) return;
    if (e.nativeEvent.isComposing || e.keyCode === 229) return;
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
      void handleSubmit();
    }
  };

  const hasInput = Boolean(text.trim()) || (!isRunning && attachments.length > 0);
  const micTitle = recording
    ? t.chat.voiceStop
    : transcribing
      ? t.chat.voiceTranscribing
      : t.chat.voiceStart;
  const actionTitle = isRunning
    ? hasInput
      ? t.chat.steer
      : t.chat.stop
    : hasInput
      ? t.chat.send
      : t.voiceSession.title;
  const primaryAction = hasInput
    ? handleSubmit
    : isRunning
      ? handleStop
      : onOpenVoiceSession;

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
      <MentionPopover
        anchorEl={containerRef.current}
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
              {att.file.type.startsWith('image/') && <Thumbnail file={att.file} />}
              <span className="max-w-40 truncate">{att.file.name}</span>
              <button
                type="button"
                title={t.chat.removeAttachment}
                onClick={() =>
                  setAttachments((prev) => prev.filter((x) => x.artifactId !== att.artifactId))
                }
                className="text-[var(--text-muted)] hover:text-[var(--text-primary)]"
              >
                <X className="h-3 w-3" />
              </button>
            </span>
          ))}
        </div>
      )}

      <div className="flex min-h-[44px] items-center gap-1.5 rounded-[22px] bg-[#202020] px-2 py-1.5 text-[#a0a0a0] shadow-[inset_0_0_0_1px_rgba(255,255,255,0.08)]">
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
        <button
          type="button"
          disabled={uploading || isRunning}
          onClick={() => fileInputRef.current?.click()}
          title={t.chat.attachFile}
          className="grid size-[30px] shrink-0 place-items-center rounded-full bg-white/5 hover:text-white disabled:opacity-40"
        >
          {uploading ? <Loader2 size={16} className="animate-spin" /> : <Plus size={20} />}
        </button>
        {recording && <div role="status" className="flex min-w-0 flex-1 items-center gap-3 px-2 text-sm text-white">
          <span className="truncate">{t.voiceSession.listening}</span>
          <span className="tabular-nums text-white/60">{Math.floor(seconds / 60)}:{String(seconds % 60).padStart(2, '0')}</span>
        </div>}
        <textarea hidden={recording}
          ref={textareaRef}
          rows={1}
          value={text}
          onChange={(e) => {
            setText(e.target.value);
            updateMentionState(e.target.value, e.target.selectionStart);
          }}
          onKeyDown={handleKeyDown}
          placeholder={formatMsg(t.chat.placeholder, { name: botDisplayName(bot) })}
          className="min-w-0 flex-1 resize-none bg-transparent text-[1.0rem] leading-[1.5rem] text-white outline-none placeholder:text-[#898989]"
        />
        <button
          type="button"
          disabled={transcribing || voiceSessionOpen}
          onClick={handleToggleVoice}
          title={micTitle}
          className={`grid size-8 shrink-0 place-items-center rounded-full hover:text-white ${recording ? 'bg-rose-500/20 text-rose-400' : 'bg-white/5'}`}
        >
          {transcribing ? (
            <Loader2 size={16} className="animate-spin" />
          ) : recording ? (
            <Square size={12} className="fill-current" />
          ) : (
            <Mic size={16} />
          )}
        </button>
        <button
          type="button"
          disabled={
            recording || transcribing || sending ||
            stopping ||
            uploading ||
            (isRunning && !activeTurnId) ||
            (!hasInput && !isRunning && voiceSessionOpen)
          }
          onClick={primaryAction}
          title={actionTitle}
          className="grid size-8 shrink-0 place-items-center rounded-full bg-[var(--bot-accent)] text-white hover:brightness-110 disabled:opacity-50"
        >
          {sending || stopping ? (
            <Loader2 size={16} className="animate-spin" />
          ) : isRunning ? (
            hasInput ? (
              <CornerDownRight size={18} />
            ) : (
              <Square size={13} className="fill-current" />
            )
          ) : hasInput ? (
            <ArrowUp size={19} />
          ) : (
            <AudioLines size={18} />
          )}
        </button>
      </div>
    </div>
  );
}
