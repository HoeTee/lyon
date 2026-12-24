import { useState } from 'react';
import {
  Bell,
  Plus,
  Store,
  Settings,
  X,
  MoreHorizontal,
  PanelLeftClose,
  PanelLeftOpen,
} from 'lucide-react';
import type { Bot } from '../../api/types';
import { useAppStore } from '../../state/store';
import { getMessages } from '../../i18n';
import { AssistantAvatar, botDisplayName } from '../common/Avatar';

function botStatusInfo(
  bot: Bot,
  threadStatus: string | undefined,
  t: ReturnType<typeof getMessages>,
): { dot: string; label: string; active: boolean } {
  const st = (threadStatus || bot.progress_json?.status || 'IDLE').toUpperCase();
  if (st === 'RUNNING' || st === 'QUEUED') {
    return {
      dot: 'bg-[#1680f3] dark:bg-[#71aeff] animate-pulse',
      label: bot.progress_json?.summary || t.sidebar.statusWorking,
      active: true,
    };
  }
  if (st === 'WAITING') {
    return { dot: 'bg-[#ee620d]', label: t.sidebar.statusWaiting, active: true };
  }
  if (st === 'PAUSED') {
    return { dot: 'bg-zinc-400', label: t.sidebar.statusPaused, active: false };
  }
  if (st === 'FAILED') {
    return { dot: 'bg-[#e72e3b]', label: t.sidebar.statusError, active: false };
  }
  return {
    dot: 'bg-[#10ab61]',
    label: bot.progress_json?.summary || t.sidebar.statusIdle,
    active: false,
  };
}

