import { NavigatePeer } from '../components/chat/mentions';
import { useDesktop } from '../bridge/useDesktop';
import React, { Suspense, useEffect, useRef, useState } from 'react';
import { useLocation, useRoute } from 'wouter';
import {
  Menu,
  Copy,
  Share2,
  ChevronLeft,
  Loader2,
} from 'lucide-react';
import { toast } from 'sonner';
import { api } from '../api/client';
import { OpenComputer } from '../components/chat/InteractiveCards';
import type { Bot, InboxItem, Plane2DeltaFrame, Plane2DurableFrame, ReplyTo, ThreadSnapshotResp } from '../api/types';
import { startPlane1Leader } from '../sse/plane1Leader';
import { startSSEStream } from '../sse/stream';
import { AUTO_RAIL_MAX_VIEWPORT, MIN_CHAT_WIDTH, MIN_SIDEBAR_WIDTH, RAIL_WIDTH, effectiveMaxSidebar, clampSidebarWidth,
  setReplyTarget, createEmptyThreadProjection, refreshBots, refreshInbox, loadTakeoverHistory, loadVoiceCalls, resolveLanguage, submitChatTurn, useAppStore } from '../state/store';
import { stopOutput, unlockAudio } from '../utils/audioOutput';
import { isDictating } from '../utils/localDictation';
import { recoverHistoryTurns } from '../utils/voiceCall';
import { RafDeltaBatcher } from '../state/rafBatcher';
import { applyUiScale, stepUiScale, getUiScale, resetUiScale, formatUiScalePercent } from '../utils/uiScale';
import { botAppearance } from '../utils/botAppearance';
import { preserveNativeMenu } from '../utils/contextMenu';
import { getMessages } from '../i18n';
import { usePopover } from '../components/common/usePopover';
import { ErrorBoundary } from '../components/common/ErrorBoundary';
import { AssistantAvatar, botDisplayName } from '../components/common/Avatar';
import { useKnowledge } from '../state/botKnowledge';
import { SidebarSearch } from '../components/sidebar/SidebarSearch';
import { LeftSidebar } from '../components/sidebar/LeftSidebar';
import { MessageActions, MessageStream, type SheetActions } from '../components/chat/MessageStream';
import { VoiceSession } from '../components/chat/VoiceSession';
import { Composer } from '../components/chat/Composer';
import { NeedsYouModal } from './NeedsYouModal';
import { CreateAssistantModal } from './CreateAssistantModal';
import { DuplicateBot, navigateAssistant } from './botCreation';

const ComputerWatchModal = React.lazy(() => import('../components/drawer/ComputerWatchModal'));
const loadDrawer = () => import('../components/drawer/DetailsDrawer').then(m => ({ default: m.DetailsDrawer }));
const preloadDrawer = () => { void loadDrawer().catch(() => {}); };
const DetailsDrawer = React.lazy(loadDrawer);
const MarketplaceModal = React.lazy(() =>
  import('./MarketplaceModal').then((m) => ({ default: m.MarketplaceModal })),
);
const SettingsModal = React.lazy(() =>
  import('./SettingsModal').then((m) => ({ default: m.SettingsModal })),
);
const BotManageModal = React.lazy(() =>
  import('./BotManageModal').then((m) => ({ default: m.BotManageModal })),
);
const FullscreenFileViewer = React.lazy(() =>
  import('./FullscreenFileViewer').then((m) => ({ default: m.FullscreenFileViewer })),
);

export function enqueueDelta(batcher: RafDeltaBatcher, threadId: string, delta: Plane2DeltaFrame) {
  const prior = useAppStore.getState().threads[threadId];
  useAppStore.getState().applyPlane2Delta(threadId, delta);
  const next = useAppStore.getState().threads[threadId];
  if (prior === next) return;
  if (delta.kind === 'draft.reset' || (prior?.activeTurnId && prior.activeTurnId !== next.activeTurnId)) batcher.clear(threadId);
  const chunk =
    delta.text ||
    delta.content ||
    (typeof delta.payload?.text === 'string' ? delta.payload.text : '') ||
    (typeof delta.payload?.content === 'string' ? delta.payload.content : '');
  if (delta.kind === 'assistant.text.delta' && chunk) {
    batcher.push(threadId, 'text', chunk);
  } else if (delta.kind === 'assistant.thinking.delta' && chunk) {
    batcher.push(threadId, 'thinking', chunk);
  }
}

export async function resyncHistory(threadId: string, snap: ThreadSnapshotResp, disposed: () => boolean) {
  const page = await api.getThreadHistory(threadId, { limit: 60 }).catch(() => undefined);
  if (disposed()) return;
  const ids = new Map(snap.messages?.map(m => [m.seq, m.request_id]));
  const items = page?.items?.map(m => ({ ...m, request_id: m.request_id ?? ids.get(m.seq) })) ?? snap.messages;
  if (!Array.isArray(items)) return;
  const state = useAppStore.getState();
  const before = page ? page.next_before_seq : state.threads[threadId]?.nextBeforeSeq;
  state.hydrateThreadHistory(threadId, items, before ?? 0, false, snap.applied_seq);
}

