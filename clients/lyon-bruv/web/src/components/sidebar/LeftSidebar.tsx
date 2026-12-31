import { useCallback, useLayoutEffect, useRef, useState } from 'react';
import { preserveNativeMenu } from '../../utils/contextMenu';
import { PanelLeftOpen, CloudCog, LayoutGrid, Plus, Search, EyeOff, ChevronDown, X } from 'lucide-react';
import type { Bot } from '../../api/types';
import { BotContextMenu, changeVisibility, type MenuPosition } from './BotContextMenu';
import { partitionBots, useAppStore } from '../../state/store';
import { getMessages } from '../../i18n';
import { botDisplayName } from '../common/Avatar';
import { botView } from '../chat/FloatingTaskBar';
import { PinnedBotGrid } from './PinnedBotGrid';
import { BotEntry } from './BotEntry';

function InlineName({ name, label, finish }: { name: string; label: string; finish: (value?: string) => void }) {
  const input = useRef<HTMLInputElement>(null);
  useLayoutEffect(() => {
    input.current?.focus();
    input.current?.select();
  }, []);
  return <div className="flex h-[54px] items-center px-2">
    <input ref={input} data-sidebar-edit maxLength={80} aria-label={label} defaultValue={name} className="min-w-0 flex-1 rounded-lg bg-[var(--bg-elevated)] px-2 py-1 text-sm outline outline-[var(--accent)]"
      onBlur={() => finish()} onKeyDown={e => {
        e.stopPropagation();
        if (e.nativeEvent.isComposing) return;
        if (e.key === 'Escape') finish();
        if (e.key === 'Enter' && e.currentTarget.value.trim()) finish(e.currentTarget.value.trim());
      }} />
  </div>;
}

