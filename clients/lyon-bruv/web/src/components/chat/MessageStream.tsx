import { autoUpdate, flip, offset, shift, useFloating } from '@floating-ui/react-dom';
import { createPortal } from 'react-dom';
import { InlineMentions, RelayRow } from './mentions';
import { lazy, Suspense, useEffect, useLayoutEffect, useRef, useState } from 'react';
import { useVirtualizer, type VirtualItem } from '@tanstack/react-virtual';
import {
  ArrowDown, Volume2, Square,
  Copy,
  Reply, Smile, SmilePlus, Ellipsis,
  ChevronDown,
  ChevronRight,
  AudioLines,
  ThumbsUp,
  ThumbsDown, X,
} from 'lucide-react';
import { toast } from 'sonner';
import type { Bot, InboxItem, ReplyTo, VoiceCall } from '../../api/types';
import { isPointAndChat, type ReplyTarget, toggleReaction, visibleReactions, botActivity, useAppStore, type ChatMessage, type ThreadProjection } from '../../state/store';
import { callDuration, saveCallFeedback, supportsCallComments, voiceTimeline, type CallRow } from './voiceTimeline';
import { formatMsg, getMessages } from '../../i18n';
import { messageGrouping } from '../../utils/messageGrouping';
import { speakVoice, unlockAudio } from '../../utils/audioOutput';
import { preserveNativeMenu } from '../../utils/contextMenu';
import { usePopover } from '../common/usePopover';
import { botDisplayName } from '../common/Avatar';
import { AssistantContent } from './WeatherCard';
import { FloatingTaskBar } from './FloatingTaskBar';
import { CaptureBadge } from './PointAndChat';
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

export interface SheetActions {
  text: string;
  requestId?: string;
  compact?: boolean;
  user: boolean;
  reply?: () => void;
  react?: (emoji: string) => void;
}

function CopyActions({ text, requestId, onClose }: Pick<SheetActions, 'text' | 'requestId'> & { onClose: () => void }) {
  const locale = useAppStore(s => s.locale);
  const t = getMessages(locale);
  function copy(value: string) {
    void copyMessage(value, t);
    onClose();
  }
  return <>
    <button type="button" onClick={() => copy(text)}><Copy size={14} />{t.common.copy}</button>
    <button type="button" disabled={!requestId?.trim()} className="disabled:opacity-40" onClick={() => requestId && copy(requestId)}>
      <Copy size={14} />{locale === 'zh-CN' ? '复制请求 ID' : 'Copy request ID'}
    </button>
  </>;
}

function useReadAloud(text: string, zh: boolean) {
  const [playback, setPlayback] = useState<AbortController>();
  useEffect(() => () => playback?.abort(), [playback]);
  function toggle() {
    if (playback) {
      playback.abort();
      setPlayback(undefined);
      return;
    }
    unlockAudio();
    const controller = new AbortController();
    setPlayback(controller);
    void speakVoice(text, controller.signal).catch(error => {
      if (!controller.signal.aborted && error?.name !== 'AbortError') toast.error(getMessages(useAppStore.getState().locale).common.unknownError);
    }).finally(() => { if (!controller.signal.aborted) setPlayback(undefined); });
  }
  return (close: () => void) => <button type="button" disabled={!text.trim()} onClick={() => { close(); toggle(); }}>
    {playback ? <Square size={14} /> : <Volume2 size={14} />}
    {playback ? (zh ? '停止朗读' : 'Stop reading') : (zh ? '朗读' : 'Read aloud')}
  </button>;
}

