import { useEffect, useRef, useState } from 'react';
import { useVirtualizer } from '@tanstack/react-virtual';
import { ChevronDown, ChevronRight, ArrowUpRight, Volume2, Square, Loader2 } from 'lucide-react';
import { toast } from 'sonner';
import { api } from '../../api/client';
import type { Bot, InboxItem } from '../../api/types';
import { useAppStore, type ChatMessage, type ThreadProjection } from '../../state/store';
import { formatMsg, getMessages } from '../../i18n';
import { AssistantAvatar, botDisplayName } from '../common/Avatar';
import { ChunkedMarkdown } from './ChunkedMarkdown';
import { ToolProgressPill } from './ToolProgressPill';
import { ArtifactCard, InboxItemCard, SwarmProgressCard } from './InteractiveCards';

function ThinkingAccordion({ thinking }: { thinking: string }) {
  const [open, setOpen] = useState(false);
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);

  if (!thinking.trim()) return null;

  return (
    <div className="mb-2">
      <button
        type="button"
        onClick={() => setOpen((v) => !v)}
        className="sand-transition inline-flex items-center gap-1 rounded-lg px-1.5 py-0.5 text-xs text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-secondary)]"
      >
        {open ? <ChevronDown className="h-3.5 w-3.5" /> : <ChevronRight className="h-3.5 w-3.5" />}
        <span>{t.chat.thinkingLabel}</span>
      </button>
      {open && (
        <div className="mt-1.5 rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-subtle)] px-3.5 py-2.5 text-xs leading-relaxed text-[var(--text-secondary)] whitespace-pre-wrap">
          {thinking}
        </div>
      )}
    </div>
  );
}

function SpeakButton({ text }: { text: string }) {
  const [state, setState] = useState<'idle' | 'loading' | 'playing'>('idle');
  const audioRef = useRef<HTMLAudioElement | null>(null);
  const urlRef = useRef<string | null>(null);
  const voiceTtsModel = useAppStore((s) => s.voiceTtsModel);
  const voiceTtsVoice = useAppStore((s) => s.voiceTtsVoice);
  const voiceProviderId = useAppStore((s) => s.voiceProviderId);
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);

  useEffect(() => {
    return () => {
      audioRef.current?.pause();
      if (urlRef.current) URL.revokeObjectURL(urlRef.current);
    };
  }, []);

  const stop = () => {
    audioRef.current?.pause();
    audioRef.current = null;
    if (urlRef.current) {
      URL.revokeObjectURL(urlRef.current);
      urlRef.current = null;
    }
    setState('idle');
  };

  const toggle = async () => {
    if (state === 'playing') {
      stop();
      return;
    }
    if (state === 'loading' || !text.trim()) return;
    setState('loading');
    try {
      const blob = await api.synthesizeSpeech({
        text: text.slice(0, 4000),
        model: voiceTtsModel || 'gpt-4o-mini-tts',
        voice: voiceTtsVoice || 'alloy',
        providerId: voiceProviderId || undefined,
      });
      const objectUrl = URL.createObjectURL(blob);
      urlRef.current = objectUrl;
      const audio = new Audio(objectUrl);
      audioRef.current = audio;
      audio.onended = () => stop();
      audio.onerror = () => stop();
      await audio.play();
      setState('playing');
    } catch (err) {
      stop();
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
    }
  };

  return (
    <button
      type="button"
      onClick={() => void toggle()}
      title={state === 'playing' ? t.chat.voiceStopPlay : t.chat.voicePlay}
      className="sand-transition mt-1.5 inline-flex items-center gap-1 rounded-lg px-1.5 py-0.5 text-[11px] text-[var(--text-muted)] opacity-60 hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] hover:opacity-100"
    >
      {state === 'loading' ? (
        <Loader2 className="h-3 w-3 animate-spin" />
      ) : state === 'playing' ? (
        <Square className="h-3 w-3 fill-current" />
      ) : (
        <Volume2 className="h-3 w-3" />
      )}
    </button>
  );
}

function MessageBubble({ message, bot }: { message: ChatMessage; bot: Bot }) {
  if (message.role === 'user') {
    return (
      <div className="flex justify-end py-1.5">
        <div className="max-w-[78%] rounded-[20px] rounded-br-[6px] bg-[var(--bubble-user-bg)] px-4 py-2.5 text-[14.5px] leading-relaxed text-[var(--bubble-user-fg)] whitespace-pre-wrap break-words">
          {message.content}
        </div>
      </div>
    );
  }

  return (
    <div className="group flex items-start gap-3 py-3">
      <div className="mt-0.5 hidden sm:block">
        <AssistantAvatar bot={bot} size="sm" />
      </div>
      <div className="min-w-0 flex-1">
        {message.thinking && <ThinkingAccordion thinking={message.thinking} />}
        {message.tools && message.tools.length > 0 && <ToolProgressPill tools={message.tools} />}
        {message.content && <ChunkedMarkdown content={message.content} />}
        {message.artifacts?.map((art) => (
          <ArtifactCard key={art.artifactId} artifact={art} />
        ))}
        {message.content && <SpeakButton text={message.content} />}
      </div>
    </div>
  );
}