export function LeftSidebar({ onSelectAssistant }: { onSelectAssistant: (bot: Bot) => void }) {
  const [collapsed, setCollapsed] = useState(false);

  const user = useAppStore((s) => s.user);
  const bots = useAppStore((s) => s.bots);
  const threads = useAppStore((s) => s.threads);
  const inboxItems = useAppStore((s) => s.inboxItems);
  const selectedBotId = useAppStore((s) => s.selectedBotId);
  const locale = useAppStore((s) => s.locale);
  const setMarketplaceOpen = useAppStore((s) => s.setMarketplaceOpen);
  const setNeedsYouOpen = useAppStore((s) => s.setNeedsYouOpen);
  const setCreateAssistantOpen = useAppStore((s) => s.setCreateAssistantOpen);
  const setSettingsOpen = useAppStore((s) => s.setSettingsOpen);
  const setManageBotId = useAppStore((s) => s.setManageBotId);
  const setMobileSidebarOpen = useAppStore((s) => s.setMobileSidebarOpen);
  const t = getMessages(locale);

  const openInboxCount = inboxItems.filter((i) => i.status === 'OPEN').length;

  return (
    <aside
      className={`sand-transition flex h-full shrink-0 flex-col bg-[var(--bg-sidebar)] pt-safe ${
        collapsed ? 'w-[72px]' : 'w-[228px]'
      }`}
    >
      {/* Top quiet chrome bar (no repeated logo clutter) */}
      <div
        className={`flex h-12 shrink-0 items-center px-3 ${
          collapsed ? 'justify-center' : 'justify-between'
        }`}
      >
        {!collapsed && (
          <span className="pl-1 text-[13px] font-semibold tracking-tight text-[var(--text-primary)]">
            Lyon
          </span>
        )}
        <div className="flex items-center gap-0.5">
          {!collapsed && (
            <button
              type="button"
              onClick={() => setCreateAssistantOpen(true)}
              title={t.sidebar.newAssistant}
              className="sand-transition rounded-lg p-1.5 text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
            >
              <Plus className="h-4 w-4" />
            </button>
          )}
          <button
            type="button"
            onClick={() => setCollapsed((v) => !v)}
            className="sand-transition hidden rounded-lg p-1.5 text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] lg:inline-flex"
          >
            {collapsed ? (
              <PanelLeftOpen className="h-4 w-4" />
            ) : (
              <PanelLeftClose className="h-4 w-4" />
            )}
          </button>
          <button
            type="button"
            onClick={() => setMobileSidebarOpen(false)}
            className="rounded-lg p-1.5 text-[var(--text-muted)] hover:bg-[var(--bg-hover)] lg:hidden"
          >
            <X className="h-4 w-4" />
          </button>
        </div>
      </div>

      {/* Needs You row (ultra-quiet unless items need action) */}
      <div className="px-2.5 pb-1.5">
        <button
          type="button"
          onClick={() => {
            setNeedsYouOpen(true);
            setMobileSidebarOpen(false);
          }}
          title={t.sidebar.needsYou}
          className={`sand-transition relative flex w-full items-center rounded-xl py-1.5 text-[12.5px] font-medium ${
            collapsed ? 'justify-center px-0' : 'justify-between px-2.5'
          } ${
            openInboxCount > 0
              ? 'bg-[var(--needs-you-bg)] text-[var(--needs-you-text)]'
              : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]'
          }`}
        >
          <span className="inline-flex items-center gap-2">
            <Bell className="h-3.5 w-3.5 shrink-0" />
            {!collapsed && <span>{t.sidebar.needsYou}</span>}
          </span>
          {openInboxCount > 0 && (
            <span
              className={`rounded-full bg-[#ee620d] px-1.5 py-0.5 text-[10px] font-semibold leading-none text-white ${
                collapsed ? 'absolute top-0.5 right-2.5' : ''
              }`}
            >
              {openInboxCount}
            </span>
          )}
        </button>
      </div>

      {/* Circular Bot Roster (Grok Bot style) */}
      <nav className="flex-1 space-y-0.5 overflow-y-auto px-2 py-1">
        {bots.map((bot) => {
          const active = bot.bot_id === selectedBotId;
          const tid = bot.main_thread_id || bot.thread_id;
          const th = threads[tid];
          const status = botStatusInfo(bot, th?.activeTurnStatus, t);
          const pendingForBot = inboxItems.filter(
            (i) => i.status === 'OPEN' && (i.bot_id === bot.bot_id || i.thread_id === tid),
          ).length;

          return (
            <div
              key={bot.bot_id}
              className={`sand-transition group flex items-center rounded-xl ${
                collapsed ? 'justify-center' : 'pr-1'
              } ${active ? 'bg-[var(--bg-active)]' : 'hover:bg-[var(--bg-hover)]'}`}
            >
              <button
                type="button"
                onClick={() => onSelectAssistant(bot)}
                title={botDisplayName(bot)}
                className={`flex min-w-0 items-center py-2 text-left ${
                  collapsed ? 'justify-center px-2' : 'flex-1 gap-2.5 px-2'
                }`}
              >
                <div className="relative">
                  <AssistantAvatar bot={bot} size="md" />
                  <span
                    className={`absolute right-0 bottom-0 h-2.5 w-2.5 rounded-full ring-2 ring-[var(--bg-sidebar)] ${status.dot}`}
                  />
                </div>
                {!collapsed && (
                  <div className="min-w-0 flex-1">
                    <div className="truncate text-[13px] font-medium leading-tight text-[var(--text-primary)]">
                      {botDisplayName(bot)}
                    </div>
                    <p className="mt-0.5 truncate text-[11px] leading-tight text-[var(--text-muted)]">
                      {status.label}
                    </p>
                  </div>
                )}
              </button>

              {!collapsed &&
                (pendingForBot > 0 ? (
                  <span className="mr-1 rounded-full bg-[#ee620d] px-1.5 py-0.5 text-[10px] font-semibold leading-none text-white">
                    {pendingForBot}
                  </span>
                ) : (
                  <button
                    type="button"
                    title={t.sidebar.manageBot}
                    onClick={(e) => {
                      e.stopPropagation();
                      setManageBotId(bot.bot_id);
                      setMobileSidebarOpen(false);
                    }}
                    className="rounded-lg p-1 text-[var(--text-muted)] opacity-0 transition hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] group-hover:opacity-100"
                  >
                    <MoreHorizontal className="h-3.5 w-3.5" />
                  </button>
                ))}
            </div>
          );
        })}

        {collapsed && (
          <button
            type="button"
            onClick={() => setCreateAssistantOpen(true)}
            title={t.sidebar.newAssistant}
            className="sand-transition mx-auto mt-1 flex h-8 w-8 items-center justify-center rounded-full border border-dashed border-[var(--border-strong)] text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
          >
            <Plus className="h-3.5 w-3.5" />
          </button>
        )}
      </nav>

      {/* Subtle Minimal Footer */}
      <div className="space-y-0.5 px-2 py-2 pb-safe">
        <button
          type="button"
          onClick={() => {
            setMarketplaceOpen(true);
            setMobileSidebarOpen(false);
          }}
          title={t.sidebar.marketplace}
          className={`sand-transition flex w-full items-center rounded-xl py-2 text-[12.5px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] ${
            collapsed ? 'justify-center px-0' : 'gap-2.5 px-2.5'
          }`}
        >
          <Store className="h-3.5 w-3.5 shrink-0" />
          {!collapsed && <span>{t.sidebar.marketplace}</span>}
        </button>

        <button
          type="button"
          onClick={() => {
            setSettingsOpen(true);
            setMobileSidebarOpen(false);
          }}
          title={t.sidebar.settings}
          className={`sand-transition flex w-full items-center rounded-xl py-2 text-[12.5px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] ${
            collapsed ? 'justify-center px-0' : 'gap-2.5 px-2.5'
          }`}
        >
          <Settings className="h-3.5 w-3.5 shrink-0" />
          {!collapsed && (
            <span className="truncate">
              {user?.display_name || user?.username || t.sidebar.settings}
            </span>
          )}
        </button>
      </div>
    </aside>
  );
}
