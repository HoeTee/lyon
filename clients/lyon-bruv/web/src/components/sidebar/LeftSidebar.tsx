import {
  Bell,
  Plus,
  Store,
  Sparkles,
  Sun,
  Moon,
  Languages,
  LogOut,
  X,
  Star,
} from 'lucide-react';
import { toast } from 'sonner';
import { api } from '../../api/client';
import type { Bot } from '../../api/types';
import { useAppStore } from '../../state/store';
import { getMessages } from '../../i18n';
import { AssistantAvatar, botDisplayName } from '../common/Avatar';

function botStatusInfo(
  bot: Bot,
  threadStatus: string | undefined,
  t: ReturnType<typeof getMessages>,
): { dot: string; label: string } {
  const st = (threadStatus || bot.progress_json?.status || 'IDLE').toUpperCase();
  if (st === 'RUNNING' || st === 'QUEUED') {
    return { dot: 'bg-amber-500 animate-pulse', label: bot.progress_json?.summary || t.sidebar.statusWorking };
  }
  if (st === 'WAITING') {
    return { dot: 'bg-orange-500', label: t.sidebar.statusWaiting };
  }
  if (st === 'PAUSED') {
    return { dot: 'bg-zinc-400', label: t.sidebar.statusPaused };
  }
  if (st === 'FAILED') {
    return { dot: 'bg-rose-500', label: t.sidebar.statusError };
  }
  return {
    dot: 'bg-emerald-500',
    label: bot.progress_json?.summary || t.sidebar.statusIdle,
  };
}

