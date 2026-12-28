import { useEffect, useRef, useState } from 'react';
import {
  X,
  BookOpen,
  FolderOpen,
  Clock,
  Trash2,
  Plus,
  FileText,
  Folder,
  ArrowLeft,
  Power,
  Settings,
  AudioLines,
  ChevronDown,
  Copy,
  Check,
  Loader2,
  RefreshCw,
} from 'lucide-react';
import { toast } from 'sonner';
import { api } from '../../api/client';
import type { Bot, FSTreeEntry, LocalPairResp } from '../../api/types';
import { botActivity, inSession, useAppStore } from '../../state/store';
import { formatMsg, getMessages } from '../../i18n';
import { AssistantAvatar, botDisplayName } from '../common/Avatar';
import { useVoiceChoices, VoiceSpeedPicker } from '../chat/VoiceSpeedPicker';
import { createPortal } from 'react-dom';
import { autoUpdate, flip, offset, shift, useFloating } from '@floating-ui/react-dom';
import { realtimeRoute } from '../../utils/realtimeVoice';
import { Library } from './Library';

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
    const mod = await import('cronstrue');
    if (locale === 'zh-CN') await import('cronstrue/locales/zh_CN');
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

const card = 'overflow-hidden rounded-xl bg-[var(--bg-subtle)] dark:bg-[#1F1F1F]';
const row =
  'flex min-h-11 w-full items-center gap-2.5 px-3 py-2 text-left text-[14px] hover:bg-[var(--bg-hover)]';

function Section({ title, children }: { title: React.ReactNode; children: React.ReactNode }) {
  return (
    <section>
      <h3 className="mb-2 flex justify-between px-3 text-[13px] text-[var(--text-secondary)]">{title}</h3>
      <div className={card}>{children}</div>
    </section>
  );
}

type WatchHandler = (workspaceId?: string) => void;

function InspectorVoiceMenu() {
  const locale = useAppStore(s => s.locale);
  const zh = locale === 'zh-CN';
  const speed = useAppStore(s => s.voiceSpeed);
  const [open, setOpen] = useState(false);
  const settingsOpen = useAppStore(s => s.settingsOpen);
  const choices = useVoiceChoices(Number(settingsOpen));
  const [callVoice, setCallVoice] = useState<string>();
  useEffect(() => {
    const run = new AbortController();
    void realtimeRoute(run.signal).then(route => {
      if (!run.signal.aborted) setCallVoice(route?.voice);
    }, () => { if (!run.signal.aborted) setCallVoice(undefined); });
    return () => run.abort();
  }, [settingsOpen]);
  const { refs, floatingStyles } = useFloating<HTMLButtonElement>({
    open, placement: 'bottom-end', strategy: 'fixed', whileElementsMounted: autoUpdate,
    middleware: [offset(4), flip({ padding: 8 }), shift({ padding: 8, crossAxis: true })],
  });
  useEffect(() => {
    if (!open) return;
    const outside = (event: Event) => {
      const target = event.target as Node;
      if (target instanceof Element && target.closest('[data-sonner-toast]')) return;
      if (!refs.reference.current?.contains(target) && !refs.floating.current?.contains(target)) setOpen(false);
    };
    const escape = (event: KeyboardEvent) => {
      if (event.key !== 'Escape' || event.isComposing) return;
      event.preventDefault();
      event.stopPropagation();
      setOpen(false);
      refs.reference.current?.focus();
    };
    refs.floating.current?.querySelector('input')?.focus({ preventScroll: true });
    document.addEventListener('pointerdown', outside, true);
    document.addEventListener('focusin', outside);
    document.addEventListener('keydown', escape, true);
    return () => {
      document.removeEventListener('pointerdown', outside, true);
      document.removeEventListener('focusin', outside);
      document.removeEventListener('keydown', escape, true);
    };
  }, [open, refs]);
  const voice = callVoice || choices.selected?.name || (choices.loading ? '…' : choices.failed ? (zh ? '不可用' : 'Unavailable') : (zh ? '默认' : 'Default'));
  const label = getMessages(locale).voiceSession.openSettings;
  return <>
    <button ref={refs.setReference} className="ml-auto flex min-w-0 items-center gap-1 p-3 text-[13px] whitespace-nowrap" aria-expanded={open} aria-haspopup="dialog" onClick={() => setOpen(!open)}>
      <span className="truncate">{voice}</span> {Number.isInteger(speed) ? speed.toFixed(1) : speed}x<ChevronDown size={14} className="shrink-0" />
    </button>
    {open && createPortal(<div ref={refs.setFloating} role="dialog" aria-label={zh ? '声音与语速' : 'Voice and speed'} data-popover
      className="z-[100] flex max-h-[calc(100dvh-16px)] w-[282px] max-w-[calc(100vw-16px)] flex-col overflow-y-auto rounded-2xl border border-white/10 bg-[#202020] text-white shadow-xl"
      style={{ ...floatingStyles, '--bot-accent': refs.reference.current && getComputedStyle(refs.reference.current).getPropertyValue('--bot-accent') } as React.CSSProperties}>
      <VoiceSpeedPicker choices={choices} />
      <button className="flex shrink-0 items-center gap-2 px-3 pb-3 text-xs opacity-75 hover:opacity-100" onClick={() => {
        setOpen(false);
        useAppStore.getState().setSettingsOpen(true, 'voice');
      }}><Settings size={14} />{label}</button>
    </div>, document.body)}
  </>;
}

