import React, { Suspense, useEffect, useRef, useState } from 'react';
import { useLocation, useRoute } from 'wouter';
import {
  Menu,
  ChevronLeft,
  Loader2,
  MessageSquare,
  Users,
  Bell,
  Settings,
} from 'lucide-react';
import { toast } from 'sonner';
import { api } from '../api/client';
import type { Bot, Plane2DeltaFrame, Plane2DurableFrame } from '../api/types';
import { startPlane1Leader } from '../sse/plane1Leader';
import { startSSEStream } from '../sse/stream';
import { createEmptyThreadProjection, useAppStore } from '../state/store';
import { RafDeltaBatcher } from '../state/rafBatcher';
import { botAppearance } from '../utils/botAppearance';
import { getMessages } from '../i18n';
import { ErrorBoundary } from '../components/common/ErrorBoundary';
import { AssistantAvatar, botDisplayName } from '../components/common/Avatar';
import { LeftSidebar } from '../components/sidebar/LeftSidebar';
import { MessageStream } from '../components/chat/MessageStream';
import { VoiceSession } from '../components/chat/VoiceSession';
import { Composer } from '../components/chat/Composer';
import { OnboardingModal } from './OnboardingModal';
import { NeedsYouModal } from './NeedsYouModal';
import { CreateAssistantModal } from './CreateAssistantModal';

const DetailsDrawer = React.lazy(() =>
  import('../components/drawer/DetailsDrawer').then((m) => ({ default: m.DetailsDrawer })),
);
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