export function MessageStream({
  bot,
  thread,
  threadInboxItems,
  onLoadOlder,
  onStarterClick,
}: {
  bot: Bot;
  thread: ThreadProjection;
  threadInboxItems: InboxItem[];
  onLoadOlder: () => void;
  onStarterClick: (prompt: string) => void;
}) {
  const parentRef = useRef<HTMLDivElement | null>(null);
  const stickToBottomRef = useRef(true);
  const starterPrompts = useAppStore((s) => s.starterPrompts);
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);

  const defaultStarters =
    starterPrompts.length > 0
      ? starterPrompts.slice(0, 3)
      : [...t.onboarding.templates.daily.starters];

  const hasStreaming = Boolean(
    thread.streamingText || thread.streamingThinking || thread.activeTools.length > 0,
  );
  const hasSwarm = thread.swarmWorkers.length > 0;
  const totalVirtualItems =
    thread.messages.length +
    (hasSwarm ? 1 : 0) +
    (hasStreaming ? 1 : 0) +
    threadInboxItems.length;

  const virtualizer = useVirtualizer({
    count: totalVirtualItems,
    getScrollElement: () => parentRef.current,
    estimateSize: () => 96,
    overscan: 6,
  });

  useEffect(() => {
    const el = parentRef.current;
    if (!el || !stickToBottomRef.current) return;
    el.scrollTop = el.scrollHeight;
  }, [
    thread.messages.length,
    thread.streamingText.length,
    thread.activeTools.length,
    threadInboxItems.length,
  ]);

  const handleScroll = () => {
    const el = parentRef.current;
    if (!el) return;
    const distanceFromBottom = el.scrollHeight - el.scrollTop - el.clientHeight;
    stickToBottomRef.current = distanceFromBottom < 120;
  };

  if (totalVirtualItems === 0) {
    return (
      <div className="flex flex-1 flex-col items-center justify-center overflow-y-auto px-5 pt-16 pb-6">
        <div className="w-full max-w-xl space-y-6 text-center">
          <div className="flex flex-col items-center gap-2">
            <h2 className="text-[22px] font-semibold tracking-tight text-[var(--text-primary)] sm:text-[26px]">
              {formatMsg(t.chat.emptyGreeting, { name: botDisplayName(bot) })}
            </h2>
            <p className="max-w-md text-[13px] leading-relaxed text-[var(--text-muted)]">
              {t.chat.emptySubtext}
            </p>
          </div>

          <div className="flex flex-wrap items-center justify-center gap-2">
            {defaultStarters.map((prompt, idx) => (
              <button
                key={idx}
                type="button"
                onClick={() => onStarterClick(prompt)}
                className="sand-transition group inline-flex max-w-full items-center gap-1.5 rounded-full border border-[var(--border-hairline)] bg-[var(--bg-subtle)] px-3.5 py-2 text-left text-xs text-[var(--text-secondary)] hover:border-[var(--border-strong)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
              >
                <span className="truncate">{prompt}</span>
                <ArrowUpRight className="h-3 w-3 shrink-0 opacity-45 transition group-hover:opacity-100" />
              </button>
            ))}
          </div>
        </div>
      </div>
    );
  }

  const msgCount = thread.messages.length;
  const swarmIndex = hasSwarm ? msgCount : -1;
  const streamIndex = hasStreaming ? msgCount + (hasSwarm ? 1 : 0) : -1;
  const inboxStartIndex = msgCount + (hasSwarm ? 1 : 0) + (hasStreaming ? 1 : 0);

  return (
    <div
      ref={parentRef}
      onScroll={handleScroll}
      className="flex-1 overflow-y-auto px-3 pt-16 pb-4 sm:px-6"
    >
      <div className="mx-auto w-full max-w-3xl">
        {thread.nextBeforeSeq > 0 && (
          <div className="mb-4 flex justify-center">
            <button
              type="button"
              onClick={onLoadOlder}
              className="sand-transition rounded-full border border-[var(--border-hairline)] bg-[var(--bg-subtle)] px-3.5 py-1 text-xs text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]"
            >
              {t.chat.loadOlder}
            </button>
          </div>
        )}

        <div
          style={{
            height: `${virtualizer.getTotalSize()}px`,
            width: '100%',
            position: 'relative',
          }}
        >
          {virtualizer.getVirtualItems().map((vRow) => {
            const idx = vRow.index;
            let content: React.ReactNode = null;

            if (idx < msgCount) {
              const msg = thread.messages[idx]!;
              content = <MessageBubble message={msg} bot={bot} />;
            } else if (idx === swarmIndex) {
              content = <SwarmProgressCard workers={thread.swarmWorkers} />;
            } else if (idx === streamIndex) {
              content = (
                <div className="flex items-start gap-3 py-3">
                  <div className="mt-0.5 hidden sm:block">
                    <AssistantAvatar bot={bot} size="sm" />
                  </div>
                  <div className="min-w-0 flex-1">
                    {thread.streamingThinking && (
                      <ThinkingAccordion thinking={thread.streamingThinking} />
                    )}
                    {thread.activeTools.length > 0 && (
                      <ToolProgressPill tools={thread.activeTools} />
                    )}
                    {thread.streamingText && (
                      <ChunkedMarkdown content={thread.streamingText} streaming />
                    )}
                  </div>
                </div>
              );
            } else {
              const item = threadInboxItems[idx - inboxStartIndex];
              if (item) {
                content = (
                  <div className="py-2">
                    <InboxItemCard item={item} />
                  </div>
                );
              }
            }

            return (
              <div
                key={vRow.key}
                data-index={idx}
                ref={virtualizer.measureElement}
                style={{
                  position: 'absolute',
                  top: 0,
                  left: 0,
                  width: '100%',
                  transform: `translateY(${vRow.start}px)`,
                }}
              >
                {content}
              </div>
            );
          })}
        </div>
      </div>
    </div>
  );
}