export function DetailsDrawer({ bot, onVoice, onWatch }: { bot: Bot; onVoice: () => void; onWatch: WatchHandler }) {
  const tab = useAppStore((s) => s.drawerTab);
  const { setDrawerTab, setDrawerOpen, setManageBotId, setNeedsYouOpen } =
    useAppStore.getState();
  const t = getMessages(useAppStore((s) => s.locale));
  const zh = useAppStore(s => s.locale === 'zh-CN');
  const tid = bot.main_thread_id || bot.thread_id;
  const idle = useAppStore(s => ['IDLE', 'FAILED'].includes(botActivity(bot, s.threads[tid]).status));
  const approvals = useAppStore((s) => s.inboxItems).filter(
    (i) =>
      i.status === 'OPEN' &&
      (i.kind === 'APPROVAL' || i.kind === 'MCP_TRUST') &&
      (i.bot_id ? i.bot_id === bot.bot_id : i.thread_id === tid),
  );
  const [expanded, setExpanded] = useState<'routine' | 'memory' | null>(null);
  const schedules = useAppStore((s) => s.schedulesByBot[bot.bot_id]);
  const [scheduleError, setScheduleError] = useState(false);
  const [reload, setReload] = useState(0);
  useEffect(() => {
    let active = true;
    setScheduleError(false);
    const initial = useAppStore.getState().schedulesByBot[bot.bot_id];
    void api
      .listSchedules(bot.bot_id)
      .then((items) => {
        if (active && useAppStore.getState().schedulesByBot[bot.bot_id] === initial) useAppStore.getState().setBotSchedules(bot.bot_id, items);
      })
      .catch(() => { if (active) setScheduleError(true); });
    return () => { active = false; };
  }, [bot.bot_id, reload]);

  return (
    <aside className="pt-safe h-full overflow-x-hidden overflow-y-auto [overflow-wrap:anywhere] border-l border-black/5 bg-white px-4 pb-6 text-[var(--text-primary)] dark:border-white/5 dark:bg-[#121212]">
      <header className="flex items-center justify-between py-3">
        <button
          aria-label={t.botManage.title}
          onClick={() => setManageBotId(bot.bot_id)}
          className="grid size-9 place-items-center rounded-full bg-[var(--bg-subtle)] hover:bg-[var(--bg-hover)]"
        >
          <Settings size={17} />
        </button>
        <button
          aria-label={t.common.close}
          onClick={() => setDrawerOpen(false)}
          className="grid size-9 place-items-center rounded-full text-[var(--text-muted)] hover:bg-[var(--bg-hover)]"
        >
          <X size={16} />
        </button>
      </header>
      <div className="mb-5 flex flex-col items-center gap-3 pt-2">
        <AssistantAvatar bot={bot} size="xl" />
        <h2 className="max-w-full truncate text-[18px] font-semibold">{botDisplayName(bot)}</h2>
        <div className="flex rounded-full bg-black/5 p-0.5 dark:bg-black/20">
          {(['activity', 'library'] as const).map((id) => (
            <button
              key={id}
              aria-pressed={tab === id}
              onClick={() => setDrawerTab(id)}
              className="rounded-full px-3 py-1 text-[13px] text-[var(--text-secondary)] aria-pressed:bg-[var(--bg-active)] aria-pressed:text-[var(--text-primary)]"
            >
              {t.inspector[id]}
            </button>
          ))}
        </div>
      </div>
      {tab === 'activity' ? (
        <div className="space-y-5">
          {idle && !approvals.length && !schedules?.length && <p className="mx-auto max-w-60 py-6 text-center text-[13px] text-[var(--text-secondary)]">
            {zh ? '交给我任务吧，工作进展都会留在这里，方便你随时查看。' : "Ask me to get to work, and I'll keep it all here for you to check in on"}
          </p>}
          <Section title={t.drawer.tabs.computer}>
            <ComputerTab bot={bot} onPreview={onWatch} />
          </Section>
          <section>
            <h3 className="mb-2 px-3 text-[13px] text-[var(--text-secondary)]">{t.voiceSession.title}</h3>
            <div className="relative flex items-center rounded-xl bg-[var(--bg-subtle)] text-sm dark:bg-[#1F1F1F]">
              <button className="flex shrink-0 items-center gap-2 p-3" onClick={onVoice} title={t.voiceSession.start}>
                <AudioLines size={16} />{zh ? '声音' : 'Voice'}
              </button>
              <InspectorVoiceMenu />
            </div>
          </section>
          {approvals.length > 0 && (
            <Section title={t.cards.approvalTitle}>
              {approvals.map((item) => (
                <button key={item.item_id} className={row} onClick={() => setNeedsYouOpen(true, item.item_id)}>
                  {item.title}
                </button>
              ))}
            </Section>
          )}
          {scheduleError && <button className={row} onClick={() => setReload(n => n + 1)}>{t.common.unknownError} · {t.common.retry}</button>}
          {!!schedules?.length && <Section title={t.drawer.tabs.schedules}><SchedulesTab bot={bot} /></Section>}
          <details className="px-3 text-xs text-[var(--text-secondary)]">
            <summary className="cursor-pointer">{zh ? '管理例程、记忆与配对' : 'Manage routines, memories & pairing'}</summary>
            <button
              className={row}
              aria-expanded={expanded === 'routine'}
              onClick={() => setExpanded(expanded === 'routine' ? null : 'routine')}
            >
              <Clock size={16} />
              {t.inspector.routine}
            </button>
            {expanded === 'routine' && <SchedulesTab bot={bot} builder />}
            <button
              className={row}
              aria-expanded={expanded === 'memory'}
              onClick={() => setExpanded(expanded === 'memory' ? null : 'memory')}
            >
              <BookOpen size={16} />
              {t.drawer.overview.memoriesLabel}
            </button>
            {expanded === 'memory' && <Memories />}
            <LocalPairing />
          </details>
        </div>
      ) : (
        <Library key={tid} tid={tid} />
      )}
    </aside>
  );
}

