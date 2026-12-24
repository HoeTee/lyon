import React, { useEffect, useRef, useState } from 'react';
import {
  ArrowUp,
  Paperclip,
  X,
  Loader2,
  CornerDownRight,
  ChevronDown,
  Check,
  Mic,
  Square,
} from 'lucide-react';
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
  const [recording, setRecording] = useState(false);
  const [transcribing, setTranscribing] = useState(false);
  const [attachments, setAttachments] = useState<UploadedAttachment[]>([]);
  const [modelMenuOpen, setModelMenuOpen] = useState(false);
  const mediaRecorderRef = useRef<MediaRecorder | null>(null);
  const audioChunksRef = useRef<Blob[]>([]);

  // @ mention state
  const [mentionOpen, setMentionOpen] = useState(false);
  const [mentionQuery, setMentionQuery] = useState('');
  const [mentionStart, setMentionStart] = useState(-1);
  const [mentionIndex, setMentionIndex] = useState(0);
  const mentionOptionsRef = useRef<MentionOption[]>([]);

  const textareaRef = useRef<HTMLTextAreaElement | null>(null);
  const fileInputRef = useRef<HTMLInputElement | null>(null);
  const containerRef = useRef<HTMLDivElement | null>(null);
  const modelMenuRef = useRef<HTMLDivElement | null>(null);

  const models = useAppStore((s) => s.models);
  const session = useAppStore((s) => s.session);
  const selectedModelOverride = useAppStore((s) => s.selectedModelOverride);
  const setSelectedModelOverride = useAppStore((s) => s.setSelectedModelOverride);
  const reasoningEffort = useAppStore((s) => s.reasoningEffort);
  const setReasoningEffort = useAppStore((s) => s.setReasoningEffort);
  const voiceSttModel = useAppStore((s) => s.voiceSttModel);
  const voiceProviderId = useAppStore((s) => s.voiceProviderId);
  const appendOptimisticUserMessage = useAppStore((s) => s.appendOptimisticUserMessage);
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);

  useEffect(() => {
    if (!modelMenuOpen) return;
    const onDocClick = (e: MouseEvent) => {
      if (modelMenuRef.current && !modelMenuRef.current.contains(e.target as Node)) {
        setModelMenuOpen(false);
      }
    };
    document.addEventListener('mousedown', onDocClick);
    return () => document.removeEventListener('mousedown', onDocClick);
  }, [modelMenuOpen]);

  const isRunning =
    activeTurnStatus === 'RUNNING' ||
    activeTurnStatus === 'QUEUED' ||
    activeTurnStatus === 'WAITING' ||
    activeTurnStatus === 'PAUSED';

  const activeModelObj =
    models.find((m) => m.id === (selectedModelOverride || bot.profile_json?.model)) ||
    models.find((m) => m.is_default);
  const activeModelLabel =
    activeModelObj?.display_name || activeModelObj?.id || selectedModelOverride || t.chat.defaultModel;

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

  const handleToggleVoice = async () => {
    if (recording) {
      mediaRecorderRef.current?.stop();
      setRecording(false);
      return;
    }
    if (
      typeof navigator === 'undefined' ||
      !navigator.mediaDevices?.getUserMedia ||
      typeof MediaRecorder === 'undefined'
    ) {
      toast.error(t.chat.voiceUnsupported);
      return;
    }
    try {
      const stream = await navigator.mediaDevices.getUserMedia({ audio: true });
      const mimeType = MediaRecorder.isTypeSupported('audio/webm;codecs=opus')
        ? 'audio/webm;codecs=opus'
        : MediaRecorder.isTypeSupported('audio/mp4')
          ? 'audio/mp4'
          : '';
      const recorder = mimeType ? new MediaRecorder(stream, { mimeType }) : new MediaRecorder(stream);
      audioChunksRef.current = [];
      recorder.ondataavailable = (ev) => {
        if (ev.data.size > 0) audioChunksRef.current.push(ev.data);
      };
      recorder.onstop = async () => {
        stream.getTracks().forEach((tr) => tr.stop());
        const blob = new Blob(audioChunksRef.current, { type: recorder.mimeType || 'audio/webm' });
        if (blob.size === 0) return;
        setTranscribing(true);
        try {
          const res = await api.transcribeAudio(blob, {
            model: voiceSttModel || 'gpt-4o-mini-transcribe',
            language: locale === 'zh-CN' ? 'zh' : 'en',
            providerId: voiceProviderId || undefined,
          });
          if (res.text) {
            setText((prev) => {
              const next = prev ? `${prev.trimEnd()} ${res.text}` : res.text;
              requestAnimationFrame(() => {
                if (textareaRef.current) autoResize(textareaRef.current);
              });
              return next;
            });
          }
        } catch (err) {
          toast.error(err instanceof Error ? err.message : t.common.unknownError);
        } finally {
          setTranscribing(false);
        }
      };
      mediaRecorderRef.current = recorder;
      recorder.start();
      setRecording(true);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.chat.voiceUnsupported);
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
        if (selectedModelOverride) options.model = selectedModelOverride;
        if (reasoningEffort !== 'medium') options.reasoning_effort = reasoningEffort;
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
    <div className="shrink-0 px-3 pb-3 pt-1 sm:px-6 sm:pb-4">
      <FloatingTaskBar status={activeTurnStatus} stopping={stopping} onStop={handleStop} />

      <div
        ref={containerRef}
        className="sand-composer-shell sand-transition relative mx-auto w-full max-w-[700px] rounded-[24px] px-3 py-2"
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
          <div className="mb-1.5 flex flex-wrap gap-1.5 px-2 pt-1">
            {attachments.map((att) => (
              <span
                key={att.artifactId}
                className="inline-flex items-center gap-1.5 rounded-lg border border-[var(--border-hairline)] bg-[var(--bg-subtle)] px-2 py-0.5 text-xs text-[var(--text-primary)]"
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
          className="max-h-40 w-full resize-none bg-transparent px-1.5 pt-1 pb-0.5 text-[14.5px] leading-relaxed text-[var(--text-primary)] placeholder:text-[var(--text-muted)] outline-none"
        />

        {/* Minimalist Bottom Strip: Attach + ChatGPT Voice Mic + Quiet Model Pill + Send */}
        <div className="mt-1 flex items-center justify-between gap-2">
          <div className="flex items-center gap-1">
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
              className="sand-transition inline-flex h-7 w-7 items-center justify-center rounded-lg text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] disabled:opacity-35"
            >
              {uploading ? (
                <Loader2 className="h-3.5 w-3.5 animate-spin" />
              ) : (
                <Paperclip className="h-3.5 w-3.5" />
              )}
            </button>

            <button
              type="button"
              disabled={transcribing}
              onClick={() => void handleToggleVoice()}
              title={recording ? t.chat.voiceStop : transcribing ? t.chat.voiceTranscribing : t.chat.voiceStart}
              className={`sand-transition inline-flex h-7 w-7 items-center justify-center rounded-lg disabled:opacity-35 ${
                recording
                  ? 'bg-rose-500/20 text-rose-400 animate-pulse'
                  : 'text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]'
              }`}
            >
              {transcribing ? (
                <Loader2 className="h-3.5 w-3.5 animate-spin" />
              ) : recording ? (
                <Square className="h-3 w-3 fill-current" />
              ) : (
                <Mic className="h-3.5 w-3.5" />
              )}
            </button>

            {/* Quiet Model & Depth Popover Pill */}
            <div ref={modelMenuRef} className="relative">
              <button
                type="button"
                onClick={() => setModelMenuOpen((v) => !v)}
                aria-label={t.chat.modelSelector}
                className="sand-transition inline-flex max-w-44 items-center gap-1 rounded-lg px-2 py-1 text-[11.5px] text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
              >
                <span className="truncate">{activeModelLabel}</span>
                <ChevronDown className="h-3 w-3 shrink-0 opacity-70" />
              </button>

              {modelMenuOpen && (
                <div
                  className="absolute bottom-full left-0 z-40 mb-2 w-64 overflow-hidden rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-elevated)] p-1.5"
                  style={{ boxShadow: 'var(--shadow-elevated)' }}
                >
                  {models.length > 0 && (
                    <div className="max-h-48 space-y-0.5 overflow-y-auto pb-1.5">
                      <button
                        type="button"
                        onClick={() => {
                          setSelectedModelOverride('');
                          setModelMenuOpen(false);
                        }}
                        className="flex w-full items-center justify-between rounded-lg px-2.5 py-1.5 text-left text-xs text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
                      >
                        <span className="truncate">{t.chat.defaultModel}</span>
                        {!selectedModelOverride && <Check className="h-3.5 w-3.5 text-[var(--accent-blue)]" />}
                      </button>
                      {models.map((m) => (
                        <button
                          key={m.id}
                          type="button"
                          onClick={() => {
                            setSelectedModelOverride(m.id);
                            setModelMenuOpen(false);
                          }}
                          className="flex w-full items-center justify-between gap-2 rounded-lg px-2.5 py-1.5 text-left text-xs text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
                        >
                          <span className="truncate">{m.display_name || m.id}</span>
                          {selectedModelOverride === m.id && (
                            <Check className="h-3.5 w-3.5 shrink-0 text-[var(--accent-blue)]" />
                          )}
                        </button>
                      ))}
                    </div>
                  )}

                  <div className="border-t border-[var(--border-hairline)] pt-1.5">
                    <div className="px-2 pb-1 text-[10px] font-medium text-[var(--text-muted)]">
                      {t.chat.effortLabel}
                    </div>
                    <div className="grid grid-cols-3 gap-1">
                      {(
                        [
                          ['low', t.chat.effortLow],
                          ['medium', t.chat.effortMedium],
                          ['high', t.chat.effortHigh],
                        ] as const
                      ).map(([lvl, label]) => (
                        <button
                          key={lvl}
                          type="button"
                          onClick={() => setReasoningEffort(lvl)}
                          className={`rounded-lg py-1 text-[11px] font-medium transition ${
                            reasoningEffort === lvl
                              ? 'bg-[var(--bg-active)] text-[var(--text-primary)]'
                              : 'text-[var(--text-muted)] hover:bg-[var(--bg-hover)]'
                          }`}
                        >
                          {label}
                        </button>
                      ))}
                    </div>
                  </div>
                </div>
              )}
            </div>
          </div>

          <button
            type="button"
            disabled={sending || (!text.trim() && attachments.length === 0)}
            onClick={handleSubmit}
            className="sand-transition inline-flex h-8 items-center justify-center gap-1 rounded-full bg-[var(--accent)] px-3 text-xs font-medium text-[var(--accent-fg)] hover:opacity-90 disabled:opacity-25"
          >
            {sending ? (
              <Loader2 className="h-3.5 w-3.5 animate-spin" />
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
