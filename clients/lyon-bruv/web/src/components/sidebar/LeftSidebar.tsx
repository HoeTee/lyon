import { useCallback, useState } from 'react';
import {
  CloudCog, LayoutGrid, MoreHorizontal, PanelLeftClose, PanelLeftOpen, Pin, Plus, Search, Eye, EyeOff, ChevronDown, X,
} from 'lucide-react';
import type { Bot } from '../../api/types';
import { BotContextMenu, changeVisibility, RequestBadge, type MenuPosition, type OpenBotMenu } from './BotContextMenu';
import { partitionBots, isBotWorking, useAppStore } from '../../state/store';
import { getMessages } from '../../i18n';
import { AssistantAvatar, botDisplayName } from '../common/Avatar';
import { PinnedBotGrid } from './PinnedBotGrid';

export function LeftSidebar({ mobile = false, rail = false, onSelectAssistant }: {
  mobile?: boolean;
  rail?: boolean;
  onSelectAssistant: (bot: Bot) => void;
}) {
  const [expanded, setExpanded] = useState(false);
  const [menu, setMenu] = useState<MenuPosition | null>(null);
  const closeMenu = useCallback(() => setMenu(null), []);
  const openMenu: OpenBotMenu = (event, bot) => {
    event.preventDefault();
    setMenu({ x: event.clientX, y: event.clientY, botId: bot.bot_id });
  };
  const user = useAppStore((s) => s.user);
  const bots = useAppStore((s) => s.bots);
  const threads = useAppStore((s) => s.threads);
  const unread = useAppStore((s) => s.unreadByBot);
  const selected = useAppStore((s) => s.manageBotId ?? s.selectedBotId);
  const pins = useAppStore((s) => s.pinnedBotIds);
  const togglePin = useAppStore((s) => s.togglePinBot);
  const collapsed = useAppStore((s) => !mobile && (rail || s.sidebarCollapsed));
  const setCollapsed = useAppStore((s) => s.setSidebarCollapsed);
  const inboxCount = useAppStore((s) => s.inboxItems.filter((i) => i.status === 'OPEN').length);
  const cloud = useAppStore((s) => s.workspaces.find((w) => w.execution_kind === 'CLOUD'));
  const locale = useAppStore(s => s.locale);
  const t = getMessages(locale);
  const { setMarketplaceOpen, setNeedsYouOpen, setCreateAssistantOpen, setMobileSidebarOpen, setDrawerOpen } = useAppStore.getState();

  const userName = user?.display_name || user?.username || t.sidebar.settings;
  const { visible, hidden } = partitionBots(bots);
  const pinned = pins.map(id => visible.find(bot => bot.bot_id === id)).filter((b): b is Bot => !!b);
  const conversations = visible.filter(bot => collapsed || !pins.includes(bot.bot_id)).map(bot => {
    const thread = threads[bot.main_thread_id || bot.thread_id];
    const status = thread && thread.activeTurnStatus !== 'IDLE' ? thread.activeTurnStatus : bot.progress_json?.status;
    const working = isBotWorking(bot, thread);
    const last = thread?.messages.slice().reverse().find(m => !m.peer && m.content);
    const progress = bot.progress_json;
    const summary = bot.lifecycle_status === 'QUARANTINED_UNKNOWN'
      ? `${locale === 'zh-CN' ? '已隔离' : 'Quarantined'} · ${bot.unresolved_count ?? '—'}`
      : working ? last?.content || t.sidebar.statusWorking
      : status === 'WAITING' ? t.sidebar.statusWaiting : status === 'FAILED' ? t.sidebar.statusError
      : status === 'PAUSED' ? t.sidebar.statusPaused : last?.content || t.sidebar.statusIdle;
    const time = new Date(last?.createdAt || progress?.updated_at || '');
    const stamp = !Number.isFinite(+time) ? '' : time.toDateString() === new Date().toDateString()
      ? time.toLocaleTimeString(locale, { timeStyle: 'short' }) : time.toLocaleDateString(locale, { month: 'short', day: 'numeric' });
    const name = botDisplayName(bot);
    return { bot, name, summary, working, stamp };
  });
  const show = locale === 'zh-CN' ? '在侧栏显示' : 'Show in sidebar';

  function open(action: () => void) {
    setMobileSidebarOpen(false);
    action();
  }

  const cloudStatus = cloud?.status === 'RUNNING' ? t.common.running : cloud?.status === 'SLEEPING'
    ? t.common.sleeping : cloud?.status === 'CREATING' ? t.common.starting : t.common.offline;

  return (
    <aside className={`group/sidebar ${mobile ? 'grok-dialog' : ''} flex h-full flex-col bg-[var(--bg-sidebar)] pt-safe ${mobile ? 'w-[min(88vw,360px)]' : 'w-full'}`}>
      <div className={`flex h-[60px] shrink-0 items-center gap-2.5 px-4 ${collapsed ? 'justify-center' : ''}`}>
        {mobile ? (
          <button type="button" className="sidebar-icon" title={t.common.close} onClick={() => setMobileSidebarOpen(false)}>
            <X size={18} />
          </button>
        ) : rail ? (
          <button type="button" className="sidebar-icon" title={t.sidebar.newAssistant}
            onClick={() => setCreateAssistantOpen(true)}><Plus size={20} /></button>
        ) : (
          <button type="button" title={collapsed ? t.sidebar.expand : t.sidebar.collapse}
            className={`sidebar-icon text-[var(--text-secondary)] ${collapsed ? '' : 'opacity-0 group-hover/sidebar:opacity-100 focus-visible:opacity-100'}`}
            onClick={() => setCollapsed(!collapsed)}>
            {collapsed ? <PanelLeftOpen size={17} /> : <PanelLeftClose size={17} />}
          </button>
        )}
        {!collapsed && <button className="sidebar-icon ml-auto bg-[var(--bg-elevated)]" title={t.common.search}
          onClick={() => useAppStore.setState({ searchOpen: true })}><Search size={17} /></button>}
        {!collapsed && (
          <button type="button" className="sidebar-icon bg-[var(--bg-elevated)]" title={t.sidebar.newAssistant}
            onClick={() => open(() => setCreateAssistantOpen(true))}><Plus size={20} /></button>
        )}
      </div>

      <nav aria-label={t.sidebar.assistantsTitle} className="min-h-0 flex-1 overflow-y-auto pb-4">
        {collapsed && <button className="sidebar-icon mx-auto mb-2" title={t.common.search}
          onClick={() => useAppStore.setState({ searchOpen: true })}><Search size={17} /></button>}
        {!collapsed && pinned.length > 0 && <PinnedBotGrid bots={pinned} onSelect={onSelectAssistant} onMenu={openMenu} />}
        {conversations.map(({ bot, name, summary, working, stamp }) => (
          <div key={bot.bot_id} onContextMenu={e => openMenu(e, bot)}
            className={`group relative mx-3 mb-1 flex h-[54px] items-center rounded-xl transition-colors duration-150 ${selected === bot.bot_id ? 'bg-[var(--bg-active)]' : 'hover:bg-[var(--bg-hover)]'}`}>
            <button type="button" title={working ? `${name} · ${t.sidebar.statusWorking}` : name} aria-current={selected === bot.bot_id} onClick={() => onSelectAssistant(bot)}
              className={`flex h-full min-w-0 flex-1 items-center gap-2.5 px-2 text-left ${collapsed ? 'justify-center' : ''}`}>
              <AssistantAvatar bot={bot} working={working} />
              {!collapsed && (
                <span className="min-w-0 flex-1">
                  <span className="flex items-center gap-1 text-[0.90625rem] font-medium leading-5">
                    <span className="flex-1 truncate">{name}</span>
                    <time className="text-[0.6875rem] font-normal text-[var(--text-muted)]">{stamp}</time>
                  </span>
                  <span className="block truncate text-[0.8125rem] leading-5 text-[var(--text-secondary)]">{summary}</span>
                </span>
              )}
              {unread[bot.bot_id] === true && <span className={`sidebar-unread ${collapsed ? 'absolute top-2 right-2' : 'mr-1'}`} aria-label={t.sidebar.unread} />}
            </button>
            <RequestBadge bot={bot} />
            {!collapsed && (
              <div className="pointer-events-none absolute right-1 flex rounded-full bg-[var(--bg-elevated)] opacity-0 transition-opacity duration-150 group-focus-within:pointer-events-auto group-focus-within:opacity-100 group-hover:pointer-events-auto group-hover:opacity-100">
                <button type="button" className="sidebar-action" title={pins.includes(bot.bot_id) ? t.sidebar.unpin : t.sidebar.pin}
                  onClick={() => togglePin(bot.bot_id)}><Pin size={14} /></button>
                <button type="button" className="sidebar-action" title={t.sidebar.manageBot}
                  onClick={e => openMenu(e, bot)}><MoreHorizontal size={16} /></button>
              </div>
            )}
          </div>
        ))}
        {hidden.length > 0 && <>
          <button title={`${locale === 'zh-CN' ? '已隐藏的助手' : 'Hidden Bots'} (${hidden.length})`}
            className="flex w-full items-center justify-center gap-2 px-5 py-2 text-xs text-[var(--text-secondary)] hover:text-[var(--text-primary)]"
            aria-expanded={expanded} onClick={() => setExpanded(!expanded)}>
            {collapsed ? <EyeOff size={17} /> : <>{locale === 'zh-CN' ? '已隐藏的助手' : 'Hidden Bots'}<span className="ml-auto">{hidden.length}</span>
            <ChevronDown size={14} className={expanded ? 'rotate-180' : ''} /></>}
          </button>
          {expanded && hidden.map(bot => <button key={bot.bot_id} title={`${show} · ${botDisplayName(bot)}`} onContextMenu={e => openMenu(e, bot)}
            onClick={() => changeVisibility(bot)} className="group flex w-full items-center gap-3 px-5 py-2 text-sm hover:bg-[var(--bg-hover)]">
            <AssistantAvatar bot={bot} />{!collapsed && <><span className="truncate">{botDisplayName(bot)}</span><Eye size={16} className="ml-auto opacity-50 group-hover:opacity-100" /></>}
          </button>)}
        </>}
        {collapsed && !rail && <button type="button" className="sidebar-icon mx-auto bg-[var(--bg-elevated)]" title={t.sidebar.newAssistant}
          onClick={() => setCreateAssistantOpen(true)}><Plus size={20} /></button>}
      </nav>

      <footer className="relative flex h-[68px] shrink-0 items-center gap-2 px-4 shadow-[0_-14px_16px_var(--bg-sidebar)]">
        <div className="relative min-w-0 flex-1">
          <button type="button" title={t.sidebar.settings} aria-expanded={!!menu && !menu.botId} onClick={e => {
            const rect = e.currentTarget.getBoundingClientRect();
            setMenu({ x: rect.left, y: rect.top - 8 });
          }}
            className={`flex w-full items-center gap-2.5 rounded-full transition-colors hover:bg-[var(--bg-hover)] text-sm text-[var(--text-secondary)] hover:text-[var(--text-primary)] ${collapsed ? 'justify-center' : ''}`}>
            <span className="grid size-9 shrink-0 place-items-center rounded-full bg-[var(--accent)] font-semibold text-[var(--accent-fg)]">{Array.from(userName)[0]}</span>
            {!collapsed && <span className="truncate">{userName}</span>}
          </button>
          {inboxCount > 0 && (
            <button type="button" title={`${t.sidebar.needsYou} (${inboxCount})`} onClick={() => open(() => setNeedsYouOpen(true))}
              className={`absolute -top-2 grid size-6 place-items-center ${collapsed ? 'right-0' : 'left-5'}`}>
              <span className="size-2.5 rounded-full bg-[#ee620d] ring-2 ring-[var(--bg-sidebar)]" />
            </button>
          )}
        </div>
        {!collapsed && (
          <>
            <button type="button" className="sidebar-icon bg-[var(--bg-elevated)]" title={t.sidebar.marketplace}
              onClick={() => open(() => setMarketplaceOpen(true))}><LayoutGrid size={17} /></button>
            <button type="button" className="sidebar-icon bg-[var(--bot-accent)] text-black" title={`${t.drawer.computer.cloudTitle} · ${cloudStatus}`}
              onClick={() => open(() => { useAppStore.getState().setManageBotId(null); setDrawerOpen(true, 'computer'); })}><CloudCog size={18} /></button>
          </>
        )}
      </footer>
      {menu && <BotContextMenu position={menu} close={closeMenu} select={onSelectAssistant} />}
    </aside>
  );
}
