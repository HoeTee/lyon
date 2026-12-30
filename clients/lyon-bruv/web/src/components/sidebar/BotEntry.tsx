import { useEffect, useRef, useState, type MouseEvent } from 'react';
import { createPortal } from 'react-dom';
import type { Bot } from '../../api/types';
import { formatMsg, getMessages } from '../../i18n';
import { useAppStore } from '../../state/store';
import { botView } from '../chat/FloatingTaskBar';
import { BotIndicator } from '../chat/ToolProgressPill';
import { AssistantAvatar, botDisplayName } from '../common/Avatar';
import { firstRequestFor, type OpenBotMenu } from './BotContextMenu';

export type EntryProps = {
  rail: boolean;
  onSelect: (bot: Bot) => void;
  onMenu: OpenBotMenu;
};

function useCelebration(botId: string, waiting: boolean) {
  const nonce = useAppStore(s => s.celebrateNonceByBot[botId]);
  const previous = useRef(nonce);
  const [key, setKey] = useState<number>();
  useEffect(() => {
    const changed = previous.current !== nonce;
    previous.current = nonce;
    if (!changed || !nonce || waiting) {
      setKey(undefined);
      return;
    }
    setKey(nonce);
    const timer = window.setTimeout(() => setKey(undefined), 1800);
    return () => clearTimeout(timer);
  }, [nonce, waiting]);
  return key;
}

