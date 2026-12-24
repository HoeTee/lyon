import { Bell, Plus, Store, Settings, Sparkles, X, MoreHorizontal } from 'lucide-react';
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
      dot: 'bg-[#71aeff] animate-pulse',
      label: bot.progress_json?.summary || t.sidebar.statusWorking,
      active: true,
    };
  }
  if (st === 'WAITING') {
    return { dot: 'bg-orange-400', label: t.sidebar.statusWaiting, active: true };
  }
  if (st === 'PAUSED') {
    return { dot: 'bg-zinc-500', label: t.sidebar.statusPaused, active: false };
  }
  if (st === 'FAILED') {
    return { dot: 'bg-rose-400', label: t.sidebar.statusError, active: false };
  }
  return {
    dot: 'bg-emerald-500/80',
    label: bot.progress_json?.summary || t.sidebar.statusIdle,
    active: false,
  };
}

export function LeftSidebar({ onSelectAssistant }: { onSelectAssistant: (bot: Bot) => void }) {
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
    <aside className="flex h-full w-64 shrink-0 flex-col border-r border-[var(--border-hairline)] bg-[var(--bg-surface)] pt-safe">
      {/* Minimal Brand Header */}
      <div className="flex h-12 shrink-0 items-center justify-between px-3.5">
        <div className="flex items-center gap-2">
          <div className="flex h-6 w-6 items-center justify-center rounded-lg bg-[var(--accent)] text-[var(--accent-fg)]">
            <Sparkles className="h-3.5 w-3.5" />
          </div>
          <span className="text-[13px] font-semibold tracking-tight text-[var(--text-primary)]">
            Lyon
          </span>
        </div>
        <div className="flex items-center gap-0.5">
          <button
            type="button"
            onClick={() => setCreateAssistantOpen(true)}
            title={t.sidebar.newAssistant}
            className="sand-transition rounded-lg p-1.5 text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
          >
            <Plus className="h-4 w-4" />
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

      {/* Quiet Needs-You Pill */}
      <div className="px-2.5 pb-2">
        <button
          type="button"
          onClick={() => {
            setNeedsYouOpen(true);
            setMobileSidebarOpen(false);
          }}
          className={`sand-transition flex w-full items-center justify-between rounded-xl px-2.5 py-1.5 text-xs font-medium ${
            openInboxCount > 0
              ? 'border border-[var(--needs-you-border)] bg-[var(--needs-you-bg)] text-[var(--needs-you-text)]'
              : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]'
          }`}
        >
          <span className="inline-flex items-center gap-2">
            <Bell className="h-3.5 w-3.5" />
            <span>{t.sidebar.needsYou}</span>
          </span>
          {openInboxCount > 0 && (
            <span className="rounded-full bg-orange-500 px-1.5 py-0.5 text-[10px] font-semibold leading-none text-white">
              {openInboxCount}
            </span>
          )}
        </button>
      </div>

      {/* Assistants List */}
      <div className="px-3.5 pb-1 pt-1">
        <span className="text-[11px] font-medium text-[var(--text-muted)]">
          {t.sidebar.assistantsTitle}
        </span>
      </div>

      <nav className="flex-1 space-y-0.5 overflow-y-auto px-2 pb-3">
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
              className={`sand-transition group flex items-center gap-1 rounded-xl pr-1 ${
                active ? 'bg-[var(--bg-active)]' : 'hover:bg-[var(--bg-hover)]'
              }`}
            >
              <button
                type="button"
                onClick={() => onSelectAssistant(bot)}
                className="flex min-w-0 flex-1 items-center gap-2.5 px-2 py-2 text-left"
              >
                <div className="relative">
                  <AssistantAvatar bot={bot} size="sm" />
                  <span
                    className={`absolute -right-0.5 -bottom-0.5 h-2 w-2 rounded-full ring-2 ring-[var(--bg-surface)] ${status.dot}`}
                  />
                </div>
                <div className="min-w-0 flex-1">
                  <div className="truncate text-[13px] font-medium text-[var(--text-primary)]">
                    {botDisplayName(bot)}
                  </div>
                  {(status.active || bot.progress_json?.summary) && (
                    <p className="truncate text-[11px] text-[var(--text-muted)]">{status.label}</p>
                  )}
                </div>
              </button>

              {pendingForBot > 0 ? (
                <span className="mr-1 rounded-full bg-orange-500 px-1.5 py-0.5 text-[10px] font-semibold leading-none text-white">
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
              )}
            </div>
          );
        })}
      </nav>

      {/* Ultra-minimal Footer: Plugin Store + Settings */}
      <div className="space-y-0.5 border-t border-[var(--border-hairline)] p-2 pb-safe">
        <button
          type="button"
          onClick={() => {
            setMarketplaceOpen(true);
            setMobileSidebarOpen(false);
          }}
          className="sand-transition flex w-full items-center gap-2.5 rounded-xl px-2.5 py-2 text-xs text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
        >
          <Store className="h-3.5 w-3.5" />
          <span>{t.sidebar.marketplace}</span>
        </button>

        <button
          type="button"
          onClick={() => {
            setSettingsOpen(true);
            setMobileSidebarOpen(false);
          }}
          className="sand-transition flex w-full items-center justify-between gap-2 rounded-xl px-2.5 py-2 text-xs text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
        >
          <span className="inline-flex min-w-0 items-center gap-2.5">
            <Settings className="h-3.5 w-3.5 shrink-0" />
            <span className="truncate">
              {user?.display_name || user?.username || t.sidebar.settings}
            </span>
          </span>
        </button>
      </div>
    </aside>
  );
}