export function MessageActions({ text, reply, react, onClose, requestId, compact, user }: SheetActions & { onClose: () => void }) {
  const dialog = useRef<HTMLDialogElement>(null);
  const locale = useAppStore(s => s.locale);
  const t = getMessages(locale);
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
        <CopyActions text={text} requestId={requestId} onClose={onClose} />
        {!compact && reply && <button type="button" onClick={() => { dialog.current?.close(); onClose(); reply(); }}>
          <Reply size={16} className={user ? '-scale-x-100' : ''} />{t.chat.quote}
        </button>}
        {!compact && react && <div className="grid grid-cols-4 text-lg">{emojis.map(emoji => <button className="p-2" key={emoji} onClick={() => { react(emoji); onClose(); }}>{emoji}</button>)}</div>}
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

const EmojiPicker = lazy(() => import('./EmojiPicker'));
const emojis = ['👍', '❤️', '😂', '😮', '🎉', '🔥', '👀', '🙏'];

export function MessageBubble({
  threadId,
  message,
  group,
  voice,
  streaming,
  entering,
  onQuote,
  onLongPress,
}: {
  threadId: string;
  message: ChatMessage;
  voice?: { interrupted?: boolean };
  group: ReturnType<typeof messageGrouping>[number];
  streaming: boolean;
  entering: boolean;
  onQuote: (target: ReplyTarget) => void;
  onLongPress: (actions: SheetActions) => void;
}) {
  // Latch only at mount: a later delta must neither cancel nor restart the entrance.
  const [animate] = useState(entering);
  const user = message.role === 'user';
  const captures = user ? message.artifacts?.filter(isPointAndChat) : undefined;
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);
  const zh = locale === 'zh-CN';
  const me = useAppStore(s => s.user?.user_id);
  const caps = useAppStore(s => s.capabilities?.features);
  const readAloud = useReadAloud(message.content, zh);
  const [localEmoji, setLocalEmoji] = useState<string[]>([]);
  const standalone = !!voice && !message.message_id;
  const canReact = standalone || !!message.message_id && (!caps || !!caps.message_reactions);
  const canReply = standalone || !!message.message_id && (!caps || !!caps.reply_to);
  const id = message.message_id;
  const [menu, setMenu] = useState<'emoji' | 'picker' | 'more' | 'context' | null>(null);
  const { refs, floatingStyles } = useFloating({ placement: user ? 'bottom-end' : 'bottom-start', strategy: 'fixed', whileElementsMounted: autoUpdate,
    middleware: [offset(6), flip(), shift({ padding: 8, crossAxis: true })] });
  useEffect(() => {
    if (!menu) return;
    function outside(e: Event) {
      const reference = refs.reference.current;
      if (refs.floating.current?.contains(e.target as Node)) return;
      if (reference instanceof Element && reference.contains(e.target as Node)) return;
      setMenu(null);
    }
    function escape(e: KeyboardEvent) { if (e.key === 'Escape') setMenu(null); }
    function viewportChanged(e: Event) {
      if (refs.reference.current instanceof Element || e.composedPath().includes(refs.floating.current!)) return;
      setMenu(null);
    }
    window.addEventListener('scroll', viewportChanged, true);
    window.addEventListener('resize', viewportChanged);
    document.addEventListener('pointerdown', outside, true);
    document.addEventListener('contextmenu', outside, true);
    document.addEventListener('keydown', escape);
    return () => {
      window.removeEventListener('scroll', viewportChanged, true);
      window.removeEventListener('resize', viewportChanged);
      document.removeEventListener('pointerdown', outside, true);
      document.removeEventListener('contextmenu', outside, true);
      document.removeEventListener('keydown', escape);
    };
  }, [menu, refs]);
  function reply() {
    setMenu(null);
    if (!canReply) return;
    const excerpt = Array.from(message.content.trim().replace(/\s+/g, ' ')).slice(0, 500).join('');
    if (excerpt) onQuote({ threadId, messageId: id, excerpt });
  }
  function react(emoji: string) {
    setMenu(null);
    if (!canReact) return;
    if (standalone) return setLocalEmoji(items => items.includes(emoji) ? items.filter(item => item !== emoji) : [...items, emoji]);
    if (threadId && id) void toggleReaction(threadId, id, emoji).catch(() => toast.error(t.common.unknownError));
  }
  const reactions = visibleReactions(message);
  const attached = standalone ? localEmoji : [...new Set(reactions.map(r => r.emoji))];
  const prior = useRef(attached);
  useLayoutEffect(() => { prior.current = attached; });
  const openActions = (compact = false) => onLongPress({ text: message.content, user, compact, requestId: message.request_id,
    reply: canReply ? reply : undefined, react: !user && canReact ? react : undefined });
  const more = <button title={zh ? '更多' : 'More'} aria-expanded={menu === 'more'} onClick={e => { refs.setReference(e.currentTarget); setMenu(menu === 'more' ? null : 'more'); }}><Ellipsis size={14} /></button>;
  const reactButton = !user && canReact && <button title={zh ? '回应' : 'React'} aria-expanded={menu === 'emoji' || menu === 'picker'} onClick={e => { refs.setReference(e.currentTarget); setMenu(menu === 'emoji' || menu === 'picker' ? null : 'emoji'); }}><Smile size={14} /></button>;
  const replyButton = <button title={zh ? '回复' : 'Reply'} disabled={!canReply} onClick={reply}><Reply size={14} className={user ? '-scale-x-100' : ''} /></button>;
  const press = useRef<AbortController | null>(null);
  const cancelPress = () => press.current?.abort();
  useEffect(() => () => press.current?.abort(), []);
  return (
    <div className={`flex flex-col ${user ? 'items-end' : 'items-start'} ${group.gapClass}`}>
      {message.reply_to && <div className="mb-1 max-w-[80%] truncate rounded-full border border-current/15 px-2 py-1 text-xs text-[var(--text-muted)]">{message.reply_to.excerpt}</div>}
      <div className={captures?.length ? 'flex w-full items-center justify-end gap-2' : 'contents'}>
      <div
        data-role={voice && message.role} data-interrupted={voice?.interrupted}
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
            openActions();
          }, 450);
          signal.addEventListener('abort', () => window.clearTimeout(timer), { once: true });
        }}
        onTouchMove={cancelPress}
        onTouchEnd={cancelPress}
        onTouchCancel={cancelPress}
        onContextMenu={(event) => {
          const target = event.target as Element;
          if (event.defaultPrevented || preserveNativeMenu(target)) return;
          event.preventDefault();
          event.stopPropagation();
          if (!event.currentTarget.contains(target)) return;
          const pointerType = (event.nativeEvent as PointerEvent).pointerType;
          if (pointerType === 'touch' || (!pointerType && window.matchMedia?.('(pointer: coarse)').matches)) return;
          const { clientX, clientY, currentTarget } = event;
          refs.setReference({ contextElement: currentTarget, getBoundingClientRect: () => new DOMRect(clientX, clientY, 0, 0) });
          setMenu('context');
        }}
        className={`message-bubble ${voice ? 'voice-bubble' : ''} ${attached.length ? 'mt-5' : ''} ${animate ? 'grok-msg-enter' : ''} group relative min-w-0 max-w-[min(80%,560px)] rounded-[18px] px-3.5 py-2.5 text-[1.0rem] leading-[1.6] md:text-[0.96875rem] 2xl:text-[1.03125rem] [overflow-wrap:anywhere] ${
          user
            ? 'bg-[var(--bot-bubble-bg)] text-white'
            : 'bg-[var(--bg-surface)] dark:bg-[#1B1B1B] text-[var(--text-primary)]'
        }`}
      >
        {!!attached.length && <div className={`absolute bottom-[calc(100%-11px)] z-[1] flex gap-1 ${user ? '-left-4' : '-right-4 flex-row-reverse'}`}>
          {attached.map(emoji => <button key={emoji} className="reaction-pill rounded-full border border-white/10 bg-[#252525] px-2 py-0.5 text-sm"
            ref={el => {
              if (el && !prior.current.includes(emoji) && !window.matchMedia?.('(prefers-reduced-motion: reduce)')?.matches) {
                el.animate?.([{ transform: 'scale(.15)' }, { transform: 'scale(1.12)' }, { transform: 'scale(1)' }], 170);
              }
            }}
            disabled={!standalone && (!canReact || !reactions.some(r => r.user_id === me && r.emoji === emoji))} onClick={() => react(emoji)}>{emoji}</button>)}
        </div>}
        {voice ? <span>{message.content}</span> : user ? (
          <div className="whitespace-pre-wrap"><InlineMentions text={message.content} /></div>
        ) : (
          <>
            {message.thinking && <ThinkingAccordion thinking={message.thinking} />}
            {message.content && <AssistantContent zh={zh} content={message.content} streaming={streaming} />}
          </>
        )}
        {message.artifacts?.filter(a => !captures?.includes(a)).map(art => <ArtifactCard key={art.artifactId} artifact={art} />)}
        {message.failed && <p role="status" className="mt-2 text-xs text-rose-500">{locale === 'zh-CN' ? '回复已中断' : 'Reply interrupted'}</p>}
        {message.content && <div className={`message-compact-actions absolute top-1/2 -translate-y-1/2 text-[var(--text-muted)] [&>button]:grid [&>button]:place-items-center [&>button]:rounded-full [&>button:hover]:bg-[var(--bg-hover)] ${user ? 'right-full' : 'left-full'}`}>
          {reactButton}
          {canReply && replyButton}
          <button type="button" aria-label={zh ? '更多' : 'More'} aria-haspopup="dialog"
            onClick={() => { setMenu(null); openActions(true); }}><Ellipsis size={18} /></button>
        </div>}
        {(message.content || menu === 'context') && (
          <div data-open={!!menu}
            className={`message-hover-actions pointer-events-none absolute top-1/2 flex -translate-y-1/2 gap-[2px] text-[var(--text-muted)] opacity-0 transition-opacity duration-150 motion-reduce:transition-none group-focus-within:pointer-events-auto group-focus-within:opacity-100 group-hover:pointer-events-auto group-hover:opacity-100 [&>button]:grid [&>button]:size-6 [&>button]:place-items-center [&>button:hover]:text-[var(--text-primary)] ${user ? 'right-full pr-1.5' : 'left-full pl-1.5'}`}>
            {user ? more : reactButton}
            {replyButton}
            {!user && more}
            {menu && createPortal(<div data-popover ref={refs.setFloating} style={floatingStyles}
              className={`z-[100] max-h-[90dvh] max-w-[95vw] overflow-auto border border-white/10 bg-[#202020] text-sm text-white shadow-xl ${menu === 'more' || menu === 'context' ? 'grid w-[224px] rounded-xl p-1 [&>button]:flex [&>button]:items-center [&>button]:gap-2 [&>button]:rounded-lg [&>button]:p-2 [&>button:hover]:bg-white/10' : menu === 'emoji' ? 'flex rounded-full p-1 [&>button]:grid [&>button]:size-[30px] [&>button]:place-items-center [&>button]:rounded-full [&>button:hover]:bg-white/10' : 'rounded-2xl'}`}>
              {menu === 'picker' ? <Suspense fallback={<div className="h-[277px] w-[264px]" />}><EmojiPicker choose={react} /></Suspense> : menu === 'emoji' ? <>
                {['👍', '😀', '👎', '❤️', '😂'].map(emoji => <button className="text-lg" key={emoji} disabled={!canReact} onClick={() => react(emoji)}>{emoji}</button>)}
                <button aria-label={zh ? '更多表情' : 'More emoji'} disabled={!canReact} onClick={() => setMenu('picker')}><SmilePlus size={18} /></button>
              </> : <>
                {menu === 'context' && <>
                  <div className="flex justify-between border-b border-white/10 pb-1 text-lg [&>button]:grid [&>button]:size-8 [&>button]:place-items-center [&>button]:rounded-full [&>button:hover]:bg-white/10">
                    {['👍', '❤️', '😂', '😮', '🙏'].map(emoji => <button key={emoji} disabled={!canReact} onClick={() => react(emoji)}>{emoji}</button>)}
                    <button aria-label={zh ? '更多表情' : 'More emoji'} disabled={!canReact} onClick={() => setMenu('picker')}><SmilePlus size={18} /></button>
                  </div>
                  <button disabled={!canReply || !message.content.trim()} onClick={reply} className="disabled:opacity-40">
                    <Reply size={14} />{zh ? '回复' : 'Reply'}
                  </button>
                </>}
                <CopyActions text={message.content} requestId={message.request_id} onClose={() => setMenu(null)} />
                {menu === 'context' && !user && readAloud(() => setMenu(null))}
              </>}
            </div>, document.body)}
          </div>
        )}
      </div>
      {!!captures?.length && <div className="flex max-w-[12%] flex-wrap gap-1">{captures.map(file => <CaptureBadge key={file.artifactId} file={file} />)}</div>}
      </div>
    </div>
  );
}