export function WorkbenchView() {
  const [bootstrapping, setBootstrapping] = useState(true);
  const [, setLocation] = useLocation();
  const [matchAssistant, params] = useRoute('/assistant/:botId');

  const sidebarWidth = useAppStore((s) => s.sidebarWidth);
  const sidebarCollapsed = useAppStore((s) => s.sidebarCollapsed);
  const setSidebarWidth = useAppStore((s) => s.setSidebarWidth);
  const markBotRead = useAppStore((s) => s.markBotRead);
  const bots = useAppStore((s) => s.bots);
  const selectedBotId = useAppStore((s) => s.selectedBotId);
  const delegation = useAppStore((s) => s.delegation);
  const threads = useAppStore((s) => s.threads);
  const inboxItems = useAppStore((s) => s.inboxItems);
  const drawerOpen = useAppStore((s) => s.drawerOpen);
  const mobileSidebarOpen = useAppStore((s) => s.mobileSidebarOpen);
  const onboardingDismissed = useAppStore((s) => s.onboardingDismissed);
  const locale = useAppStore((s) => s.locale);

  const setSession = useAppStore((s) => s.setSession);
  const setBots = useAppStore((s) => s.setBots);
  const setWorkspaces = useAppStore((s) => s.setWorkspaces);
  const setInboxItems = useAppStore((s) => s.setInboxItems);
  const setModels = useAppStore((s) => s.setModels);
  const setMarketData = useAppStore((s) => s.setMarketData);
  const selectBot = useAppStore((s) => s.selectBot);
  const setDrawerOpen = useAppStore((s) => s.setDrawerOpen);
  const setMobileSidebarOpen = useAppStore((s) => s.setMobileSidebarOpen);
  const setNeedsYouOpen = useAppStore((s) => s.setNeedsYouOpen);
  const setSettingsOpen = useAppStore((s) => s.setSettingsOpen);
  const hydrateThreadHistory = useAppStore((s) => s.hydrateThreadHistory);
  const applyThreadSnapshot = useAppStore((s) => s.applyThreadSnapshot);
  const applyPlane1Event = useAppStore((s) => s.applyPlane1Event);
  const applyPlane2Durable = useAppStore((s) => s.applyPlane2Durable);
  const applyPlane2Delta = useAppStore((s) => s.applyPlane2Delta);
  const flushStreamingDelta = useAppStore((s) => s.flushStreamingDelta);
  const appendOptimisticUserMessage = useAppStore((s) => s.appendOptimisticUserMessage);
  const resetSessionState = useAppStore((s) => s.resetSessionState);

  const t = getMessages(locale);

  const quoteRef = useRef<((text: string) => void) | null>(null);
  const batcherRef = useRef<RafDeltaBatcher | null>(null);
  if (!batcherRef.current) {
    batcherRef.current = new RafDeltaBatcher((tid, payload) => {
      useAppStore.getState().flushStreamingDelta(tid, payload.text, payload.thinking);
    });
  }

  useEffect(() => {
    let cancelled = false;
    const boot = async () => {
      try {
        const sessions = await api.listSessions();
        let activeSession = sessions.find((s) => s.status === 'OPEN') || sessions[0];
        if (!activeSession) {
          const created = await api.createSession({ wake_cloud: false });
          activeSession = created.session;
        }
        if (cancelled) return;
        setSession(activeSession);

        const [botList, wsList, inbox, modelList, presetList, pkgList] = await Promise.all([
          api.listBots().catch(() => []),
          api.listWorkspaces().catch(() => []),
          api.listInbox('OPEN').catch(() => []),
          api.listModels().catch(() => []),
          api.listMarketPresets().catch(() => []),
          api.listMarketPackages().catch(() => []),
        ]);
        if (cancelled) return;

        setBots(botList);
        setWorkspaces(wsList);
        setInboxItems(inbox);
        setModels(modelList);
        setMarketData(presetList, pkgList);
      } catch (err) {
        if (!cancelled) {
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
    if (bots.some((b) => b.bot_id === params.botId) && selectedBotId !== params.botId) {
      selectBot(params.botId);
    }
  }, [matchAssistant, params?.botId, bots, selectedBotId, selectBot]);

  useEffect(() => {
    const stop = startPlane1Leader({
      client: api,
      onEvent: (evt) => {
        applyPlane1Event(evt);
        if (evt.kind === 'bot.created' || evt.kind === 'bot.updated') {
          void api.listBots().then(setBots).catch(() => {});
        }
        if (evt.kind === 'workspace.status') {
          void api.listWorkspaces().then(setWorkspaces).catch(() => {});
        }
      },
      onTerminalError: (status) => {
        if (status === 401 || status === 403) {
          toast.error(t.auth.sessionExpired);
          resetSessionState();
        }
      },
    });
    return () => stop();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  const activeBot: Bot | undefined =
    bots.find((b) => b.bot_id === selectedBotId) || bots[0];
  useEffect(() => {
    if (!bootstrapping && selectedBotId) markBotRead(selectedBotId);
  }, [bootstrapping, selectedBotId, markBotRead]);
  const activeThreadId = activeBot ? activeBot.main_thread_id || activeBot.thread_id : '';
  const [drawerWidth, setDrawerWidth] = useState(320);
  const [voiceThread, setVoiceThread] = useState<string | null>(null);
  useEffect(() => setVoiceThread(null), [activeBot?.bot_id, activeThreadId]);
  const openVoice = () => setVoiceThread(activeThreadId);
  const activeThread = activeThreadId
    ? threads[activeThreadId] || createEmptyThreadProjection(activeThreadId)
    : null;

  useEffect(() => {
    if (!activeThreadId) return;
    let disposed = false;
    let stopPlane2: (() => void) | null = null;
    const batcher = batcherRef.current!;

    const connect = async () => {
      let startCursor = useAppStore.getState().threads[activeThreadId]?.appliedSeq || 0;
      let startDelta = useAppStore.getState().threads[activeThreadId]?.deltaCursor || '0-0';

      try {
        const [hist, snap] = await Promise.all([
          api.getThreadHistory(activeThreadId, { limit: 60 }),
          api.getThreadSnapshot(activeThreadId),
        ]);
        if (disposed) return;
        hydrateThreadHistory(activeThreadId, hist.items || [], hist.next_before_seq || 0);
        applyThreadSnapshot(activeThreadId, snap);
        startCursor = snap.applied_seq ?? snap.last_seq ?? 0;
        startDelta = snap.delta_cursor || '0-0';
      } catch {
        if (disposed) return;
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
        onResync: () => api.getThreadSnapshot(activeThreadId),
        onSnapshotApplied: (snap) => {
          batcher.clear(activeThreadId);
          applyThreadSnapshot(activeThreadId, snap);
          void api
            .getThreadHistory(activeThreadId, { limit: 60 })
            .then((h) => hydrateThreadHistory(activeThreadId, h.items || [], h.next_before_seq || 0))
            .catch(() => {});
        },
        onEvent: (msg) => {
          if (msg.event === 'durable') {
            batcher.flushNow();
            try {
              const frame = JSON.parse(msg.data) as Plane2DurableFrame;
              applyPlane2Durable(frame);
            } catch {
              // Ignore malformed frame
            }
          } else if (msg.event === 'delta') {
            try {
              const delta = JSON.parse(msg.data) as Plane2DeltaFrame;
              applyPlane2Delta(activeThreadId, delta);
              const chunk =
                delta.text ||
                delta.content ||
                (typeof delta.payload?.text === 'string' ? delta.payload.text : '') ||
                (typeof delta.payload?.content === 'string' ? delta.payload.content : '');
              if (delta.kind === 'assistant.text.delta' && chunk) {
                batcher.push(activeThreadId, 'text', chunk);
              } else if (delta.kind === 'assistant.thinking.delta' && chunk) {
                batcher.push(activeThreadId, 'thinking', chunk);
              }
            } catch {
              // Ignore malformed delta
            }
          }
        },
        onTerminalError: (status) => {
          if (status === 401 || status === 403) {
            toast.error(t.auth.sessionExpired);
            resetSessionState();
          }
        },
      });
    };

    void connect();
    return () => {
      disposed = true;
      batcher.flushNow();
      stopPlane2?.();
    };
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [activeThreadId]);

  const handleSelectAssistant = (bot: Bot) => {
    selectBot(bot.bot_id, null);
    setLocation(`/assistant/${encodeURIComponent(bot.bot_id)}`);
  };

  const handleLoadOlder = async () => {
    if (!activeThreadId || !activeThread || activeThread.nextBeforeSeq <= 0) return;
    try {
      const res = await api.getThreadHistory(activeThreadId, {
        beforeSeq: activeThread.nextBeforeSeq,
        limit: 50,
      });
      hydrateThreadHistory(activeThreadId, res.items || [], res.next_before_seq || 0, true);
    } catch {
      // Non-fatal
    }
  };

  const handleStarterClick = async (prompt: string) => {
    if (!activeThreadId) return;
    appendOptimisticUserMessage(activeThreadId, prompt);
    try {
      await api.submitTurn(activeThreadId, {
        text: prompt,
        executionHint: 'CLOUD',
      });
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
    }
  };

  const primaryBot = bots.find((b) => b.is_primary) || bots[0];
  const showOnboarding =
    !bootstrapping &&
    !onboardingDismissed &&
    bots.length <= 1 &&
    Boolean(activeThread?.historyLoaded) &&
    (activeThread?.messages.length ?? 0) === 0;

  const openInboxCount = inboxItems.filter((i) => i.status === 'OPEN').length;
  const threadInboxItems = inboxItems.filter(
    (i) =>
      i.status === 'OPEN' &&
      (i.thread_id === activeThreadId || (activeBot && i.bot_id === activeBot.bot_id)),
  );

  void flushStreamingDelta;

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
  return (
    <div
      className="grok-workspace flex h-full overflow-hidden bg-[var(--bg-chrome)] lg:grid xl:[--inspector-size:var(--drawer-width)]"
      style={{
        gridTemplateColumns: 'var(--sidebar-width) minmax(0, 1fr) var(--inspector-size, 0px)',
        '--drawer-width': `${drawerOpen && activeBot ? drawerWidth : 0}px`,
        '--sidebar-width': `${sidebarCollapsed ? 88 : sidebarWidth}px`,
        '--bot-accent': appearance.accent,
        '--bot-accent-soft': appearance.accentSoft,
        '--bot-bubble-bg': appearance.userBubbleBg,
        '--bot-bubble-fg': '#ffffff',
      } as React.CSSProperties}
    >
      {/* Desktop Left Sidebar sitting seamlessly on chrome */}
      <div className="relative hidden h-full min-w-0 border-r-[0.5px] border-[var(--border-hairline)] lg:block">
        <ErrorBoundary regionName="sidebar">
          <LeftSidebar onSelectAssistant={handleSelectAssistant} />
        </ErrorBoundary>
        {!sidebarCollapsed && (
          <div
            role="separator" aria-orientation="vertical" aria-label={t.sidebar.assistantsTitle}
            aria-valuemin={280} aria-valuemax={400} aria-valuenow={sidebarWidth} tabIndex={0}
            className="absolute inset-y-0 -right-1 z-30 w-2 cursor-col-resize touch-none hover:bg-[var(--border-hairline)]"
            onPointerDown={(e) => e.currentTarget.setPointerCapture(e.pointerId)}
            onPointerMove={(e) => {
              if (e.currentTarget.hasPointerCapture(e.pointerId)) setSidebarWidth(e.clientX);
            }}
            onKeyDown={(e) => {
              if (e.key === 'ArrowLeft') setSidebarWidth(sidebarWidth - 10);
              if (e.key === 'ArrowRight') setSidebarWidth(sidebarWidth + 10);
            }}
          />
        )}
      </div>

      {/* Mobile Slide-Over Sidebar */}
      {mobileSidebarOpen && (
        <div
          className="fixed inset-0 z-40 flex bg-black/45 backdrop-blur-xs lg:hidden"
          onClick={() => setMobileSidebarOpen(false)}
        >
          <div className="h-full" onClick={(e) => e.stopPropagation()}>
            <ErrorBoundary regionName="sidebar-mobile">
              <LeftSidebar mobile onSelectAssistant={handleSelectAssistant} />
            </ErrorBoundary>
          </div>
        </div>
      )}

      <main className="relative flex min-h-0 min-w-0 flex-1 flex-col overflow-hidden bg-[var(--bg-pane)] pt-safe">
        {/* Grok Bot Floating Header Island (NO full-width border-b bar!) */}
        <div className="pointer-events-none absolute inset-x-0 top-[10px] z-20 flex h-10 items-center justify-between px-3 sm:px-4">
          {/* Left mobile menu / back button */}
          <div className="pointer-events-auto flex items-center gap-1">
            <button
              type="button"
              onClick={() => setMobileSidebarOpen(true)}
              className="sand-island sand-transition flex h-9 w-9 items-center justify-center rounded-full text-[var(--text-secondary)] hover:text-[var(--text-primary)] lg:hidden"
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
            <button
              type="button"
              aria-expanded={drawerOpen}
              onClick={() => setDrawerOpen(!drawerOpen)}
              title={t.chat.openDetails}
              className="pointer-events-auto absolute left-1/2 inline-flex h-[40px] max-w-[46%] -translate-x-1/2 items-center gap-2 rounded-full bg-[#1c1c1c]/90 pr-3 pl-2 text-sm font-medium text-white shadow-[0_0_0_1px_rgba(255,255,255,0.08)] backdrop-blur-md"
            >
              <AssistantAvatar bot={activeBot} size="sm" />
              <span className="truncate">{botDisplayName(activeBot)}</span>
            </button>
          )}
          <button
            type="button"
            disabled={!activeThread?.messages.some((m) => m.role !== 'system' && m.content.trim())}
            onClick={shareTranscript}
            className="pointer-events-auto h-9 rounded-full bg-[#202020]/95 px-4 text-sm text-white backdrop-blur-md hover:bg-[#292929] disabled:opacity-50"
          >
            {t.chat.share}
          </button>
        </div>

        {/* Chat Stream + Floating Pill Composer */}
        <ErrorBoundary regionName="chat">
          {activeBot && activeThread ? (
            <div className="flex min-h-0 flex-1 flex-col">
              <div className="relative min-h-0 flex-1">
                <div className="pointer-events-none absolute inset-x-0 top-0 z-10 h-16 bg-linear-to-b from-[var(--bg-pane)] to-transparent" />
                <div className="pointer-events-none absolute inset-x-0 bottom-0 z-10 h-4 bg-linear-to-t from-[var(--bg-pane)] to-transparent" />
                <MessageStream
                  bot={activeBot}
                  thread={activeThread}
                  threadInboxItems={threadInboxItems}
                  onLoadOlder={handleLoadOlder}
                  onStarterClick={handleStarterClick}
                  onQuote={(text) => quoteRef.current?.(text)}
                />
              </div>
              <Composer
                key={activeThreadId}
                voiceSessionOpen={voiceThread === activeThreadId}
                onOpenVoiceSession={openVoice}
                quoteRef={quoteRef}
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

        {/* Mobile Bottom Tab Bar (< lg) */}
        <nav className="grid shrink-0 grid-cols-4 border-t border-[var(--border-hairline)] bg-[var(--bg-pane)]/95 px-2 pt-1.5 pb-safe backdrop-blur-md lg:hidden">
          <button
            type="button"
            onClick={() => {
              setMobileSidebarOpen(false);
              setDrawerOpen(false);
            }}
            className="flex flex-col items-center gap-0.5 py-1 text-[10px] font-medium text-[var(--text-primary)]"
          >
            <MessageSquare className="h-4 w-4" />
            <span>{t.chat.mobileChat}</span>
          </button>

          <button
            type="button"
            onClick={() => setMobileSidebarOpen(true)}
            className="flex flex-col items-center gap-0.5 py-1 text-[10px] font-medium text-[var(--text-muted)] hover:text-[var(--text-primary)]"
          >
            <Users className="h-4 w-4" />
            <span>{t.chat.mobileAssistants}</span>
          </button>

          <button
            type="button"
            onClick={() => setNeedsYouOpen(true)}
            className="relative flex flex-col items-center gap-0.5 py-1 text-[10px] font-medium text-[var(--text-muted)] hover:text-[var(--text-primary)]"
          >
            <div className="relative">
              <Bell className="h-4 w-4" />
              {openInboxCount > 0 && (
                <span className="absolute -top-1 -right-2 flex h-3.5 min-w-3.5 items-center justify-center rounded-full bg-[#ee620d] px-1 text-[9px] font-semibold text-white">
                  {openInboxCount}
                </span>
              )}
            </div>
            <span>{t.chat.mobileInbox}</span>
          </button>

          <button
            type="button"
            onClick={() => setSettingsOpen(true)}
            className="flex flex-col items-center gap-0.5 py-1 text-[10px] font-medium text-[var(--text-muted)] hover:text-[var(--text-primary)]"
          >
            <Settings className="h-4 w-4" />
            <span>{t.chat.mobileSettings}</span>
          </button>
        </nav>
      </main>

      {drawerOpen && activeBot && (
        <div className="fixed inset-0 z-40 flex justify-end bg-black/45 xl:relative xl:z-auto xl:min-w-0 xl:bg-transparent"
          onClick={() => setDrawerOpen(false)}>
          <div className="relative h-full w-[min(320px,100vw)] xl:w-full" onClick={(e) => e.stopPropagation()}>
            <div role="separator" aria-orientation="vertical" aria-label={t.drawer.title}
              aria-valuemin={300} aria-valuemax={560} aria-valuenow={drawerWidth} tabIndex={0}
              className="absolute inset-y-0 -left-1 z-30 hidden w-2 cursor-col-resize touch-none hover:bg-[var(--border-hairline)] xl:block"
              onPointerDown={(e) => e.currentTarget.setPointerCapture(e.pointerId)}
              onPointerMove={(e) => {
                if (!e.currentTarget.hasPointerCapture(e.pointerId)) return;
                const width = window.innerWidth - e.clientX;
                if (width < 244) setDrawerOpen(false);
                else setDrawerWidth(Math.max(300, Math.min(560, width)));
              }}
              onKeyDown={(e) => {
                if (e.key === 'ArrowLeft') setDrawerWidth(Math.min(560, drawerWidth + 10));
                if (e.key === 'ArrowRight') setDrawerWidth(Math.max(300, drawerWidth - 10));
                if (e.key === 'Escape') setDrawerOpen(false);
              }} />
            <ErrorBoundary regionName="drawer">
              <Suspense fallback={null}>
                <DetailsDrawer key={activeBot.bot_id} bot={activeBot} onVoice={openVoice} />
              </Suspense>
            </ErrorBoundary>
          </div>
        </div>
      )}
      {activeBot && voiceThread && voiceThread === activeThreadId && (
        <VoiceSession key={activeBot.bot_id} bot={activeBot} threadId={voiceThread} onClose={() => setVoiceThread(null)} />
      )}

      {/* Modals & Viewers */}
      {showOnboarding && <OnboardingModal onCompleted={() => {}} />}
      <Suspense fallback={null}>
        <MarketplaceModal />
        <SettingsModal />
        <BotManageModal />
        <FullscreenFileViewer />
      </Suspense>
      <NeedsYouModal />
      <CreateAssistantModal />
    </div>
  );
}
