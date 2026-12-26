import { useLayoutEffect, useRef } from 'react';
import { createPortal } from 'react-dom';
import { Bell, CheckCheck, LogOut, PanelRight, Pin, PinOff, Settings, SlidersHorizontal, Trash2 } from 'lucide-react';
import { toast } from 'sonner';
import { api } from '../../api/client';
import type { Bot, InboxItem } from '../../api/types';
import { isBotWorking, useAppStore } from '../../state/store';
import { getMessages } from '../../i18n';
import { AssistantAvatar, botDisplayName } from '../common/Avatar';

export type MenuPosition = { x: number; y: number; botId?: string };
export type OpenBotMenu = (event: React.MouseEvent, bot: Bot) => void;

export function requestsFor(bot: Bot, items: InboxItem[]) {
  return items.filter(item => item.status === 'OPEN' && (item.bot_id ? item.bot_id === bot.bot_id :
    !!item.thread_id && item.thread_id === (bot.main_thread_id || bot.thread_id)));
}

export function RequestBadge({ bot }: { bot: Bot }) {
  const requests = requestsFor(bot, useAppStore(s => s.inboxItems));
  const t = getMessages(useAppStore(s => s.locale));
  if (!requests.length) return null;
  return <button type="button" title={`${t.sidebar.needsYou} (${requests.length})`}
    aria-label={`${botDisplayName(bot)} · ${t.sidebar.needsYou} (${requests.length})`}
    className="absolute left-0 top-0 z-10 flex items-start justify-start"
    onClick={() => {
      const state = useAppStore.getState();
      state.setMobileSidebarOpen(false);
      state.setNeedsYouOpen(true, requests[0].item_id);
    }}><span className="min-w-5 rounded-full bg-orange-500 px-1 text-center text-xs font-semibold leading-5 text-black">{requests.length}</span></button>;
}

export function BotContextMenu({ position, close, select }: {
  position: MenuPosition; close: () => void; select: (bot: Bot) => void;
}) {
  const ref = useRef<HTMLDivElement>(null);
  const bot = useAppStore(s => s.bots.find(b => b.bot_id === position.botId));
  const pinned = useAppStore(s => !!bot && s.pinnedBotIds.includes(bot.bot_id));
  const thread = useAppStore(s => bot && s.threads[bot.main_thread_id || bot.thread_id]);
  const inbox = useAppStore(s => s.inboxItems);
  const locale = useAppStore(s => s.locale);
  const t = getMessages(locale);
  const zh = locale === 'zh-CN';
  const state = useAppStore.getState();
  const working = bot && isBotWorking(bot, thread);
  const blocked = bot && requestsFor(bot, inbox).length > 0;
  useLayoutEffect(() => {
    const card = ref.current;
    if (!card) { close(); return; }
    card.style.top = `${Math.max(8, Math.min(position.y - (bot ? 0 : card.offsetHeight), window.innerHeight - card.offsetHeight - 8))}px`;
    const outside = (event: Event) => { if (!event.composedPath().includes(card)) close(); };
    const escape = (event: KeyboardEvent) => { if (event.key === 'Escape') close(); };
    const controller = new AbortController();
    const options = { signal: controller.signal, capture: true };
    window.addEventListener('pointerdown', outside, options);
    window.addEventListener('keydown', escape, options);
    window.addEventListener('scroll', outside, options);
    window.addEventListener('resize', close, options);
    return () => controller.abort();
  }, [position, bot, close]);

  async function remove() {
    if (!bot || bot.is_primary || !window.confirm(t.botManage.deleteConfirm)) return;
    try {
      await api.deleteBot(bot.bot_id);
      state.setBots(useAppStore.getState().bots.filter(b => b.bot_id !== bot.bot_id));
      toast.success(t.botManage.deleted);
    } catch (error) { toast.error(error instanceof Error ? error.message : t.common.unknownError); }
  }
  async function signOut() {
    try { await api.logout(); } catch { toast.error(t.common.unknownError); return; }
    state.resetSessionState();
    toast.success(t.auth.logoutDone);
  }
  function action(Icon: typeof Pin, label: string, run: () => void, danger = false) {
    return <button type="button" className={`flex h-[34px] w-full items-center gap-2.5 rounded-lg px-2.5 hover:bg-white/10 ${danger ? 'text-red-400' : ''}`}
      onClick={() => { close(); run(); }}><Icon size={15} />{label}</button>;
  }
  if (position.botId && !bot) return null;
  return createPortal(
    <div ref={ref} data-sidebar-menu className="fixed z-50 max-h-[calc(100dvh-16px)] w-[224px] max-w-[calc(100vw-16px)] overflow-y-auto rounded-xl border border-white/10 bg-[#202020] px-1.5 py-1.5 text-[13.5px] text-white shadow-2xl"
      style={{ left: Math.max(8, Math.min(position.x, window.innerWidth - 240)) }}
      onClick={e => e.stopPropagation()} onContextMenu={e => e.preventDefault()}>
      {bot ? <>
        <div className="mb-1 flex items-center gap-2 border-b border-white/10 px-2 py-2.5">
          <AssistantAvatar bot={bot} size="sm" working={working} />
          <span className="min-w-0 flex-1 truncate font-medium">{botDisplayName(bot)}</span>
          <span className="rounded-full bg-white/10 px-2 py-1 text-[11px] text-white/70">{blocked ? t.sidebar.needsYou : working ? t.sidebar.statusWorking : t.sidebar.statusIdle}</span>
        </div>
        {action(pinned ? PinOff : Pin, pinned ? t.sidebar.unpin : t.sidebar.pin, () => state.togglePinBot(bot.bot_id))}
        {action(PanelRight, zh ? '打开详情' : 'Open Inspector', () => { select(bot); state.setDrawerOpen(true, 'activity'); })}
        {action(SlidersHorizontal, t.sidebar.manageBot, () => { state.setMobileSidebarOpen(false); state.setManageBotId(bot.bot_id); })}
        {action(CheckCheck, zh ? '标为已读' : 'Mark as read', () => state.markBotRead(bot.bot_id))}
        {!bot.is_primary && <><hr className="my-1 border-white/10" />{action(Trash2, t.botManage.deleteBot, remove, true)}</>}
      </> : <>
        {action(Settings, t.sidebar.settings, () => { state.setMobileSidebarOpen(false); state.setSettingsOpen(true); })}
        {action(Bell, t.sidebar.needsYou, () => { state.setMobileSidebarOpen(false); state.setNeedsYouOpen(true); })}
        <hr className="my-1 border-white/10" />
        {action(LogOut, t.auth.logout, signOut)}
      </>}
    </div>, document.body,
  );
}