function voiceTitle(call: VoiceCall, fallback: string) {
  const title = call.title?.trim();
  if (call.title_status === 'pending' || !title || /^voice chat$/i.test(title)) return fallback;
  if (!/^user:/i.test(title)) return title;
  const excerpt = title.slice(5).split(/(?:assistant|user):/i, 1)[0].trim().replace(/\s+/g, ' ');
  const chars = Array.from(excerpt);
  return chars.length > 48 ? chars.slice(0, 48).join('') + '…' : excerpt || fallback;
}

function VoiceCallRow({ entering, threadId, row, expanded, toggle, saving, rate, onQuote, onLongPress }: {
  threadId: string;
  entering: boolean;
  row: CallRow;
  expanded: boolean;
  toggle: () => void;
  saving: boolean;
  rate: (value: 'up' | 'down', comment?: string) => Promise<boolean>;
} & Pick<StreamProps, 'onQuote' | 'onLongPress'>) {
  const locale = useAppStore(s => s.locale);
  const zh = locale === 'zh-CN';
  const [animate] = useState(entering);
  const { call, transcript } = row;
  const [rating, setRating] = useState<'up' | 'down'>();
  const [comment, setComment] = useState('');
  const commentBox = useRef<HTMLTextAreaElement>(null);
  useLayoutEffect(() => { if (rating) commentBox.current?.focus(); }, [rating]);
  const title = voiceTitle(call, getMessages(locale).voiceSession.title);
  const { refs, floatingStyles } = useFloating<HTMLButtonElement>({ placement: 'bottom-start', strategy: 'fixed', whileElementsMounted: autoUpdate,
    middleware: [offset(6), flip(), shift({ padding: 8, crossAxis: true })] });
  const menu = usePopover(refs.floating);
  const card = useRef<HTMLDivElement>(null);
  const previousHeight = useRef(0);
  useLayoutEffect(() => {
    const el = card.current;
    const height = previousHeight.current;
    previousHeight.current = 0;
    if (!height || !el?.animate || window.matchMedia?.('(prefers-reduced-motion: reduce)').matches) return;
    const motion = el.animate([{ height: `${height}px` }, { height: `${el.offsetHeight}px` }],
      { duration: 180, easing: 'ease-out' });
    return () => motion.cancel();
  }, [expanded]);
  const fullText = expanded ? call.utterances?.map(u => `${u.role}: ${u.text}`).join('\n') ||
    transcript.map(m => `${m.role}: ${m.content}`).join('\n') || call.summary.trim() : '';
  const readAloud = useReadAloud(fullText, zh);
  const requestId = call.request_id || call.utterances?.find(u => u.request_id)?.request_id || transcript.find(m => m.request_id)?.request_id;
  function toggleCard() {
    previousHeight.current = card.current?.offsetHeight ?? 0;
    menu.setOpen(false);
    toggle();
  }
  const send = async (value: string) => {
    if (!rating || !await rate(rating, value)) return;
    setRating(undefined);
    setComment('');
  };
  const lines = expanded && call.utterances?.length ? call.utterances.map((u, seq): ChatMessage => {
    const linked = u.message_id ? transcript.find(m => m.message_id === u.message_id) :
      transcript[seq]?.role === u.role && transcript[seq].content === u.text ? transcript[seq] : undefined;
    return { ...linked, id: `${u.role}-${u.id}`, role: u.role, seq, content: u.text,
      message_id: linked?.message_id, request_id: u.request_id || linked?.request_id || call.request_id };
  }) : transcript;
  const groups = expanded ? messageGrouping(lines) : [];
  return (
    <div ref={card} onContextMenu={e => { if (!preserveNativeMenu(e.target as Element)) e.preventDefault(); }} className={`mt-2 w-full overflow-hidden ${expanded ? 'voice-archive rounded-2xl border border-[var(--border-hairline)] bg-[var(--bg-surface)]' : ''} ${animate ? 'grok-msg-enter' : ''}`}>
      <div className={rating ? 'mx-auto my-2 max-w-md rounded-2xl border border-[var(--border-hairline)] bg-[var(--bg-elevated)] p-2 shadow-sm' : undefined}>
      <div className="relative flex select-none h-10 items-center justify-center gap-0.5 px-10 text-xs text-[var(--text-muted)] [&>button]:rounded-full [&>button:hover]:bg-[var(--bg-hover)] [&>button:hover]:text-[var(--text-primary)]">
        {expanded && <div ref={menu.ref} className="absolute right-2 z-10">
          <button ref={refs.setReference} type="button" aria-expanded={menu.open} aria-label={zh ? '更多操作' : 'More actions'} title={zh ? '更多操作' : 'More actions'}
            onClick={() => menu.setOpen(!menu.open)} className="grid size-[23px] place-items-center rounded-full hover:bg-[var(--bg-hover)]">
            <Ellipsis size={16} />
          </button>
          {menu.open && createPortal(<div data-popover ref={refs.setFloating} style={floatingStyles}
            className="z-[100] grid max-h-[90dvh] w-40 max-w-[95vw] overflow-auto rounded-xl bg-[var(--bg-elevated)] p-1 text-xs text-[var(--text-primary)] shadow-xl ring-1 ring-[var(--border-hairline)] [&>button]:flex [&>button]:items-center [&>button]:gap-2 [&>button]:rounded-lg [&>button]:p-2 [&>button]:text-left [&>button:hover]:bg-[var(--bg-hover)]">
            <CopyActions text={fullText} requestId={requestId} onClose={() => menu.setOpen(false)} />
            {readAloud(() => menu.setOpen(false))}
          </div>, document.body)}
        </div>}
        <button key="title" type="button" aria-expanded={expanded} onClick={toggleCard}
          className="relative flex h-[27px] min-w-0 items-center gap-1.5 px-2 text-[var(--text-primary)]">
          <AudioLines size={14} className="shrink-0" />
          <span className="min-w-[2ch] truncate">{title}</span>
          <span className="shrink-0 tabular-nums">· {call.ended_at ? callDuration(call) : zh ? '通话中' : 'In progress'}</span>
        </button>
        {call.ended_at && (['up', 'down'] as const).map(value => {
          const Icon = value === 'up' ? ThumbsUp : ThumbsDown;
          const label = value === 'up' ? (zh ? '赞' : 'Good') : (zh ? '踩' : 'Bad');
          return <button key={value} type="button" aria-label={label} title={label} disabled={saving}
            aria-pressed={(rating ?? call.feedback) === value} onClick={() => {
              if (!supportsCallComments() || (!rating && call.feedback === value)) void rate(value);
              else setRating(rating === value ? undefined : value);
            }}
            className="grid size-7 shrink-0 place-items-center aria-pressed:bg-[var(--bg-hover)] aria-pressed:text-[var(--bot-accent)] disabled:opacity-50">
            <Icon size={14} fill={(rating ?? call.feedback) === value ? 'currentColor' : 'none'} />
          </button>;
        })}
        {expanded && <button type="button" aria-label={zh ? '收起' : 'Collapse'} onClick={toggleCard}
          className="absolute left-2 grid size-[27px] place-items-center"><X size={16} /></button>}
      </div>
      {rating && <div className="flex flex-wrap items-center justify-end gap-2 p-1 text-xs">
        <label className="grid w-full gap-2 text-[var(--text-secondary)]">{zh ? '添加评论' : 'Add a comment'}
        <textarea ref={commentBox} disabled={saving} className="w-full resize-none rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] p-3 text-sm text-[var(--text-primary)] focus:border-[var(--bot-accent)] focus:outline-none" maxLength={1000} value={comment}
          placeholder={zh ? '补充反馈（可选）' : 'Optional comment'} onChange={e => setComment(e.target.value)} />
        </label>
        <button className="rounded-full px-3 py-2 hover:bg-[var(--bg-hover)]" disabled={saving} onClick={() => send('')}>{zh ? '跳过评论' : 'Skip comment'}</button>
        <button className="rounded-full bg-[var(--text-primary)] px-4 py-2 font-medium text-[var(--bg-surface)] disabled:opacity-50" disabled={saving} onClick={() => send(comment.trim())}>{zh ? '发送' : 'Send'}</button>
      </div>}
      </div>
      {expanded && <div className={`voice-archive-body flex max-h-[300px] flex-col gap-2 overflow-y-auto overscroll-contain px-4 py-3 text-sm [overflow-wrap:anywhere] ${menu.open ? 'min-h-24' : ''}`}>
        {!call.utterances?.length && call.summary.trim() && <p className="mt-2 text-sm whitespace-pre-wrap text-[var(--text-secondary)] [overflow-wrap:anywhere]">{call.summary}</p>}
        {!lines.length && !call.summary && <p className="mt-2 text-center text-xs text-[var(--text-muted)]">{zh ? '暂无文字记录' : 'No transcript available'}</p>}
        {lines.map((message, index) => <MessageBubble threadId={threadId} key={message.id} message={message}
          voice={{ interrupted: call.utterances?.[index]?.interrupted }}
          group={groups[index]} streaming={message.id === 'stream'} entering={false}
          onQuote={onQuote} onLongPress={onLongPress} />)}
      </div>}
    </div>
  );
}

