import { signOut } from '../../state/logout';
import { useEffect, useLayoutEffect, useRef, useState } from 'react';
import { createPortal } from 'react-dom';
import { ArrowUp, ArrowDown, Bell, Copy, Eye, EyeOff, Pencil, Mail, CheckCheck, LogOut, AppWindow, Check, ChevronRight, FolderPlus, Pin, PinOff, Settings, Trash2 } from 'lucide-react';
import { toast } from 'sonner';
import { api } from '../../api/client';
import type { Bot, InboxItem } from '../../api/types';
import { removeBot, useAppStore } from '../../state/store';
import { getMessages } from '../../i18n';
import { botDisplayName } from '../common/Avatar';

export type MenuPosition = { x: number; y: number; botId?: string; sectionId?: string };
export type OpenBotMenu = (position: MenuPosition) => void;

export function firstRequestFor(bot: Bot, items: InboxItem[]) {
  return items.find(item => item.status === 'OPEN' && (item.bot_id ? item.bot_id === bot.bot_id :
    !!item.thread_id && item.thread_id === (bot.main_thread_id || bot.thread_id)));
}

export async function changeVisibility(bot: Bot) {
  const store = useAppStore.getState();
  try {
    const updated = await api.patchBot(bot.bot_id, { hidden: !bot.hidden });
    if (store.sessionEpoch === useAppStore.getState().sessionEpoch) store.upsertBot(updated);
  } catch { toast.error(getMessages(store.locale).common.unknownError); }
}

