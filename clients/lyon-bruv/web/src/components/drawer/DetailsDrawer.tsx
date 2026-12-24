import { useEffect, useState } from 'react';
import {
  X,
  BookOpen,
  FolderOpen,
  Clock,
  Monitor,
  Trash2,
  Plus,
  FileText,
  Folder,
  ArrowLeft,
  Power,
  Laptop,
  Copy,
  Check,
  Loader2,
  RefreshCw,
  Maximize2,
} from 'lucide-react';
import { toast } from 'sonner';
import { api } from '../../api/client';
import type { Bot, FSTreeEntry, LocalPairResp } from '../../api/types';
import { useAppStore, type DrawerTab } from '../../state/store';
import { formatMsg, getMessages } from '../../i18n';
import { botDisplayName } from '../common/Avatar';
import { ChunkedMarkdown } from '../chat/ChunkedMarkdown';
import { highlightCode } from '../../utils/highlight';

function buildCron(
  freq: 'daily' | 'weekly' | 'monthly',
  hour: number,
  minute: number,
  weekday: number,
  dayOfMonth: number,
): string {
  if (freq === 'daily') return `${minute} ${hour} * * *`;
  if (freq === 'weekly') return `${minute} ${hour} * * ${weekday}`;
  return `${minute} ${hour} ${dayOfMonth} * *`;
}

async function describeCronHuman(expr: string, locale: 'zh-CN' | 'en-US'): Promise<string> {
  try {
    const mod = await import('cronstrue/i18n');
    const cronstrue = mod.default || mod;
    return cronstrue.toString(expr, {
      locale: locale === 'zh-CN' ? 'zh_CN' : 'en',
      use24HourTimeFormat: true,
    });
  } catch {
    try {
      const core = await import('cronstrue');
      const fn = core.default || core;
      return fn.toString(expr, { use24HourTimeFormat: true });
    } catch {
      return expr;
    }
  }
}

export function DetailsDrawer({ bot }: { bot: Bot }) {
  const drawerTab = useAppStore((s) => s.drawerTab);
  const setDrawerTab = useAppStore((s) => s.setDrawerTab);
  const setDrawerOpen = useAppStore((s) => s.setDrawerOpen);
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);

  const tabs: Array<{ id: DrawerTab; label: string; icon: typeof BookOpen }> = [
    { id: 'overview', label: t.drawer.tabs.overview, icon: BookOpen },
    { id: 'files', label: t.drawer.tabs.files, icon: FolderOpen },
    { id: 'schedules', label: t.drawer.tabs.schedules, icon: Clock },
    { id: 'computer', label: t.drawer.tabs.computer, icon: Monitor },
  ];

  return (
    <aside className="flex h-full w-88 shrink-0 flex-col border-l border-[var(--border-hairline)] bg-[var(--bg-surface)]">
      {/* Header */}
      <div className="flex items-center justify-between border-b border-[var(--border-hairline)] px-4 py-3">
        <div className="min-w-0">
          <div className="truncate text-sm font-semibold text-[var(--text-primary)]">
            {botDisplayName(bot)}
          </div>
          <div className="text-[11px] text-[var(--text-muted)]">{t.drawer.title}</div>
        </div>
        <button
          type="button"
          onClick={() => setDrawerOpen(false)}
          className="rounded-lg p-1.5 text-[var(--text-muted)] transition hover:bg-[var(--bg-subtle)] hover:text-[var(--text-primary)]"
        >
          <X className="h-4 w-4" />
        </button>
      </div>

      {/* 4 Tabs */}
      <div className="grid grid-cols-4 gap-1 border-b border-[var(--border-hairline)] bg-[var(--bg-subtle)]/50 p-1.5">
        {tabs.map((tab) => {
          const Icon = tab.icon;
          const active = drawerTab === tab.id;
          return (
            <button
              key={tab.id}
              type="button"
              onClick={() => setDrawerTab(tab.id)}
              className={`flex flex-col items-center gap-1 rounded-xl py-1.5 text-[11px] font-medium transition ${
                active
                  ? 'bg-[var(--bg-surface)] text-[var(--text-primary)] shadow-2xs'
                  : 'text-[var(--text-muted)] hover:text-[var(--text-primary)]'
              }`}
            >
              <Icon className="h-3.5 w-3.5" />
              <span className="truncate">{tab.label}</span>
            </button>
          );
        })}
      </div>

      {/* Tab Body */}
      <div className="flex-1 overflow-y-auto p-4">
        {drawerTab === 'overview' && <OverviewTab bot={bot} />}
        {drawerTab === 'files' && <FilesTab />}
        {drawerTab === 'schedules' && <SchedulesTab bot={bot} />}
        {drawerTab === 'computer' && <ComputerTab />}
      </div>
    </aside>
  );
}

