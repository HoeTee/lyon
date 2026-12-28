import { useEffect, useRef, useState, type MouseEvent } from 'react';
import { createPortal } from 'react-dom';
import type { Bot } from '../../api/types';
import { getMessages } from '../../i18n';
import { useAppStore } from '../../state/store';
import { botView } from '../chat/FloatingTaskBar';
import { BotIndicator } from '../chat/ToolProgressPill';
import { AssistantAvatar, botDisplayName } from '../common/Avatar';
import { RequestBadge, type OpenBotMenu } from './BotContextMenu';

export type EntryProps = {
  rail: boolean;
  onSelect: (bot: Bot) => void;
  onMenu: OpenBotMenu;
};

export function BotEntry({ bot, rail, pinned = false, view, onSelect, onMenu }: EntryProps & { bot: Bot; pinned?: boolean; view?: ReturnType<typeof botView> }) {
  const locale = useAppStore(s => s.locale);
  const thread = useAppStore(s => !view ? s.threads[bot.main_thread_id || bot.thread_id] : undefined);
  const unread = useAppStore(s => s.unreadByBot[bot.bot_id]);
  const selected = useAppStore(s => (s.manageBotId ?? s.selectedBotId) === bot.bot_id);
  const { indicator, preview: summary } = view ?? botView(bot, thread, locale);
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
    className={`relative select-none touch-manipulation ${rail ? 'mx-auto mb-1 size-[52px]' : pinned ? 'w-full' : 'mx-3 mb-1 h-[54px]'}`}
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
      className={`flex w-full select-none items-center rounded-xl transition-colors ${selected ? 'bg-[var(--bg-active)]' : 'hover:bg-[var(--bg-hover)]'} ${rail ? 'h-full justify-center' : pinned ? 'h-[104px] flex-col gap-1.5 px-1 pt-3' : 'h-full gap-2.5 px-2 text-left'}`}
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
      <span className={`grid shrink-0 place-items-center ${pinned && !rail ? 'size-14 [&>svg]:size-14' : 'size-9'}`}>
        <BotIndicator bot={bot} indicator={indicator} size={pinned && !rail ? 'lg' : 'md'} />
      </span>
      {!rail && (pinned ? <span className="w-full truncate text-[12.5px]">{name}</span> :
        <span className="min-w-0 flex-1 leading-5">
          <span className="block truncate text-[0.90625rem] font-medium">{name}</span>
          <span className={`block w-full truncate text-[0.8125rem] ${indicator === 'dots' ? 'grok-live-status' : 'text-[var(--text-secondary)]'}`}>{summary}</span>
        </span>)}
      {unread && <span className={`sidebar-unread ${rail || pinned ? 'absolute top-2 right-1' : 'mr-1'}`} aria-label={getMessages(locale).sidebar.unread} />}
    </button>
    <RequestBadge bot={bot} />
    {anchor && createPortal(<div role="tooltip" className="pointer-events-none fixed z-50 flex w-60 max-w-[calc(100vw-16px)] gap-2 rounded-xl border border-white/10 bg-[#202020] p-3 text-sm text-white shadow-xl"
      style={{ left: Math.max(8, Math.min(anchor.right + 10, window.innerWidth - 248)), top: Math.max(8, Math.min(anchor.top, window.innerHeight - 100)) }}>
      <AssistantAvatar bot={bot} size="sm" />
      <div className="min-w-0"><strong className="block truncate">{name}</strong><div className="line-clamp-2 text-white/70">{summary}</div></div>
    </div>, document.body)}
  </div>;
}