export function BotContextMenu({ position, close, rename, move }: {
  position: MenuPosition; close: () => void; rename: (id: string) => void; move: (bot?: Bot, destination?: string) => void;
}) {
  const ref = useRef<HTMLDivElement>(null);
  const bot = useAppStore(s => s.bots.find(b => b.bot_id === position.botId));
  const unread = useAppStore(s => !!bot && s.unreadByBot[bot.bot_id]);
  const pinned = useAppStore(s => !!bot && s.pinnedBotIds.includes(bot.bot_id));
  const sections = useAppStore(s => s.sidebarSections);
  const index = sections.findIndex(s => s.id === position.sectionId);
  const section = sections[index];
  const current = sections.find(s => bot && s.botIds.includes(bot.bot_id));
  const locale = useAppStore(s => s.locale);
  const t = getMessages(locale);
  const zh = locale === 'zh-CN';
  const state = useAppStore.getState();
  const [moving, setMoving] = useState(false);
  const [copied, setCopied] = useState(false);
  const [confirming, setConfirming] = useState(false);
  const [deleting, setDeleting] = useState(false);
  const removeLabel = zh ? '删除' : 'Delete';
  const createLabel = zh ? '新建分组' : 'Create section';
  function reorder(delta: number) {
    const next = [...sections];
    next.splice(index, 1);
    next.splice(index + delta, 0, section);
    state.setSidebarSections(next);
  }
  useLayoutEffect(() => {
    const card = ref.current;
    if (!card) { close(); return; }
    if (!confirming) {
      card.style.top = `${Math.max(8, Math.min(position.y - (bot || section ? 0 : card.offsetHeight), window.innerHeight - card.offsetHeight - 8))}px`;
    }
    const submenu = card.querySelector<HTMLElement>('[data-move]');
    if (submenu) {
      const anchor = card.querySelector('[aria-haspopup]')!.getBoundingClientRect();
      const rect = card.getBoundingClientRect();
      const left = rect.right + submenu.offsetWidth <= window.innerWidth ? rect.right - 2 : rect.left - submenu.offsetWidth + 2;
      submenu.style.left = `${Math.max(8, left)}px`;
      submenu.style.top = `${Math.max(8, Math.min(anchor.top, window.innerHeight - submenu.offsetHeight - 8))}px`;
    }
    if (!moving) card.querySelector('button')?.focus({ preventScroll: true });
    const outside = (event: Event) => { if (!event.composedPath().includes(card) && !deleting) close(); };
    const escape = (event: KeyboardEvent) => {
      if (event.key !== 'Escape' || deleting) return;
      event.stopPropagation();
      if (moving) setMoving(false); else close();
    };
    const controller = new AbortController();
    const options = { signal: controller.signal, capture: true };
    card.addEventListener('contextmenu', e => {
      e.preventDefault();
      e.stopPropagation();
    }, options);
    window.addEventListener('pointerdown', outside, options);
    window.addEventListener('keydown', escape, options);
    if (!confirming) {
      window.addEventListener('scroll', outside, options);
      window.addEventListener('resize', close, options);
    }
    return () => controller.abort();
  }, [position, !!bot, section, close, moving, confirming, deleting]);
  useEffect(() => {
    if (!copied || confirming || moving) return;
    const fade = !window.matchMedia?.('(prefers-reduced-motion: reduce)').matches
      ? ref.current?.animate?.([{ opacity: 1 }, { opacity: 0 }], { delay: 900, duration: 200, fill: 'forwards' }) : undefined;
    const timer = setTimeout(close, 1100);
    return () => { clearTimeout(timer); fade?.cancel(); };
  }, [copied, close, confirming, moving]);

  async function remove() {
    if (section) {
      state.setSidebarSections(sections.filter(s => s !== section));
      close();
      return;
    }
    if (!bot || bot.is_primary || deleting) return;
    setDeleting(true);
    try {
      if (await removeBot(bot)) toast.success(t.botManage.deleted);
    } catch (error) { toast.error(error instanceof Error ? error.message : t.common.unknownError); }
    finally { close(); }
  }
  async function copyConversation() {
    const id = bot?.main_thread_id || bot?.thread_id;
    if (!id) return toast.error(t.common.unknownError);
    try {
      await navigator.clipboard.writeText(id);
      setCopied(true);
    } catch { toast.error(t.common.unknownError); }
  }
  function action(Icon: typeof Pin, label: string, run: () => void, options: { stay?: boolean; danger?: boolean; more?: boolean; disabled?: boolean } = {}) {
    return <button type="button" role="menuitem" disabled={options.disabled} aria-haspopup={options.more ? 'menu' : undefined}
      aria-expanded={options.more ? moving : undefined} onMouseEnter={e => { if (!e.currentTarget.closest('[data-move]')) setMoving(!!options.more); }}
      className={`flex disabled:opacity-40 h-[34px] w-full items-center gap-2.5 rounded-lg px-2.5 hover:bg-white/10 focus-visible:bg-white/10 ${options.danger ? 'text-red-400' : ''}`}
      onClick={() => { if (!options.stay) close(); else if (copied) setCopied(false); run(); }}><Icon size={15} className="shrink-0" /><span className="truncate">{label}</span>{options.more && <ChevronRight className="ml-auto" size={14} />}</button>;
  }
  const rule = <hr className="my-1 border-white/10" />;
  if ((position.botId && !bot) || (position.sectionId && !section)) return null;
  if (confirming && (section || (bot && !bot.is_primary))) return createPortal(
    <div className="fixed inset-0 z-[60] grid place-items-center bg-black/65 p-4">
      <div ref={ref} data-sidebar-menu role="dialog" aria-modal="true" aria-labelledby="delete-bot-name"
        onKeyDown={e => {
          if (e.key !== 'Tab') return;
          e.preventDefault();
          const buttons = e.currentTarget.querySelectorAll('button');
          buttons[document.activeElement === buttons[0] ? 1 : 0].focus();
        }} className="w-full max-w-sm rounded-2xl border border-white/10 bg-[#202020] p-5 text-white shadow-2xl">
        <h2 id="delete-bot-name" className="break-words text-lg font-semibold">{removeLabel} {section ? section.name : botDisplayName(bot!)}?</h2>
        <p className="my-4 text-sm text-white/70">{section ? (zh ? '助手将移至未分组，聊天记录会保留。' : 'Bots will return to Ungrouped. Chats will be kept.') : t.botManage.deleteConfirm}</p>
        <div className="flex justify-end gap-2 text-sm">
          <button disabled={deleting} className="rounded-full bg-white/10 px-4 py-2" onClick={close}>{t.common.cancel}</button>
          <button disabled={deleting} className="rounded-full bg-red-600 px-4 py-2" onClick={remove}>{removeLabel}</button>
        </div>
      </div>
    </div>, document.body);
  return createPortal(
    <div ref={ref} data-sidebar-menu role="menu" className="fixed z-[60] max-h-[calc(100dvh-16px)] w-[224px] max-w-[calc(100vw-16px)] overflow-y-auto rounded-xl border border-white/10 bg-[#202020] px-1.5 py-1.5 text-[13.5px] text-white shadow-2xl"
      style={{ left: Math.max(8, Math.min(position.x, window.innerWidth - 232)) }}
      onKeyDown={e => {
        if (e.key !== 'ArrowDown' && e.key !== 'ArrowUp') return;
        e.preventDefault();
        const items = Array.from(e.currentTarget.querySelectorAll<HTMLButtonElement>('button:not(:disabled)'));
        const index = items.findIndex(item => item === document.activeElement);
        items[(index + (e.key === 'ArrowDown' ? 1 : -1) + items.length) % items.length].focus();
      }} onClick={e => e.stopPropagation()} onContextMenu={e => e.preventDefault()}>
      {section ? <>
        {action(Pencil, zh ? '重命名' : 'Rename', () => rename(section.id))}
        {action(ArrowUp, zh ? '上移' : 'Move up', () => reorder(-1), { disabled: index === 0 })}
        {action(ArrowDown, zh ? '下移' : 'Move down', () => reorder(1), { disabled: index === sections.length - 1 })}
        {action(Trash2, removeLabel, () => setConfirming(true), { danger: true, stay: true })}
        {rule}
        {action(FolderPlus, createLabel, () => move(), { disabled: sections.length >= 100 })}
      </> : bot ? <>
        {action(pinned ? PinOff : Pin, pinned ? t.sidebar.unpin : zh ? '置顶' : 'Pin', () => state.togglePinBot(bot.bot_id))}
        {!pinned && action(FolderPlus, zh ? '移动到' : 'Move to', () => setMoving(true), { stay: true, more: true })}
        {!pinned && moving && <div data-move role="menu" className="fixed z-10 max-h-[calc(100dvh-16px)] w-52 overflow-auto rounded-xl border border-white/10 bg-[#202020] p-1.5 shadow-2xl">
          {sections.map(s => <div key={s.id}>{action(current === s ? Check : FolderPlus, s.name, () => move(bot, s.id), { disabled: current === s })}</div>)}
          {current && action(FolderPlus, zh ? '未分组' : 'Ungrouped', () => move(bot, ''))}
          {rule}
          {action(FolderPlus, createLabel, () => move(bot), { disabled: sections.length >= 100 })}
        </div>}
        {unread ? action(CheckCheck, zh ? '标为已读' : 'Mark as read', () => state.markBotRead(bot.bot_id))
          : action(Mail, zh ? '标为未读' : 'Mark as unread', () => state.markBotUnread(bot.bot_id))}
        {action(AppWindow, zh ? '新窗口' : 'New window', () => window.open(`/assistant/${encodeURIComponent(bot.bot_id)}`, '_blank', 'popup,noopener,noreferrer'))}
        {rule}
        {action(copied ? Check : Copy, zh ? '复制对话 ID' : 'Copy conversation ID', copyConversation, { stay: true })}
        {rule}
        {action(bot.hidden ? Eye : EyeOff, bot.hidden ? (zh ? '在侧栏显示' : 'Show in sidebar')
          : (zh ? '从侧栏隐藏' : 'Hide from sidebar'), () => changeVisibility(bot))}
        {!bot.is_primary && action(Trash2, removeLabel, () => setConfirming(true), { danger: true, stay: true })}
      </> : <>
        {action(Settings, t.sidebar.settings, () => { state.setMobileSidebarOpen(false); state.setSettingsOpen(true); })}
        {action(Bell, t.sidebar.needsYou, () => { state.setMobileSidebarOpen(false); state.setNeedsYouOpen(true); })}
        {rule}
        {action(LogOut, t.auth.logout, signOut)}
      </>}
    </div>, document.body,
  );
}