function OverviewTab({ bot }: { bot: Bot }) {
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);
  const upsertBot = useAppStore((s) => s.upsertBot);
  const packages = useAppStore((s) => s.packages);
  const memories = useAppStore((s) => s.memories);
  const setMemories = useAppStore((s) => s.setMemories);

  const initialInstructions =
    (typeof bot.profile_json?.instructions === 'string' && bot.profile_json.instructions) ||
    (typeof bot.profile_json?.system_prompt === 'string' && bot.profile_json.system_prompt) ||
    '';

  const [instructions, setInstructions] = useState(initialInstructions);
  const [savingRole, setSavingRole] = useState(false);
  const [memKey, setMemKey] = useState('');
  const [memContent, setMemContent] = useState('');
  const [addingMem, setAddingMem] = useState(false);

  useEffect(() => {
    setInstructions(initialInstructions);
  }, [bot.bot_id, initialInstructions]);

  useEffect(() => {
    void api
      .listMemories()
      .then(setMemories)
      .catch(() => {});
  }, [setMemories]);

  const handleSaveRole = async () => {
    setSavingRole(true);
    try {
      const updated = await api.patchBot(bot.bot_id, { instructions });
      upsertBot(updated);
      toast.success(t.drawer.overview.roleSaved);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
    } finally {
      setSavingRole(false);
    }
  };

  const handleAddMemory = async () => {
    if (!memKey.trim() || !memContent.trim()) return;
    setAddingMem(true);
    try {
      const created = await api.createMemory({
        key: memKey.trim(),
        content: memContent.trim(),
        scope: 'USER',
      });
      setMemories([created, ...memories]);
      setMemKey('');
      setMemContent('');
      toast.success(t.drawer.overview.memorySaved);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
    } finally {
      setAddingMem(false);
    }
  };

  const handleDeleteMemory = async (memoryId: string) => {
    try {
      await api.deleteMemory(memoryId);
      setMemories(memories.filter((m) => m.memory_id !== memoryId));
      toast.success(t.drawer.overview.memoryDeleted);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
    }
  };

  return (
    <div className="space-y-6">
      {/* Role instructions */}
      <section className="space-y-2">
        <label className="text-xs font-semibold text-[var(--text-primary)]">
          {t.drawer.overview.roleLabel}
        </label>
        <textarea
          rows={4}
          value={instructions}
          onChange={(e) => setInstructions(e.target.value)}
          placeholder={t.drawer.overview.rolePlaceholder}
          className="w-full rounded-2xl border border-[var(--border-hairline)] bg-[var(--bg-canvas)] p-3 text-xs leading-relaxed text-[var(--text-primary)] outline-none focus:border-amber-500"
        />
        <button
          type="button"
          disabled={savingRole}
          onClick={handleSaveRole}
          className="rounded-xl bg-[var(--accent)] px-3.5 py-1.5 text-xs font-medium text-[var(--accent-fg)] transition hover:opacity-90 disabled:opacity-50"
        >
          {savingRole ? t.common.saving : t.drawer.overview.saveRole}
        </button>
      </section>

      {/* Capabilities */}
      <section className="space-y-2">
        <h4 className="text-xs font-semibold text-[var(--text-primary)]">
          {t.drawer.overview.capabilitiesLabel}
        </h4>
        {packages.length === 0 ? (
          <p className="rounded-xl border border-dashed border-[var(--border-hairline)] p-3 text-xs text-[var(--text-muted)]">
            {t.drawer.overview.noCapabilities}
          </p>
        ) : (
          <div className="flex flex-wrap gap-1.5">
            {packages.map((pkg) => (
              <span
                key={pkg.package_id}
                className="rounded-full border border-[var(--border-hairline)] bg-[var(--bg-subtle)] px-2.5 py-1 text-xs text-[var(--text-primary)]"
              >
                {pkg.display_name || pkg.package_id}
              </span>
            ))}
          </div>
        )}
      </section>

      {/* Memories CRUD */}
      <section className="space-y-2.5">
        <h4 className="text-xs font-semibold text-[var(--text-primary)]">
          {t.drawer.overview.memoriesLabel}
        </h4>

        <div className="space-y-2 rounded-2xl border border-[var(--border-hairline)] bg-[var(--bg-canvas)] p-3">
          <input
            type="text"
            value={memKey}
            onChange={(e) => setMemKey(e.target.value)}
            placeholder={t.drawer.overview.memoryKeyPlaceholder}
            className="w-full rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-2.5 py-1.5 text-xs text-[var(--text-primary)] outline-none focus:border-amber-500"
          />
          <textarea
            rows={2}
            value={memContent}
            onChange={(e) => setMemContent(e.target.value)}
            placeholder={t.drawer.overview.memoryContentPlaceholder}
            className="w-full rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-2.5 py-1.5 text-xs text-[var(--text-primary)] outline-none focus:border-amber-500"
          />
          <button
            type="button"
            disabled={addingMem || !memKey.trim() || !memContent.trim()}
            onClick={handleAddMemory}
            className="inline-flex items-center gap-1 rounded-xl bg-[var(--accent)] px-3 py-1.5 text-xs font-medium text-[var(--accent-fg)] transition hover:opacity-90 disabled:opacity-40"
          >
            <Plus className="h-3.5 w-3.5" />
            {t.drawer.overview.addMemory}
          </button>
        </div>

        {memories.length === 0 ? (
          <p className="text-xs text-[var(--text-muted)]">{t.drawer.overview.noMemories}</p>
        ) : (
          <div className="space-y-2">
            {memories.map((m) => (
              <div
                key={m.memory_id}
                className="group flex items-start justify-between gap-2 rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-canvas)] p-2.5"
              >
                <div className="min-w-0 flex-1">
                  <div className="truncate text-xs font-medium text-[var(--text-primary)]">{m.key}</div>
                  <p className="mt-0.5 text-xs text-[var(--text-secondary)] whitespace-pre-wrap">
                    {m.content}
                  </p>
                </div>
                <button
                  type="button"
                  onClick={() => handleDeleteMemory(m.memory_id)}
                  className="rounded-lg p-1 text-[var(--text-muted)] opacity-0 transition hover:bg-rose-50 hover:text-rose-500 group-hover:opacity-100 dark:hover:bg-rose-500/15"
                >
                  <Trash2 className="h-3.5 w-3.5" />
                </button>
              </div>
            ))}
          </div>
        )}
      </section>
    </div>
  );
}