export function SidebarDivider({ width, viewport = window.innerWidth, onDrag }: { width: number; viewport?: number; onDrag: (width?: number) => void }) {
  const label = useAppStore(s => s.locale) === 'zh-CN' ? '调整侧边栏宽度' : 'Resize sidebar';
  const drag = useRef<{ id: number; left: number; collapsed: boolean; width: number } | null>(null);
  useEffect(() => () => {
    if (drag.current) useAppStore.setState({ sidebarCollapsed: drag.current.collapsed });
  }, []);
  function finish(event: React.PointerEvent, cancel = false) {
    const current = drag.current;
    if (!current || current.id !== event.pointerId) return;
    drag.current = null;
    const state = useAppStore.getState();
    state.setSidebarCollapsed(cancel ? current.collapsed : current.width === RAIL_WIDTH);
    if (!cancel && current.width >= MIN_SIDEBAR_WIDTH) state.setSidebarWidth(clampSidebarWidth(current.width, viewport));
    onDrag();
  }
  return <div role="separator" aria-orientation="vertical" aria-label={label}
    aria-valuemin={RAIL_WIDTH} aria-valuemax={effectiveMaxSidebar(viewport)} aria-valuenow={width} tabIndex={0}
    className="absolute inset-y-0 -right-[7px] z-30 w-[14px] cursor-col-resize touch-none hover:bg-[var(--border-hairline)]"
    onPointerDown={e => {
      if (e.button !== 0 || drag.current) return;
      const left = e.currentTarget.closest('.grok-workspace')!.getBoundingClientRect().left;
      e.currentTarget.setPointerCapture(e.pointerId);
      drag.current = { id: e.pointerId, left, collapsed: width === RAIL_WIDTH, width };
      onDrag(width);
    }}
    onPointerMove={e => {
      const current = drag.current;
      if (!current || e.pointerId !== current.id) return;
      const next = Math.round(e.clientX - current.left);
      const collapsed = current.width === RAIL_WIDTH ? next < 242 : next <= 230;
      current.width = collapsed ? RAIL_WIDTH : clampSidebarWidth(next, viewport);
      if (collapsed !== useAppStore.getState().sidebarCollapsed) useAppStore.setState({ sidebarCollapsed: collapsed });
      onDrag(current.width);
    }}
    onPointerUp={e => finish(e)} onPointerCancel={e => finish(e, true)} onLostPointerCapture={e => finish(e, true)}
    onKeyDown={e => {
      if (e.key !== 'ArrowLeft' && e.key !== 'ArrowRight') return;
      e.preventDefault();
      const state = useAppStore.getState();
      if (e.key === 'ArrowLeft' && width <= MIN_SIDEBAR_WIDTH) state.setSidebarCollapsed(true);
      else if (width === RAIL_WIDTH) state.setSidebarCollapsed(false);
      else state.setSidebarWidth(clampSidebarWidth(width + (e.key === 'ArrowLeft' ? -10 : 10), viewport));
    }} />;
}

export { navigateAssistant };

export function VoiceCallHistory({ threadId }: { threadId: string }) {
  const locale = useAppStore(s => s.locale);
  const pending = useAppStore(s => s.threads[threadId]?.voiceCalls?.filter(c => c.title_status === 'pending').map(c => c.call_id).join(','));
  useEffect(() => {
    if (!pending) return;
    const run = new AbortController();
    let timer: number;
    function schedule(delay: number) {
      timer = window.setTimeout(async () => {
        await loadVoiceCalls(threadId, run.signal).catch(() => {});
        if (!run.signal.aborted && delay < 16000) schedule(delay * 2);
      }, delay);
    }
    schedule(1000);
    return () => { run.abort(); window.clearTimeout(timer); };
  }, [threadId, pending]);
  const [attempt, setAttempt] = useState(0);
  const [failed, setFailed] = useState(false);
  useEffect(() => {
    const run = new AbortController();
    void loadVoiceCalls(threadId, run.signal).catch(() => {
      if (!run.signal.aborted) setFailed(true);
    });
    return () => run.abort();
  }, [threadId, attempt]);
  return failed ? <p role="alert" className="p-2 text-center text-sm">
    {locale === 'zh-CN' ? '无法加载语音通话记录' : 'Could not load voice calls.'}
    <button className="ml-2 underline" onClick={() => { setFailed(false); setAttempt(n => n + 1); }}>{getMessages(locale).common.retry}</button>
  </p> : null;
}