export function LeftSidebar({ mobile = false, rail = false, dragging = false, onExpand, onSelectAssistant }: {
  mobile?: boolean;
  onExpand?: () => void;
  rail?: boolean;
  dragging?: boolean;
  onSelectAssistant: (bot: Bot) => void;
}) {
  const [expanded, setExpanded] = useState(false);
  const [menu, setMenu] = useState<MenuPosition | null>(null);
  const [editing, setEditing] = useState<string>();
  const closeMenu = useCallback(() => setMenu(null), []);
  const sidebar = useRef<HTMLElement>(null);
  useLayoutEffect(() => {
    const aside = sidebar.current!;
    const preventNativeMenu = (e: Event) => {
      if (e.target instanceof Element && !preserveNativeMenu(e.target)) e.preventDefault();
    };
    aside.addEventListener('contextmenu', preventNativeMenu, { capture: true, passive: false });
    return () => aside.removeEventListener('contextmenu', preventNativeMenu, true);
  }, []);
  const user = useAppStore(s => s.user);
  const bots = useAppStore(s => s.bots);
  const threads = useAppStore(s => s.threads);
  const pins = useAppStore(s => s.pinnedBotIds);
  const sections = useAppStore(s => s.sidebarSections);
  const inboxCount = useAppStore(s => s.inboxItems.filter(i => i.status === 'OPEN').length);
  const cloud = useAppStore(s => s.workspaces.find(w => w.execution_kind === 'CLOUD'));
  const locale = useAppStore(s => s.locale);
  const zh = locale === 'zh-CN';
  const t = getMessages(locale);
  const { setMarketplaceOpen, setNeedsYouOpen, setCreateAssistantOpen, setMobileSidebarOpen, setDrawerOpen, setSidebarSections } = useAppStore.getState();
  const collapsed = useAppStore(s => !mobile && (rail || s.sidebarCollapsed));
  const entry = { rail: collapsed, onSelect: onSelectAssistant, onMenu: setMenu };
  const userName = user?.display_name || user?.username || t.sidebar.settings;
  const { visible, hidden } = partitionBots(bots);
  const pinned = pins.map(id => visible.find(bot => bot.bot_id === id)).filter((b): b is Bot => !!b);
  const conversations = visible.filter(bot => !pins.includes(bot.bot_id)).map(bot => ({
    bot, view: botView(bot, threads[bot.main_thread_id || bot.thread_id], locale),
    section: sections.find(s => s.botIds.includes(bot.bot_id))?.id,
  })).sort((a, b) => b.view.activityAt - a.view.activityAt);
  const newSection = zh ? '新建分组' : 'New section';
  function expandSidebar() {
    useAppStore.getState().setSidebarCollapsed(false);
    onExpand?.();
  }
  function move(bot?: Bot, destination?: string) {
    const next = sections.map(s => ({ ...s, botIds: s.botIds.filter(id => id !== bot?.bot_id) }));
    if (destination === undefined) {
      if (collapsed) expandSidebar();
      const id = crypto.randomUUID();
      next.push({ id, name: newSection, collapsed: false, botIds: bot ? [bot.bot_id] : [] });
      setEditing(id);
    } else if (bot) next.find(s => s.id === destination)?.botIds.push(bot.bot_id);
    setSidebarSections(next);
  }
  function rows(section?: string) {
    return conversations.filter(item => item.section === section).map(({ bot, view }) => <BotEntry {...entry} key={bot.bot_id} bot={bot} view={view} />);
  }
  function open(action: () => void) {
    setMobileSidebarOpen(false);
    action();
  }
  const cloudStatus = cloud?.status === 'RUNNING' ? t.common.running : cloud?.status === 'SLEEPING'
    ? t.common.sleeping : cloud?.status === 'CREATING' ? t.common.starting : t.common.offline;
  const create = <button type="button" className="sidebar-icon bg-[var(--bg-elevated)]" title={t.sidebar.newAssistant}
    onClick={() => open(() => setCreateAssistantOpen(true))}><Plus size={20} /></button>;
  const utilities = <>
    <button type="button" className="sidebar-icon bg-[var(--bg-elevated)]" title={t.templates.connect}
      onClick={() => open(() => setMarketplaceOpen(true))}><LayoutGrid size={17} /></button>
    <button type="button" className="sidebar-icon bg-[var(--bot-accent)] text-black" title={`${t.drawer.computer.cloudTitle} · ${cloudStatus}`}
      onClick={() => open(() => { useAppStore.getState().setManageBotId(null); setDrawerOpen(true, 'computer'); })}><CloudCog size={18} /></button>
  </>;
  const hiddenLabel = zh ? '已隐藏的助手' : 'Hidden Bots';
  return (
    <aside ref={sidebar} className={`flex h-full select-none flex-col bg-[var(--bg-sidebar)] pt-safe ${mobile ? 'grok-dialog w-[min(88vw,360px)]' : 'w-full'}`}>
      <div className={`flex shrink-0 items-center gap-2.5 ${collapsed ? 'flex-col py-3' : 'h-[60px] px-4'}`}>
        {collapsed && <button type="button" className="sidebar-icon hover:bg-[var(--bg-hover)]" title={t.sidebar.expand}
          onClick={expandSidebar}><PanelLeftOpen size={19} /></button>}
        {mobile && <button type="button" className="sidebar-icon" title={t.common.close} onClick={() => setMobileSidebarOpen(false)}><X size={18} /></button>}
        <button className={`sidebar-icon bg-[var(--bg-elevated)] ${collapsed ? '' : 'ml-auto'}`} title={t.common.search}
          onClick={() => useAppStore.setState({ searchOpen: true })}><Search size={17} /></button>
        {create}
      </div>
      <nav aria-label={t.sidebar.assistantsTitle} className="min-h-0 flex-1 overflow-y-auto pb-4 [scrollbar-width:none]">
        <PinnedBotGrid {...entry} bots={pinned} dragging={dragging} />
        {collapsed && pinned.length > 0 && <hr className="mx-auto mb-2 w-9 border-[var(--border-hairline)]" />}
        {sections.map(section => <section key={section.id} aria-label={section.name}>
          {editing === section.id ? <InlineName name={section.name} label={zh ? '分组名称' : 'Section name'} finish={name => {
            setEditing(undefined);
            if (name) setSidebarSections(sections.map(s => s.id === section.id ? { ...s, name } : s));
          }} /> : !collapsed && <button className="flex w-full items-center gap-1 px-5 py-2 text-left text-xs text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]"
            aria-expanded={!section.collapsed} onClick={() => setSidebarSections(sections.map(s => s === section ? { ...s, collapsed: !s.collapsed } : s))}
            onContextMenu={e => { e.preventDefault(); setMenu({ sectionId: section.id, x: e.clientX, y: e.clientY }); }}>
            <ChevronDown size={14} className={`shrink-0 transition-transform ${section.collapsed ? '-rotate-90' : ''}`} />
            <span className="truncate">{section.name}</span></button>}
          <div inert={!collapsed && section.collapsed} aria-hidden={!collapsed && !!section.collapsed}
            className={`grid motion-safe:transition-[grid-template-rows] ${!collapsed && section.collapsed ? 'grid-rows-[0fr]' : 'grid-rows-[1fr]'}`}>
            <div className="min-h-0 overflow-hidden">{rows(section.id)}</div>
          </div>
        </section>)}
        {!!sections.length && !collapsed && <h3 className="px-5 py-2 text-xs text-[var(--text-secondary)]">{zh ? '未分组' : 'Ungrouped'}</h3>}
        {rows()}
        {hidden.length > 0 && <>
          <button title={`${hiddenLabel} (${hidden.length})`}
            className="flex w-full items-center justify-center gap-2 px-5 py-2 text-xs text-[var(--text-secondary)] hover:text-[var(--text-primary)]"
            aria-expanded={expanded} onClick={() => setExpanded(!expanded)}>
            {collapsed ? <EyeOff size={17} /> : <>{hiddenLabel}<span className="ml-auto">{hidden.length}</span>
            <ChevronDown size={14} className={expanded ? 'rotate-180' : ''} /></>}
          </button>
          {expanded && hidden.map(bot => <div key={bot.bot_id} title={`${zh ? '在侧栏显示' : 'Show in sidebar'} · ${botDisplayName(bot)}`}>
            <BotEntry {...entry} bot={bot} onSelect={changeVisibility} />
          </div>)}
        </>}
      </nav>
      <footer className={`relative flex shrink-0 items-center gap-2 shadow-[0_-14px_16px_var(--bg-sidebar)] ${collapsed ? 'flex-col py-4' : 'h-[68px] px-4'}`}>
        {collapsed && utilities}
        <div className={`relative min-w-0 ${collapsed ? '' : 'flex-1'}`}>
          <button type="button" title={t.sidebar.settings} aria-expanded={!!menu && !menu.botId && !menu.sectionId} onClick={e => {
            const rect = e.currentTarget.getBoundingClientRect();
            setMenu({ x: rect.left, y: rect.top - 8 });
          }} className="flex w-full items-center gap-2.5 rounded-full text-sm text-[var(--text-secondary)] transition-colors hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]">
            <span className="grid size-9 shrink-0 place-items-center rounded-full bg-[var(--accent)] font-semibold text-[var(--accent-fg)]">{Array.from(userName)[0]}</span>
            {!collapsed && <span className="truncate">{userName}</span>}
          </button>
          {inboxCount > 0 && <button type="button" title={`${t.sidebar.needsYou} (${inboxCount})`} onClick={() => open(() => setNeedsYouOpen(true))}
            className="absolute -top-2 left-5 grid size-6 place-items-center">
            <span className="size-2.5 rounded-full bg-[#ee620d] ring-2 ring-[var(--bg-sidebar)]" />
          </button>}
        </div>
        {!collapsed && utilities}
      </footer>
      {menu && <BotContextMenu key={menu.botId ?? menu.sectionId} position={menu} close={closeMenu} rename={setEditing} move={move} />}
    </aside>
  );
}