function FilesTab() {
  const workspaces = useAppStore((s) => s.workspaces);
  const setWorkspaces = useAppStore((s) => s.setWorkspaces);
  const setFullscreenFile = useAppStore((s) => s.setFullscreenFile);
  const session = useAppStore((s) => s.session);
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);

  const activeWs =
    workspaces.find((w) => w.status === 'RUNNING') ||
    workspaces.find((w) => w.execution_kind === 'CLOUD') ||
    workspaces[0];

  const [currentPath, setCurrentPath] = useState('');
  const [entries, setEntries] = useState<FSTreeEntry[]>([]);
  const [loadingTree, setLoadingTree] = useState(false);
  const [selectedFile, setSelectedFile] = useState<{ path: string; content: string } | null>(null);
  const [loadingFile, setLoadingFile] = useState(false);
  const [waking, setWaking] = useState(false);

  const loadDir = async (wid: string, relPath: string) => {
    setLoadingTree(true);
    try {
      const list = await api.listWorkspaceTree(wid, relPath);
      setEntries(list);
      setCurrentPath(relPath);
    } catch {
      setEntries([]);
    } finally {
      setLoadingTree(false);
    }
  };

  useEffect(() => {
    if (activeWs && activeWs.status === 'RUNNING') {
      void loadDir(activeWs.workspace_id, '');
    }
  }, [activeWs?.workspace_id, activeWs?.status]);

  const handleWake = async () => {
    setWaking(true);
    try {
      await api.wakeCloudComputer(session?.session_id);
      const list = await api.listWorkspaces();
      setWorkspaces(list);
      toast.success(t.drawer.computer.cloudReady);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
    } finally {
      setWaking(false);
    }
  };

  const handleOpenEntry = async (entry: FSTreeEntry) => {
    if (!activeWs) return;
    const isDir = entry.is_dir || entry.type === 'dir';
    if (isDir) {
      setSelectedFile(null);
      await loadDir(activeWs.workspace_id, entry.path || entry.name);
      return;
    }
    setLoadingFile(true);
    try {
      const fileRes = await api.readWorkspaceFile(activeWs.workspace_id, entry.path || entry.name);
      setSelectedFile({ path: fileRes.path, content: fileRes.content });
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
    } finally {
      setLoadingFile(false);
    }
  };

  if (!activeWs || activeWs.status !== 'RUNNING') {
    return (
      <div className="flex flex-col items-center gap-3 rounded-2xl border border-dashed border-[var(--border-hairline)] p-6 text-center">
        <FolderOpen className="h-8 w-8 text-[var(--text-muted)]" />
        <p className="text-xs leading-relaxed text-[var(--text-secondary)]">{t.drawer.files.noWorkspace}</p>
        <button
          type="button"
          disabled={waking}
          onClick={handleWake}
          className="inline-flex items-center gap-1.5 rounded-xl bg-[var(--accent)] px-3.5 py-1.5 text-xs font-medium text-[var(--accent-fg)] transition hover:opacity-90 disabled:opacity-50"
        >
          {waking ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Power className="h-3.5 w-3.5" />}
          {waking ? t.drawer.computer.wakingCloud : t.drawer.files.wakeNow}
        </button>
      </div>
    );
  }

  const goParent = () => {
    const parts = currentPath.split('/').filter(Boolean);
    parts.pop();
    setSelectedFile(null);
    void loadDir(activeWs.workspace_id, parts.join('/'));
  };

  const isHtmlFile = selectedFile?.path.toLowerCase().endsWith('.html') || selectedFile?.path.toLowerCase().endsWith('.htm');
  const isMdFile = selectedFile?.path.toLowerCase().endsWith('.md');

  return (
    <div className="space-y-3">
      <div className="flex items-center justify-between gap-2">
        <div className="flex min-w-0 items-center gap-1.5 text-xs text-[var(--text-secondary)]">
          {currentPath && (
            <button
              type="button"
              onClick={goParent}
              className="rounded-lg p-1 hover:bg-[var(--bg-subtle)]"
              title={t.drawer.files.backUp}
            >
              <ArrowLeft className="h-3.5 w-3.5" />
            </button>
          )}
          <span className="truncate font-medium">{currentPath || t.drawer.files.rootFolder}</span>
        </div>
        <button
          type="button"
          onClick={() => loadDir(activeWs.workspace_id, currentPath)}
          className="rounded-lg p-1 text-[var(--text-muted)] hover:bg-[var(--bg-subtle)]"
        >
          <RefreshCw className={`h-3.5 w-3.5 ${loadingTree ? 'animate-spin' : ''}`} />
        </button>
      </div>

      {entries.length === 0 && !loadingTree ? (
        <p className="py-6 text-center text-xs text-[var(--text-muted)]">{t.drawer.files.emptyDir}</p>
      ) : (
        <div className="max-h-56 space-y-1 overflow-y-auto rounded-2xl border border-[var(--border-hairline)] bg-[var(--bg-canvas)] p-1.5">
          {entries.map((entry) => {
            const isDir = entry.is_dir || entry.type === 'dir';
            return (
              <button
                key={entry.path || entry.name}
                type="button"
                onClick={() => handleOpenEntry(entry)}
                className="flex w-full items-center gap-2 rounded-xl px-2.5 py-1.5 text-left text-xs text-[var(--text-primary)] transition hover:bg-[var(--bg-hover)]"
              >
                {isDir ? (
                  <Folder className="h-3.5 w-3.5 shrink-0 text-amber-500" />
                ) : (
                  <FileText className="h-3.5 w-3.5 shrink-0 text-[var(--text-muted)]" />
                )}
                <span className="truncate">{entry.name}</span>
              </button>
            );
          })}
        </div>
      )}

      {loadingFile ? (
        <div className="flex items-center justify-center py-8 text-xs text-[var(--text-muted)]">
          <Loader2 className="mr-2 h-4 w-4 animate-spin" />
          {t.common.loading}
        </div>
      ) : selectedFile ? (
        <div className="space-y-2 rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-canvas)] p-3">
          <div className="flex items-center justify-between gap-2">
            <div className="truncate font-mono text-[11px] font-medium text-[var(--text-primary)]">
              {selectedFile.path}
            </div>
            <button
              type="button"
              onClick={() => setFullscreenFile(selectedFile)}
              title={t.drawer.files.fullscreen}
              className="sand-transition inline-flex shrink-0 items-center gap-1 rounded-lg px-2 py-0.5 text-[11px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
            >
              <Maximize2 className="h-3 w-3" />
              <span>{t.drawer.files.fullscreen}</span>
            </button>
          </div>
          {isHtmlFile ? (
            <div className="space-y-1">
              <p className="text-[10px] text-[var(--text-muted)]">{t.cards.artifactHtmlSandboxNote}</p>
              <iframe
                title={selectedFile.path}
                sandbox="allow-scripts"
                referrerPolicy="no-referrer"
                srcDoc={selectedFile.content}
                className="h-72 w-full rounded-xl border border-[var(--border-hairline)] bg-white"
              />
            </div>
          ) : isMdFile ? (
            <div className="max-h-72 overflow-y-auto">
              <ChunkedMarkdown content={selectedFile.content} />
            </div>
          ) : (
            <pre className="max-h-72 overflow-auto rounded-lg bg-[var(--code-bg)] p-2.5 font-mono text-[11px] leading-relaxed text-[var(--code-text)]">
              <code
                dangerouslySetInnerHTML={{
                  __html: highlightCode(
                    selectedFile.content,
                    selectedFile.path.split('.').pop(),
                  ),
                }}
              />
            </pre>
          )}
        </div>
      ) : (
        <p className="text-center text-[11px] text-[var(--text-muted)]">{t.drawer.files.selectFileHint}</p>
      )}
    </div>
  );
}

