import { useEffect, useLayoutEffect, useRef, useState } from 'react';
import { useVirtualizer, type VirtualItem } from '@tanstack/react-virtual';
import {
  ArrowDown,
  Copy,
  Reply,
  ChevronDown,
  ChevronRight,
  ArrowUpRight,
  Volume2,
  Square,
  Loader2,
} from 'lucide-react';
import { toast } from 'sonner';
import { api } from '../../api/client';
import type { Bot, InboxItem } from '../../api/types';
import { useAppStore, type ChatMessage, type ThreadProjection } from '../../state/store';
import { formatMsg, getMessages } from '../../i18n';
import { messageGrouping } from '../../utils/messageGrouping';
import { botDisplayName } from '../common/Avatar';
import { ChunkedMarkdown } from './ChunkedMarkdown';
import { FloatingTaskBar } from './FloatingTaskBar';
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

function SpeakButton({ text, labeled }: { text: string; labeled?: boolean }) {
  const [state, setState] = useState<'idle' | 'loading' | 'playing'>('idle');
  const mounted = useRef(false);
  const audioRef = useRef<HTMLAudioElement | null>(null);
  const urlRef = useRef<string | null>(null);
  const voiceTtsModel = useAppStore((s) => s.voiceTtsModel);
  const voiceTtsVoice = useAppStore((s) => s.voiceTtsVoice);
  const voiceProviderId = useAppStore((s) => s.voiceProviderId);
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);

  useEffect(() => {
    mounted.current = true;
    return () => {
      mounted.current = false;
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
      if (!mounted.current) return;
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
    >
      {state === 'loading' ? (
        <Loader2 className="h-3 w-3 animate-spin" />
      ) : state === 'playing' ? (
        <Square className="h-3 w-3 fill-current" />
      ) : (
        <Volume2 className="h-3 w-3" />
      )}
      {labeled && (state === 'playing' ? t.chat.voiceStopPlay : t.chat.voicePlay)}
    </button>
  );
}

export function MessageActions({ text, onQuote, onClose }: {
  text: string;
  onQuote: (text: string) => void;
  onClose: () => void;
}) {
  const dialog = useRef<HTMLDialogElement>(null);
  const t = getMessages(useAppStore((s) => s.locale));
  useLayoutEffect(() => {
    const element = dialog.current!;
    element.showModal();
    return () => element.close();
  }, []);
  return (
    <dialog ref={dialog} onCancel={onClose}
      onPointerDown={(event) => {
        if (event.target === event.currentTarget) onClose();
      }}
      className="fixed inset-x-0 top-auto bottom-[var(--keyboard-offset,0px)] mx-auto mb-3 w-[min(360px,92vw)] rounded-3xl bg-[var(--bg-surface)] text-[var(--text-primary)] shadow-xl backdrop:bg-black/40">
      <div className="pb-safe grid p-2 text-sm [&>button]:flex [&>button]:min-h-11 [&>button]:items-center [&>button]:gap-3 [&>button]:rounded-xl [&>button]:px-4 [&>button:active]:bg-[var(--bg-hover)]">
        <button type="button" onClick={() => { void copyMessage(text, t); onClose(); }}>
          <Copy size={16} />{t.common.copy}
        </button>
        <SpeakButton text={text} labeled />
        <button type="button" onClick={() => { dialog.current?.close(); onClose(); onQuote(text); }}>
          <Reply size={16} />{t.chat.quote}
        </button>
      </div>
    </dialog>
  );
}

async function copyMessage(text: string, t: ReturnType<typeof getMessages>) {
  try {
    await navigator.clipboard.writeText(text);
    toast.success(t.chat.codeCopied);
  } catch {
    toast.error(t.chat.copyFailed);
  }
}

function MessageBubble({
  message,
  group,
  streaming,
  entering,
  onQuote,
  onLongPress,
}: {
  message: ChatMessage;
  group: ReturnType<typeof messageGrouping>[number];
  streaming: boolean;
  entering: boolean;
  onQuote: (text: string) => void;
  onLongPress: (text: string) => void;
}) {
  // Latch only at mount: a later delta must neither cancel nor restart the entrance.
  const [animate] = useState(entering);
  const user = message.role === 'user';
  const t = getMessages(useAppStore((s) => s.locale));
  const press = useRef<AbortController | null>(null);
  const cancelPress = () => press.current?.abort();
  useEffect(() => () => press.current?.abort(), []);
  return (
    <div className={`flex ${user ? 'justify-end' : ''} ${group.gapClass}`}>
      <div
        style={group.corners}
        onTouchStart={(event) => {
          cancelPress();
          if (event.touches.length !== 1 || !message.content) return;
          const bubble = event.currentTarget;
          press.current = new AbortController();
          const { signal } = press.current;
          window.addEventListener('scroll', cancelPress, { capture: true, signal });
          const timer = window.setTimeout(() => {
            // Suppress the synthetic tap on the newly opened sheet at finger lift.
            bubble.addEventListener('touchend', (end) => end.preventDefault(), { signal, passive: false });
            onLongPress(message.content);
          }, 450);
          signal.addEventListener('abort', () => window.clearTimeout(timer), { once: true });
        }}
        onTouchMove={cancelPress}
        onTouchEnd={cancelPress}
        onTouchCancel={cancelPress}
        onContextMenu={(event) => {
          if (window.matchMedia('(pointer: coarse)').matches) event.preventDefault();
        }}
        className={`message-bubble ${animate ? 'grok-msg-enter' : ''} group relative min-w-0 max-w-[min(80%,560px)] rounded-[18px] px-3.5 py-2.5 text-[16px] leading-[1.6] md:text-[15.5px] 2xl:text-[16.5px] [overflow-wrap:anywhere] ${
          user
            ? 'bg-[var(--bot-bubble-bg)] text-white'
            : 'bg-[var(--bg-surface)] dark:bg-[#1B1B1B] text-[var(--text-primary)]'
        }`}
      >
        {user ? (
          <div className="whitespace-pre-wrap">{message.content}</div>
        ) : (
          <>
            {message.thinking && <ThinkingAccordion thinking={message.thinking} />}
            {message.tools?.length ? <ToolProgressPill tools={message.tools} /> : null}
            {message.content && <ChunkedMarkdown content={message.content} streaming={streaming} />}
            {message.artifacts?.map((art) => (
              <ArtifactCard key={art.artifactId} artifact={art} />
            ))}
          </>
        )}
        {message.content && (
          <div
            className={`message-hover-actions pointer-events-none absolute top-1/2 flex -translate-y-1/2 gap-[2px] text-[var(--text-muted)] opacity-0 transition-opacity duration-150 motion-reduce:transition-none group-focus-within:pointer-events-auto group-focus-within:opacity-100 group-hover:pointer-events-auto group-hover:opacity-100 [&>button]:grid [&>button]:size-6 [&>button]:place-items-center [&>button]:rounded-full [&>button:hover]:bg-[var(--bg-hover)] [&>button:hover]:text-[var(--text-primary)] ${
              user ? 'right-full pr-1.5' : 'left-full pl-1.5'
            }`}
          >
            <button type="button" title={t.common.copy} onClick={() => void copyMessage(message.content, t)}>
              <Copy size={14} />
            </button>
            <SpeakButton text={message.content} />
            <button type="button" title={t.chat.quote} onClick={() => onQuote(message.content)}>
              <Reply size={14} />
            </button>
          </div>
        )}
      </div>
    </div>
  );
}

interface StreamProps {
  bot: Bot;
  thread: ThreadProjection;
  threadInboxItems: InboxItem[];
  onLoadOlder: () => void;
  onStarterClick: (prompt: string) => void;
  onQuote: (text: string) => void;
  onLongPress: (text: string) => void;
}

type Position = { offset: number; measurements: VirtualItem[]; unreadAfter?: string };

export function MessageStream(props: StreamProps) {
  const positions = useRef(new Map<string, Position>());
  return <ThreadStream key={props.thread.threadId} {...props} positions={positions.current} />;
}

function ThreadStream({
  bot,
  thread,
  threadInboxItems,
  onLoadOlder,
  onStarterClick,
  onQuote,
  onLongPress,
  positions,
}: StreamProps & { positions: Map<string, Position> }) {
  const parentRef = useRef<HTMLDivElement>(null);
  const [saved] = useState(() => positions.get(thread.threadId));
  const [showJump, setShowJump] = useState(false);
  const [unreadAfter, setUnreadAfter] = useState(saved?.unreadAfter);
  const starterPrompts = useAppStore((s) => s.starterPrompts);
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);

  const defaultStarters =
    starterPrompts.length > 0 ? starterPrompts.slice(0, 3) : [...t.onboarding.templates.daily.starters];

  const messages = thread.messages.slice();
  if (thread.streamingText || thread.streamingThinking) {
    messages.push({
      id: 'stream',
      seq: 0,
      role: 'assistant',
      content: thread.streamingText,
      thinking: thread.streamingThinking,
    });
  }
  // Only the newly appended suffix can enter. History prepends and virtual remounts stay still.
  const previous = useRef({ messages: thread.messages, streaming: messages.length > thread.messages.length });
  useLayoutEffect(() => {
    previous.current = { messages: thread.messages, streaming: messages.length > thread.messages.length };
  }, [thread.messages, messages.length]);
  const appendedFrom = thread.messages === previous.current.messages ? thread.messages.length
    : previous.current.messages.length ? thread.messages.lastIndexOf(previous.current.messages.at(-1)!) + 1 : 0;
  const hasSwarm = thread.swarmWorkers.length > 0;
  const keys = messages.map((m) => m.id);
  const swarmIndex = hasSwarm ? messages.length : -1;
  if (hasSwarm) keys.push('swarm');
  const inboxStartIndex = keys.length;
  keys.push(...threadInboxItems.map((item) => `inbox-${item.item_id}`));
  const running = thread.activeTurnStatus !== 'IDLE' && thread.activeTurnStatus !== 'FAILED';
  const taskIndex =
    running || thread.activeTools.some((step) => step.status === 'running') ? keys.length : -1;
  if (taskIndex !== -1) keys.push(`task-${thread.activeTurnId}`);
  const totalVirtualItems = keys.length;
  const previousIndex = messages.findIndex((m) => m.id === unreadAfter);
  const divider = previousIndex >= 0 ? previousIndex + 1 : -1;
  const groups = messageGrouping(messages, divider);
  const virtualizer = useVirtualizer({
    count: totalVirtualItems,
    getItemKey: (index) => keys[index],
    getScrollElement: () => parentRef.current,
    estimateSize: () => 96,
    overscan: 6,
    paddingStart: thread.nextBeforeSeq > 0 ? 116 : 64,
    paddingEnd: 16,
    anchorTo: 'end',
    scrollEndThreshold: 32,
    initialOffset: saved?.offset,
    initialMeasurementsCache: saved?.measurements,
  });

  const lastFinal = thread.messages.at(-1)?.id;
  const lastSeen = useRef(saved?.unreadAfter ?? lastFinal);
  const atBottom = useRef(!saved);
  const streaming = messages.length > thread.messages.length;
  useLayoutEffect(() => {
    if (!totalVirtualItems) return;
    if (atBottom.current) {
      // A streaming bubble is inserted before the live task, so the last key may not change.
      const smooth = lastSeen.current !== undefined && lastSeen.current !== lastFinal && !streaming &&
        !window.matchMedia('(prefers-reduced-motion: reduce)').matches;
      lastSeen.current = lastFinal;
      virtualizer.scrollToEnd({ behavior: smooth ? 'smooth' : 'auto' });
    } else if (lastSeen.current && !unreadAfter) {
      setUnreadAfter(lastSeen.current);
    }
  }, [lastFinal, streaming, totalVirtualItems, unreadAfter, virtualizer]);

  useLayoutEffect(
    () => () => {
      if (atBottom.current) positions.delete(thread.threadId);
      else
        positions.set(thread.threadId, {
          offset: virtualizer.scrollOffset ?? 0,
          measurements: virtualizer.takeSnapshot(),
          unreadAfter: lastSeen.current,
        });
    },
    [positions, thread.threadId, virtualizer],
  );

  const hasRows = totalVirtualItems > 0;
  useLayoutEffect(() => {
    const el = parentRef.current;
    if (!el) return;
    const updateJump = () => setShowJump(el.scrollHeight - el.scrollTop - el.clientHeight > 160);
    const observer = new ResizeObserver(updateJump);
    observer.observe(el);
    observer.observe(el.firstElementChild!);
    return () => observer.disconnect();
  }, [hasRows]);

  const handleScroll = () => {
    const el = parentRef.current!;
    const distance = el.scrollHeight - el.scrollTop - el.clientHeight;
    atBottom.current = distance <= 32;
    setShowJump(distance > 160);
    if (atBottom.current) {
      lastSeen.current = lastFinal;
      setUnreadAfter(undefined);
    }
  };

  if (totalVirtualItems === 0) {
    return (
      <div className="flex h-full flex-col items-center justify-center overflow-y-auto px-5 pt-16 pb-6">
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

  return (
    <>
      <div
        ref={parentRef}
        onScroll={handleScroll}
        className="h-full overflow-x-hidden overflow-y-auto [overflow-anchor:none]"
      >
        <div className="grok-chat-column relative" style={{ height: virtualizer.getTotalSize() }}>
          {thread.nextBeforeSeq > 0 && (
            <div className="absolute inset-x-0 top-16 flex justify-center">
              <button
                type="button"
                onClick={onLoadOlder}
                className="sand-transition rounded-full border border-[var(--border-hairline)] bg-[var(--bg-subtle)] px-3.5 py-1 text-xs text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]"
              >
                {t.chat.loadOlder}
              </button>
            </div>
          )}

          {virtualizer.getVirtualItems().map(({ index, key, start }) => {
            const message = messages[index];
            return (
              <div
                key={key}
                data-index={index}
                ref={virtualizer.measureElement}
                className="absolute top-0 left-0 flow-root w-full"
                style={{ transform: `translateY(${start}px)` }}
              >
                {message ? (
                  <>
                    {index === divider && (
                      <div className="mt-4 flex items-center gap-2 text-[10px] font-medium text-[var(--bot-accent)]">
                        <span className="h-px flex-1 bg-current opacity-25" />
                        {t.chat.newMessages}
                        <span className="h-px flex-1 bg-current opacity-25" />
                      </div>
                    )}
                    <MessageBubble
                      message={message}
                      group={groups[index]}
                      streaming={message.id === 'stream'}
                      entering={message.id === 'stream' ? !previous.current.streaming : index >= appendedFrom && !!message.liveAppend}
                      onQuote={onQuote}
                      onLongPress={onLongPress}
                    />
                  </>
                ) : index === taskIndex ? (
                  <FloatingTaskBar bot={bot} thread={thread} />
                ) : index === swarmIndex ? (
                  <SwarmProgressCard workers={thread.swarmWorkers} />
                ) : (
                  <div className="py-2">
                    <InboxItemCard item={threadInboxItems[index - inboxStartIndex]} />
                  </div>
                )}
              </div>
            );
          })}
        </div>
      </div>
      {showJump && (
        <button
          type="button"
          title={t.chat.scrollLatest}
          onClick={() => virtualizer.scrollToEnd()}
          className="absolute bottom-3 left-1/2 z-20 grid size-8 -translate-x-1/2 place-items-center rounded-full border border-[var(--border-hairline)] bg-[var(--bg-surface)] text-[var(--text-primary)] shadow-md"
        >
          <ArrowDown size={16} />
        </button>
      )}
    </>
  );
}
