import React, { useEffect, useImperativeHandle, useLayoutEffect, useRef, useState } from 'react';
import { ArrowUp, Plus, X, Check, Paperclip, CircleDot, Loader2, CornerDownRight, AudioLines, Mic, Square } from 'lucide-react';
import { toast } from 'sonner';
import { api } from '../../api/client';
import type { Bot } from '../../api/types';
import { submitChatTurn, useAppStore } from '../../state/store';
import { formatMsg, getMessages } from '../../i18n';
import { botDisplayName } from '../common/Avatar';
import { usePopover } from '../common/usePopover';
import { captureVoice, SpeechRecovery, voiceError } from './VoiceSession';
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
  const menu = usePopover();
  const level = useRef<HTMLSpanElement>(null);
  const [diagnostic, setDiagnostic] = useState('');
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
  const spellCheck = useAppStore(s => s.spellCheck);
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);
  const zh = locale === 'zh-CN';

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
    setDiagnostic('');
    if (dictation.current || voiceSessionOpen) return;
    const run = new AbortController();
    dictation.current = run;
    setMentionOpen(false);
    setTranscribing(true);
    try {
      const transcript = await captureVoice(run.signal, {
        dictation: true,
        meter: value => level.current?.style.setProperty('--level', String(value)),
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
      if (!run.signal.aborted) setDiagnostic(error instanceof DOMException && error.name === 'NotSupportedError'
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
  const actionTitle = isRunning ? (hasInput ? t.chat.steer : t.chat.stop) : t.chat.send;
  const primaryAction = isRunning && !hasInput ? handleStop : handleSubmit;
  const iconButton = 'grid size-8 shrink-0 place-items-center rounded-full bg-white/5 hover:text-white disabled:opacity-40';
  const accentButton = 'grid size-8 shrink-0 place-items-center rounded-full bg-[var(--bot-accent)] text-white hover:brightness-110 disabled:opacity-50';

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
      {diagnostic && <div className="mb-2 rounded-xl bg-[var(--bg-subtle)] p-3 text-sm" role="alert">
        <button className="float-right" title={t.common.close} onClick={() => setDiagnostic('')}><X size={15} /></button>
        {t.voiceSession.recognition} · {diagnostic}
        <div className="mt-2 flex flex-wrap gap-3 text-xs underline"><SpeechRecovery onSwitch={() => setDiagnostic('')} /></div>
      </div>}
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
        <div ref={menu.ref} className="relative shrink-0">
          <button type="button" disabled={uploading || isRunning || recording || transcribing}
            aria-expanded={menu.open} onClick={() => { setMentionOpen(false); menu.setOpen(!menu.open); }}
            title={zh ? '更多操作' : 'More actions'} className={iconButton}>
            {uploading ? <Loader2 size={16} className="animate-spin" /> : <Plus size={20} />}
          </button>
          {menu.open && <div data-popover className="absolute bottom-full -left-2 z-20 mb-2 w-48 rounded-[14px] border border-white/10 bg-[#202020] p-1 text-sm text-white shadow-xl">
            <button className="flex w-full items-center gap-2 rounded-xl px-3 py-2 hover:bg-white/5"
              onClick={() => { menu.setOpen(false); fileInputRef.current?.click(); }}>
              <Paperclip size={15} />{zh ? '添加文件' : 'Attach files'}
            </button>
            <button className="flex w-full items-center gap-2 rounded-xl px-3 py-2 hover:bg-white/5" onClick={() => {
              menu.setOpen(false);
              const starter = zh ? '请帮我整理一个可重复执行的任务。提交前请先让我确认。\n目标：\n步骤：\n执行时间：'
                : 'Help me plan a repeatable task. Ask for confirmation before scheduling it.\nGoal: \nSteps: \nSchedule: ';
              setText(draft => draft ? `${draft}\n\n${starter}` : starter);
              textareaRef.current?.focus();
            }}><CircleDot size={15} className="text-red-400" />{zh ? '教助手执行任务' : 'Teach a task'}</button>
          </div>}
        </div>
        {recording && <div role="status" className="flex min-w-0 flex-1 items-center gap-2 text-sm text-white">
          <span className="mr-auto truncate text-white/60">{t.voiceSession.listening}</span>
          <span className="tabular-nums">{Math.floor(seconds / 60)}:{String(seconds % 60).padStart(2, '0')}</span>
          <span ref={level} aria-hidden className="flex items-center gap-0.5">
            {[6, 12, 18, 10, 14, 7].map(height => <i key={height} className="w-0.5 rounded-full bg-white/70" style={{ height: `calc(3px + var(--level, 0) * ${height}px)` }} />)}
          </span>
          <button title={t.common.cancel} className={iconButton} onClick={() => {
            dictation.current?.abort();
            dictation.current = null;
            setRecording(false);
            requestAnimationFrame(() => textareaRef.current?.focus());
          }}><X size={17} /></button>
          <button title={zh ? '完成听写' : 'Finish dictation'} className={accentButton} onClick={() => {
            finish.current?.();
            finish.current = undefined;
            setRecording(false);
            setTranscribing(true);
          }}><Check size={17} /></button>
        </div>}
        <textarea spellCheck={spellCheck} hidden={recording}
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
        {!recording && <>
          <button type="button" disabled={transcribing || voiceSessionOpen} onClick={handleToggleVoice}
            title={transcribing ? t.chat.voiceTranscribing : t.chat.voiceStart} className={iconButton}>
            {transcribing ? <Loader2 size={16} className="animate-spin" /> : <Mic size={16} />}
          </button>
          <button type="button" disabled={transcribing || voiceSessionOpen || sending || stopping}
            onClick={onOpenVoiceSession} aria-pressed={voiceSessionOpen} title={t.voiceSession.title} className={accentButton}>
            <AudioLines size={18} />
          </button>
          {(isRunning || hasInput || sending || stopping) && <button type="button"
            disabled={transcribing || sending || stopping || uploading || (isRunning && !activeTurnId)}
            onClick={primaryAction} title={actionTitle} className={accentButton}>
            {sending || stopping ? <Loader2 size={16} className="animate-spin" /> : isRunning
              ? (hasInput ? <CornerDownRight size={18} /> : <Square size={13} className="fill-current" />)
              : <ArrowUp size={19} />}
          </button>}
        </>}
      </div>
    </div>
  );
}