function SchedulesTab({ bot }: { bot: Bot }) {
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);
  const schedules = useAppStore((s) => s.schedulesByBot[bot.bot_id] || []);
  const setBotSchedules = useAppStore((s) => s.setBotSchedules);

  const [freq, setFreq] = useState<'daily' | 'weekly' | 'monthly'>('daily');
  const [hour, setHour] = useState(9);
  const [minute, setMinute] = useState(0);
  const [weekday, setWeekday] = useState(1);
  const [dayOfMonth, setDayOfMonth] = useState(1);
  const [prompt, setPrompt] = useState('');
  const [previewText, setPreviewText] = useState('');
  const [saving, setSaving] = useState(false);
  const [humanLabels, setHumanLabels] = useState<Record<string, string>>({});

  const cronExpr = buildCron(freq, hour, minute, weekday, dayOfMonth);

  useEffect(() => {
    void describeCronHuman(cronExpr, locale).then(setPreviewText);
  }, [cronExpr, locale]);

  useEffect(() => {
    void api
      .listSchedules(bot.bot_id)
      .then((items) => setBotSchedules(bot.bot_id, items))
      .catch(() => {});
  }, [bot.bot_id, setBotSchedules]);

  useEffect(() => {
    let active = true;
    void Promise.all(
      schedules.map(async (s) => [s.routine_id, await describeCronHuman(s.cron_expr, locale)] as const),
    ).then((pairs) => {
      if (active) setHumanLabels(Object.fromEntries(pairs));
    });
    return () => {
      active = false;
    };
  }, [schedules, locale]);

  const handleCreate = async () => {
    if (!prompt.trim()) return;
    setSaving(true);
    try {
      const tz = Intl.DateTimeFormat().resolvedOptions().timeZone || 'Asia/Shanghai';
      const created = await api.createSchedule(bot.bot_id, {
        cron_expr: cronExpr,
        timezone: tz,
        prompt: prompt.trim(),
        execution_hint: 'CLOUD',
      });
      setBotSchedules(bot.bot_id, [created, ...schedules]);
      setPrompt('');
      toast.success(t.drawer.schedules.created);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
    } finally {
      setSaving(false);
    }
  };

  const handleToggle = async (routineId: string, enabled: boolean, revision: number) => {
    try {
      const updated = await api.updateSchedule(routineId, {
        enabled: !enabled,
        expected_revision: revision,
      });
      setBotSchedules(
        bot.bot_id,
        schedules.map((s) => (s.routine_id === routineId ? updated : s)),
      );
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
    }
  };

  const handleDelete = async (routineId: string) => {
    try {
      await api.deleteSchedule(routineId);
      setBotSchedules(
        bot.bot_id,
        schedules.filter((s) => s.routine_id !== routineId),
      );
      toast.success(t.drawer.schedules.deleted);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
    }
  };

  return (
    <div className="space-y-5">
      {/* Human-friendly builder */}
      <div className="space-y-3 rounded-2xl border border-[var(--border-hairline)] bg-[var(--bg-canvas)] p-3.5">
        <div className="text-xs font-semibold text-[var(--text-primary)]">
          {t.drawer.schedules.createTitle}
        </div>

        <div className="grid grid-cols-3 gap-1.5">
          {(['daily', 'weekly', 'monthly'] as const).map((f) => (
            <button
              key={f}
              type="button"
              onClick={() => setFreq(f)}
              className={`rounded-xl py-1.5 text-xs font-medium transition ${
                freq === f
                  ? 'bg-[var(--accent)] text-[var(--accent-fg)]'
                  : 'border border-[var(--border-hairline)] bg-[var(--bg-surface)] text-[var(--text-secondary)]'
              }`}
            >
              {t.drawer.schedules[f]}
            </button>
          ))}
        </div>

        <div className="grid grid-cols-2 gap-2">
          <div>
            <label className="mb-1 block text-[11px] text-[var(--text-muted)]">
              {t.drawer.schedules.timeLabel}
            </label>
            <input
              type="time"
              value={`${String(hour).padStart(2, '0')}:${String(minute).padStart(2, '0')}`}
              onChange={(e) => {
                const [h, m] = e.target.value.split(':').map(Number);
                if (!Number.isNaN(h)) setHour(h);
                if (!Number.isNaN(m)) setMinute(m);
              }}
              className="w-full rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-2.5 py-1.5 text-xs text-[var(--text-primary)] outline-none"
            />
          </div>

          {freq === 'weekly' && (
            <div>
              <label className="mb-1 block text-[11px] text-[var(--text-muted)]">
                {t.drawer.schedules.weekdayLabel}
              </label>
              <select
                value={weekday}
                onChange={(e) => setWeekday(Number(e.target.value))}
                className="w-full rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-2.5 py-1.5 text-xs text-[var(--text-primary)] outline-none"
              >
                {t.drawer.schedules.weekdays.map((day, idx) => (
                  <option key={day} value={idx}>
                    {day}
                  </option>
                ))}
              </select>
            </div>
          )}

          {freq === 'monthly' && (
            <div>
              <label className="mb-1 block text-[11px] text-[var(--text-muted)]">
                {t.drawer.schedules.dayOfMonthLabel}
              </label>
              <input
                type="number"
                min={1}
                max={28}
                value={dayOfMonth}
                onChange={(e) => setDayOfMonth(Math.min(28, Math.max(1, Number(e.target.value) || 1)))}
                className="w-full rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-2.5 py-1.5 text-xs text-[var(--text-primary)] outline-none"
              />
            </div>
          )}
        </div>

        <div className="rounded-xl bg-[var(--bg-subtle)] px-3 py-2 text-xs text-[var(--text-secondary)]">
          <span className="font-medium text-[var(--text-primary)]">{t.drawer.schedules.previewLabel}：</span>
          <span>{previewText || cronExpr}</span>
        </div>

        <div>
          <label className="mb-1 block text-[11px] text-[var(--text-muted)]">
            {t.drawer.schedules.promptLabel}
          </label>
          <textarea
            rows={2}
            value={prompt}
            onChange={(e) => setPrompt(e.target.value)}
            placeholder={t.drawer.schedules.promptPlaceholder}
            className="w-full rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] p-2.5 text-xs text-[var(--text-primary)] outline-none focus:border-amber-500"
          />
        </div>

        <button
          type="button"
          disabled={saving || !prompt.trim()}
          onClick={handleCreate}
          className="w-full rounded-xl bg-[var(--accent)] py-2 text-xs font-medium text-[var(--accent-fg)] transition hover:opacity-90 disabled:opacity-40"
        >
          {saving ? t.common.saving : t.drawer.schedules.createButton}
        </button>
      </div>

      {/* Existing schedules */}
      <div className="space-y-2">
        {schedules.length === 0 ? (
          <p className="text-center text-xs text-[var(--text-muted)]">{t.drawer.schedules.noSchedules}</p>
        ) : (
          schedules.map((item) => (
            <div
              key={item.routine_id}
              className="rounded-2xl border border-[var(--border-hairline)] bg-[var(--bg-canvas)] p-3"
            >
              <div className="flex items-start justify-between gap-2">
                <div className="min-w-0 flex-1">
                  <div className="text-xs font-medium text-[var(--text-primary)]">
                    {humanLabels[item.routine_id] || item.cron_expr}
                  </div>
                  <p className="mt-1 text-xs text-[var(--text-secondary)]">{item.prompt}</p>
                </div>
                <div className="flex items-center gap-1">
                  <button
                    type="button"
                    onClick={() => handleToggle(item.routine_id, item.enabled, item.revision)}
                    className={`rounded-full px-2 py-0.5 text-[10px] font-medium ${
                      item.enabled
                        ? 'bg-emerald-500/15 text-emerald-600 dark:text-emerald-400'
                        : 'bg-zinc-500/15 text-[var(--text-muted)]'
                    }`}
                  >
                    {item.enabled ? t.common.enabled : t.common.paused}
                  </button>
                  <button
                    type="button"
                    onClick={() => handleDelete(item.routine_id)}
                    className="rounded-lg p-1 text-[var(--text-muted)] hover:bg-rose-50 hover:text-rose-500 dark:hover:bg-rose-500/15"
                  >
                    <Trash2 className="h-3.5 w-3.5" />
                  </button>
                </div>
              </div>
            </div>
          ))
        )}
      </div>
    </div>
  );
}