export function LeftSidebar({ onSelectAssistant }: { onSelectAssistant: (bot: Bot) => void }) {
  const user = useAppStore((s) => s.user);
  const bots = useAppStore((s) => s.bots);
  const threads = useAppStore((s) => s.threads);
  const inboxItems = useAppStore((s) => s.inboxItems);
  const selectedBotId = useAppStore((s) => s.selectedBotId);
  const simpleMode = useAppStore((s) => s.simpleMode);
  const setSimpleMode = useAppStore((s) => s.setSimpleMode);
  const theme = useAppStore((s) => s.theme);
  const setTheme = useAppStore((s) => s.setTheme);
  const locale = useAppStore((s) => s.locale);
  const setLocale = useAppStore((s) => s.setLocale);
  const setMarketplaceOpen = useAppStore((s) => s.setMarketplaceOpen);
  const setNeedsYouOpen = useAppStore((s) => s.setNeedsYouOpen);
  const setCreateAssistantOpen = useAppStore((s) => s.setCreateAssistantOpen);
  const setMobileSidebarOpen = useAppStore((s) => s.setMobileSidebarOpen);
  const resetSessionState = useAppStore((s) => s.resetSessionState);
  const t = getMessages(locale);

  const openInboxCount = inboxItems.filter((i) => i.status === 'OPEN').length;

  const handleLogout = async () => {
    try {
      await api.logout();
    } catch {
      // Clear local session even if server already revoked cookie
    }
    resetSessionState();
    toast.success(t.auth.logoutDone);
  };

  return (
    <aside className="flex h-full w-68 shrink-0 flex-col border-r border-[var(--border-hairline)] bg-[var(--bg-surface)]">
      {/* Brand header */}
      <div className="flex items-center justify-between px-4 py-3.5">
        <div className="flex items-center gap-2.5">
          <div className="flex h-8 w-8 items-center justify-center rounded-xl bg-zinc-900 text-amber-400 shadow-xs dark:bg-zinc-100 dark:text-amber-600">
            <Sparkles className="h-4 w-4" />
          </div>
          <div>
            <div className="text-sm font-semibold tracking-tight text-[var(--text-primary)]">
              {t.brand.name}
            </div>
            <div className="text-[11px] text-[var(--text-muted)]">
              {user?.display_name || user?.username}
            </div>
          </div>
        </div>
        <button
          type="button"
          onClick={() => setMobileSidebarOpen(false)}
          className="rounded-lg p-1.5 text-[var(--text-muted)] hover:bg-[var(--bg-subtle)] lg:hidden"
        >
          <X className="h-4 w-4" />
        </button>
      </div>

      {/* Top orange Needs-You badge */}
      <div className="px-3 pb-2">
        <button
          type="button"
          onClick={() => setNeedsYouOpen(true)}
          className={`flex w-full items-center justify-between rounded-2xl border px-3 py-2 text-xs font-medium transition ${
            openInboxCount > 0
              ? 'border-[var(--needs-you-border)] bg-[var(--needs-you-bg)] text-[var(--needs-you-text)] shadow-xs hover:brightness-95'
              : 'border-[var(--border-hairline)] bg-[var(--bg-subtle)]/70 text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
          }`}
        >
          <span className="inline-flex items-center gap-2">
            <Bell className="h-3.5 w-3.5" />
            <span>{t.sidebar.needsYou}</span>
          </span>
          <span
            className={`rounded-full px-2 py-0.5 text-[11px] font-semibold ${
              openInboxCount > 0
                ? 'bg-orange-500 text-white'
                : 'bg-[var(--bg-surface)] text-[var(--text-muted)]'
            }`}
          >
            {openInboxCount}
          </span>
        </button>
      </div>

      {/* Assistants Roster */}
      <div className="flex items-center justify-between px-4 pb-1.5 pt-2">
        <span className="text-[11px] font-medium text-[var(--text-muted)]">
          {t.sidebar.assistantsTitle}
        </span>
        <button
          type="button"
          onClick={() => setCreateAssistantOpen(true)}
          title={t.sidebar.newAssistant}
          className="inline-flex items-center gap-1 rounded-lg px-1.5 py-0.5 text-[11px] font-medium text-[var(--text-secondary)] transition hover:bg-[var(--bg-subtle)] hover:text-[var(--text-primary)]"
        >
          <Plus className="h-3.5 w-3.5" />
          <span>{t.sidebar.newAssistant}</span>
        </button>
      </div>

      <nav className="flex-1 space-y-1 overflow-y-auto px-2.5 pb-3">
        {bots.map((bot) => {
          const active = bot.bot_id === selectedBotId;
          const tid = bot.main_thread_id || bot.thread_id;
          const th = threads[tid];
          const status = botStatusInfo(bot, th?.activeTurnStatus, t);
          const pendingForBot = inboxItems.filter(
            (i) => i.status === 'OPEN' && (i.bot_id === bot.bot_id || i.thread_id === tid),
          ).length;

          return (
            <button
              key={bot.bot_id}
              type="button"
              onClick={() => onSelectAssistant(bot)}
              className={`group flex w-full items-center gap-2.5 rounded-2xl px-2.5 py-2 text-left transition ${
                active
                  ? 'bg-[var(--bg-subtle)] shadow-2xs'
                  : 'hover:bg-[var(--bg-subtle)]/60'
              }`}
            >
              <div className="relative">
                <AssistantAvatar bot={bot} size="md" />
                <span
                  className={`absolute -right-0.5 -bottom-0.5 h-2.5 w-2.5 rounded-full ring-2 ring-[var(--bg-surface)] ${status.dot}`}
                />
              </div>

              <div className="min-w-0 flex-1">
                <div className="flex items-center gap-1">
                  {bot.is_primary && (
                    <Star className="h-3 w-3 shrink-0 fill-amber-400 text-amber-400" />
                  )}
                  <span className="truncate text-[13px] font-medium text-[var(--text-primary)]">
                    {botDisplayName(bot)}
                  </span>
                </div>
                <p className="truncate text-[11px] text-[var(--text-muted)]">{status.label}</p>
              </div>

              {pendingForBot > 0 && (
                <span className="rounded-full bg-orange-500 px-1.5 py-0.5 text-[10px] font-semibold text-white">
                  {pendingForBot}
                </span>
              )}
            </button>
          );
        })}
      </nav>

      {/* Bottom Controls: Marketplace, Simple Mode, Theme/Lang/Logout */}
      <div className="space-y-2 border-t border-[var(--border-hairline)] p-3">
        <button
          type="button"
          onClick={() => setMarketplaceOpen(true)}
          className="flex w-full items-center gap-2.5 rounded-xl px-3 py-2 text-xs font-medium text-[var(--text-primary)] transition hover:bg-[var(--bg-subtle)]"
        >
          <Store className="h-4 w-4 text-amber-500" />
          <span>{t.sidebar.marketplace}</span>
        </button>

        {/* Simple Mode Toggle */}
        <label className="flex cursor-pointer items-center justify-between rounded-xl bg-[var(--bg-subtle)]/70 px-3 py-2">
          <div>
            <div className="text-xs font-medium text-[var(--text-primary)]">
              {t.sidebar.simpleMode}
            </div>
            <div className="text-[10px] text-[var(--text-muted)]">
              {simpleMode ? t.sidebar.simpleModeHint : t.sidebar.proModeHint}
            </div>
          </div>
          <button
            type="button"
            role="switch"
            aria-checked={simpleMode}
            onClick={() => setSimpleMode(!simpleMode)}
            className={`relative inline-flex h-5 w-9 shrink-0 items-center rounded-full transition ${
              simpleMode ? 'bg-amber-500' : 'bg-zinc-300 dark:bg-zinc-700'
            }`}
          >
            <span
              className={`inline-block h-3.5 w-3.5 transform rounded-full bg-white shadow-xs transition ${
                simpleMode ? 'translate-x-4.5' : 'translate-x-1'
              }`}
            />
          </button>
        </label>

        {/* Utility Row */}
        <div className="flex items-center justify-between pt-1">
          <div className="flex items-center gap-1">
            <button
              type="button"
              onClick={() => setTheme(theme === 'dark' ? 'light' : 'dark')}
              title={theme === 'dark' ? t.sidebar.themeLight : t.sidebar.themeDark}
              className="rounded-lg p-1.5 text-[var(--text-secondary)] transition hover:bg-[var(--bg-subtle)]"
            >
              {theme === 'dark' ? <Sun className="h-4 w-4" /> : <Moon className="h-4 w-4" />}
            </button>
            <button
              type="button"
              onClick={() => setLocale(locale === 'zh-CN' ? 'en-US' : 'zh-CN')}
              title={t.sidebar.language}
              className="rounded-lg p-1.5 text-[var(--text-secondary)] transition hover:bg-[var(--bg-subtle)]"
            >
              <Languages className="h-4 w-4" />
            </button>
          </div>
          <button
            type="button"
            onClick={handleLogout}
            title={t.auth.logout}
            className="inline-flex items-center gap-1 rounded-lg px-2 py-1 text-xs text-[var(--text-muted)] transition hover:bg-[var(--bg-subtle)] hover:text-rose-500"
          >
            <LogOut className="h-3.5 w-3.5" />
            <span>{t.auth.logout}</span>
          </button>
        </div>
      </div>
    </aside>
  );
}