// Key streams by thread so navigating away never drops the call's owner cursor.
function ThreadEvents({ activeThreadId }: { activeThreadId: string }) {
  const { hydrateThreadHistory, applyThreadSnapshot, applyPlane2Durable, resetSessionState, sessionEpoch: epoch, locale } = useAppStore.getState();
  const t = getMessages(locale);
  useEffect(() => {
    let disposed = false;
    let retry: number | undefined;
    let stopPlane2: (() => void) | null = null;
    const batcher = new RafDeltaBatcher((tid, payload) => {
      const current = useAppStore.getState();
      if (current.sessionEpoch === epoch && current.threads[tid]?.activeTurnStatus === 'RUNNING') {
        current.flushStreamingDelta(tid, payload.text, payload.thinking);
      }
    });

    const connect = async () => {
      let startCursor = useAppStore.getState().threads[activeThreadId]?.appliedSeq || 0;
      let startDelta = useAppStore.getState().threads[activeThreadId]?.deltaCursor || '0-0';

      try {
        const before = useAppStore.getState().threads[activeThreadId];
        const snap = await api.getThreadSnapshot(activeThreadId);
        if (disposed) return;
        const hist = await api.getThreadHistory(activeThreadId, { limit: 60 });
        if (disposed) return;
        const now = useAppStore.getState().threads[activeThreadId];
        if (now?.activeTurnStatus === 'QUEUED' && (!now.activeTurnId || before?.activeTurnId !== now.activeTurnId)) {
          retry = window.setTimeout(connect, 100);
          return;
        }
        hydrateThreadHistory(activeThreadId, hist.items || [], hist.next_before_seq || 0);
        applyThreadSnapshot(activeThreadId, snap);
        startCursor = snap.applied_seq ?? snap.last_seq ?? 0;
        startDelta = useAppStore.getState().threads[activeThreadId].deltaCursor;
      } catch {
        if (disposed) return;
        retry = window.setTimeout(connect, 3000);
        return;
      }

      stopPlane2 = startSSEStream({
        initialCursor: startCursor,
        initialDeltaCursor: startDelta,
        buildUrl: ({ cursor, deltaCursor }) => {
          const qs = new URLSearchParams();
          if (cursor > 0) qs.set('cursor', String(cursor));
          if (deltaCursor) qs.set('delta_cursor', deltaCursor);
          const suffix = qs.toString() ? `?${qs.toString()}` : '';
          return api.buildUrl(`/v1/threads/${encodeURIComponent(activeThreadId)}/events${suffix}`);
        },
        headers: () => api.buildAuthHeaders(),
        onResync: async () => {
          const snap = await api.getThreadSnapshot(activeThreadId);
          const current = useAppStore.getState().threads[activeThreadId];
          return snap.turn_id && current?.deltaTurnId === snap.turn_id && current.activeTurnId === snap.turn_id && current.deltaCursor !== '0-0'
            ? { ...snap, delta_cursor: current.deltaCursor } : snap;
        },
        onSnapshotApplied: (snap) => {
          if (disposed) return;
          batcher.flushNow();
          applyThreadSnapshot(activeThreadId, snap);
          void resyncHistory(activeThreadId, snap, () => disposed || epoch !== useAppStore.getState().sessionEpoch);
        },
        onEvent: (msg) => {
          if (disposed || epoch !== useAppStore.getState().sessionEpoch) return;
          if (msg.event === 'durable') {
            batcher.flushNow();
            try {
              const frame = JSON.parse(msg.data) as Plane2DurableFrame;
              if (frame.thread_id === activeThreadId) applyPlane2Durable(frame);
            } catch {
              // Ignore malformed frame
            }
          } else if (msg.event === 'delta') {
            try {
              const delta = JSON.parse(msg.data) as Plane2DeltaFrame;
              enqueueDelta(batcher, activeThreadId, delta);
            } catch {
              // Ignore malformed delta
            }
          }
        },
        onTerminalError: (status) => {
          if (disposed || epoch !== useAppStore.getState().sessionEpoch) return;
          if (status === 401 || status === 403) {
            toast.error(t.auth.sessionExpired);
            api.setBearerToken(null);
            resetSessionState();
          }
        },
      });
    };

    void connect();
    return () => {
      disposed = true;
      window.clearTimeout(retry);
      batcher.flushNow();
      stopPlane2?.();
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [activeThreadId]);

  return null;
}

export function WorkbenchView() {
  const [bootstrapping, setBootstrapping] = useState(true);
  const [, setLocation] = useLocation();
  const [matchAssistant, params] = useRoute('/assistant/:botId');

  const sidebarWidth = useAppStore((s) => s.sidebarWidth);
  const sidebarCollapsed = useAppStore((s) => s.sidebarCollapsed);
  const [dragWidth, setDragWidth] = useState<number>();
  const markBotRead = useAppStore((s) => s.markBotRead);
  const bots = useAppStore((s) => s.bots);
  const selectedBotId = useAppStore((s) => s.selectedBotId);
  const delegation = useAppStore((s) => s.delegation);
  const threads = useAppStore((s) => s.threads);
  const inboxItems = useAppStore((s) => s.inboxItems);
  const settledTakeovers = useAppStore(s => s.settledTakeovers);
  const drawerOpen = useAppStore((s) => s.drawerOpen);
  const mobileSidebarOpen = useAppStore((s) => s.mobileSidebarOpen);
  const locale = useAppStore((s) => s.locale);

  const setSession = useAppStore((s) => s.setSession);
  const userId = useAppStore(s => s.user?.user_id);
  const setWorkspaces = useAppStore((s) => s.setWorkspaces);
  const setModels = useAppStore((s) => s.setModels);
  const setMarketData = useAppStore((s) => s.setMarketData);
  const selectBot = useAppStore((s) => s.selectBot);
  const setDrawerOpen = useAppStore((s) => s.setDrawerOpen);
  const setMobileSidebarOpen = useAppStore((s) => s.setMobileSidebarOpen);
  const hydrateThreadHistory = useAppStore((s) => s.hydrateThreadHistory);
  const applyPlane1Event = useAppStore((s) => s.applyPlane1Event);


  const resetSessionState = useAppStore((s) => s.resetSessionState);

  const t = getMessages(locale);
  const share = usePopover();

  const epoch = useAppStore(s => s.sessionEpoch);
  useEffect(() => {
    let cancelled = false;
    const boot = async () => {
      try {
        const sessions = await api.listSessions();
        if (cancelled) return;
        let activeSession = sessions.find((s) => s.status === 'OPEN') || sessions[0];
        if (!activeSession) {
          const created = await api.createSession({ wake_cloud: false });
          activeSession = created.session;
        }
        if (cancelled) return;
        setSession(activeSession);
        void loadTakeoverHistory();

        const [botList, wsList, modelList, presetList, pkgList] = await Promise.all([
          refreshBots().catch(() => null),
          api.listWorkspaces().catch(() => null),
          api.listModels().catch(() => null),
          api.listMarketPresets().catch(() => null),
          api.listMarketPackages().catch(() => null),
          refreshInbox(),
        ]);
        if (cancelled) return;

        if (botList) {
          const { selectedBotId } = useAppStore.getState();
          const previews = botList.filter(bot => !bot.hidden && bot.bot_id !== selectedBotId);
          // Include preceding public prose when the newest row is a relay marker.
          async function loadPreviews() {
            while (!cancelled && previews.length) {
              const bot = previews.shift()!;
              const id = bot.main_thread_id || bot.thread_id;
              if (!id || useAppStore.getState().threads[id]?.messages.length) continue;
              const page = await api.getThreadHistory(id, { limit: 10 }).catch(() => null);
              if (!cancelled && page?.items.length && !useAppStore.getState().threads[id]?.messages.length) {
                hydrateThreadHistory(id, page.items, page.next_before_seq || 0);
              }
            }
          }
          for (let i = 0; i < 3; i++) void loadPreviews();
        }
        if (wsList) setWorkspaces(wsList);
        if (modelList) setModels(modelList);
        if (presetList && pkgList) setMarketData(presetList, pkgList);
        if (!botList || !wsList || !modelList || !presetList || !pkgList) toast.error(t.common.unknownError);
      } catch (err) {
        if (!cancelled) {
          useAppStore.setState({ inboxUnavailable: true });
          toast.error(err instanceof Error ? err.message : t.common.unknownError);
        }
      } finally {
        if (!cancelled) setBootstrapping(false);
      }
    };
    void boot();
    return () => {
      cancelled = true;
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  useEffect(() => {
    if (!matchAssistant || !params?.botId || !bots.length) return;
    const target = bots.find(b => b.bot_id === params.botId);
    if (target?.hidden) {
      setLocation(selectedBotId ? `/assistant/${encodeURIComponent(selectedBotId)}` : '/', { replace: true });
    } else if (target && selectedBotId !== params.botId) {
      selectBot(params.botId);
    }
  }, [matchAssistant, params?.botId, bots, selectedBotId, selectBot, setLocation]);

  useEffect(() => {
    if (!userId) return;
    let active = true;
    const stop = startPlane1Leader({
      userId,
      client: api,
      onEvent: (evt) => {
        if (!active || epoch !== useAppStore.getState().sessionEpoch) return;
        applyPlane1Event(evt);
        if (evt.kind === 'bot.created' || evt.kind === 'bot.updated') {
          void refreshBots().catch(() => {});
        }
        if (evt.kind === 'workspace.status') {
          void api.listWorkspaces().then(list => { if (active) setWorkspaces(list); }).catch(() => {});
        }
      },
      onTerminalError: (status) => {
        if (!active || epoch !== useAppStore.getState().sessionEpoch) return;
        if (status === 401 || status === 403) {
          toast.error(t.auth.sessionExpired);
          api.setBearerToken(null);
          resetSessionState();
        }
      },
    });
    return () => { active = false; stop(); };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [userId]);

  const activeBot: Bot | undefined =
    bots.find((b) => b.bot_id === selectedBotId) || bots.find(b => !b.hidden);
  useEffect(() => {
    if (!bootstrapping && selectedBotId) markBotRead(selectedBotId);
  }, [bootstrapping, selectedBotId, markBotRead]);
  const activeThreadId = activeBot ? activeBot.main_thread_id || activeBot.thread_id : '';
  const [watch, setWatch] = useState<{ threadId: string; workspaceId?: string; bot: Bot; takeover?: InboxItem }>();
  useEffect(() => setWatch(undefined), [activeThreadId]);
  useEffect(() => {
    function scaleShortcut(e: KeyboardEvent) {
      if (!(e.ctrlKey || e.metaKey) || e.altKey || e.isComposing) return;
      const delta = ['=', '+'].includes(e.key) || e.code === 'NumpadAdd' ? 1
        : e.key === '-' || e.code === 'NumpadSubtract' ? -1
        : e.key === '0' || e.code === 'Numpad0' ? 0 : undefined;
      if (delta === undefined) return;
      e.preventDefault();
      const scale = delta ? applyUiScale(stepUiScale(getUiScale(), delta)) : resetUiScale();
      const shortcut = e.metaKey ? '⌘0' : 'Ctrl+0';
      const percent = formatUiScalePercent(scale);
      toast(locale === 'zh-CN' ? `界面缩放 ${percent} · ${shortcut} 重置` : `Interface scale ${percent} · ${shortcut} to reset`,
        { id: 'ui-scale', duration: 1200 });
    }
    window.addEventListener('keydown', scaleShortcut, true);
    return () => window.removeEventListener('keydown', scaleShortcut, true);
  }, [locale]);
  const [preferredDrawerWidth, setDrawerWidth] = useState(320);
  const sessionId = useAppStore(s => s.session?.session_id);
  const [voiceOwner, setVoiceOwner] = useState<{ thread: string; bot: string; epoch: number; sessionId?: string; userId?: string }>();
  const [voiceCall, setVoiceCall] = useState<string>();
  const [collapsing, setCollapsing] = useState(false);
  const owner = voiceOwner && voiceOwner.epoch === epoch && voiceOwner.sessionId === sessionId && voiceOwner.userId === userId
    ? bots.find(bot => bot.bot_id === voiceOwner.bot && (bot.main_thread_id || bot.thread_id) === voiceOwner.thread) : undefined;
  const voiceThread = owner && voiceOwner?.thread;
  useEffect(() => {
    if (voiceOwner && !owner) setVoiceOwner(undefined);
  }, [voiceOwner, owner]);
  const island = useRef<HTMLDivElement>(null);
  const [resizing, setResizing] = useState(false);
  const voiceActive = !!voiceThread && voiceThread === activeThreadId;
  const openVoice = () => {
    if (voiceThread) {
      if (!voiceActive && owner) handleSelectAssistant(owner);
      return;
    }
    setCollapsing(false);
    setVoiceCall(undefined);
    if (isDictating()) {
      toast.info(locale === 'zh-CN' ? '请先结束听写' : 'Finish dictation first');
      return;
    }
    unlockAudio();
    stopOutput();
    if (window.innerWidth < 1024) setDrawerOpen(false);
    if (activeBot) setVoiceOwner({ thread: activeThreadId, bot: activeBot.bot_id, epoch, sessionId, userId });
  };
  const activeThread = activeThreadId
    ? threads[activeThreadId] || createEmptyThreadProjection(activeThreadId)
    : null;

  const missingTurns = activeThread?.voiceCalls?.length && activeThread.historyLoaded
    ? activeThread.messages.filter(m => m.seq > 0 && !m.turnId) : [];
  const firstMissing = missingTurns[0]?.seq;
  const lastMissing = missingTurns.at(-1)?.seq;
  useEffect(() => {
    if (activeThreadId && firstMissing && lastMissing) return recoverHistoryTurns(activeThreadId, firstMissing, lastMissing);
  }, [activeThreadId, firstMissing, lastMissing]);

  useEffect(() => () => stopOutput(), [activeThreadId]);

  const handleSelectAssistant = (bot: Bot) => navigateAssistant(bot, setLocation);
  const desktopPick = useDesktop(bots, activeBot, collapsing ? undefined : voiceThread, handleSelectAssistant, openVoice);

  const handleLoadOlder = async () => {
    if (!activeThreadId || !activeThread || activeThread.nextBeforeSeq <= 0) return;
    try {
      const res = await api.getThreadHistory(activeThreadId, {
        beforeSeq: activeThread.nextBeforeSeq,
        limit: 50,
      });
      if (epoch !== useAppStore.getState().sessionEpoch || useAppStore.getState().threads[activeThreadId]?.nextBeforeSeq !== activeThread.nextBeforeSeq) return;
      hydrateThreadHistory(activeThreadId, res.items || [], res.next_before_seq || 0, true, activeThread.appliedSeq);
    } catch {
      // Non-fatal
    }
  };

  const handleStarterClick = async (prompt: string, reply_to?: ReplyTo) => {
    if (!activeThreadId) return;
    try {
      await submitChatTurn(activeThreadId, {
        text: prompt,
        reply_to,
      });
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
    }
  };

  const primaryBot = bots.find((b) => b.is_primary) || bots.find(b => !b.hidden);

  const [actions, setActions] = useState<SheetActions>();
  useEffect(() => setActions(undefined), [activeThreadId]);
  const managed = useAppStore(s => s.bots.find(bot => bot.bot_id === s.manageBotId));
  const marketplaceTarget = useAppStore(s => s.marketplaceTarget);
  const marketOpen = useAppStore(s => s.marketplaceOpen);
  const knowledge = useKnowledge(!!managed || marketOpen, marketplaceTarget ?? managed?.bot_id);
  const modal = useAppStore((s) =>
    s.createAssistantOpen ? 'create' :
    s.needsYouOpen ? 'inbox' :
    s.fullscreenFile ? 'viewer' :
    s.searchOpen ? 'search' :
    s.settingsOpen ? 'settings' :
    s.marketplaceOpen ? 'marketplace' : s.manageBotId ? 'manage' : null,
  );
  const overlay = actions ? 'actions' : modal ?? (
    watch ? 'watch' : voiceActive ? 'voice' :
    drawerOpen ? 'inspector' : mobileSidebarOpen ? 'sidebar' : null
  );
  useEffect(() => {
    function back(event: Event) {
      if (event instanceof KeyboardEvent && (event.key !== 'Escape' || event.isComposing)) return;
      if (event instanceof KeyboardEvent && isDictating()) return;
      if (event instanceof KeyboardEvent && document.querySelector('[data-sidebar-menu], [data-sidebar-edit]:focus, [data-popover]')) return;
      const bridge = window as Window & { __lyonBackConsumed?: boolean };
      bridge.__lyonBackConsumed = !!overlay;
      if (!overlay) return;
      event.preventDefault();
      event.stopPropagation();
      const store = useAppStore.getState();
      const step = document.querySelector<HTMLButtonElement>('[data-template-back]');
      if (step && (overlay === 'create' || overlay === 'marketplace')) {
        step.click();
        if (event.type === 'popstate') history.pushState({ ...history.state, lyonOverlay: true }, '');
        return;
      }
      switch (overlay) {
        case 'actions': setActions(undefined); break;
        case 'create': store.setCreateAssistantOpen(false); break;
        case 'inbox': store.setNeedsYouOpen(false); break;
        case 'viewer': store.setFullscreenFile(null); break;
        case 'search': useAppStore.setState({ searchOpen: false }); break;
        case 'manage': store.setManageBotId(null); break;
        case 'settings': {
          const nested = document.querySelector('.settings-pane dialog[open]');
          if (nested) {
            nested.dispatchEvent(new Event('cancel', { cancelable: true }));
            if (event.type === 'popstate') history.pushState({ ...history.state, lyonOverlay: true }, '');
            break;
          }
          if (store.settingsDetail && window.innerWidth < 640) {
            useAppStore.setState({ settingsDetail: false });
            if (event.type === 'popstate') history.pushState({ ...history.state, lyonOverlay: true }, '');
          } else store.setSettingsOpen(false);
          break;
        }
        case 'marketplace': store.setMarketplaceOpen(false); break;
        case 'watch': setWatch(undefined); break;
        case 'voice': island.current?.querySelector<HTMLButtonElement>('.voice-actions button:last-child')?.click(); break;
        case 'inspector': store.setDrawerOpen(false); break;
        case 'sidebar': store.setMobileSidebarOpen(false); break;
      }
    }
    window.addEventListener('keydown', back, true);
    window.addEventListener('lyon:back', back);
    window.addEventListener('popstate', back);
    return () => {
      window.removeEventListener('keydown', back, true);
      window.removeEventListener('lyon:back', back);
      window.removeEventListener('popstate', back);
    };
  }, [overlay]);

  // Keep one same-URL entry while overlays are stacked. Android dispatches back directly.
  useEffect(() => {
    if ('LyonAndroid' in window) return;
    if (overlay && !history.state?.lyonOverlay) history.pushState({ ...history.state, lyonOverlay: true }, '');
    if (!overlay && !bootstrapping && history.state?.lyonOverlay) history.back();
  }, [overlay, bootstrapping]);

  const [width, setWidth] = useState(window.innerWidth);
  const [viewportResizing, setViewportResizing] = useState(false);
  useEffect(() => {
    const viewport = window.visualViewport;
    let previousWidth = window.innerWidth;
    let settle: number | undefined;
    const resize = () => {
      if (previousWidth !== window.innerWidth) {
        previousWidth = window.innerWidth;
        setViewportResizing(true);
        window.clearTimeout(settle);
        settle = window.setTimeout(() => setViewportResizing(false), 100);
      }
      setWidth(window.innerWidth);
      if (window.innerWidth >= 640 && useAppStore.getState().mobileSidebarOpen) setMobileSidebarOpen(false);
      const bottom = viewport && viewport.scale === 1 ? viewport.height + viewport.offsetTop : window.innerHeight;
      document.documentElement.style.setProperty('--keyboard-offset', `${Math.max(0, window.innerHeight - bottom)}px`);
    };
    resize();
    window.addEventListener('resize', resize);
    viewport?.addEventListener('resize', resize);
    viewport?.addEventListener('scroll', resize);
    return () => {
      window.clearTimeout(settle);
      window.removeEventListener('resize', resize);
      viewport?.removeEventListener('resize', resize);
      viewport?.removeEventListener('scroll', resize);
      document.documentElement.style.removeProperty('--keyboard-offset');
    };
  }, [setMobileSidebarOpen]);
  const maxDrawerWidth = width >= 1024 ? Math.min(560, width - RAIL_WIDTH - MIN_CHAT_WIDTH) : 560;
  const drawerWidth = Math.min(preferredDrawerWidth, maxDrawerWidth);
  const availableWidth = width - (width >= 1024 && drawerOpen && activeBot ? drawerWidth : 0);
  const [expandedNarrow, setExpandedNarrow] = useState(false);
  const narrow = availableWidth <= AUTO_RAIL_MAX_VIEWPORT;
  const rail = narrow && !expandedNarrow;
  useEffect(() => { if (!narrow) setExpandedNarrow(false); }, [narrow]);
  useEffect(() => {
    if (rail) setDragWidth(undefined);
  }, [rail]);
  const displayedWidth = rail || sidebarCollapsed ? RAIL_WIDTH : clampSidebarWidth(dragWidth ?? sidebarWidth, availableWidth);
  const threadInboxItems = [...inboxItems, ...settledTakeovers].filter(i =>
    i.thread_id ? i.thread_id === activeThreadId : i.bot_id === activeBot?.bot_id,
  );



  useEffect(() => {
    const followSystem = () => {
      if (useAppStore.getState().languagePref === 'auto') useAppStore.getState().setLocale(resolveLanguage('auto'));
    };
    window.addEventListener('languagechange', followSystem);
    return () => window.removeEventListener('languagechange', followSystem);
  }, []);

  const accent = useAppStore(s => s.accentMode);
  useEffect(() => {
    if (!userId) return;
    const reload = () => useAppStore.getState().syncPreferences();
    const refresh = () => { if (!document.hidden) void reload().catch(() => {}); };
    void reload().catch(() => toast.error(getMessages(useAppStore.getState().locale).common.unknownError));
    window.addEventListener('focus', refresh);
    document.addEventListener('visibilitychange', refresh);
    return () => {
      window.removeEventListener('focus', refresh);
      document.removeEventListener('visibilitychange', refresh);
    };
  }, [userId]);
  const [retainDrawer, setRetainDrawer] = useState(drawerOpen);
  const resizingLayout = resizing || viewportResizing || dragWidth !== undefined;
  const animateDrawer = !resizingLayout && !window.matchMedia?.('(prefers-reduced-motion: reduce)').matches;
  useEffect(() => {
    if (drawerOpen || !animateDrawer) return setRetainDrawer(drawerOpen);
    // No transitionend if interrupted before the first paint.
    const fallback = window.setTimeout(() => setRetainDrawer(false), 280);
    return () => clearTimeout(fallback);
  }, [drawerOpen, animateDrawer]);
  const region = `${activeBot?.bot_id}:${activeThreadId}`;
  if (bootstrapping) {
    return (
      <div className="flex h-full items-center justify-center bg-[var(--bg-chrome)] text-xs text-[var(--text-muted)]">
        <Loader2 className="mr-2 h-4 w-4 animate-spin" />
        <span>{t.common.loading}</span>
      </div>
    );
  }

  const shareTranscript = async () => {
    if (!activeBot || !activeThread) return;
    const transcript = activeThread.messages
      .filter((m) => m.role !== 'system' && m.content.trim())
      .slice(-20)
      .map((m) => `**${m.role === 'user' ? t.chat.you : botDisplayName(activeBot)}**\n\n${m.content.trim()}`)
      .join('\n\n');
    if (!transcript) return;
    try {
      await navigator.clipboard.writeText(transcript);
      toast.success(t.chat.transcriptCopied);
    } catch {
      toast.error(t.chat.copyFailed);
    }
  };

  const appearance = botAppearance(activeBot);
  const custom = accent !== 'bot_color';
  return (
    <OpenComputer.Provider value={item => {
      const workspaceId = item.payload_json?.workspace_id;
      const botId = item.payload_json?.bot_id || item.bot_id;
      const bot = bots.find(b => b.bot_id === botId);
      if (!bot || typeof workspaceId !== 'string' || !workspaceId) return toast.error(t.common.unknownError);
      useAppStore.getState().setNeedsYouOpen(false);
      setWatch({ threadId: activeThreadId, bot, workspaceId, takeover: item });
    }}>
    <div
      onContextMenu={event => {
        if (!event.defaultPrevented && !preserveNativeMenu(event.target as Element)) event.preventDefault();
      }}
      onTransitionEnd={event => {
        if (!drawerOpen && event.target === event.currentTarget && event.propertyName === 'grid-template-columns') setRetainDrawer(false);
      }}
      data-resizing={resizingLayout}
      className="grok-workspace flex h-full overflow-hidden bg-[var(--bg-chrome)] sm:grid lg:[--inspector-size:var(--drawer-width)]"
      style={{
        gridTemplateColumns: 'var(--sidebar-width) minmax(0, 1fr) var(--inspector-size, 0px)',
        '--drawer-width': `${drawerOpen && activeBot ? drawerWidth : 0}px`,
        '--sidebar-width': `${displayedWidth}px`,
        '--bot-accent': custom ? accent : appearance.accent,
        '--bot-accent-soft': custom ? `color-mix(in srgb, ${accent} 18%, transparent)` : appearance.accentSoft,
        '--bot-bubble-bg': custom ? accent : appearance.userBubbleBg,
        '--bot-bubble-fg': '#ffffff',
      } as React.CSSProperties}
    >
      {[...new Set([activeThreadId, voiceThread])].map(id => id && <ThreadEvents key={id} activeThreadId={id} />)}
      {/* Desktop Left Sidebar sitting seamlessly on chrome */}
      <div inert={!!watch || marketOpen} className="relative hidden h-full min-w-0 border-r-[0.5px] border-[var(--border-hairline)] sm:block">
        <ErrorBoundary regionName="sidebar">
          <LeftSidebar rail={rail} onExpand={() => setExpandedNarrow(narrow)} dragging={dragWidth !== undefined} onSelectAssistant={handleSelectAssistant} />
        </ErrorBoundary>
        {!rail && <SidebarDivider viewport={availableWidth} width={displayedWidth} onDrag={setDragWidth} />}
      </div>

      {/* Mobile Slide-Over Sidebar */}
      {mobileSidebarOpen && (
        <div
          className="fixed inset-0 z-40 flex bg-black/45 backdrop-blur-xs sm:hidden"
          onClick={() => setMobileSidebarOpen(false)}
        >
          <div className="mobile-sidebar h-full" onClick={(e) => e.stopPropagation()}>
            <ErrorBoundary regionName="sidebar-mobile">
              <LeftSidebar mobile onSelectAssistant={handleSelectAssistant} />
            </ErrorBoundary>
          </div>
        </div>
      )}

      <main inert={!!watch || !!managed || marketOpen} className="relative flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden bg-[var(--bg-pane)] pt-safe">
        {/* Grok Bot Floating Header Island (NO full-width border-b bar!) */}
        <div className="pointer-events-none select-none absolute inset-x-0 top-[calc(10px+env(safe-area-inset-top))] z-20 flex h-10 items-center justify-between px-3 sm:px-4">
          {/* Left mobile menu / back button */}
          <div className="pointer-events-auto flex items-center gap-1">
            <button
              type="button"
              aria-label={t.sidebar.assistantsTitle}
              onClick={() => setMobileSidebarOpen(true)}
              className="sand-island sand-transition flex h-9 w-9 items-center justify-center rounded-full text-[var(--text-secondary)] hover:text-[var(--text-primary)] sm:hidden"
            >
              <Menu className="h-4 w-4" />
            </button>

            {delegation && primaryBot && (
              <button
                type="button"
                onClick={() => handleSelectAssistant(primaryBot)}
                className="sand-island sand-transition inline-flex h-9 items-center gap-1 rounded-full px-3 text-xs font-medium text-[var(--text-secondary)] hover:text-[var(--text-primary)]"
              >
                <ChevronLeft className="h-3.5 w-3.5" />
                <span className="sr-only xl:not-sr-only">{t.chat.delegationBack}</span>
              </button>
            )}
          </div>

          {activeBot && (
            <div className="voice-island" data-active="false">
              <AssistantAvatar bot={activeBot} size="sm" switchKey={activeBot.bot_id} />
              <button type="button" aria-expanded={drawerOpen}
                onPointerEnter={preloadDrawer} onFocus={preloadDrawer} onClick={() => setDrawerOpen(!drawerOpen)} title={t.chat.openDetails}
                className="island-name truncate text-[0.9375rem] font-medium">
                {(activeThread?.cloudWaking || activeThread?.activeTools.some(tool => tool.executionKind === 'CLOUD' && tool.status === 'running')) &&
                  <span title={activeThread.cloudWaking ? t.inspector.waking : t.inspector.awake} className="mr-2 inline-block size-2 animate-pulse rounded-full bg-cyan-400" />}
                {botDisplayName(activeBot)}
              </button>

            </div>
          )}
          <div ref={share.ref} className="pointer-events-auto relative">
            <button type="button" aria-label={t.chat.share} aria-expanded={share.open} onClick={() => share.setOpen(!share.open)}
              className="h-9 rounded-full bg-[#202020]/95 px-2.5 text-sm text-white backdrop-blur-md hover:bg-[#292929] md:px-4">
              <Share2 size={16} className="md:hidden" /><span className="hidden md:inline">{t.chat.share}</span>
            </button>
            {share.open && <div data-popover className="absolute right-0 top-full mt-1 w-64 rounded-[14px] bg-[var(--bg-elevated)] p-1 text-sm text-[var(--text-primary)] shadow-xl ring-1 ring-[var(--border-hairline)]">
              <button disabled={!activeThread?.messages.some(m => m.role !== 'system' && m.content.trim())}
                className="flex w-full items-center gap-3 rounded-xl p-2 text-left hover:bg-[var(--bg-hover)] disabled:opacity-50"
                onClick={() => { share.setOpen(false); void shareTranscript(); }}>
                <Copy size={15} /><span>{t.templates.transcript}
                  <small className="block text-[var(--text-secondary)]">{locale === 'zh-CN' ? '最近 20 条已加载的文本消息' : 'Last 20 loaded text messages'}</small>
                </span>
              </button>
              {activeBot && <DuplicateBot bot={activeBot} dismiss={() => share.setOpen(false)} />}
            </div>}
          </div>
        </div>

        {/* Chat Stream + Floating Pill Composer */}
        <ErrorBoundary regionName={`chat:${region}`}>
          {activeBot && activeThread ? (
            <div className="flex min-h-0 flex-1 flex-col">
              <VoiceCallHistory key={`history-${activeThread.threadId}`} threadId={activeThread.threadId} />
              <div className="relative min-h-0 flex-1">
                <div className="pointer-events-none absolute inset-x-0 top-0 z-10 h-24 bg-linear-to-b from-[var(--bg-pane)] via-[var(--bg-pane)] to-transparent" />
                <div className="pointer-events-none absolute inset-x-0 bottom-0 z-10 h-4 bg-linear-to-t from-[var(--bg-pane)] to-transparent" />
                <NavigatePeer.Provider value={handleSelectAssistant}>
                <MessageStream hiddenCall={voiceActive ? voiceCall : undefined}
                  bot={activeBot}
                  thread={activeThread}
                  threadInboxItems={threadInboxItems}
                  onLoadOlder={handleLoadOlder}
                  onStarterClick={handleStarterClick}
                  onLongPress={setActions}
                  onQuote={target => setReplyTarget(activeThreadId, target)}
                />
                </NavigatePeer.Provider>
              </div>
              {voiceThread && <div ref={island} className="voice-island voice-dock" data-active={voiceActive} data-collapse={collapsing}>
                {voiceActive && owner && <AssistantAvatar bot={owner} size="sm" />}
                <VoiceSession key={voiceThread} threadId={voiceThread} onCall={setVoiceCall}
                compact={!voiceActive} owner={owner} onReturn={() => owner && handleSelectAssistant(owner)}
                onCollapse={() => setCollapsing(true)} onClose={() => setVoiceOwner(undefined)} />
              </div>}
              <Composer
                key={activeThreadId}
                desktopPick={desktopPick}
                voiceCallId={voiceActive && !collapsing ? voiceCall : undefined}
                voiceSessionOpen={!!voiceThread && !collapsing}
                onOpenVoiceSession={openVoice}
                bot={activeBot}
                threadId={activeThreadId}
                activeTurnId={activeThread.activeTurnId}
                activeTurnRevision={activeThread.activeTurnRevision}
                activeTurnStatus={activeThread.activeTurnStatus}
              />
            </div>
          ) : (
            <div className="flex flex-1 items-center justify-center text-xs text-[var(--text-muted)]">
              {t.common.empty}
            </div>
          )}
        </ErrorBoundary>
      </main>

      {(drawerOpen || (retainDrawer && animateDrawer)) && activeBot && (
        <div data-open={drawerOpen} inert={!drawerOpen || !!watch || !!managed || marketOpen} className="inspector-clip fixed inset-0 z-40 flex overflow-hidden justify-end lg:justify-start bg-black/45 lg:relative lg:z-auto lg:min-w-0 lg:bg-transparent"
          onClick={() => setDrawerOpen(false)}>
          <div style={{ '--final-width': `${drawerWidth}px` } as React.CSSProperties}
            onTransitionEnd={e => { if (!drawerOpen && e.target === e.currentTarget && e.propertyName === 'transform') setRetainDrawer(false); }}
            className="inspector-panel relative h-full w-full shrink-0 md:w-[320px] lg:w-[var(--final-width)]" onClick={(e) => e.stopPropagation()}>
            <div role="separator" aria-orientation="vertical" aria-label={t.drawer.title}
              aria-valuemin={300} aria-valuemax={maxDrawerWidth} aria-valuenow={drawerWidth} tabIndex={0}
              className="absolute inset-y-0 -left-1 z-30 hidden w-2 cursor-col-resize touch-none hover:bg-[var(--border-hairline)] lg:block"
              onPointerDown={(e) => { setResizing(true); e.currentTarget.setPointerCapture(e.pointerId); }}
              onLostPointerCapture={() => setResizing(false)}
              onPointerMove={(e) => {
                if (!e.currentTarget.hasPointerCapture(e.pointerId)) return;
                const width = window.innerWidth - e.clientX;
                if (width < 244) { setResizing(false); setDrawerOpen(false); }
                else setDrawerWidth(Math.max(300, Math.min(maxDrawerWidth, width)));
              }}
              onKeyDown={(e) => {
                if (e.key === 'ArrowLeft') setDrawerWidth(Math.min(maxDrawerWidth, drawerWidth + 10));
                if (e.key === 'ArrowRight') setDrawerWidth(Math.max(300, drawerWidth - 10));
              }} />
            <ErrorBoundary key={`drawer:${region}`} regionName="drawer" onDismiss={() => setDrawerOpen(false)}>
              <Suspense fallback={<button className="float-right p-4" onClick={() => setDrawerOpen(false)}>{t.common.close}</button>}>
                <DetailsDrawer key={activeBot.bot_id} bot={activeBot} onVoice={openVoice}
                  onWatch={workspaceId => setWatch({ threadId: activeThreadId, bot: activeBot, workspaceId })} />
              </Suspense>
            </ErrorBoundary>
          </div>
        </div>
      )}
      {actions && <MessageActions {...actions} onClose={() => setActions(undefined)} />}
      {/* Modals & Viewers */}
      {watch?.threadId === activeThreadId &&
        <ErrorBoundary modal regionName="watch" key={`watch:${region}`} onDismiss={() => setWatch(undefined)}>
          <Suspense fallback={null}><ComputerWatchModal bot={watch.bot} takeover={watch.takeover} workspaceId={watch.workspaceId} onClose={() => setWatch(undefined)} /></Suspense>
        </ErrorBoundary>}
      {managed && <div hidden={marketOpen} inert={marketOpen} className={marketOpen ? 'hidden' : 'contents'}>
        <ErrorBoundary modal regionName="manage" key={`manage:${managed.bot_id}:${region}`} onDismiss={() => useAppStore.getState().setManageBotId(null)}>
          <Suspense fallback={null}><BotManageModal bot={managed} knowledge={knowledge} /></Suspense>
        </ErrorBoundary>
      </div>}
      {marketOpen && <ErrorBoundary modal regionName="marketplace" key={`market:${marketplaceTarget}:${region}`} onDismiss={() => useAppStore.getState().setMarketplaceOpen(false)}>
        <Suspense fallback={null}><MarketplaceModal knowledge={knowledge} targetBotId={marketplaceTarget} /></Suspense>
      </ErrorBoundary>}
      <Suspense fallback={null}>
        <SettingsModal />

        <ErrorBoundary regionName="viewer"><FullscreenFileViewer /></ErrorBoundary>
      </Suspense>
      <SidebarSearch select={handleSelectAssistant} />
      <NeedsYouModal />
      <CreateAssistantModal select={handleSelectAssistant} />
    </div>
    </OpenComputer.Provider>
  );
}