function ComputerTab() {
  const workspaces = useAppStore((s) => s.workspaces);
  const setWorkspaces = useAppStore((s) => s.setWorkspaces);
  const session = useAppStore((s) => s.session);
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);

  const [waking, setWaking] = useState(false);
  const [pairing, setPairing] = useState(false);
  const [pairInfo, setPairInfo] = useState<LocalPairResp | null>(null);
  const [copiedToken, setCopiedToken] = useState(false);

  useEffect(() => {
    void api
      .listWorkspaces()
      .then(setWorkspaces)
      .catch(() => {});
  }, [setWorkspaces]);

  const cloudWs = workspaces.find((w) => w.execution_kind === 'CLOUD');
  const cloudOnline = cloudWs?.status === 'RUNNING';

  const handleWakeCloud = async () => {
    setWaking(true);
    try {
      await api.wakeCloudComputer(session?.session_id);
      const list = await api.listWorkspaces();
      setWorkspaces(list);
      toast.success(t.drawer.computer.cloudReady);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
    } finally {
      setWaking(false);
    }
  };

  const handlePairLocal = async () => {
    if (!session?.session_id) return;
    setPairing(true);
    try {
      const resp = await api.pairLocalComputer(session.session_id);
      setPairInfo(resp);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
    } finally {
      setPairing(false);
    }
  };

  const copyPairToken = async () => {
    if (!pairInfo) return;
    try {
      await navigator.clipboard.writeText(pairInfo.pair_token);
      setCopiedToken(true);
      setTimeout(() => setCopiedToken(false), 1800);
    } catch {
      // Ignore clipboard failure
    }
  };

  return (
    <div className="space-y-4">
      {/* Cloud Computer Card */}
      <div className="rounded-2xl border border-[var(--border-hairline)] bg-[var(--bg-canvas)] p-4">
        <div className="flex items-start justify-between gap-2">
          <div className="flex items-center gap-2.5">
            <div className="flex h-9 w-9 items-center justify-center rounded-xl bg-amber-500/15 text-amber-600 dark:text-amber-400">
              <Monitor className="h-4.5 w-4.5" />
            </div>
            <div>
              <div className="text-xs font-semibold text-[var(--text-primary)]">
                {t.drawer.computer.cloudTitle}
              </div>
              <span
                className={`inline-flex items-center gap-1 text-[11px] ${
                  cloudOnline ? 'text-emerald-600 dark:text-emerald-400' : 'text-[var(--text-muted)]'
                }`}
              >
                <span
                  className={`h-1.5 w-1.5 rounded-full ${cloudOnline ? 'bg-emerald-500' : 'bg-zinc-400'}`}
                />
                {cloudOnline ? t.common.running : t.common.sleeping}
              </span>
            </div>
          </div>
        </div>
        <p className="mt-2.5 text-xs leading-relaxed text-[var(--text-secondary)]">
          {t.drawer.computer.cloudDesc}
        </p>
        <p className="mt-1.5 text-[11px] leading-relaxed text-[var(--text-muted)]">
          {t.drawer.computer.readOnlyNoWake}
        </p>
        <button
          type="button"
          disabled={waking}
          onClick={handleWakeCloud}
          className="mt-3 inline-flex w-full items-center justify-center gap-1.5 rounded-xl bg-[var(--accent)] py-2 text-xs font-medium text-[var(--accent-fg)] transition hover:opacity-90 disabled:opacity-50"
        >
          {waking ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Power className="h-3.5 w-3.5" />}
          {waking ? t.drawer.computer.wakingCloud : t.drawer.computer.wakeCloud}
        </button>
      </div>

      {/* Local Computer Pairing Card */}
      <div className="rounded-2xl border border-[var(--border-hairline)] bg-[var(--bg-canvas)] p-4">
        <div className="flex items-center gap-2.5">
          <div className="flex h-9 w-9 items-center justify-center rounded-xl bg-sky-500/15 text-sky-600 dark:text-sky-400">
            <Laptop className="h-4.5 w-4.5" />
          </div>
          <div className="text-xs font-semibold text-[var(--text-primary)]">
            {t.drawer.computer.localTitle}
          </div>
        </div>
        <p className="mt-2 text-xs leading-relaxed text-[var(--text-secondary)]">
          {t.drawer.computer.localDesc}
        </p>

        <button
          type="button"
          disabled={pairing || !session?.session_id}
          onClick={handlePairLocal}
          className="mt-3 inline-flex w-full items-center justify-center gap-1.5 rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] py-2 text-xs font-medium text-[var(--text-primary)] transition hover:bg-[var(--bg-hover)] disabled:opacity-50"
        >
          {pairing && <Loader2 className="h-3.5 w-3.5 animate-spin" />}
          {t.drawer.computer.pairButton}
        </button>

        {pairInfo && (
          <div className="mt-3 space-y-2 rounded-xl border border-sky-200 bg-sky-50/70 p-3 dark:border-sky-500/30 dark:bg-sky-500/10">
            <div className="text-[11px] font-semibold text-[var(--text-primary)]">
              {t.drawer.computer.pairingTitle}
            </div>
            <p className="text-[11px] text-[var(--text-secondary)]">{t.drawer.computer.pairingHint}</p>
            <div className="flex items-center gap-2">
              <code className="flex-1 truncate rounded-lg bg-[var(--bg-surface)] px-2.5 py-1.5 font-mono text-xs text-[var(--text-primary)]">
                {pairInfo.pair_token}
              </code>
              <button
                type="button"
                onClick={copyPairToken}
                className="inline-flex items-center gap-1 rounded-lg bg-[var(--accent)] px-2.5 py-1.5 text-[11px] font-medium text-[var(--accent-fg)]"
              >
                {copiedToken ? <Check className="h-3 w-3" /> : <Copy className="h-3 w-3" />}
                {copiedToken ? t.common.copied : t.common.copy}
              </button>
            </div>
            <p className="text-[10px] text-[var(--text-muted)]">
              {formatMsg(t.drawer.computer.pairingExpires, {
                minutes: Math.max(1, Math.round(pairInfo.expires_in_seconds / 60)),
              })}
            </p>
          </div>
        )}
      </div>

      {/* Connected Devices List */}
      <div className="space-y-2">
        <div className="text-xs font-semibold text-[var(--text-primary)]">
          {t.drawer.computer.connectedDevices}
        </div>
        {workspaces.length === 0 ? (
          <p className="text-xs text-[var(--text-muted)]">{t.drawer.computer.noDevices}</p>
        ) : (
          workspaces.map((ws) => {
            const isOnline = ws.status === 'RUNNING';
            const isCloud = ws.execution_kind === 'CLOUD';
            return (
              <div
                key={ws.workspace_id}
                className="flex items-center justify-between rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-canvas)] px-3 py-2 text-xs"
              >
                <div className="min-w-0">
                  <div className="flex items-center gap-1.5">
                    <span className="rounded-md bg-[var(--bg-subtle)] px-1.5 py-0.5 text-[10px] font-medium text-[var(--text-secondary)]">
                      {isCloud ? t.drawer.computer.cloudBadge : t.drawer.computer.localBadge}
                    </span>
                    <span className="truncate font-medium text-[var(--text-primary)]">
                      {ws.local_root_hint || (isCloud ? t.drawer.computer.cloudTitle : ws.workspace_id)}
                    </span>
                  </div>
                </div>
                <span
                  className={`shrink-0 text-[11px] font-medium ${
                    isOnline ? 'text-emerald-600 dark:text-emerald-400' : 'text-[var(--text-muted)]'
                  }`}
                >
                  {isOnline ? t.common.online : t.common.offline}
                </span>
              </div>
            );
          })
        )}
      </div>
    </div>
  );
}