function Memories() {
  const t = getMessages(useAppStore((s) => s.locale));
  const memories = useAppStore((s) => s.memories);
  const owner = useAppStore(s => s.sessionEpoch);
  const setMemories = useAppStore((s) => s.setMemories);

  const [memKey, setMemKey] = useState('');
  const [memContent, setMemContent] = useState('');
  const [addingMem, setAddingMem] = useState(false);

  useEffect(() => {
    void api
      .listMemories()
      .then(list => { if (owner === useAppStore.getState().sessionEpoch && memories === useAppStore.getState().memories) setMemories(list); })
      .catch(() => {});
  }, [setMemories]);

  const handleAddMemory = async () => {
    if (!memKey.trim() || !memContent.trim()) return;
    setAddingMem(true);
    try {
      const created = await api.createMemory({
        key: memKey.trim(),
        content: memContent.trim(),
        scope: 'USER',
      });
      if (owner !== useAppStore.getState().sessionEpoch) return;
      setMemories([created, ...useAppStore.getState().memories]);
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
      if (owner !== useAppStore.getState().sessionEpoch) return;
      setMemories(useAppStore.getState().memories.filter((m) => m.memory_id !== memoryId));
      toast.success(t.drawer.overview.memoryDeleted);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
    }
  };

  return (
    <div className="p-2">
      <section className="space-y-2.5">
        <h4 className="text-[13px] font-semibold text-[var(--text-primary)]">
          {t.drawer.overview.memoriesLabel}
        </h4>

        <div className="space-y-2 rounded-2xl border border-[var(--border-hairline)] bg-[var(--bg-canvas)] p-3">
          <input
            type="text"
            value={memKey}
            onChange={(e) => setMemKey(e.target.value)}
            placeholder={t.drawer.overview.memoryKeyPlaceholder}
            className="w-full rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-2.5 py-1.5 text-[14px] text-[var(--text-primary)] outline-none focus:border-amber-500"
          />
          <textarea
            rows={2}
            value={memContent}
            onChange={(e) => setMemContent(e.target.value)}
            placeholder={t.drawer.overview.memoryContentPlaceholder}
            className="w-full rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-2.5 py-1.5 text-[14px] text-[var(--text-primary)] outline-none focus:border-amber-500"
          />
          <button
            type="button"
            disabled={addingMem || !memKey.trim() || !memContent.trim()}
            onClick={handleAddMemory}
            className="inline-flex items-center gap-1 rounded-xl bg-[var(--accent)] px-3 py-1.5 text-[13px] font-medium text-[var(--accent-fg)] transition hover:opacity-90 disabled:opacity-40"
          >
            <Plus className="h-3.5 w-3.5" />
            {t.drawer.overview.addMemory}
          </button>
        </div>

        {memories.length === 0 ? (
          <p className="text-[13px] text-[var(--text-muted)]">{t.drawer.overview.noMemories}</p>
        ) : (
          <div className="space-y-2">
            {memories.map((m) => (
              <div
                key={m.memory_id}
                className="group flex items-start justify-between gap-2 rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-canvas)] p-2.5"
              >
                <div className="min-w-0 flex-1">
                  <div className="truncate text-[14px] font-medium text-[var(--text-primary)]">{m.key}</div>
                  <p className="mt-0.5 text-[13px] text-[var(--text-secondary)] whitespace-pre-wrap">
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

function useSessionWorkspaces() {
  const session = useAppStore((s) => s.session);
  return useAppStore((s) => s.workspaces).filter(
    (w) => w.status !== 'DELETED' && inSession(w, session),
  );
}

export function FilesTab({ previewId }: { previewId?: string }) {
  const workspaces = useSessionWorkspaces();
  const setWorkspaces = useAppStore((s) => s.setWorkspaces);
  const setFullscreenFile = useAppStore((s) => s.setFullscreenFile);
  const session = useAppStore((s) => s.session);
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);

  const activeWs =
    previewId ? workspaces.find((w) => w.workspace_id === previewId) :
    workspaces.find((w) => w.workspace_id === session?.default_workspace_id) ||
    workspaces.find((w) => w.status === 'RUNNING') ||
    workspaces.find((w) => w.execution_kind === 'CLOUD') ||
    workspaces[0];

  const [currentPath, setCurrentPath] = useState('');
  const [truncated, setTruncated] = useState(false);
  const [entries, setEntries] = useState<FSTreeEntry[]>([]);
  const request = useRef(0);
  const [treeError, setTreeError] = useState(false);
  const [loadingTree, setLoadingTree] = useState(false);
  const [loadingFile, setLoadingFile] = useState(false);
  const [waking, setWaking] = useState(false);

  const loadDir = async (wid: string, relPath: string) => {
    const version = ++request.current;
    setTreeError(false);
    setLoadingTree(true);
    try {
      const list = await api.listWorkspaceTree(wid, relPath);
      if (request.current !== version) return;
      setEntries(list.entries);
      setTruncated(list.truncated);
      setCurrentPath(relPath);
    } catch {
      if (request.current === version) setTreeError(true);
    } finally {
      if (request.current === version) setLoadingTree(false);
    }
  };

  useEffect(() => {
    setEntries([]);
    setCurrentPath('');
    if (activeWs && ['RUNNING', 'AWAKE'].includes(activeWs.status)) {
      void loadDir(activeWs.workspace_id, '');
    }
    return () => { request.current++; };
  }, [activeWs?.workspace_id, activeWs?.status]);

  const handleWake = async () => {
    setWaking(true);
    try {
      const target = await api.wakeCloudComputer(session?.session_id);
      const list = await api.listWorkspaces();
      setWorkspaces(list);
      if (list.some(ws => ws.workspace_id === target.workspace_id && ['RUNNING', 'AWAKE'].includes(ws.status))) {
        toast.success(t.drawer.computer.cloudReady);
      }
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
      await loadDir(activeWs.workspace_id, entry.path || entry.name);
      return;
    }
    setLoadingFile(true);
    try {
      const version = request.current;
      const fileRes = await api.readWorkspaceFile(activeWs.workspace_id, entry.path || entry.name);
      if (version !== request.current) return;
      setFullscreenFile({ path: fileRes.path, content: fileRes.content });
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
    } finally {
      setLoadingFile(false);
    }
  };

  if (!activeWs || !['RUNNING', 'AWAKE'].includes(activeWs.status)) {
    return (
      <div className="flex flex-col items-center gap-3 rounded-2xl border border-dashed border-[var(--border-hairline)] p-6 text-center">
        <FolderOpen className="h-8 w-8 text-[var(--text-muted)]" />
        <p className="text-[13px] leading-relaxed text-[var(--text-secondary)]">
          {activeWs && ['CREATING', 'WAKING'].includes(activeWs.status) ? t.common.starting : activeWs?.status === 'SLEEPING' ? t.inspector.sleeping : t.common.offline}
        </p>
        {!previewId && activeWs?.execution_kind === 'CLOUD' && ['SLEEPING', 'OFFLINE'].includes(activeWs.status) && <button
          type="button"
          disabled={waking}
          onClick={handleWake}
          className="inline-flex items-center gap-1.5 rounded-xl bg-[var(--accent)] px-3.5 py-1.5 text-[13px] font-medium text-[var(--accent-fg)] transition hover:opacity-90 disabled:opacity-50"
        >
          {waking ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Power className="h-3.5 w-3.5" />}
          {waking ? t.drawer.computer.wakingCloud : t.drawer.files.wakeNow}
        </button>}
      </div>
    );
  }

  const goParent = () => {
    const parts = currentPath.split('/').filter(Boolean);
    parts.pop();
    void loadDir(activeWs.workspace_id, parts.join('/'));
  };

  return (
    <div className="space-y-3">
      <div className="flex items-center justify-between gap-2">
        <div className="flex min-w-0 items-center gap-1.5 text-[13px] text-[var(--text-secondary)]">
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
          <span className="truncate font-medium">{activeWs.execution_kind === 'CLOUD' ? t.drawer.computer.cloudTitle : t.inspector.local} · {currentPath || t.drawer.files.rootFolder}</span>
        </div>
        <button
          type="button"
          onClick={() => loadDir(activeWs.workspace_id, currentPath)}
          className="rounded-lg p-1 text-[var(--text-muted)] hover:bg-[var(--bg-subtle)]"
        >
          <RefreshCw className={`h-3.5 w-3.5 ${loadingTree ? 'animate-spin' : ''}`} />
        </button>
      </div>

      {truncated && <p role="status" className="text-xs">{locale === 'zh-CN' ? '仅显示前 200 项，请打开子目录继续浏览。' : 'First 200 entries shown. Open a subdirectory to browse more.'}</p>}
      {treeError ? <p role="alert" className="text-xs">{t.common.unknownError}</p> : entries.length === 0 && !loadingTree ? (
        <p className="py-6 text-center text-[13px] text-[var(--text-muted)]">{t.drawer.files.emptyDir}</p>
      ) : (
        <div className="max-h-56 space-y-1 overflow-y-auto rounded-2xl border border-[var(--border-hairline)] bg-[var(--bg-canvas)] p-1.5">
          {entries.map((entry) => {
            const isDir = entry.is_dir || entry.type === 'dir';
            return (
              <button
                key={entry.path || entry.name}
                type="button"
                onClick={() => handleOpenEntry(entry)}
                className="flex w-full items-center gap-2 rounded-xl px-2.5 py-1.5 text-left text-[14px] text-[var(--text-primary)] transition hover:bg-[var(--bg-hover)]"
              >
                {isDir ? (
                  <Folder className="h-3.5 w-3.5 shrink-0 text-amber-500" />
                ) : (
                  <FileText className="h-3.5 w-3.5 shrink-0 text-[var(--text-muted)]" />
                )}
                <span className="truncate">{entry.name || entry.path}</span>
              </button>
            );
          })}
        </div>
      )}

      {loadingFile ? (
        <div className="flex items-center justify-center py-8 text-[13px] text-[var(--text-muted)]">
          <Loader2 className="mr-2 h-4 w-4 animate-spin" />
          {t.common.loading}
        </div>
      ) : null}
    </div>
  );
}

function SchedulesTab({ bot, builder = false }: { bot: Bot; builder?: boolean }) {
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);
  const schedules = useAppStore((s) => s.schedulesByBot[bot.bot_id]) ?? [];
  const setBotSchedules = useAppStore((s) => s.setBotSchedules);

  const [freq, setFreq] = useState<'daily' | 'weekly' | 'monthly'>('daily');
  const [hour, setHour] = useState(9);
  const [minute, setMinute] = useState(0);
  const [weekday, setWeekday] = useState(1);
  const [dayOfMonth, setDayOfMonth] = useState(1);
  const [prompt, setPrompt] = useState('');
  const [previewText, setPreviewText] = useState('');
  const [saving, setSaving] = useState(false);
  const latest = () => useAppStore.getState().schedulesByBot[bot.bot_id] ?? [];
  const [confirmId, setConfirmId] = useState<string>();
  const [pending, setPending] = useState<Record<string, boolean>>({});
  const [humanLabels, setHumanLabels] = useState<Record<string, string>>({});

  const cronExpr = buildCron(freq, hour, minute, weekday, dayOfMonth);

  useEffect(() => {
    if (builder) void describeCronHuman(cronExpr, locale).then(setPreviewText);
  }, [builder, cronExpr, locale]);

  useEffect(() => {
    let active = true;
    if (builder) return;
    void Promise.all(
      schedules.map(async (s) => [s.routine_id, await describeCronHuman(s.cron_expr, locale)] as const),
    ).then((pairs) => {
      if (active) setHumanLabels(Object.fromEntries(pairs));
    });
    return () => {
      active = false;
    };
  }, [builder, schedules, locale]);

  const handleCreate = async () => {
    if (!prompt.trim()) return;
    setSaving(true);
    try {
      const { timezone } = useAppStore.getState();
      const tz = timezone === 'auto' ? Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC' : timezone;
      const created = await api.createSchedule(bot.bot_id, {
        cron_expr: cronExpr,
        timezone: tz,
        prompt: prompt.trim(),
        execution_hint: 'CLOUD',
      });
      setBotSchedules(bot.bot_id, [created, ...latest()]);
      setPrompt('');
      toast.success(t.drawer.schedules.created);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
    } finally {
      setSaving(false);
    }
  };

  const handleToggle = async (routineId: string, enabled: boolean, revision: number) => {
    setPending(prev => ({ ...prev, [routineId]: true }));
    try {
      const updated = await api.updateSchedule(routineId, {
        enabled: !enabled,
        expected_revision: revision,
      });
      setBotSchedules(
        bot.bot_id,
        latest().map((s) => (s.routine_id === routineId ? updated : s)),
      );
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
    } finally {
      setPending(prev => ({ ...prev, [routineId]: false }));
    }
  };

  const handleDelete = async (routineId: string) => {
    setPending(prev => ({ ...prev, [routineId]: true }));
    try {
      await api.deleteSchedule(routineId);
      setBotSchedules(
        bot.bot_id,
        latest().filter((s) => s.routine_id !== routineId),
      );
      toast.success(t.drawer.schedules.deleted);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
    } finally {
      setPending(prev => ({ ...prev, [routineId]: false }));
    }
  };

  if (builder)
    return (
      <div className="space-y-3 rounded-2xl border border-[var(--border-hairline)] bg-[var(--bg-canvas)] p-3.5">
        <div className="text-[13px] font-semibold text-[var(--text-primary)]">
          {t.drawer.schedules.createTitle}
        </div>

        <div className="grid grid-cols-3 gap-1.5">
          {(['daily', 'weekly', 'monthly'] as const).map((f) => (
            <button
              key={f}
              type="button"
              onClick={() => setFreq(f)}
              className={`rounded-xl py-1.5 text-[13px] font-medium transition ${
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
            <label className="mb-1 block text-[13px] text-[var(--text-muted)]">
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
              className="w-full rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-2.5 py-1.5 text-[14px] text-[var(--text-primary)] outline-none"
            />
          </div>

          {freq === 'weekly' && (
            <div>
              <label className="mb-1 block text-[13px] text-[var(--text-muted)]">
                {t.drawer.schedules.weekdayLabel}
              </label>
              <select
                value={weekday}
                onChange={(e) => setWeekday(Number(e.target.value))}
                className="w-full rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-2.5 py-1.5 text-[14px] text-[var(--text-primary)] outline-none"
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
              <label className="mb-1 block text-[13px] text-[var(--text-muted)]">
                {t.drawer.schedules.dayOfMonthLabel}
              </label>
              <input
                type="number"
                min={1}
                max={28}
                value={dayOfMonth}
                onChange={(e) => setDayOfMonth(Math.min(28, Math.max(1, Number(e.target.value) || 1)))}
                className="w-full rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-2.5 py-1.5 text-[14px] text-[var(--text-primary)] outline-none"
              />
            </div>
          )}
        </div>

        <div className="rounded-xl bg-[var(--bg-subtle)] px-3 py-2 text-[13px] text-[var(--text-secondary)]">
          <span className="font-medium text-[var(--text-primary)]">{t.drawer.schedules.previewLabel}：</span>
          <span>{previewText || cronExpr}</span>
        </div>

        <div>
          <label className="mb-1 block text-[13px] text-[var(--text-muted)]">
            {t.drawer.schedules.promptLabel}
          </label>
          <textarea
            rows={2}
            value={prompt}
            onChange={(e) => setPrompt(e.target.value)}
            placeholder={t.drawer.schedules.promptPlaceholder}
            className="w-full rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] p-2.5 text-[14px] text-[var(--text-primary)] outline-none focus:border-amber-500"
          />
        </div>

        <button
          type="button"
          disabled={saving || !prompt.trim()}
          onClick={handleCreate}
          className="w-full rounded-xl bg-[var(--accent)] py-2 text-[13px] font-medium text-[var(--accent-fg)] transition hover:opacity-90 disabled:opacity-40"
        >
          {saving ? t.common.saving : t.drawer.schedules.createButton}
        </button>
      </div>
    );
  return (
    <div className="space-y-2">
      {schedules.map((item) => (
        <div
          key={item.routine_id}
          className="rounded-2xl border border-[var(--border-hairline)] bg-[var(--bg-canvas)] p-3"
        >
          <div className="flex items-start justify-between gap-2">
            <div className="min-w-0 flex-1">
              <div className="text-[14px] font-medium text-[var(--text-primary)]">
                {humanLabels[item.routine_id] || item.cron_expr}
              </div>
              <p className="mt-1 text-[13px] text-[var(--text-secondary)]">{item.prompt}</p>
              <p className="mt-1 text-xs text-[var(--text-muted)]">{item.timezone}</p>
              {item.last_fire_at && <p className="text-xs">{locale === 'zh-CN' ? '上次触发' : 'Last triggered'} · {new Date(item.last_fire_at).toLocaleString(locale)}</p>}
            </div>
            <div className="flex items-center gap-1">
              <button
                type="button"
                role="switch" aria-checked={item.enabled} aria-label={item.prompt}
                disabled={pending[item.routine_id]}
                onClick={() => handleToggle(item.routine_id, item.enabled, item.revision)}
                className={`rounded-full px-2 py-0.5 text-[13px] font-medium ${
                  item.enabled
                    ? 'bg-emerald-500/15 text-emerald-600 dark:text-emerald-400'
                    : 'bg-zinc-500/15 text-[var(--text-muted)]'
                }`}
              >
                {item.enabled ? t.common.enabled : t.common.paused}
              </button>
              <button
                type="button"
                aria-label={`${t.common.delete} · ${item.prompt}`} disabled={pending[item.routine_id]}
                onClick={() => setConfirmId(item.routine_id)}
                className="rounded-lg p-1 text-[var(--text-muted)] hover:bg-rose-50 hover:text-rose-500 dark:hover:bg-rose-500/15"
              >
                <Trash2 className="h-3.5 w-3.5" />
              </button>
            </div>
          </div>
          {confirmId === item.routine_id && (
            <div className="mt-3 flex items-center justify-end gap-3 border-t border-current/10 pt-2 text-sm">
              <button type="button" onClick={() => setConfirmId(undefined)}>{t.common.cancel}</button>
              <button type="button" className="rounded-lg bg-red-500/15 px-3 py-1 text-red-500"
                disabled={pending[item.routine_id]} onClick={() => handleDelete(item.routine_id)}>{t.common.delete}</button>
            </div>
          )}
        </div>
      ))}
    </div>
  );
}

function useThumbnail(wid: string | undefined, bot: string) {
  const [preview, setPreview] = useState<string>();
  useEffect(() => {
    setPreview(undefined);
    if (!wid) return;
    const run = new AbortController();
    let url: string | undefined;
    let timer: number;
    async function refresh(id: string) {
      try {
        const blob = await api.desktopThumbnail(id, bot, run.signal);
        if (run.signal.aborted) return;
        if (url) URL.revokeObjectURL(url);
        url = blob ? URL.createObjectURL(blob) : undefined;
        setPreview(url);
      } catch { /* Keep the avatar or last frame on transient read failures. */ }
      if (!run.signal.aborted) timer = window.setTimeout(() => void refresh(id), 10000);
    }
    void refresh(wid);
    return () => {
      run.abort();
      window.clearTimeout(timer);
      if (url) URL.revokeObjectURL(url);
    };
  }, [wid, bot]);
  return wid ? preview : undefined;
}

export function ComputerTab({ bot, onPreview }: { bot: Bot; onPreview: WatchHandler }) {
  const autoWaking = useAppStore((s) => s.threads[bot.main_thread_id || bot.thread_id]?.cloudWaking);
  const workspaces = useSessionWorkspaces();
  const setWorkspaces = useAppStore((s) => s.setWorkspaces);
  const session = useAppStore((s) => s.session);
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);

  const [waking, setWaking] = useState(false);
  useEffect(() => {
    void api
      .listWorkspaces()
      .then(setWorkspaces)
      .catch(() => {});
  }, [setWorkspaces]);

  const clouds = workspaces.filter(w => w.execution_kind === 'CLOUD');
  const cloudWs = clouds.find(w => w.workspace_id === session?.cloud_workspace_id)
    ?? clouds.find(w => w.workspace_id === session?.default_workspace_id)
    ?? clouds.find(w => w.session_id === bot.session_id) ?? clouds[0];
  const cloudOnline = cloudWs?.status === 'RUNNING' || cloudWs?.status === 'AWAKE';
  const desktop = useAppStore(s => s.capabilities?.features.cloud_desktop);
  const thumbnail = useThumbnail(desktop && cloudOnline ? cloudWs.workspace_id : undefined, bot.bot_id);
  const starting = waking || autoWaking || cloudWs?.status === 'CREATING' || cloudWs?.status === 'WAKING';
  const cloudStatus = cloudOnline
    ? t.inspector.awake
    : starting
      ? t.inspector.waking
      : cloudWs?.status === 'SLEEPING'
        ? t.common.sleeping
        : t.common.offline;

  const handleWakeCloud = async () => {
    setWaking(true);
    try {
      const target = await api.wakeCloudComputer(session?.session_id);
      const list = await api.listWorkspaces();
      setWorkspaces(list);
      if (list.some(ws => ws.workspace_id === target.workspace_id && ['RUNNING', 'AWAKE'].includes(ws.status))) {
        toast.success(t.drawer.computer.cloudReady);
      }
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
    } finally {
      setWaking(false);
    }
  };

  return (
    <div className="p-3 text-[14px]">
      <div className="flex items-center gap-2">
        <div className="min-w-0 flex-1">
          <button className="block w-full text-left" disabled={!desktop && !cloudOnline && !starting} onClick={() => onPreview(cloudWs?.workspace_id)}>
            {locale === 'zh-CN' ? '助手的电脑' : "Bot's computer"}
            <span className="block text-[13px] text-[var(--text-secondary)]">{cloudStatus}</span>
          </button>
          <div className="flex items-center gap-2 text-[13px] text-[var(--text-secondary)]">
            {!cloudOnline && !starting && (!cloudWs || ['SLEEPING', 'OFFLINE'].includes(cloudWs.status)) && (
              <button onClick={handleWakeCloud} className="rounded-full bg-[var(--bg-active)] px-2 py-0.5">
                {t.inspector.wake}
              </button>
            )}
          </div>
        </div>
        <button type="button" className="grok-computer-preview" disabled={!desktop && !cloudOnline && !starting}
          aria-label={t.drawer.tabs.computer}
          data-state={cloudOnline ? 'awake' : starting ? 'waking' : 'asleep'}
          onClick={() => onPreview(cloudWs?.workspace_id)}>
          {thumbnail ? <img className="absolute inset-0 size-full rounded-lg object-cover" alt="" src={thumbnail} />
            : <AssistantAvatar bot={bot} size="sm" working={!cloudOnline && starting} />}
          {!cloudOnline && !starting && <span aria-hidden="true">z</span>}
        </button>
      </div>
    </div>
  );
}

function LocalPairing() {
  const workspaces = useSessionWorkspaces();
  const session = useAppStore(s => s.session);
  const t = getMessages(useAppStore(s => s.locale));
  const [pairing, setPairing] = useState(false);
  const [pairInfo, setPairInfo] = useState<LocalPairResp | null>(null);
  const [copiedToken, setCopiedToken] = useState(false);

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

  const local = workspaces.some((w) => w.execution_kind === 'LOCAL' && w.status === 'RUNNING');
  return (
    <div className="px-3 py-2">
          <button disabled={local || pairing || !session?.session_id} onClick={handlePairLocal}
            className="text-[13px] text-[var(--text-secondary)] hover:text-[var(--text-primary)]">
            {local ? t.inspector.local : t.inspector.pair}
          </button>
      {pairInfo && (
        <div className="mt-3 space-y-2 rounded-xl border border-sky-200 bg-sky-50/70 p-3 dark:border-sky-500/30 dark:bg-sky-500/10">
          <div className="text-[13px] font-semibold text-[var(--text-primary)]">
            {t.drawer.computer.pairingTitle}
          </div>
          <p className="text-[13px] text-[var(--text-secondary)]">{t.drawer.computer.pairingHint}</p>
          <div className="flex items-center gap-2">
            <code className="flex-1 truncate rounded-lg bg-[var(--bg-surface)] px-2.5 py-1.5 font-mono text-[14px] text-[var(--text-primary)]">
              {pairInfo.pair_token}
            </code>
            <button
              type="button"
              onClick={copyPairToken}
              className="inline-flex items-center gap-1 rounded-lg bg-[var(--accent)] px-2.5 py-1.5 text-[13px] font-medium text-[var(--accent-fg)]"
            >
              {copiedToken ? <Check className="h-3 w-3" /> : <Copy className="h-3 w-3" />}
              {copiedToken ? t.common.copied : t.common.copy}
            </button>
          </div>
          <p className="text-[13px] text-[var(--text-muted)]">
            {formatMsg(t.drawer.computer.pairingExpires, {
              minutes: Math.max(1, Math.round(pairInfo.expires_in_seconds / 60)),
            })}
          </p>
        </div>
      )}
    </div>
  );
}