interface StreamProps {
  hiddenCall?: string;
  bot: Bot;
  thread: ThreadProjection;
  threadInboxItems: InboxItem[];
  onLoadOlder: () => void;
  onStarterClick: (prompt: string, reply_to?: ReplyTo) => void;
  onQuote: (target: ReplyTarget) => void;
  onLongPress: (actions: SheetActions) => void;
}

type Position = { offset: number; measurements: VirtualItem[]; unreadAfter?: string };

export function MessageStream(props: StreamProps) {
  const positions = useRef(new Map<string, Position>());
  return <ThreadStream key={props.thread.threadId} {...props} positions={positions.current} />;
}

function ThreadStream({
  hiddenCall,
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
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);

  const [expanded, setExpanded] = useState(new Set<string>());
  const [saving, setSaving] = useState(new Set<string>());
  async function rate(call: VoiceCall, value: 'up' | 'down', comment?: string) {
    const id = call.call_id;
    if (saving.has(id)) return false;
    setSaving(ids => new Set(ids).add(id));
    try {
      await saveCallFeedback(call, value, comment);
      return true;
    } catch {
      toast.error(locale === 'zh-CN' ? '反馈保存失败，请重试。' : 'Could not save feedback. Please try again.');
      return false;
    } finally {
      setSaving(ids => {
        const next = new Set(ids);
        next.delete(id);
        return next;
      });
    }
  }
  const { rows: messages, divider, jobs, pendingTurn } = voiceTimeline(thread, unreadAfter, hiddenCall);
  const previous = useRef(thread.messages);
  const pendingCall = useRef<string>(undefined);
  const enteringCall = !hiddenCall && pendingCall.current;
  useLayoutEffect(() => {
    if (hiddenCall) pendingCall.current = hiddenCall;
    else if (messages.some(m => m.id === `call-${pendingCall.current}`)) pendingCall.current = undefined;
    previous.current = thread.messages;
  });
  // ID-based diff also handles an optimistic echo and the final arriving together.
  const priorIds = thread.messages === previous.current ? undefined : new Set(previous.current.map(m => m.id));
  const takeovers = threadInboxItems.filter(i => i.kind === 'DESKTOP_TAKEOVER')
    .sort((a, b) => a.seq && b.seq ? a.seq - b.seq : Date.parse(a.created_at) - Date.parse(b.created_at));
  const openTakeover = takeovers.some(i => i.status === 'OPEN');
  const rows: (typeof messages[number] | InboxItem)[] = [...messages];
  for (const item of takeovers) {
    const created = Date.parse(item.created_at);
    if (item.status !== 'OPEN' && thread.nextBeforeSeq > 0 && messages.length &&
        (item.seq ? item.seq < thread.nextBeforeSeq : created < Date.parse(messages[0].createdAt ?? ''))) continue;
    const index = rows.findIndex(row => {
      if ('item_id' in row) return false;
      if ('seq' in row && row.optimistic) return true;
      if ('seq' in row && row.seq && item.seq) return row.seq > item.seq;
      const time = Date.parse(row.createdAt ?? '');
      return time > created || (time === created && row.role === 'user');
    });
    rows.splice(index < 0 ? rows.length : index, 0, item);
  }
  const keys = rows.map(row => 'item_id' in row ? `inbox-${row.item_id}` : row.id);
  const swarmIndex = thread.swarmWorkers.length ? keys.length : -1;
  if (swarmIndex >= 0) keys.push('swarm');
  const inboxStartIndex = keys.length;
  const otherItems = threadInboxItems.filter(i => i.kind !== 'DESKTOP_TAKEOVER');
  keys.push(...otherItems.map(item => `inbox-${item.item_id}`));
  const { status } = botActivity(bot, thread);
  const waitingOnCard = openTakeover || (status === 'WAITING' && takeovers.some(item => thread.activeTurnId &&
    (item.turn_id || item.payload_json?.turn_id) === thread.activeTurnId) && !otherItems.length);
  const taskTurn = thread.activeTurnId || (thread.activeTurnStatus === 'IDLE' && bot.progress_json?.turn_id);
  const submittingVoice = !!pendingTurn && pendingTurn === taskTurn && !!thread.voiceSubmission && (!hiddenCall || thread.voiceSubmission.callId === hiddenCall);
  const voiceTask = !!taskTurn && !jobs.has(taskTurn) && (submittingVoice || !!thread.voiceCalls?.some(call =>
    call.thread_id === thread.threadId && call.turn_ids.includes(taskTurn) && (call.call_id === hiddenCall || !!call.ended_at)));
  const generating = !voiceTask && !waitingOnCard && (['QUEUED', 'RUNNING', 'WAITING', 'PAUSED'].includes(status) || !!thread.streamingText || !!thread.streamingThinking);
  const taskIndex = generating ? keys.length : -1;
  // Swap the live row for an equally tall gap; its fading copy never changes list height.
  const lastTask = useRef<{ bot: Bot; thread: ThreadProjection }>(undefined);
  const [tail, setTail] = useState<typeof lastTask.current>();
  useLayoutEffect(() => {
    if (generating) lastTask.current = { bot, thread };
  }, [generating, bot, thread]);
  useLayoutEffect(() => {
    if (voiceTask) lastTask.current = undefined;
    if (generating || voiceTask) { setTail(undefined); return; }
    if (!lastTask.current) return;
    setTail(lastTask.current);
    lastTask.current = undefined;
    const timer = setTimeout(() => setTail(undefined), 100);
    return () => clearTimeout(timer);
  }, [generating, voiceTask]);
  if (taskIndex !== -1) keys.push(`task-${thread.activeTurnId}`);
  const totalVirtualItems = keys.length;
  const dividerIndex = divider < 0 ? -1 : rows.indexOf(messages[divider]);
  const groups = messageGrouping(rows.map(row => 'item_id' in row ? { role: 'system' as const, createdAt: row.created_at } : row), dividerIndex);
  const virtualizer = useVirtualizer({
    count: totalVirtualItems,
    getItemKey: (index) => keys[index],
    getScrollElement: () => parentRef.current,
    estimateSize: i => i === taskIndex ? 40 : 96,
    overscan: 6,
    paddingStart: thread.nextBeforeSeq > 0 ? 116 : 64,
    paddingEnd: generating ? 16 : 56,
    anchorTo: 'end',
    scrollEndThreshold: 32,
    initialOffset: saved?.offset,
    initialMeasurementsCache: saved?.measurements,
  });

  const lastFinal = messages.at(-1)?.id;
  const lastSeen = useRef(saved?.unreadAfter ?? lastFinal);
  const atBottom = useRef(!saved);
  useLayoutEffect(() => {
    if (!totalVirtualItems) return;
    if (atBottom.current) {
      lastSeen.current = lastFinal;
      virtualizer.scrollToEnd({ behavior: 'auto' });
    } else if (lastSeen.current && !unreadAfter) {
      setUnreadAfter(lastSeen.current);
    }
  }, [lastFinal, generating, totalVirtualItems, unreadAfter, virtualizer]);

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
    const updateJump = () => {
      if (atBottom.current) el.scrollTop = el.scrollHeight;
      setShowJump(el.scrollHeight - el.scrollTop - el.clientHeight > 160);
    };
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

  if (!thread.historyLoaded && totalVirtualItems === 0) return <p role="status" className="p-10 text-center">{t.common.loading}</p>;
  if (totalVirtualItems === 0) {
    return (
      <div className="flex h-full items-center justify-center px-5 text-center">
        <h2 className="text-[22px] font-semibold tracking-tight text-[var(--text-primary)] sm:text-[26px]">
          {formatMsg(t.chat.emptyGreeting, { name: botDisplayName(bot) })}
        </h2>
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
            const row = rows[index];
            const message = row && !('item_id' in row) ? row : undefined;
            const prompt = message && 'failure' in message && message.failure
              ? thread.messages.find(m => m.turnId === message.turnId && m.role === 'user') : undefined;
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
                    {groups[index].dateBreak && message.createdAt && (
                      <time dateTime={message.createdAt} className="mt-5 block text-center text-xs text-[var(--text-muted)]">
                        {new Date(message.createdAt).toDateString() === new Date().toDateString()
                          ? (locale === 'zh-CN' ? '今天' : 'Today') : new Date(message.createdAt).toLocaleDateString(locale)}{' '}
                        {new Date(message.createdAt).toLocaleTimeString(locale, { timeStyle: 'short' })}
                      </time>
                    )}
                    {index === dividerIndex && (
                      <div className="mt-4 flex items-center gap-2 text-[10px] font-medium text-[var(--bot-accent)]">
                        <span className="h-px flex-1 bg-current opacity-25" />
                        {t.chat.newMessages}
                        <span className="h-px flex-1 bg-current opacity-25" />
                      </div>
                    )}
                    {'call' in message ? <VoiceCallRow entering={enteringCall === message.call.call_id} threadId={thread.threadId} row={message} expanded={expanded.has(message.id)}
                      toggle={() => setExpanded(ids => {
                        const next = new Set(ids);
                        if (!next.delete(message.id)) next.add(message.id);
                        return next;
                      })}
                      saving={saving.has(message.call.call_id)} rate={(value, comment) => rate(message.call, value, comment)}
                      onQuote={onQuote} onLongPress={onLongPress} /> : message.peer ? <RelayRow peer={message.peer} /> : message.failure ? (
                        <div role="alert" className="my-4 text-sm text-rose-400">
                          {locale === 'zh-CN' ? '回复失败' : 'Reply failed'} · {message.failure}
                          <button disabled={!prompt || !!thread.activeTurnId || thread.activeTurnStatus === 'QUEUED'} className="ml-3 underline disabled:opacity-50" onClick={() => {
                            if (prompt) onStarterClick(prompt.content, prompt.reply_to);
                          }}>{t.common.retry}</button>
                        </div>
                      ) : <MessageBubble
                      threadId={thread.threadId}
                      message={message}
                      group={groups[index]}
                      streaming={message.id === 'stream'}
                      entering={!!message.liveAppend && !!priorIds && !priorIds.has(message.id)}
                      onQuote={onQuote}
                      onLongPress={onLongPress}
                    />}
                  </>
                ) : index === taskIndex ? (
                  <FloatingTaskBar bot={bot} thread={thread} />
                ) : index === swarmIndex ? (
                  <SwarmProgressCard workers={thread.swarmWorkers} />
                ) : (
                  <div className="py-2">
                    <InboxItemCard item={row && 'item_id' in row ? row : otherItems[index - inboxStartIndex]} />
                  </div>
                )}
              </div>
            );
          })}
          {!generating && !voiceTask && !waitingOnCard && tail && <div inert className="task-tail absolute inset-x-0 bottom-4 h-10 overflow-hidden"><FloatingTaskBar {...tail} /></div>}
        </div>
      </div>
      {showJump && (
        <button
          type="button"
          title={t.chat.scrollLatest}
          onClick={() => { atBottom.current = true; virtualizer.scrollToEnd(); }}
          className="jump-latest absolute bottom-2 left-1/2 z-20 grid size-8 -translate-x-1/2 place-items-center rounded-full border border-[var(--border-hairline)] bg-[var(--bg-surface)] text-[var(--text-primary)] shadow-md"
        >
          <ArrowDown size={16} />
        </button>
      )}
    </>
  );
}