export function BotEntry({ bot, rail, pinned = false, view, onSelect, onMenu }: EntryProps & { bot: Bot; pinned?: boolean; view?: ReturnType<typeof botView> }) {
  const locale = useAppStore(s => s.locale);
  const thread = useAppStore(s => !view ? s.threads[bot.main_thread_id || bot.thread_id] : undefined);
  const unread = useAppStore(s => s.unreadByBot[bot.bot_id]);
  const selected = useAppStore(s => (s.manageBotId ?? s.selectedBotId) === bot.bot_id);
  const { indicator, preview } = view ?? botView(bot, thread, locale);
  const request = useAppStore(s => firstRequestFor(bot, s.inboxItems));
  const celebrateKey = useCelebration(bot.bot_id, !!request);
  const t = getMessages(locale);
  const raw = request?.payload_json?.reason;
  const reason = (typeof raw === 'string' && raw.trim() || request?.title || '').replace(/^\s*Take control(?:\s*[:：]|$)\s*/i, '').trim();
  const summary = !request ? preview : reason ? formatMsg(t.sidebar.waitingForYou, { reason }) : t.chat.waitingYou;
  const mood = request ? 'waiting' : celebrateKey ? 'celebrate' : indicator === 'static' ? 'idle' : 'working';
  const dots = mood === 'working' && indicator === 'dots';
  const size = pinned && !rail ? 'lg' : 'md';
  const dot = (request || unread) && <span aria-hidden="true" className={`sidebar-dot ${request ? 'sidebar-request' : 'sidebar-unread'} ${rail ? 'sidebar-dot-rail' : pinned ? 'sidebar-dot-pin' : 'mr-1.5'}`} />;
  const name = botDisplayName(bot);
  const [anchor, setAnchor] = useState<DOMRect>();
  const dwell = useRef<number>(undefined);
  const press = useRef<number>(undefined);
  const held = useRef(false);
  const row = useRef<HTMLDivElement>(null);
  function dismiss() {
    clearTimeout(dwell.current);
    setAnchor(undefined);
  }
  function show(button: HTMLElement) {
    if (!rail && !pinned) return;
    clearTimeout(dwell.current);
    dwell.current = window.setTimeout(() => {
      if (!document.querySelector('[data-sidebar-menu]')) setAnchor(button.getBoundingClientRect());
    }, 300);
  }
  function menu(x: number, y: number) {
    clearTimeout(press.current);
    dismiss();
    onMenu({ x, y, botId: bot.bot_id });
  }
  function contextMenu(e: MouseEvent<HTMLDivElement>) {
    e.preventDefault();
    e.stopPropagation();
    if (!held.current) menu(e.clientX, e.clientY);
  }
  useEffect(() => {
    const controller = new AbortController();
    const options = { capture: true, passive: false, signal: controller.signal };
    row.current!.addEventListener('contextmenu', e => e.preventDefault(), options);
    row.current!.addEventListener('touchend', e => {
      if (!held.current) return;
      e.preventDefault();
      e.stopPropagation();
    }, options);
    return () => {
      controller.abort();
      clearTimeout(dwell.current);
      clearTimeout(press.current);
    };
  }, []);
  useEffect(() => {
    if (!anchor) return;
    window.addEventListener('scroll', dismiss, true);
    window.addEventListener('resize', dismiss);
    return () => {
      window.removeEventListener('scroll', dismiss, true);
      window.removeEventListener('resize', dismiss);
    };
  }, [anchor]);
  return <div ref={row} data-bot-entry={bot.bot_id} style={{ WebkitTouchCallout: 'none' }}
    className={`relative w-full select-none touch-manipulation ${rail ? 'mb-1 h-[52px]' : pinned ? '' : 'mb-1 h-[54px] px-3'}`}
    onContextMenuCapture={e => e.preventDefault()} onContextMenu={contextMenu}
    onPointerDown={e => {
      held.current = false;
      dismiss();
      if (e.pointerType !== 'touch') return;
      const { clientX, clientY } = e;
      press.current = window.setTimeout(() => { held.current = true; menu(clientX, clientY); }, 500);
    }}
    onPointerUp={() => clearTimeout(press.current)} onPointerCancel={() => clearTimeout(press.current)}
    onPointerMove={e => { if (e.pointerType === 'touch') clearTimeout(press.current); }}>
    <button type="button" aria-label={name} aria-current={selected} aria-haspopup="menu"
      aria-description={request ? summary : unread ? t.sidebar.unread : undefined}
      className={`flex w-full select-none items-center rounded-xl transition-colors ${selected ? 'bg-[var(--bg-active)]' : 'hover:bg-[var(--bg-hover)]'} ${rail ? 'mx-auto h-full max-w-[52px] justify-center' : pinned ? 'h-[104px] flex-col gap-1.5 px-1 pt-3' : 'h-full gap-2.5 px-2 text-left'}`}
      onClick={e => { dismiss(); if (!held.current || !e.detail) onSelect(bot); held.current = false; }}
      onKeyDown={e => {
        if (e.key === 'Escape') dismiss();
        if (e.key !== 'ContextMenu' && !(e.shiftKey && e.key === 'F10')) return;
        e.preventDefault();
        const rect = e.currentTarget.getBoundingClientRect();
        menu(rect.left + 12, rect.bottom);
      }}
      onFocus={e => show(e.currentTarget)} onBlur={dismiss}
      onMouseEnter={e => show(e.currentTarget)} onMouseLeave={dismiss}>
      <span className={`sidebar-avatar relative grid shrink-0 place-items-center ${pinned && !rail ? 'size-14 [&>svg]:size-14' : 'size-9'}`}>
        {dots ? <BotIndicator bot={bot} indicator="dots" size={size} /> :
          <AssistantAvatar bot={bot} mood={mood} celebrateKey={celebrateKey} size={size} />}
        {(rail || pinned) && dot}
      </span>
      {!rail && (pinned ? <span className="w-full truncate text-[12.5px]">{name}</span> :
        <span className="min-w-0 flex-1 leading-5">
          <span className="block truncate text-[0.90625rem] font-medium">{name}</span>
          <span className={`block w-full truncate text-[0.8125rem] ${request ? 'sidebar-waiting' : dots ? 'grok-live-status' : 'text-[var(--text-secondary)]'}`}>{summary}</span>
        </span>)}
      {!rail && !pinned && dot}
    </button>
    {anchor && createPortal(<div role="tooltip" className="pointer-events-none fixed z-50 flex w-60 max-w-[calc(100vw-16px)] gap-2 rounded-xl border border-white/10 bg-[#202020] p-3 text-sm text-white shadow-xl"
      style={{ left: Math.max(8, Math.min(anchor.right + 10, window.innerWidth - 248)), top: Math.max(8, Math.min(anchor.top, window.innerHeight - 100)) }}>
      <AssistantAvatar bot={bot} size="sm" mood={request ? 'waiting' : 'idle'} />
      <div className="min-w-0"><strong className="block truncate">{name}</strong><div className={`line-clamp-2 ${request ? 'sidebar-waiting' : 'text-white/70'}`}>{summary}</div></div>
    </div>, document.body)}
  </div>;
}
