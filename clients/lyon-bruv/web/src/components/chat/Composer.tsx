import React, { useRef, useState } from 'react';
import { ArrowUp, Paperclip, X, Loader2, CornerDownRight, SlidersHorizontal } from 'lucide-react';
import { toast } from 'sonner';
import { api } from '../../api/client';
import type { Bot } from '../../api/types';
import { useAppStore } from '../../state/store';
import { formatMsg, getMessages } from '../../i18n';
import { botDisplayName } from '../common/Avatar';
import { MentionPopover, type MentionOption } from './MentionPopover';
import { FloatingTaskBar } from './FloatingTaskBar';

interface UploadedAttachment {
  artifactId: string;
  filename: string;
}

export function Composer({
  bot,
  threadId,
  activeTurnId,
  activeTurnRevision,
  activeTurnStatus,
  onSent,
}: {
  bot: Bot;
  threadId: string;
  activeTurnId: string | null;
  activeTurnRevision: number;
  activeTurnStatus: 'IDLE' | 'QUEUED' | 'RUNNING' | 'WAITING' | 'PAUSED' | 'FAILED';
  onSent?: () => void;
}) {
  const [text, setText] = useState('');
  const [sending, setSending] = useState(false);
  const [stopping, setStopping] = useState(false);
  const [uploading, setUploading] = useState(false);
  const [attachments, setAttachments] = useState<UploadedAttachment[]>([]);

  // @ mention state
  const [mentionOpen, setMentionOpen] = useState(false);
  const [mentionQuery, setMentionQuery] = useState('');
  const [mentionStart, setMentionStart] = useState(-1);
  const [mentionIndex, setMentionIndex] = useState(0);
  const mentionOptionsRef = useRef<MentionOption[]>([]);

  const textareaRef = useRef<HTMLTextAreaElement | null>(null);
  const fileInputRef = useRef<HTMLInputElement | null>(null);
  const containerRef = useRef<HTMLDivElement | null>(null);

  const simpleMode = useAppStore((s) => s.simpleMode);
  const models = useAppStore((s) => s.models);
  const session = useAppStore((s) => s.session);
  const selectedModelOverride = useAppStore((s) => s.selectedModelOverride);
  const setSelectedModelOverride = useAppStore((s) => s.setSelectedModelOverride);
  const reasoningEffort = useAppStore((s) => s.reasoningEffort);
  const setReasoningEffort = useAppStore((s) => s.setReasoningEffort);
  const appendOptimisticUserMessage = useAppStore((s) => s.appendOptimisticUserMessage);
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);

  const isRunning =
    activeTurnStatus === 'RUNNING' ||
    activeTurnStatus === 'QUEUED' ||
    activeTurnStatus === 'WAITING' ||
    activeTurnStatus === 'PAUSED';

  const autoResize = (el: HTMLTextAreaElement) => {
    el.style.height = 'auto';
    el.style.height = `${Math.min(el.scrollHeight, 180)}px`;
  };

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
          autoResize(el);
        }
      });
    }
  };

  const handleFileChange = async (e: React.ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0];
    e.target.value = '';
    if (!file) return;
    setUploading(true);
    try {
      const artifactId = await api.uploadFile(file, session?.session_id);
      setAttachments((prev) => [...prev, { artifactId, filename: file.name }]);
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
    if (sending) return;

    setSending(true);
    setMentionOpen(false);
    try {
      if (isRunning && activeTurnId) {
        await api.controlTurn(threadId, activeTurnId, {
          kind: 'STEER',
          text: content,
          expectedRevision: activeTurnRevision || undefined,
        });
        setText('');
        if (textareaRef.current) textareaRef.current.style.height = 'auto';
        onSent?.();
      } else {
        const attachmentIds = attachments.map((a) => a.artifactId);
        const options: Record<string, unknown> = {};
        if (!simpleMode) {
          if (selectedModelOverride) options.model = selectedModelOverride;
          if (reasoningEffort) options.reasoning_effort = reasoningEffort;
        }
        const sentText = content || attachments.map((a) => `[${a.filename}]`).join(' ');
        appendOptimisticUserMessage(threadId, sentText);
        setText('');
        setAttachments([]);
        if (textareaRef.current) textareaRef.current.style.height = 'auto';
        await api.submitTurn(threadId, {
          text: sentText,
          executionHint: 'CLOUD',
          attachmentArtifactIds: attachmentIds,
          options,
        });
        onSent?.();
      }
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
    } finally {
      setSending(false);
    }
  };

  const handleKeyDown = (e: React.KeyboardEvent<HTMLTextAreaElement>) => {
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

    if (e.key === 'Enter' && !e.shiftKey && !e.nativeEvent.isComposing) {
      e.preventDefault();
      void handleSubmit();
    }
  };

  const placeholder = isRunning
    ? t.chat.steerPlaceholder
    : formatMsg(t.chat.placeholder, { name: botDisplayName(bot) });

  return (
    <div className="shrink-0 px-3 pb-3 pt-1 sm:px-6 sm:pb-5">
      <FloatingTaskBar status={activeTurnStatus} stopping={stopping} onStop={handleStop} />

      <div
        ref={containerRef}
        className="relative mx-auto w-full max-w-3xl rounded-3xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] p-2.5 shadow-sm transition focus-within:border-zinc-400 dark:focus-within:border-zinc-600"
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
          <div className="mb-2 flex flex-wrap gap-1.5 px-2 pt-1">
            {attachments.map((att) => (
              <span
                key={att.artifactId}
                className="inline-flex items-center gap-1.5 rounded-full border border-[var(--border-hairline)] bg-[var(--bg-subtle)] px-2.5 py-1 text-xs text-[var(--text-primary)]"
              >
                <span className="max-w-40 truncate">{att.filename}</span>
                <button
                  type="button"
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

        <textarea
          ref={textareaRef}
          rows={1}
          value={text}
          onChange={(e) => {
            setText(e.target.value);
            autoResize(e.target);
            updateMentionState(e.target.value, e.target.selectionStart ?? e.target.value.length);
          }}
          onKeyDown={handleKeyDown}
          placeholder={placeholder}
          className="max-h-44 w-full resize-none bg-transparent px-3 py-1.5 text-sm leading-relaxed text-[var(--text-primary)] placeholder:text-[var(--text-muted)] outline-none"
        />

        <div className="mt-1 flex items-center justify-between gap-2 px-1.5">
          <div className="flex flex-wrap items-center gap-1.5">
            <input
              ref={fileInputRef}
              type="file"
              className="hidden"
              onChange={handleFileChange}
            />
            <button
              type="button"
              disabled={uploading || isRunning}
              onClick={() => fileInputRef.current?.click()}
              title={t.chat.attachFile}
              className="inline-flex h-8 w-8 items-center justify-center rounded-full text-[var(--text-secondary)] transition hover:bg-[var(--bg-subtle)] hover:text-[var(--text-primary)] disabled:opacity-40"
            >
              {uploading ? <Loader2 className="h-4 w-4 animate-spin" /> : <Paperclip className="h-4 w-4" />}
            </button>

            {!simpleMode && (
              <div className="flex items-center gap-1.5">
                <SlidersHorizontal className="ml-1 h-3.5 w-3.5 text-[var(--text-muted)]" />
                {models.length > 0 && (
                  <select
                    aria-label={t.chat.modelLabel}
                    value={selectedModelOverride}
                    onChange={(e) => setSelectedModelOverride(e.target.value)}
                    className="max-w-44 truncate rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-subtle)] px-2 py-1 text-xs text-[var(--text-primary)] outline-none"
                  >
                    <option value="">{t.chat.modelLabel}: 默认</option>
                    {models.map((m) => (
                      <option key={m.id} value={m.id}>
                        {m.display_name || m.id}
                      </option>
                    ))}
                  </select>
                )}
                <select
                  aria-label={t.chat.effortLabel}
                  value={reasoningEffort}
                  onChange={(e) => setReasoningEffort(e.target.value as 'low' | 'medium' | 'high')}
                  className="rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-subtle)] px-2 py-1 text-xs text-[var(--text-primary)] outline-none"
                >
                  <option value="low">{t.chat.effortLabel}: {t.chat.effortLow}</option>
                  <option value="medium">{t.chat.effortLabel}: {t.chat.effortMedium}</option>
                  <option value="high">{t.chat.effortLabel}: {t.chat.effortHigh}</option>
                </select>
              </div>
            )}
          </div>

          <button
            type="button"
            disabled={sending || (!text.trim() && attachments.length === 0)}
            onClick={handleSubmit}
            className="inline-flex h-9 items-center gap-1.5 rounded-full bg-[var(--accent)] px-3.5 text-xs font-medium text-[var(--accent-fg)] shadow-xs transition hover:opacity-90 disabled:opacity-35"
          >
            {sending ? (
              <Loader2 className="h-4 w-4 animate-spin" />
            ) : isRunning ? (
              <>
                <CornerDownRight className="h-3.5 w-3.5" />
                <span>{t.chat.steer}</span>
              </>
            ) : (
              <ArrowUp className="h-4 w-4" />
            )}
          </button>
        </div>
      </div>
    </div>
  );
}
