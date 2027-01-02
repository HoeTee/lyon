import { uuidv7 } from '../api/uuidv7';
import { api, APIError } from '../api/client';
import { needsCloudComputer } from '../utils/cloudIntent';
import { stripEnvelopeHeader } from '../utils/messageText';
import { create } from 'zustand';
import type {
  Bot,
  BotProgress,
  CapabilitiesResp,
  HistoryMessage, Reaction, ReplyTo,
  InboxItem,
  InstalledPackage,
  MarketPreset,
  ModelInfo,
  Preferences, SidebarPreferences,
  PeerMarker,
  Plane1Event,
  Plane2DeltaFrame,
  Plane2DurableFrame,
  RoutineSchedule,
  Session,
  ThreadSnapshotResp,
  UsageSnapshot,
  UserMemory,
  UserProfile,
  VoiceCall,
  Workspace,
} from '../api/types';
import { loadLocale, type Locale } from '../i18n';

// A history request can also start *after* an optimistic write but before its POST commits.
const localCalls = new WeakSet<VoiceCall>();

export function upsertVoiceCall(call: VoiceCall, optimistic = false) {
  if (optimistic) localCalls.add(call);
  useAppStore.setState(({ threads }) => {
    const id = call.thread_id;
    const thread = threads[id] ?? createEmptyThreadProjection(id);
    const calls = (thread.voiceCalls ?? []).filter(item => item.call_id !== call.call_id);
    calls.push(call);
    calls.sort((a, b) => Date.parse(a.started_at) - Date.parse(b.started_at));
    return { threads: { ...threads, [id]: { ...thread, voiceCalls: calls } } };
  });
}

export function settleVoiceCall(call: VoiceCall) {
  localCalls.delete(call);
}

export async function loadVoiceCalls(id: string, signal: AbortSignal) {
  const before = useAppStore.getState().threads[id]?.voiceCalls;
  const { calls } = await api.listVoiceCalls(id, signal);
  if (signal.aborted) return;
  useAppStore.setState(({ threads }) => {
    const thread = threads[id] ?? createEmptyThreadProjection(id);
    // Preserve POST/PATCH receipts that raced the history fetch.
    const merged = new Map(calls.map(call => [call.call_id, call]));
    for (const call of thread.voiceCalls ?? []) {
      if (!before?.includes(call) || localCalls.has(call)) merged.set(call.call_id, call);
    }
    return { threads: { ...threads, [id]: { ...thread, voiceCalls: [...merged.values()] } } };
  });
}

export interface ChatArtifactRef {
  windowTitle?: string;
  source?: string;
  artifactId: string;
  filename: string;
  mimeType?: string;
  sizeBytes?: number;
}

export interface ToolStepView {
  resultSeq?: number;
  stepId: string;
  toolName: string;
  executionKind?: 'CLOUD' | 'LOCAL';
  status: 'running' | 'completed' | 'failed';
  startedAt?: number;
  durationMs?: number;
  args?: Record<string, unknown>;
  summary?: string;
  artifacts?: ChatArtifactRef[];
}

export interface ReplyTarget { threadId: string; messageId?: string; excerpt: string }

export interface ChatMessage {
  request_id?: string;
  message_id?: string;
  reply_to?: ReplyTo;
  reactions?: Reaction[];
  pendingReactions?: Record<string, Reaction>;
  reactionSeq?: number;
  toolOutput?: boolean;
  peer?: PeerMarker;
  failure?: string;
  botId?: string;
  turnId?: string;
  id: string;
  seq: number;
  role: 'user' | 'assistant' | 'system';
  content: string;
  thinking?: string;
  createdAt?: string;
  failed?: boolean;
  optimistic?: boolean;
  liveAppend?: boolean;
  tools?: ToolStepView[];
  artifacts?: ChatArtifactRef[];
}

export interface SwarmWorkerView {
  workerId: string;
  roleDesc: string;
  status: string;
  summaryText?: string;
  reportArtifactId?: string;
}

export function isPointAndChat(file: ChatArtifactRef) {
  return file.source === 'point_and_chat' || (file.source == null && /^point-and-chat-\d+\.png$/i.test(file.filename) &&
    (!file.mimeType || file.mimeType.toLowerCase() === 'image/png'));
}

export type ScreenCapture = ChatArtifactRef & {
  createdAt: string; pending: boolean; callId?: string; reservationId?: string;
  selectionId?: string; appName?: string; controlType?: string; voiceImage?: string; announced?: boolean;
};

export function updateCaptures(threadId: string, update: (files: ScreenCapture[]) => ScreenCapture[]) {
  useAppStore.setState(({ threads }) => {
    const thread = threads[threadId] ?? createEmptyThreadProjection(threadId);
    return { threads: { ...threads, [threadId]: { ...thread, captures: update(thread.captures ?? []) } } };
  });
}

export function activateVoiceCaptures(threadId: string, callId: string) {
  useAppStore.setState(({ threads }) => {
    const thread = threads[threadId] ?? createEmptyThreadProjection(threadId);
    return { threads: { ...threads, [threadId]: { ...thread, activeVoiceCallId: callId,
      captures: thread.captures?.filter(f => !f.pending || !f.callId || f.callId === callId) } } };
  });
}

export function retireVoiceCaptures(threadId: string, callId: string) {
  useAppStore.setState(({ threads }) => {
    const thread = threads[threadId];
    if (thread?.activeVoiceCallId !== callId) return {};
    return { threads: { ...threads, [threadId]: { ...thread, activeVoiceCallId: undefined,
      captures: thread.captures?.filter(f => !f.pending || f.announced || f.callId !== callId)
        .map(f => f.callId === callId ? { ...f, pending: false, voiceImage: undefined } : f) } } };
  });
}

export function reserveCaptures(threadId: string, requestId: string, include: (file: ScreenCapture) => boolean) {
  const { threads, sessionEpoch } = useAppStore.getState();
  const thread = threads[threadId];
  const files = thread?.captures?.filter(f => f.pending && (!f.callId || f.callId === thread.activeVoiceCallId) && include(f));
  if (!files?.length) return;
  updateCaptures(threadId, all => all.map(f => files.includes(f) ? { ...f, pending: false, reservationId: requestId } : f));
  return {
    ids: files.map(f => f.artifactId),
    restore(error: unknown) {
      // Transport failures leave acceptance unknown. Only retry a definite rejection.
      if (!(error instanceof APIError)) return;
      const rejected = error.status >= 400 && error.status < 500 && error.status !== 408;
      const serverRejected = error.status >= 500 && error.status < 600 && /(^|_)REJECTED$/.test(error.code);
      if (!rejected && !serverRejected) return;
      const state = useAppStore.getState();
      const current = state.threads[threadId];
      if (state.sessionEpoch !== sessionEpoch || !current) return;
      updateCaptures(threadId, all => all.map(f => f.reservationId === requestId && (!f.callId || f.callId === current.activeVoiceCallId)
        ? { ...f, pending: true } : f));
    },
  };
}

function reconcileCaptures(files: ScreenCapture[] | undefined, requestId: string | undefined, ids: unknown[], artifacts?: ChatArtifactRef[]) {
  if (!files?.length) return files;
  const accepted = new Set([...ids, ...(artifacts?.map(a => a.artifactId) ?? [])]);
  const matches = (f: ScreenCapture) => (requestId && f.reservationId === requestId) || accepted.has(f.artifactId);
  if (!files.some(matches)) return files;
  return files.map(f => matches(f) ? { ...f, pending: false, reservationId: undefined } : f);
}

export function takeVoiceCaptures(threadId: string, requestId: string, callId?: string) {
  if (callId) return reserveCaptures(threadId, requestId, f => f.callId === callId);
}

export interface ThreadProjection {
  activeVoiceCallId?: string;
  captures?: ScreenCapture[];
  threadId: string;
  appliedSeq: number;
  deltaCursor: string;
  deltaTurnId?: string;
  retiredTurns?: string[];
  bufferedReactions?: Map<string, Map<string, { seq: number; reaction: Reaction }>>;
  messages: ChatMessage[];
  replyTarget?: ReplyTarget;
  streamingText: string;
  streamingThinking: string;
  activeTurnId: string | null;
  activeTurnRevision: number;
  finishedAt?: number;
  turnStartedAt?: number;
  lastFinishedTurn?: { id: string; reply: string | null };
  finishedTurns?: { id: string; reply: string | null }[];
  voiceCalls?: VoiceCall[];
  voiceSteerByRequest?: Record<string, string>;
  voiceJobByRequest?: Record<string, string | null>; // null until the submit receipt arrives
  voiceRequestByTurn?: Record<string, string>;
  unresolvedVoice?: { requestId: string; afterSeq: number; accept: (turnId: string) => void }[];
  voiceSubmission?: { callId: string; requestId: string; afterSeq: number; text: string };
  activeTurnStatus: 'IDLE' | 'QUEUED' | 'RUNNING' | 'WAITING' | 'PAUSED' | 'FAILED';
  cloudWaking?: boolean;
  livePhase?: 'preparing';
  activeTools: ToolStepView[];
  swarmWorkers: SwarmWorkerView[];
  swarmRunId?: string;
  usage: UsageSnapshot | null;
  historyLoaded: boolean;
  paginated?: boolean;
  nextBeforeSeq: number;
}

export interface PackageSyncState {
  status: 'PENDING' | 'SYNCING' | 'SYNCED' | 'FAILED' | string;
  error?: string;
  workspaceId?: string;
  updatedAt: number;
}

export type DrawerTab = 'activity' | 'library';
export type ThemeMode = 'light' | 'dark' | 'system';

export interface DelegationContext {
  fromBotId: string;
  toBotId: string;
}

export function createEmptyThreadProjection(threadId: string): ThreadProjection {
  return {
    threadId,
    appliedSeq: 0,
    deltaCursor: '0-0',
    messages: [],
    streamingText: '',
    streamingThinking: '',
    activeTurnId: null,
    activeTurnRevision: 0,
    activeTurnStatus: 'IDLE',
    activeTools: [],
    swarmWorkers: [],
    usage: null,
    historyLoaded: false,
    nextBeforeSeq: 0,
  };
}

function readStorage<T>(key: string, fallback: T): T {
  try {
    if (typeof localStorage === 'undefined') return fallback;
    const raw = localStorage.getItem(key);
    if (raw === null) return fallback;
    if (typeof fallback === 'boolean') return (raw === 'true') as unknown as T;
    if (typeof fallback === 'string') return raw as unknown as T;
    return JSON.parse(raw) as T;
  } catch {
    return fallback;
  }
}

function writeStorage(key: string, value: unknown): void {
  try {
    if (typeof localStorage === 'undefined') return;
    localStorage.setItem(key, typeof value === 'string' ? value : JSON.stringify(value));
  } catch {
    // Ignore storage quota or private mode failures
  }
}

function extractText(payload: Record<string, unknown> | undefined): string {
  if (!payload) return '';
  if (typeof payload.content === 'string') return payload.content;
  if (typeof payload.text === 'string') return payload.text;
  if (typeof payload.message === 'string') return payload.message;
  return '';
}

function extractArtifact(payload: Record<string, unknown> | undefined): ChatArtifactRef | undefined {
  if (!payload) return undefined;
  const id =
    (typeof payload.artifact_id === 'string' && payload.artifact_id) ||
    (typeof payload.report_artifact_id === 'string' && payload.report_artifact_id) ||
    '';
  if (!id) return undefined;
  return {
    ...(payload.point_context ? { source: 'point_and_chat' } : typeof payload.source === 'string' && { source: payload.source }),
    artifactId: id,
    filename:
      (typeof payload.filename === 'string' && payload.filename) ||
      (typeof payload.file_name === 'string' && payload.file_name) ||
      id,
    mimeType: typeof payload.mime_type === 'string' ? payload.mime_type : undefined,
    sizeBytes: typeof payload.size_bytes === 'number' ? payload.size_bytes : undefined,
  };
}

export function retired(thread: ThreadProjection, id: string) {
  return thread.retiredTurns?.includes(id) || thread.finishedTurns?.some(t => t.id === id) || thread.lastFinishedTurn?.id === id;
}

function retire(ids: string[] = [], id?: string | null) {
  return id ? [id, ...ids.slice(0, 31)] : ids;
}

export function botActivity(bot: Bot, thread?: ThreadProjection) {
  const feed = bot.progress_json;
  const turn = feed?.turn_id;
  const updated = Date.parse(feed?.updated_at || '') || 0;
  const local = thread?.activeTurnStatus ?? 'IDLE';
  const background = { status: feed?.status || local, action: feed?.current_action, thread: undefined };
  if (!thread) return background;
  const different = turn && thread.activeTurnId && turn !== thread.activeTurnId;
  const stale = (turn && retired(thread, turn)) || (thread.finishedAt && updated <= thread.finishedAt);
  const runningTool = thread.activeTools.some(step => step.status === 'running');
  const foreground = { status: local === 'IDLE' && runningTool ? 'RUNNING' : local, thread, action: undefined };
  if (stale && turn !== thread.activeTurnId) return foreground;
  // A background thread can retain the last selected turn until its next snapshot.
  if (different) return updated > (thread.turnStartedAt ?? Infinity) ? background : foreground;
  const current = turn ? turn === thread.activeTurnId : updated > (thread.turnStartedAt ?? Infinity);
  if (current && feed?.status && !['QUEUED', 'RUNNING'].includes(feed.status)) return background;
  if ((local === 'IDLE' && !runningTool) || local === 'FAILED') return background;
  if (local === 'QUEUED' && !current) return foreground;
  return { ...foreground, action: feed?.current_action };
}

export function isBotWorking(bot: Bot, thread?: ThreadProjection) {
  return ['RUNNING', 'QUEUED'].includes(botActivity(bot, thread).status);
}

interface ProgressEntry { value: BotProgress; staleSummary?: string; retired: string[]; feedSeq: number }

function mergeProgress(previous: ProgressEntry | undefined, incoming: BotProgress, feedSeq?: number): ProgressEntry {
  const snapshot = feedSeq === undefined;
  const old = previous?.value;
  const turn = incoming.turn_id || old?.turn_id;
  const changed = !!turn && turn !== old?.turn_id;
  const before = Date.parse(old?.updated_at || '') || 0;
  const at = Date.parse(incoming.updated_at || '') || 0;
  if (previous && (at < before || (snapshot && at === before && before > 0) ||
    (at === before && feedSeq && feedSeq <= previous.feedSeq) || (turn && previous.retired.includes(turn)))) return previous;
  const status = incoming.status ?? (changed ? undefined : old?.status);
  const active = status === 'RUNNING' || status === 'QUEUED';
  if (previous && turn && !changed && active && ['IDLE', 'SUCCEEDED', 'COMPLETED', 'CANCELLED', 'CANCELED', 'FAILED'].includes(old?.status ?? '')) return previous;
  const summary = !changed && incoming.summary === undefined ? old?.summary : incoming.summary?.trim() || undefined;
  const staleSummary = active ? (changed ? old?.summary?.trim() : previous?.staleSummary) : undefined;
  const action = incoming.current_action ?? (changed || snapshot ? undefined : old?.current_action);
  return {
    feedSeq: feedSeq || previous?.feedSeq || 0,
    staleSummary,
    retired: retire(previous?.retired, changed ? old?.turn_id : null),
    value: { ...old, ...incoming, status, turn_id: turn, current_action: active && action ? action : undefined,
      progress_detail: active ? incoming.progress_detail : undefined,
      summary: summary === staleSummary ? undefined : summary },
  };
}

function artifactsFor(payload: Record<string, unknown>, tools: ToolStepView[] = []) {
  const files = new Map<string, ChatArtifactRef>();
  for (const tool of tools) for (const a of tool.artifacts ?? []) files.set(a.artifactId, a);
  for (const raw of [payload, ...(Array.isArray(payload.artifacts) ? payload.artifacts : [])]) {
    if (!raw || typeof raw !== 'object') continue;
    const file = extractArtifact(raw);
    if (file && !files.has(file.artifactId)) files.set(file.artifactId, file);
  }
  return files.size ? [...files.values()] : undefined;
}

function toolArtifacts(payload: Record<string, unknown>) {
  const files = new Map<string, ChatArtifactRef>();
  for (let raw of [payload, payload.content, payload.result, payload.output]) {
    if (typeof raw === 'string' && raw.trimStart().startsWith('{')) {
      try { raw = JSON.parse(raw); } catch { continue; }
    }
    if (!raw || typeof raw !== 'object') continue;
    for (const a of artifactsFor(raw as Record<string, unknown>) ?? []) files.set(a.artifactId, a);
  }
  return files.size ? [...files.values()] : undefined;
}

function appendFailure(messages: ChatMessage[], turnId: string, seq: number, rawReason: unknown): ChatMessage[] {
  const reason = String(rawReason || '').toLowerCase();
  const failure = ['timeout', 'rate_limit', 'unavailable'].includes(reason) ? reason : 'failed';
  const prior = messages.find(m => m.turnId === turnId && m.failure);
  if (prior) {
    if (prior.failure !== 'failed' || failure === 'failed') return messages;
    return messages.map(m => m === prior ? { ...m, failure, seq } : m);
  }
  return [...messages, { id: `failure-${turnId}`, seq, turnId, role: 'assistant', content: '', failed: true, failure }];
}

function flushTurn(thread: ThreadProjection, seq: number, failed: boolean, turnId?: string,
  createdAt?: string, payload: Record<string, unknown> = {}): ChatMessage[] {
  const { messages, streamingText, streamingThinking, activeTools } = thread;
  const files = artifactsFor(payload, activeTools);
  const artifacts = files && turnId ? files.filter(file => !messages.some(m => m.turnId === turnId &&
    m.artifacts?.some(previous => previous.artifactId === file.artifactId))) : files;
  if (!streamingText.trim() && !streamingThinking && !activeTools.length && !artifacts?.length) {
    return messages;
  }
  const sameSeq = messages.find(m => m.seq === seq && seq > 0);
  if (sameSeq?.role === 'assistant' && (!turnId || !sameSeq.turnId || turnId === sameSeq.turnId)) {
    return messages.map(m => m === sameSeq ? {
      ...m, failed: failed || m.failed, content: m.content || streamingText,
      artifacts: artifacts?.length ? [...(m.artifacts ?? []), ...artifacts] : m.artifacts,
    } : m);
  }
  return [...messages, {
    id: `seq-${seq}-flush`, seq, turnId, createdAt: createdAt || new Date().toISOString(),
    liveAppend: !failed, failed, role: 'assistant', content: streamingText,
    thinking: streamingThinking || undefined, artifacts,
    tools: activeTools.map(tool => tool.status === 'running'
      ? { ...tool, status: failed ? 'failed' : 'completed' } : tool),
  }];
}

type SidebarSection = { id: string; name: string; collapsed?: boolean; botIds: string[] };

function loadSections(userId = ''): SidebarSection[] {
  const saved = readStorage<unknown>(`lyon-bruv:sidebarSections:${userId}`, []);
  return Array.isArray(saved) ? saved.filter(item => typeof item?.id === 'string' && typeof item.name === 'string' &&
    Array.isArray(item.botIds) && item.botIds.every((id: unknown) => typeof id === 'string')) : [];
}

export interface AppState {
  progressByBot: Record<string, ProgressEntry>;
  sidebarSections: SidebarSection[];
  setSidebarSections: (sections: SidebarSection[]) => void;
  // Auth & Capabilities
  sessionEpoch: number;
  authChecked: boolean;
  user: UserProfile | null;
  capabilities: CapabilitiesResp | null;
  session: Session | null;

  // Server Projections
  bots: Bot[];
  workspaces: Workspace[];
  workspacesLoaded: boolean;
  inboxItems: InboxItem[];
  settledTakeovers: InboxItem[];
  inboxCursor?: string;
  inboxUnavailable: boolean;
  inboxFocus?: string;
  models: ModelInfo[];
  presets: MarketPreset[];
  packages: InstalledPackage[];
  packageSyncMap: Record<string, PackageSyncState>;
  memories: UserMemory[];
  schedulesByBot: Record<string, RoutineSchedule[]>;
  threads: Record<string, ThreadProjection>;

  // Navigation & UI Preferences
  selectedBotId: string | null;
  delegation: DelegationContext | null;
  sidebarWidth: number;
  sidebarCollapsed: boolean;
  pinPreferences: string[];
  pinnedBotIds: string[];
  pinsCustomized: boolean;
  unreadByBot: Record<string, boolean>;
  seenReplySeqByBot: Record<string, number>;
  celebrateNonceByBot: Record<string, number>;
  setSidebarWidth: (width: number) => void;
  setSidebarCollapsed: (collapsed: boolean) => void;
  togglePinBot: (botId: string) => void;
  markBotUnread: (botId: string) => void;
  markBotRead: (botId: string) => void;
  requireCtrlEnter: boolean;
  setRequireCtrlEnter: (value: boolean) => void;
  simpleMode: boolean;
  theme: ThemeMode;
  locale: Locale;
  drawerOpen: boolean;
  drawerTab: DrawerTab;
  searchOpen: boolean;
  marketplaceTarget?: string;
  marketplaceOpen: boolean;
  approvalsOnly?: boolean;
  needsYouOpen: boolean;
  createAssistantOpen: boolean;
  settingsOpen: boolean;
  settingsDetail: boolean;
  settingsInitialTab?: SettingsTab | 'notifications' | 'webhooks';
  preferredMicrophoneId: string;
  setPreferredMicrophoneId: (id: string) => void;
  spellCheck: boolean;
  accentMode: string;
  languagePref: Preferences['language'];
  timezone: string;
  savingPreferences: boolean;
  syncPreferences: (patch?: Partial<Preferences>) => Promise<void>;
  renameBot?: boolean;
  manageBotId: string | null;
  fullscreenPreviewVersion: number;
  fullscreenFile: { path: string; content: string; downloadUrl?: string; previewUrl?: string;
    attachment?: { threadId: string; file: ChatArtifactRef } } | null;
  mobileSidebarOpen: boolean;
  selectedModelOverride: string;
  reasoningEffort: 'low' | 'medium' | 'high';
  voiceEngine: 'auto' | 'browser' | 'cloud';
  voiceSttModel: string;
  voiceTtsModel: string;
  voiceTtsVoice: string;
  voiceSelections: Record<string, string>;
  browserVoice: string;
  voiceProviderId: string;
  voiceSpeed: number;
  speechProviderId: string;
  realtimeProviderId: string;
  speechLanguage: string;
  localStt: boolean;
  localTts: boolean;
  browserStt: boolean;
  browserTts: boolean;

  // Actions
  setAuthState: (user: UserProfile | null, checked?: boolean) => void;
  setCapabilities: (caps: CapabilitiesResp | null) => void;
  setSession: (session: Session | null) => void;
  setBots: (bots: Bot[]) => void;
  upsertBot: (bot: Bot) => void;
  setWorkspaces: (workspaces: Workspace[]) => void;
  setInboxItems: (items: InboxItem[], cursor?: string) => void;
  removeInboxItem: (itemId: string, decision?: string) => void;
  setModels: (models: ModelInfo[]) => void;
  setMarketData: (presets: MarketPreset[], packages: InstalledPackage[]) => void;
  setMemories: (memories: UserMemory[]) => void;
  setBotSchedules: (botId: string, schedules: RoutineSchedule[]) => void;

  selectBot: (botId: string | null, delegation?: DelegationContext | null) => void;
  setSimpleMode: (v: boolean) => void;
  setTheme: (theme: ThemeMode) => void;
  setLocale: (locale: Locale) => Promise<void>;
  setDrawerOpen: (open: boolean, tab?: DrawerTab | 'computer') => void;
  setDrawerTab: (tab: DrawerTab) => void;
  setMarketplaceOpen: (open: boolean, target?: string) => void;
  setNeedsYouOpen: (open: boolean, itemId?: string, approvalsOnly?: boolean) => void;
  setCreateAssistantOpen: (open: boolean) => void;
  setSettingsOpen: (open: boolean, tab?: AppState['settingsInitialTab']) => void;
  setManageBotId: (botId: string | null) => void;
  setFullscreenFile: (file: AppState['fullscreenFile']) => void;
  setMobileSidebarOpen: (open: boolean) => void;
  setSelectedModelOverride: (model: string) => void;
  setReasoningEffort: (effort: 'low' | 'medium' | 'high') => void;
  setVoiceConfig: (patch: {
    voiceEngine?: 'auto' | 'browser' | 'cloud';
    voiceSttModel?: string;
    voiceTtsModel?: string;
    voiceTtsVoice?: string;
    voiceSelections?: Record<string, string>;
    browserVoice?: string;
    voiceProviderId?: string;
    voiceSpeed?: number;
    speechProviderId?: string;
    realtimeProviderId?: string;
    speechLanguage?: string;
    localStt?: boolean;
    localTts?: boolean;
    browserStt?: boolean;
    browserTts?: boolean;
  }) => void;

  // Thread projection actions
  hydrateThreadHistory: (threadId: string, items: HistoryMessage[], nextBeforeSeq: number, prepend?: boolean, requestedAtSeq?: number) => void;
  appendOptimisticUserMessage: (threadId: string, content: string, turnId?: string, artifacts?: ChatArtifactRef[], reply?: ReplyTo, request?: { id: string; preserveTurn: boolean }) => void;
  flushStreamingDelta: (threadId: string, textDelta: string, thinkingDelta: string) => void;
  applyThreadSnapshot: (threadId: string, snap: ThreadSnapshotResp) => void;
  applyPlane2Durable: (frame: Plane2DurableFrame) => void;
  applyPlane2Delta: (threadId: string, delta: Plane2DeltaFrame) => void;
  applyPlane1Event: (event: Plane1Event) => void;
  reconcileControl: (tid: string, id: string, control: { status: string; revision?: number }) => void;
  resetSessionState: () => void;
}

let botVersion = 0;
export async function refreshBots() {
  const version = ++botVersion;
  const epoch = useAppStore.getState().sessionEpoch;
  const bots = await api.listBots({ includeHidden: true });
  const state = useAppStore.getState();
  if (version === botVersion && state.sessionEpoch === epoch) state.setBots(bots);
  return useAppStore.getState().bots;
}

export async function removeBot(bot: Bot) {
  const owner = useAppStore.getState().sessionEpoch;
  const result = await api.deleteBot(bot.bot_id);
  const state = useAppStore.getState();
  if (state.sessionEpoch !== owner) return false;
  if (result.lifecycle_status === 'REMOVED') {
    state.applyPlane1Event({ kind: 'bot.removed', feed_seq: 0, payload: { bot_id: bot.bot_id } });
    return true;
  }
  if (result.lifecycle_status === 'QUARANTINED_UNKNOWN') {
    state.applyPlane1Event({ kind: 'bot.quarantined', feed_seq: 0, payload: { bot_id: bot.bot_id, unknown_steps: result.unresolved_count } });
    throw new Error(`${state.locale === 'zh-CN' ? '助手已隔离，待处理步骤' : 'Bot quarantined · unresolved steps'}: ${result.unresolved_count}`);
  }
  throw new Error('Deletion not confirmed');
}

// The actionable inbox and the chat timeline have different lifetimes.
function inboxUpdate(state: AppState, items: InboxItem[]) {
  const settled = new Map(state.settledTakeovers.map(item => [item.item_id, item]));
  for (const item of items) {
    if (item.kind === 'DESKTOP_TAKEOVER' && item.status !== 'OPEN') settled.set(item.item_id, item);
  }
  const inboxItems = items.filter(item => item.status === 'OPEN' && !settled.has(item.item_id));
  const openIds = new Set(inboxItems.map(item => item.item_id));
  for (const item of state.inboxItems) {
    if (item.kind === 'DESKTOP_TAKEOVER' && !settled.has(item.item_id) && !openIds.has(item.item_id)) {
      settled.set(item.item_id, { ...item, status: 'CANCELLED' });
    }
  }
  return { inboxItems, settledTakeovers: [...settled.values()] };
}

function closeInbox(state: AppState, id: string, status: string, decision?: string) {
  const item = state.inboxItems.find(i => i.item_id === id) ?? state.settledTakeovers.find(i => i.item_id === id);
  const items = state.inboxItems.filter(i => i.item_id !== id);
  if (item?.kind === 'DESKTOP_TAKEOVER') items.push({ ...item, status, decision: decision || item.decision });
  return inboxUpdate(state, items);
}

const resolvingTakeovers = new Set<string>();

export async function resolveTakeover(id: string, decision: 'REJECT' | 'CONFIRM') {
  const state = useAppStore.getState();
  if (resolvingTakeovers.has(id) || state.settledTakeovers.some(item => item.item_id === id)) return false;
  resolvingTakeovers.add(id);
  try {
    await api.resolveInboxItem(id, { decision });
    if (state.sessionEpoch !== useAppStore.getState().sessionEpoch) return false;
    state.removeInboxItem(id, decision);
    return true;
  } finally {
    resolvingTakeovers.delete(id);
  }
}

export async function loadTakeoverHistory() {
  const epoch = useAppStore.getState().sessionEpoch;
  let cursor: string | undefined;
  do {
    const page = await api.listInbox('ALL', cursor).catch(() => null);
    if (!page || epoch !== useAppStore.getState().sessionEpoch) return;
    const history = page.items.filter(i => i.kind === 'DESKTOP_TAKEOVER' && i.status !== 'OPEN');
    if (history.length) useAppStore.setState(state => inboxUpdate(state, [...history, ...state.settledTakeovers, ...state.inboxItems]));
    cursor = page.next_cursor;
  } while (cursor);
}

let inboxVersion = 0;
export async function refreshInbox(cursor?: string) {
  const version = ++inboxVersion;
  const initial = useAppStore.getState();
  const page = await api.listInbox('OPEN', cursor).catch(() => null);
  const state = useAppStore.getState();
  if (version !== inboxVersion || state.sessionEpoch !== initial.sessionEpoch) return;
  if (!page) return useAppStore.setState({ inboxUnavailable: true });
  const retained = cursor || page.next_cursor ? state.inboxItems : state.inboxItems.filter(i => !initial.inboxItems.includes(i));
  const merged = new Map(retained.map(i => [i.item_id, i]));
  for (const item of page.items) merged.set(item.item_id, item);
  state.setInboxItems([...merged.values()], page.next_cursor);
}

export async function hydrateInbox(summary: InboxItem) {
  const owner = useAppStore.getState().sessionEpoch;
  const item = await api.getInboxItem(summary.item_id).catch(() => null);
  useAppStore.setState(state => {
    if (state.sessionEpoch !== owner || !state.inboxItems.includes(summary)) return state;
    if (!item || item.item_id !== summary.item_id || (state.user && item.user_id && item.user_id !== state.user.user_id)) {
      return { inboxItems: state.inboxItems.map(i => i === summary ? { ...i, hydration: 'failed' as const } : i) };
    }
    const turn = item.turn_id || item.payload_json?.turn_id;
    const closed = item.status !== 'OPEN' || (item.kind !== 'UNKNOWN_RECONCILE' && state.threads[item.thread_id]?.finishedTurns?.some(t => t.id === turn));
    return inboxUpdate(state, state.inboxItems.map(i => i !== summary ? i : {
      ...item, kind: item.kind || item.item_kind || 'UNKNOWN', status: closed && item.status === 'OPEN' ? 'CANCELLED' : item.status,
    }));
  });
}

function marker(kind: string | undefined, raw: Partial<PeerMarker>): PeerMarker | undefined {
  if (kind !== 'message_to_bot' && kind !== 'message_from_bot') return;
  const { peer_bot_id, peer_slug, peer_display_name, delivery_id } = raw;
  if (!peer_bot_id || !delivery_id) return { kind };
  return { kind, peer_bot_id, peer_slug, peer_display_name, delivery_id };
}

export const MIN_SIDEBAR_WIDTH = 264;
export const MAX_SIDEBAR_WIDTH = 440;
export const MIN_CHAT_WIDTH = 466;
export const RAIL_WIDTH = 96;
export const AUTO_RAIL_MAX_VIEWPORT = 732;

export function effectiveMaxSidebar(viewportWidth: number) {
  return Math.max(MIN_SIDEBAR_WIDTH, Math.min(MAX_SIDEBAR_WIDTH, viewportWidth - MIN_CHAT_WIDTH));
}

export function clampSidebarWidth(width: number, viewportWidth = Infinity) {
  return Number.isFinite(width) ? Math.max(MIN_SIDEBAR_WIDTH, Math.min(effectiveMaxSidebar(viewportWidth), width)) : MIN_SIDEBAR_WIDTH;
}

function loadPins(userId: string) {
  const saved = userId ? readStorage<unknown>(`lyon-bruv:pinnedBotIds:${userId}`, null) : null;
  return { pinsCustomized: Array.isArray(saved), pinnedBotIds: [],
    pinPreferences: Array.isArray(saved) ? [...new Set(saved.filter(id => typeof id === 'string'))] : [] };
}

const savedUnread = readStorage<unknown>('lyon-bruv:unreadByBot', {});

export function partitionBots(bots: Bot[]) {
  return { visible: bots.filter(b => !b.hidden), hidden: bots.filter(b => b.hidden) };
}

function botListState(state: AppState, incoming: Bot[]) {
  const progressByBot = { ...state.progressByBot };
  const seenReplySeqByBot = { ...state.seenReplySeqByBot };
  const bots = incoming.map(bot => {
    const id = bot.bot_id;
    seenReplySeqByBot[id] ??= bot.progress_json?.last_reply_seq ?? 0;
    if (bot.progress_json) progressByBot[id] = mergeProgress(progressByBot[id], bot.progress_json);
    const progress = progressByBot[id]?.value;
    return progress && progress !== bot.progress_json ? { ...bot, progress_json: progress } : bot;
  });
  const { visible } = partitionBots(bots);
  const selectedBotId = visible.some(b => b.bot_id === state.selectedBotId) ? state.selectedBotId : visible[0]?.bot_id ?? null;
  return {
    bots, progressByBot, seenReplySeqByBot, selectedBotId, pinnedBotIds: pinsFor(state, visible),
    manageBotId: visible.some(b => b.bot_id === state.manageBotId) ? state.manageBotId : null,
    delegation: selectedBotId === state.selectedBotId ? state.delegation : null,
  };
}

function pinsFor(state: AppState, bots: Bot[]) {
  if (!state.pinsCustomized) return bots.filter((b) => b.is_primary).slice(0, 1).map((b) => b.bot_id);
  return state.pinPreferences.filter((id) => bots.some((b) => b.bot_id === id));
}

function updateUnread(state: AppState, id: string | undefined, unread: boolean, manual = false) {
  if (!id || (unread && !manual && state.selectedBotId === id) ||
      (state.unreadByBot[id] === true) === unread) return state.unreadByBot;
  const next = { ...state.unreadByBot };
  if (unread) next[id] = true;
  else delete next[id];
  writeStorage('lyon-bruv:unreadByBot', next);
  return next;
}

function threadActivity(state: AppState, tid: string) {
  const bot = state.bots.find((b) => (b.main_thread_id || b.thread_id) === tid);
  return updateUnread(state, bot?.bot_id, true);
}

const initialTheme: ThemeMode = (() => {
  const saved = readStorage<string>('lyon-bruv:theme', '');
  if (saved === 'dark' || saved === 'light' || saved === 'system') return saved;
  return 'dark';
})();

const savedEngine = readStorage<string>('lyon-bruv:voiceEngine', 'auto');
const savedRealtime = readStorage<string>('lyon-bruv:realtimeProviderId', '');
const savedSpeech = readStorage<string>('lyon-bruv:speechProviderId', '');
// Earlier clients wrote the same WebSocket ID to both preferences.
const duplicatedRealtime = !!savedRealtime && savedRealtime === savedSpeech;
export type SettingsTab = 'general' | 'account' | 'voice' | 'models' | 'usage' | 'bot' | 'permissions' | 'vault';
export function resolveLanguage(language: Preferences['language']): Locale {
  if (language !== 'auto') return language;
  return globalThis.navigator?.language?.startsWith('zh') ? 'zh-CN' : 'en-US';
}
export const accentPresets = { blue: '#3878ed', purple: '#8954dc', green: '#14865b', orange: '#db6919', pink: '#d64687' };
const preferenceDefaults = { spellCheck: true, accentMode: 'bot_color', timezone: 'auto', languagePref: 'auto' as const, savingPreferences: false };
const initialLocale: Locale = readStorage<string>('lyon-bruv:locale', 'zh-CN') === 'en-US' ? 'en-US' : 'zh-CN';
let localeRequest = 0;

// Each login owns a separate queue. Late responses cannot publish into a new session.
function sidebarQueue(legacyPins: string[] = []) {
  let revision: number | undefined;
  let localGen = 0;
  let retries = 0;
  let dirty = false;
  let saving = false;
  let timer: ReturnType<typeof setTimeout> | undefined;
  function schedule() {
    dirty = true;
    clearTimeout(timer);
    if (!saving && revision !== undefined) timer = setTimeout(flush, 200);
  }
  const queue = {
    cancel() { clearTimeout(timer); },
    edited() {
      localGen++;
      retries = 0;
      schedule();
    },
    migratePins(state: AppState, bots: Bot[]) {
      const userId = state.user?.user_id;
      if (!userId || state.pinsCustomized || !legacyPins.length) return;
      const owned = new Set(bots.filter(bot => bot.user_id === userId).map(bot => bot.bot_id));
      const pinPreferences = legacyPins.filter(id => owned.has(id));
      legacyPins = [];
      if (!pinPreferences.length) return;
      writeStorage(`lyon-bruv:pinnedBotIds:${userId}`, pinPreferences);
      if (revision === 0) schedule();
      return { pinsCustomized: true, pinPreferences };
    },
    hydrate(sidebar: SidebarPreferences, conflict = false) {
      if (queue !== sidebarSync || (saving && !conflict)) return;
      const next = sidebar.revision ?? 0;
      if (!conflict && dirty) {
        revision ??= next;
        schedule();
        return;
      }
      if (revision !== undefined && next < revision) return;
      const state = useAppStore.getState();
      const sections = sidebar.sections ?? [];
      const pins = sidebar.pinned_bot_ids ?? [];
      revision = next;
      if (!conflict && !next && !sections.length && !pins.length) {
        if (state.sidebarSections.length || state.pinsCustomized) schedule();
        return;
      }
      dirty = false;
      const sidebarSections = sections.map(({ id, name, bot_ids, collapsed }) => ({ id, name, botIds: bot_ids, collapsed: !!collapsed }));
      const userId = state.user?.user_id;
      writeStorage(`lyon-bruv:sidebarSections:${userId}`, sidebarSections);
      writeStorage(`lyon-bruv:pinnedBotIds:${userId}`, pins);
      useAppStore.setState({ sidebarSections, pinsCustomized: true, pinPreferences: pins,
        pinnedBotIds: pins.filter(id => state.bots.some(b => b.bot_id === id && !b.hidden)) });
    },
  };
  async function flush() {
    if (queue !== sidebarSync || saving || !dirty || revision === undefined) return;
    const state = useAppStore.getState();
    if (!state.user) return;
    dirty = false;
    saving = true;
    const sentGen = localGen;
    try {
      const result = await api.updatePreferences({ expected_sidebar_revision: revision, sidebar: {
        sections: state.sidebarSections.map(({ id, name, botIds, collapsed }) => ({ id, name, bot_ids: botIds, collapsed: !!collapsed })),
        pinned_bot_ids: state.pinsCustomized ? state.pinPreferences : state.pinnedBotIds,
      } });
      if (queue !== sidebarSync) return;
      revision = result.sidebar?.revision;
    } catch (error) {
      if (queue !== sidebarSync) return;
      if (error instanceof APIError && error.status === 409 && error.code === 'STALE_REVISION' && error.preferences?.sidebar) {
        const sidebar = error.preferences.sidebar;
        if (localGen > sentGen && retries < 2) {
          revision = sidebar.revision ?? 0;
          retries++;
          dirty = true;
        } else {
          queue.hydrate(sidebar, true);
        }
      } else {
        // Keep the optimistic cache; retry on the next edit or focus, never in a loop.
        dirty = true;
        return;
      }
    } finally { saving = false; }
    if (dirty) schedule();
  }
  return queue;
}
let sidebarSync = sidebarQueue();

export const useAppStore = create<AppState>((set, get) => ({
  ...preferenceDefaults,
  preferredMicrophoneId: readStorage('lyon-bruv:micDeviceId', ''),
  setPreferredMicrophoneId: (preferredMicrophoneId) => {
    writeStorage('lyon-bruv:micDeviceId', preferredMicrophoneId);
    set({ preferredMicrophoneId });
  },
  syncPreferences: async (patch) => {
    const user = get().user;
    if (!user || get().savingPreferences) return;
    const queue = sidebarSync;
    set({ savingPreferences: true });
    try {
      const prefs = await (patch ? api.updatePreferences(patch) : api.getPreferences());
      if (queue !== sidebarSync) return;
      if (!patch && prefs.sidebar) queue.hydrate(prefs.sidebar);
      const locale = resolveLanguage(prefs.language);
      const request = ++localeRequest;
      await loadLocale(locale);
      if (request !== localeRequest || queue !== sidebarSync) return;
      writeStorage('lyon-bruv:locale', locale);
      const accentMode = accentPresets[prefs.accent as keyof typeof accentPresets] ?? prefs.accent;
      set({ locale, languagePref: prefs.language, timezone: prefs.timezone, accentMode, spellCheck: prefs.spell_check });
    } finally {
      if (queue === sidebarSync) set({ savingPreferences: false });
    }
  },
  sessionEpoch: 0,
  authChecked: false,
  user: null,
  capabilities: null,
  session: null,

  bots: [],
  workspacesLoaded: false,
  workspaces: [],
  inboxItems: [], settledTakeovers: [],
  inboxUnavailable: false,
  inboxFocus: undefined,
  models: [],
  presets: [],
  packages: [],
  packageSyncMap: {},
  memories: [],
  schedulesByBot: {},
  threads: {},

  selectedBotId: null,
  delegation: null,
  progressByBot: {},
  seenReplySeqByBot: {}, celebrateNonceByBot: {},
  sidebarSections: loadSections(),
  setSidebarSections: (sidebarSections) => {
    writeStorage(`lyon-bruv:sidebarSections:${get().user?.user_id ?? ''}`, sidebarSections);
    set({ sidebarSections });
    sidebarSync.edited();
  },
  sidebarWidth: clampSidebarWidth(readStorage('lyon-bruv:sidebarWidth', MIN_SIDEBAR_WIDTH)),
  sidebarCollapsed: readStorage('lyon-bruv:sidebarCollapsed', false),
  ...loadPins(''),
  unreadByBot: Object.fromEntries(Object.entries(savedUnread ?? {}).filter(([, v]) => v === true)),
  setSidebarWidth: (width) => {
    const sidebarWidth = clampSidebarWidth(width);
    writeStorage('lyon-bruv:sidebarWidth', sidebarWidth);
    set({ sidebarWidth });
  },
  setSidebarCollapsed: (sidebarCollapsed) => {
    writeStorage('lyon-bruv:sidebarCollapsed', sidebarCollapsed);
    set({ sidebarCollapsed });
  },
  togglePinBot: (id) => set((state) => {
    const pins = state.pinsCustomized ? state.pinPreferences : pinsFor(state, state.bots);
    const pinnedBotIds = pins.includes(id) ? pins.filter((p) => p !== id) : [...pins, id].slice(-100);
    if (state.user) writeStorage(`lyon-bruv:pinnedBotIds:${state.user.user_id}`, pinnedBotIds);
    sidebarSync.edited();
    return { pinPreferences: pinnedBotIds, pinnedBotIds: pinnedBotIds.filter(id => state.bots.some(b => b.bot_id === id && !b.hidden)), pinsCustomized: true };
  }),
  markBotUnread: (id) => set((state) => ({ unreadByBot: updateUnread(state, id, true, true) })),
  markBotRead: (id) => set((state) => ({ unreadByBot: updateUnread(state, id, false) })),
  requireCtrlEnter: readStorage('lyon-bruv:requireCtrlEnter', false),
  setRequireCtrlEnter: (requireCtrlEnter) => {
    writeStorage('lyon-bruv:requireCtrlEnter', requireCtrlEnter);
    set({ requireCtrlEnter });
  },
  simpleMode: readStorage<boolean>('lyon-bruv:simpleMode', true),
  theme: initialTheme,
  locale: initialLocale,
  drawerOpen: false,
  drawerTab: 'activity',
  searchOpen: false,
  marketplaceOpen: false,
  needsYouOpen: false,
  createAssistantOpen: false,
  settingsOpen: false,
  settingsDetail: false,
  manageBotId: null,
  fullscreenPreviewVersion: 0,
  fullscreenFile: null,
  mobileSidebarOpen: false,
  selectedModelOverride: '',
  reasoningEffort: 'medium',
  voiceEngine: savedEngine === 'browser' || (savedEngine === 'cloud' && !duplicatedRealtime) ? savedEngine : 'auto',
  voiceSttModel: readStorage<string>('lyon-bruv:voiceSttModel', ''),
  voiceTtsModel: readStorage<string>('lyon-bruv:voiceTtsModel', ''),
  voiceTtsVoice: readStorage<string>('lyon-bruv:voiceTtsVoice', ''),
  voiceSelections: readStorage<Record<string, string>>('lyon-bruv:voiceSelections', {}),
  browserVoice: readStorage<string>('lyon-bruv:browserVoice', ''),
  voiceProviderId: readStorage<string>('lyon-bruv:voiceProviderId', ''),
  voiceSpeed: readStorage<number>('lyon-bruv:voiceSpeed', 1),
  speechProviderId: duplicatedRealtime ? '' : savedSpeech,
  realtimeProviderId: savedRealtime,
  speechLanguage: readStorage<string>('lyon-bruv:speechLanguage', ''),
  localStt: readStorage<boolean>('lyon-bruv:localStt', false),
  localTts: readStorage<boolean>('lyon-bruv:localTts', false),
  browserStt: readStorage<boolean>('lyon-bruv:browserStt', false),
  browserTts: readStorage<boolean>('lyon-bruv:browserTts', false),

  setAuthState: (user, checked = true) => {
    if (user && user.user_id === get().user?.user_id) return set({ user, authChecked: checked });
    if (get().user) get().resetSessionState();
    sidebarSync.cancel();
    let legacyPins: string[] = [];
    if (user) {
      const previous = readStorage('lyon-bruv:speechAccount', '');
      const legacy = readStorage<unknown>('lyon-bruv:pinnedBotIds', null);
      if (Array.isArray(legacy)) {
        // Consume before changing speechAccount: a later login must not inherit ownership.
        if (!previous || previous === user.user_id) legacyPins = [...new Set(legacy.filter(id => typeof id === 'string'))];
        writeStorage('lyon-bruv:pinnedBotIds', null);
      }
      if (previous && previous !== user.user_id) {
        get().setVoiceConfig({ voiceEngine: 'auto', localStt: false, localTts: false, browserStt: false,
          browserTts: false, realtimeProviderId: '', speechProviderId: '', voiceProviderId: '', voiceTtsVoice: '', voiceSttModel: '', voiceTtsModel: '' });
      }
      writeStorage('lyon-bruv:speechAccount', user.user_id);
    }
    sidebarSync = sidebarQueue(legacyPins);
    set({ user, ...loadPins(user?.user_id ?? ''), authChecked: checked, sidebarSections: loadSections(user?.user_id) });
  },
  setCapabilities: (capabilities) => set({ capabilities }),
  setSession: (session) => set({ session }),

  setBots: (bots) =>
    set((state) => {
      const sorted = [...bots].sort((a, b) => {
        if (a.is_primary !== b.is_primary) return a.is_primary ? -1 : 1;
        return a.created_at.localeCompare(b.created_at);
      });
      const migrated = sidebarSync.migratePins(state, sorted);
      if (!migrated) return botListState(state, sorted);
      return { ...botListState({ ...state, ...migrated }, sorted), ...migrated };
    }),

  upsertBot: (bot) =>
    set((state) => {
      botVersion++;
      const idx = state.bots.findIndex((b) => b.bot_id === bot.bot_id);
      const next = idx >= 0 ? state.bots.map((b, i) => (i === idx ? bot : b)) : [...state.bots, bot];
      next.sort((a, b) => (a.is_primary === b.is_primary ? 0 : a.is_primary ? -1 : 1));
      return botListState(state, next);
    }),

  setWorkspaces: (workspaces) => set((state) => ({ ...workspaceUpdate(state, workspaces), workspacesLoaded: true })),
  setInboxItems: (items, inboxCursor) => set(state => ({
    inboxCursor,
    ...inboxUpdate(state, items.filter(item => {
      if (item.kind === 'UNKNOWN_RECONCILE' || item.status !== 'OPEN') return true;
      const id = item.turn_id || item.payload_json?.turn_id;
      return !id || !state.threads[item.thread_id]?.finishedTurns?.some(turn => turn.id === id);
    }).map(item => item.hydration ? item : ({ ...item, kind: item.kind || item.item_kind || 'UNKNOWN' }))),
    inboxUnavailable: false,
  })),
  removeInboxItem: (itemId, decision) => set(state => closeInbox(state, itemId, 'RESOLVED', decision)),
  setModels: (models) => set({ models }),

  setMarketData: (presets, packages) =>
    set((state) => {
      const syncMap = { ...state.packageSyncMap };
      for (const pkg of packages) {
        const latestSync = pkg.workspace_syncs?.[0];
        if (latestSync) {
          syncMap[pkg.package_id] = {
            status: latestSync.status,
            error: latestSync.last_error,
            workspaceId: latestSync.workspace_id,
            updatedAt: Date.now(),
          };
        }
      }
      return { presets, packages, packageSyncMap: syncMap };
    }),

  setMemories: (memories) => set({ memories }),
  setBotSchedules: (botId, schedules) =>
    set((state) => ({ schedulesByBot: { ...state.schedulesByBot, [botId]: schedules } })),

  selectBot: (selectedBotId, delegation = null) =>
    set((state) => ({
      selectedBotId, delegation, mobileSidebarOpen: false,
      fullscreenFile: null, fullscreenPreviewVersion: state.fullscreenPreviewVersion + 1,
      unreadByBot: updateUnread(state, selectedBotId ?? undefined, false),
    })),

  setSimpleMode: (simpleMode) => {
    writeStorage('lyon-bruv:simpleMode', simpleMode);
    set({ simpleMode });
  },

  setTheme: (theme) => {
    writeStorage('lyon-bruv:theme', theme);
    set({ theme });
  },

  setLocale: async (locale) => {
    const request = ++localeRequest;
    await loadLocale(locale);
    if (request !== localeRequest) return;
    writeStorage('lyon-bruv:locale', locale);
    set({ locale });
  },

  setDrawerOpen: (drawerOpen, tab) =>
    set((state) => ({ drawerOpen, drawerTab: tab === 'computer' ? 'activity' : tab ?? state.drawerTab })),
  setDrawerTab: (drawerTab) => set({ drawerTab, drawerOpen: true }),
  setMarketplaceOpen: (marketplaceOpen, marketplaceTarget) => set({ marketplaceOpen, marketplaceTarget }),
  setNeedsYouOpen: (needsYouOpen, inboxFocus, approvalsOnly) => set({ needsYouOpen, inboxFocus, approvalsOnly }),
  setCreateAssistantOpen: (createAssistantOpen) => set({ createAssistantOpen }),
  setSettingsOpen: (settingsOpen, settingsInitialTab) => set({ settingsOpen, settingsInitialTab, settingsDetail: !!settingsInitialTab }),
  setManageBotId: (manageBotId) => set({ manageBotId, renameBot: false }),
  setFullscreenFile: (fullscreenFile) => set(state => ({ fullscreenFile, fullscreenPreviewVersion: state.fullscreenPreviewVersion + 1 })),
  setMobileSidebarOpen: (mobileSidebarOpen) => set({ mobileSidebarOpen }),

  setSelectedModelOverride: (selectedModelOverride) => set({ selectedModelOverride }),
  setReasoningEffort: (reasoningEffort) => set({ reasoningEffort }),
  setVoiceConfig: (patch) =>
    set((state) => {
      const next = {
        voiceEngine: patch.voiceEngine ?? state.voiceEngine,
        voiceSttModel: patch.voiceSttModel ?? state.voiceSttModel,
        voiceTtsModel: patch.voiceTtsModel ?? state.voiceTtsModel,
        voiceTtsVoice: patch.voiceTtsVoice ?? state.voiceTtsVoice,
        voiceSelections: patch.voiceSelections ?? state.voiceSelections,
        browserVoice: patch.browserVoice ?? state.browserVoice,
        voiceProviderId: patch.voiceProviderId ?? state.voiceProviderId,
        voiceSpeed: patch.voiceSpeed ?? state.voiceSpeed,
        speechProviderId: patch.speechProviderId ?? state.speechProviderId,
        realtimeProviderId: patch.realtimeProviderId ?? state.realtimeProviderId,
        speechLanguage: patch.speechLanguage ?? state.speechLanguage,
        localStt: patch.localStt ?? state.localStt,
        localTts: patch.localTts ?? state.localTts,
        browserStt: patch.browserStt ?? state.browserStt,
        browserTts: patch.browserTts ?? state.browserTts,
      };
      writeStorage('lyon-bruv:voiceEngine', next.voiceEngine);
      writeStorage('lyon-bruv:voiceSttModel', next.voiceSttModel);
      writeStorage('lyon-bruv:voiceTtsModel', next.voiceTtsModel);
      writeStorage('lyon-bruv:voiceTtsVoice', next.voiceTtsVoice);
      writeStorage('lyon-bruv:voiceSelections', next.voiceSelections);
      writeStorage('lyon-bruv:browserVoice', next.browserVoice);
      writeStorage('lyon-bruv:voiceProviderId', next.voiceProviderId);
      writeStorage('lyon-bruv:voiceSpeed', next.voiceSpeed);
      writeStorage('lyon-bruv:speechProviderId', next.speechProviderId);
      writeStorage('lyon-bruv:realtimeProviderId', next.realtimeProviderId);
      writeStorage('lyon-bruv:speechLanguage', next.speechLanguage);
      writeStorage('lyon-bruv:localStt', next.localStt);
      writeStorage('lyon-bruv:localTts', next.localTts);
      writeStorage('lyon-bruv:browserStt', next.browserStt);
      writeStorage('lyon-bruv:browserTts', next.browserTts);
      return next;
    }),

  hydrateThreadHistory: (threadId, items, nextBeforeSeq, prepend, requestedAtSeq) =>
    set((state) => {
      const existing = state.threads[threadId] || createEmptyThreadProjection(threadId);
      let captures = existing.captures;
      const mapped: ChatMessage[] = items.filter(m => !m.private && m.subtype !== 'batch' && !(m.role === 'bot' && m.subtype)).map((m) => {
        const peer = m.role === 'bot' && !m.kind ? marker('message_from_bot', {}) : marker(m.kind, m);
        if (peer) return { id: `seq-${m.seq}`, seq: m.seq, turnId: m.turn_id, createdAt: m.created_at,
          role: 'system', content: '', peer };
        const artifacts = artifactsFor({ ...m });
        const request_id = m.client_request_id || m.request_id;
        if (m.role === 'user') captures = reconcileCaptures(captures, request_id, m.attachment_artifact_ids ?? [], artifacts);
        return {
          request_id,
          message_id: m.message_id ?? (m.role === 'tool' ? undefined : String(m.seq)),
          reply_to: m.reply_to, reactions: m.reactions ?? [],
          toolOutput: m.role === 'tool',
          id: `seq-${m.seq}`,
          seq: m.seq,
          role: m.role === 'user' ? 'user' : 'assistant',
          content: stripEnvelopeHeader(m.content || ''),
          createdAt: m.created_at || m.occurred_at,
          turnId: m.turn_id,
          botId: m.bot_id,
          failed: m.failed,
          artifacts,
        };
      });
      // Synthetic alerts can share the snapshot cursor with a real history row.
      const alerts = existing.messages.filter(m => m.failure);
      const combined = [...mapped, ...existing.messages.filter(m => !m.failure)];
      const bySeq = new Map<number, ChatMessage>();
      const optimistic: ChatMessage[] = [];
      for (const msg of combined) {
        if (msg.optimistic && msg.seq <= 0) {
          optimistic.push(msg);
        } else {
          const prior = bySeq.get(msg.seq);
          bySeq.set(msg.seq, prior ? {
            ...msg,
            request_id: prior.request_id ?? msg.request_id,
            message_id: prior.message_id ?? msg.message_id,
            reply_to: prior.reply_to ?? msg.reply_to,
            reactions: msg.reactionSeq && requestedAtSeq !== undefined && msg.reactionSeq > requestedAtSeq
              ? msg.reactions : prior.reactions ?? msg.reactions,
            artifacts: prior.artifacts && msg.artifacts
              ? [...new Map([...msg.artifacts, ...prior.artifacts].map(a => [a.artifactId, a])).values()]
              : msg.artifacts ?? prior.artifacts,
            createdAt: prior.createdAt ?? msg.createdAt,
            failed: msg.failed || prior.failed, botId: msg.botId ?? prior.botId, turnId: msg.turnId ?? prior.turnId,
          } : msg);
        }
      }
      const bufferedReactions = new Map(existing.bufferedReactions);
      for (const [seq, message] of bySeq) {
        if (!bufferedReactions.size) break;
        if (!message.message_id) continue;
        const updates = bufferedReactions.get(message.message_id);
        if (!updates) continue;
        let merged = message;
        for (const update of updates.values()) {
          if (requestedAtSeq !== undefined && update.seq <= requestedAtSeq) continue;
          merged = { ...commitReaction(merged, update.reaction), reactionSeq: Math.max(merged.reactionSeq ?? 0, update.seq) };
        }
        bySeq.set(seq, merged);
        bufferedReactions.delete(message.message_id);
      }
      const deliveries = new Set<string>();
      const ordered = [...bySeq.values(), ...alerts].sort((a, b) => a.seq - b.seq);
      // History can omit turn IDs. Link a tool-only row to the live result by
      // source sequence and artifact ID, never by filename or message text.
      const outputs = new Map<string, ChatArtifactRef>();
      for (const m of ordered) if (m.toolOutput) {
        for (const file of m.artifacts ?? []) outputs.set(`${m.seq}:${file.artifactId}`, file);
      }
      const attached = new Map<string, ChatArtifactRef>();
      for (const m of ordered) for (const step of m.tools ?? []) {
        for (const a of step.artifacts ?? []) {
          const key = `${step.resultSeq}:${a.artifactId}`;
          const metadata = outputs.get(key);
          if (metadata) {
            attached.set(`${m.seq}:${a.artifactId}`, metadata);
            outputs.delete(key);
          }
        }
      }
      const deduped = ordered.flatMap(m => {
        if (m.peer?.delivery_id) {
          const id = `${m.peer.kind}:${m.peer.delivery_id}`;
          if (deliveries.has(id)) return [];
          deliveries.add(id);
        }
        if (!m.artifacts?.length) return [m];
        const artifacts = m.artifacts.flatMap(file => {
          const key = `${m.seq}:${file.artifactId}`;
          if (m.toolOutput && !outputs.has(key)) return [];
          return [attached.get(key) ?? file];
        });
        return m.toolOutput && !artifacts.length ? [] : [{ ...m, artifacts }];
      });
      // Legacy echoes may lack a turn ID. Never pair them across reply targets.
      const echoKey = (m: ChatMessage) => JSON.stringify([m.reply_to?.message_id, m.content.trim()]);
      const users = deduped.filter(m => m.role === 'user');
      const requests = new Map(users.filter(m => m.request_id).map(m => [m.request_id, m]));
      const durable = new Map(users.map(m => [echoKey(m), m]));
      const pending = optimistic.filter(m => {
        const exact = m.request_id && requests.get(m.request_id);
        const match = exact || durable.get(echoKey(m));
        if (!match || m.role !== 'user') return true;
        if (!exact && ((m.request_id && match.request_id) || (m.turnId && match.turnId !== m.turnId))) return true;
        durable.delete(echoKey(m));
        if (m.artifacts && !match.artifacts) {
          const index = deduped.indexOf(match);
          deduped[index] = { ...match, artifacts: m.artifacts };
        }
        return false;
      });
      const bot = !existing.historyLoaded && state.bots.find(b => (b.main_thread_id || b.thread_id) === threadId);
      const replySeq = bot && mapped.reduce((seq, m) => m.role === 'assistant' && !m.toolOutput && !m.failed ? Math.max(seq, m.seq) : seq, 0);
      const maxSeq = ordered.at(-1)?.seq ?? existing.appliedSeq;
      const failedTurn = existing.activeTurnStatus === 'FAILED' && existing.lastFinishedTurn;
      const messages = failedTurn ? appendFailure(deduped, failedTurn.id, existing.appliedSeq, undefined) : deduped;
      return {
        ...(bot && replySeq && replySeq > (state.seenReplySeqByBot[bot.bot_id] ?? 0) && {
          seenReplySeqByBot: { ...state.seenReplySeqByBot, [bot.bot_id]: replySeq },
        }),
        threads: {
          ...state.threads,
          [threadId]: {
            ...existing,
            captures,
            appliedSeq: Math.max(existing.appliedSeq, maxSeq),
            messages: [...messages, ...pending],
            bufferedReactions,
            historyLoaded: true,
            paginated: prepend || existing.paginated,
            nextBeforeSeq: !prepend && existing.paginated ? existing.nextBeforeSeq : nextBeforeSeq,
          },
        },
      };
    }),

  appendOptimisticUserMessage: (threadId, content, turnId, artifacts, reply_to, request) =>
    set((state) => {
      const existing = state.threads[threadId] || createEmptyThreadProjection(threadId);
      const msg: ChatMessage = {
        request_id: request?.id,
        id: `opt-${Date.now()}-${Math.random().toString(36).slice(2, 6)}`,
        turnId,
        seq: 0,
        role: 'user',
        content,
        artifacts,
        reply_to,
        optimistic: true,
        liveAppend: true,
        createdAt: new Date().toISOString(),
      };
      const messages = [...existing.messages, msg];
      if (request?.preserveTurn) return { threads: { ...state.threads, [threadId]: { ...existing, messages } } };
      return {
        threads: {
          ...state.threads,
          [threadId]: {
            ...existing,
            messages,
            activeTurnId: turnId ?? existing.activeTurnId,
            activeTurnStatus: 'QUEUED', turnStartedAt: Date.now(),
            activeTurnRevision: 0,
            deltaTurnId: turnId, deltaCursor: '0-0',
            cloudWaking: false,
            livePhase: undefined,
            streamingText: '',
            streamingThinking: '',
          },
        },
      };
    }),

  flushStreamingDelta: (threadId, textDelta, thinkingDelta) =>
    set((state) => {
      if (!textDelta && !thinkingDelta) return state;
      const existing = state.threads[threadId] || createEmptyThreadProjection(threadId);
      return {
        threads: {
          ...state.threads,
          [threadId]: {
            ...existing,
            livePhase: undefined,
            streamingText: existing.streamingText + textDelta,
            streamingThinking: existing.streamingThinking + thinkingDelta,
            activeTurnStatus: 'RUNNING',
          },
        },
      };
    }),

  applyThreadSnapshot: (threadId, snap) =>
    set((state) => {
      const existing = state.threads[threadId] || createEmptyThreadProjection(threadId);
      // Snapshot application owns the cursor; resyncHistory owns page insertion.
      const ids = new Map(snap.messages?.filter(m => m.client_request_id || m.request_id).map(m => [m.seq, m.client_request_id || m.request_id]));
      let messages = ids.size ? existing.messages.map(m => !m.request_id && ids.has(m.seq)
        ? { ...m, request_id: ids.get(m.seq) } : m) : existing.messages;
      const statusUpper = (snap.turn_status || snap.status || 'IDLE').toUpperCase();
      const mappedStatus: ThreadProjection['activeTurnStatus'] =
        statusUpper === 'RUNNING' || statusUpper === 'QUEUED' || statusUpper === 'WAITING' || statusUpper === 'PAUSED'
          ? (statusUpper as ThreadProjection['activeTurnStatus'])
          : statusUpper === 'FAILED'
            ? 'FAILED'
            : 'IDLE';
      const terminal = mappedStatus === 'IDLE' || mappedStatus === 'FAILED';
      const sameTurn = !!existing.activeTurnId && existing.activeTurnId === snap.turn_id;
      const resume = sameTurn && existing.deltaTurnId === snap.turn_id && existing.deltaCursor !== '0-0';
      const interrupted = ['FAILED', 'CANCELLED', 'CANCELED'].includes(statusUpper);
      const turnId = snap.turn_id || existing.activeTurnId || undefined;
      const nextSeq = typeof snap.applied_seq === 'number' ? snap.applied_seq : snap.last_seq ?? 0;
      if (interrupted && (!snap.turn_id || sameTurn)) messages = flushTurn({ ...existing, messages }, nextSeq, true, turnId);
      if (mappedStatus === 'FAILED' && turnId) {
        messages = appendFailure(messages, turnId, nextSeq, undefined);
      }
      return {
        ...(terminal && turnId && inboxUpdate(state, state.inboxItems.filter(item => item.kind === 'UNKNOWN_RECONCILE' ||
          (item.turn_id || item.payload_json?.turn_id || item.lineage_json?.turn_id) !== turnId))),
        threads: {
          ...state.threads,
          [threadId]: {
            ...existing,
            messages,
            // Rule 5: unconditionally replace cursor with applied_seq (even downward!)
            appliedSeq: nextSeq,
            retiredTurns: terminal ? retire(existing.retiredTurns, turnId)
              : retire(existing.retiredTurns, sameTurn ? null : existing.activeTurnId).filter(id => id !== snap.turn_id),
            deltaTurnId: terminal ? undefined : snap.turn_id,
            deltaCursor: !terminal && resume ? existing.deltaCursor : snap.delta_cursor || '0-0',
            ...(!terminal && !sameTurn && { streamingText: '', streamingThinking: '', activeTools: [] }),
            activeTurnId: terminal ? null : snap.turn_id || existing.activeTurnId,
            activeTurnRevision: snap.revision ?? (sameTurn ? existing.activeTurnRevision : 0),
            activeTurnStatus: mappedStatus,
            turnStartedAt: terminal ? undefined : sameTurn ? existing.turnStartedAt : Date.now(),
            ...(terminal && {
              cloudWaking: false, livePhase: undefined, activeTools: [], swarmWorkers: [], swarmRunId: undefined,
              streamingText: '', streamingThinking: '',
              ...(interrupted && turnId && { lastFinishedTurn: { id: turnId, reply: null }, finishedAt: Date.now() }),
            }),
          },
        },
      };
    }),

  applyPlane2Durable: (frame) => {
    const payload = frame.payload || {};
    const request_id = typeof payload.client_request_id === 'string' && payload.client_request_id ? payload.client_request_id :
      typeof payload.request_id === 'string' && payload.request_id.trim() ? payload.request_id : undefined;
    // Publish membership before the late echo can render a standalone task.
    if (request_id && frame.turn_id && /^user[._]message$/.test(frame.kind)) {
      const late = get().threads[frame.thread_id]?.unresolvedVoice?.find(item =>
        item.requestId === request_id && frame.seq > item.afterSeq);
      late?.accept(frame.turn_id);
    }
    set((state) => {
      const tid = frame.thread_id;
      const existing = state.threads[tid] || createEmptyThreadProjection(tid);
      const nextSeq = Math.max(existing.appliedSeq, frame.seq || 0);
      const kind = frame.kind;

      const advance = { threads: { ...state.threads, [tid]: { ...existing, appliedSeq: nextSeq } } };
      if (kind === 'message.reaction') {
        const { message_id, user_id, emoji, active } = payload;
        if (typeof message_id !== 'string' || typeof user_id !== 'string' || typeof emoji !== 'string' || typeof active !== 'boolean') return advance;
        const reaction = { message_id, user_id, emoji, active };
        const message = existing.messages.find(m => m.message_id === message_id);
        if (!message) {
          const updates = new Map(existing.bufferedReactions?.get(message_id));
          const key = JSON.stringify([emoji, user_id]);
          if ((updates.get(key)?.seq ?? 0) >= frame.seq) return advance;
          updates.set(key, { seq: frame.seq, reaction });
          advance.threads[tid].bufferedReactions = new Map(existing.bufferedReactions).set(message_id, updates);
        } else if ((message.reactionSeq ?? 0) < frame.seq) {
          advance.threads[tid].messages = existing.messages.map(m => m === message
            ? { ...commitReaction(m, reaction), reactionSeq: frame.seq } : m);
        }
        return advance;
      }
      const legacyRelay = kind === 'bot_message' || (kind === 'bot.message' && /INFORMATION_ONLY|botbatch:|From bot:dispatch/.test(extractText(payload)));
      const peer = legacyRelay ? marker('message_from_bot', {}) : marker(kind, payload);
      if (payload.private || payload.subtype === 'batch' || (payload.subtype && kind.startsWith('bot')) || payload.name === 'bot_dispatch') return advance;
      if (peer) {
        if (existing.messages.some(m => m.seq === frame.seq || (peer.delivery_id && m.peer?.kind === peer.kind && m.peer.delivery_id === peer.delivery_id))) return advance;
        const row: ChatMessage = { id: `seq-${frame.seq}`, seq: frame.seq, role: 'system', content: '',
          turnId: frame.turn_id, peer, createdAt: frame.occurred_at };
        return { threads: { ...state.threads, [tid]: { ...existing, appliedSeq: nextSeq, messages: [...existing.messages, row] } } };
      }
      const failed = kind === 'turn.failed' || kind === 'turn_failed';
      if (frame.turn_id && retired(existing, frame.turn_id) && !/^(assistant|user)[._]message$/.test(kind)) {
        // A terminal snapshot can precede the failure event at its projection cursor.
        if (failed && existing.activeTurnStatus === 'FAILED' && existing.lastFinishedTurn?.id === frame.turn_id) {
          advance.threads[tid].messages = appendFailure(existing.messages, frame.turn_id, frame.seq, payload.reason);
        }
        return advance;
      }
      const foreign = frame.turn_id && existing.activeTurnId && frame.turn_id !== existing.activeTurnId;
      const startsTurn = (kind === 'turn.started' || kind === 'turn_started') && frame.seq > existing.appliedSeq;
      if (foreign && !startsTurn && !/^(assistant|user)[._]message$/.test(kind)) return advance;
      let inboxItems = state.inboxItems;
      let messages = existing.messages;
      if (request_id && frame.seq > 0 && /^(assistant|bot|user)[._]message$/.test(kind)) {
        messages = messages.map(m => m.seq === frame.seq && !m.request_id ? { ...m, request_id } : m);
      }
      let streamingText = existing.streamingText;
      let streamingThinking = existing.streamingThinking;
      let activeTurnId = existing.activeTurnId;
      let activeTurnRevision = existing.activeTurnRevision;
      let activeTurnStatus = existing.activeTurnStatus;
      let lastFinishedTurn = existing.lastFinishedTurn;
      let finishedAt = existing.finishedAt;
      let resetSwarm = false;
      let activeTools = existing.activeTools;
      let usage = existing.usage;

      let captures = existing.captures;
      if (kind === 'user.message' || kind === 'user_message') {
        if (!foreign && frame.turn_id && frame.seq > existing.appliedSeq && !retired(existing, frame.turn_id)) {
          activeTurnId = frame.turn_id;
          if (typeof payload.revision === 'number') activeTurnRevision = Math.max(activeTurnRevision, payload.revision);
          if (['IDLE', 'QUEUED', 'FAILED'].includes(activeTurnStatus)) activeTurnStatus = 'RUNNING';
        }
        const text = stripEnvelopeHeader(extractText(payload));
        const reply_to = payload.reply_to as ReplyTo | undefined;
        const pending = (request_id && messages.find(m => m.seq === 0 && m.optimistic && m.request_id === request_id)) ||
          messages.find(m => m.seq === 0 && m.optimistic && (!request_id || !m.request_id) && m.role === 'user' &&
            (!m.turnId || !frame.turn_id || m.turnId === frame.turn_id) &&
            m.reply_to?.message_id === reply_to?.message_id && m.content.trim() === text.trim());
        const ids = Array.isArray(payload.attachment_artifact_ids) ? payload.attachment_artifact_ids : [];
        const attachments = artifactsFor(payload) ?? pending?.artifacts ?? (ids.length ? ids.filter(id => typeof id === 'string')
          .map(artifactId => existing.captures?.find(f => f.artifactId === artifactId) ?? { artifactId, filename: artifactId }) : undefined);
        captures = reconcileCaptures(captures, request_id, ids, attachments);
        const priorCount = messages.length;
        // Legacy steers can share a turn request ID; only seq identifies a durable row.
        const echoed = messages.find(m => frame.seq > 0 && m.seq === frame.seq);
        if (echoed && frame.turn_id && !echoed.turnId) {
          messages = messages.map(m => m === echoed ? { ...m, turnId: frame.turn_id } : m);
        }
        if (pending && (text || attachments || echoed)) messages = messages.filter(m => m !== pending);
        if ((text || attachments) && !echoed) {
          const row: ChatMessage = {
            id: `seq-${frame.seq}`,
            seq: frame.seq,
            role: 'user',
            request_id, message_id: String(payload.message_id ?? frame.seq),
            reply_to,
            turnId: frame.turn_id || pending?.turnId,
            artifacts: attachments,
            liveAppend: priorCount === messages.length && frame.seq > existing.appliedSeq,
            content: text,
            createdAt: frame.occurred_at || new Date().toISOString(),
          };
          const next = messages.findIndex(m => m.optimistic || m.seq > row.seq);
          messages = next < 0 ? [...messages, row] : [...messages.slice(0, next), row, ...messages.slice(next)];
        }
      } else if (
        kind === 'assistant.message' ||
        kind === 'assistant_message' ||
        kind === 'bot.message'
      ) {
        const historical = foreign || (frame.seq > 0 && frame.seq <= existing.appliedSeq);
        const text = stripEnvelopeHeader(extractText(payload) || (historical ? '' : streamingText));
        const thinking =
          (typeof payload.thinking === 'string' && payload.thinking) ||
          (typeof payload.reasoning_content === 'string' && payload.reasoning_content) ||
          (!historical && streamingThinking) ||
          undefined;
        const finished = historical ? [] : activeTools.filter(tool => tool.status !== 'running');
        const allArts = artifactsFor(payload, finished);

        if (frame.turn_id && frame.seq > 0) {
          messages = messages.map(m => m.seq === frame.seq && !m.turnId ? { ...m, turnId: frame.turn_id } : m);
        }
        if ((text || allArts || finished.length) && !messages.some((m) => m.seq === frame.seq && frame.seq > 0)) {
          messages = [
            ...messages,
            {
              id: `seq-${frame.seq}`,
              seq: frame.seq,
              role: 'assistant',
              request_id, message_id: String(payload.message_id ?? frame.seq),
              turnId: frame.turn_id || activeTurnId || undefined,
              content: text,
              liveAppend: !historical && frame.seq > existing.appliedSeq,
              thinking,
              createdAt: frame.occurred_at || new Date().toISOString(),
              tools: finished.length ? finished : undefined,
              artifacts: allArts,
            },
          ];
        }
        if (historical) {
          return { threads: { ...state.threads, [tid]: { ...existing, messages, appliedSeq: nextSeq } } };
        }
        streamingText = '';
        streamingThinking = '';
        activeTools = activeTools.filter(tool => tool.status === 'running');
      } else if (kind === 'tool.started' || kind === 'tool_started') {
        const stepId = frame.step_id || String(payload.step_id || `step-${frame.seq}`);
        const toolName = String(payload.tool_name || payload.tool || payload.name || 'generic');
        const args =
          payload.args && typeof payload.args === 'object'
            ? (payload.args as Record<string, unknown>)
            : undefined;
        activeTools = [
          ...activeTools.filter((t) => t.stepId !== stepId),
          {
            stepId, toolName, status: 'running', startedAt: Date.now(), args,
            executionKind: payload.execution_kind === 'CLOUD' || payload.execution_kind === 'LOCAL'
              ? payload.execution_kind : undefined,
          },
        ];
      } else if (kind === 'tool.completed' || kind === 'tool_result' || kind === 'tool.result' || kind === 'tool.finished' || kind === 'tool.failed') {
        const stepId = frame.step_id || String(payload.step_id || '');
        const failed = kind === 'tool.failed' || payload.status === 'FAILED' || payload.is_error === true || Boolean(payload.error);
        const summary =
          typeof payload.summary === 'string'
            ? payload.summary
            : typeof payload.result_summary === 'string'
              ? payload.result_summary
              : undefined;
        const artifacts = toolArtifacts(payload);
        const matched = activeTools.some((t) => t.stepId === stepId);
        if (matched) {
          activeTools = activeTools.map((t) =>
            t.stepId === stepId
              ? {
                  ...t,
                  resultSeq: frame.seq,
                  status: failed ? 'failed' : 'completed',
                  durationMs: t.startedAt ? Math.max(1, Date.now() - t.startedAt) : undefined,
                  summary,
                  artifacts: artifacts ?? t.artifacts,
                }
              : t,
          );
        } else {
          activeTools = [
            ...activeTools,
            {
              resultSeq: frame.seq,
              stepId: stepId || `step-${frame.seq}`,
              toolName: String(payload.tool_name || payload.tool || payload.name || 'generic'),
              status: failed ? 'failed' : 'completed',
              summary,
              artifacts,
            },
          ];
        }
      } else if (startsTurn) {
        if (foreign) {
          streamingText = streamingThinking = '';
          activeTools = [];
          activeTurnRevision = 0;
        }
        resetSwarm = !!existing.activeTurnId && frame.turn_id !== existing.activeTurnId;
        activeTurnId = frame.turn_id || activeTurnId;
        activeTurnStatus = 'RUNNING';
        if (typeof payload.revision === 'number') activeTurnRevision = payload.revision;
      } else if (kind === 'draft.reset') {
        streamingText = streamingThinking = '';
      } else if (kind === 'turn.waiting') {
        activeTurnId = frame.turn_id || activeTurnId;
        activeTurnStatus = 'WAITING';
        if (typeof payload.revision === 'number') activeTurnRevision = payload.revision;
      } else if (kind === 'turn.paused') {
        activeTurnId = frame.turn_id || activeTurnId;
        activeTurnStatus = 'PAUSED';
        if (typeof payload.revision === 'number') activeTurnRevision = payload.revision;
      } else if (
        kind === 'turn.succeeded' ||
        kind === 'turn.completed' ||
        kind === 'turn.done' ||
        kind === 'turn.cancelled' ||
        kind === 'turn.canceled' ||
        failed
      ) {
        resetSwarm = true;
        finishedAt = Date.parse(frame.occurred_at || '') || Date.now();
        const succeeded = ['turn.succeeded', 'turn.completed', 'turn.done'].includes(kind);
        messages = flushTurn(existing, frame.seq, !succeeded, frame.turn_id || activeTurnId || undefined, frame.occurred_at, payload);
        if (payload.usage && typeof payload.usage === 'object') {
          usage = payload.usage as UsageSnapshot;
        }
        streamingText = '';
        streamingThinking = '';
        activeTools = [];
        const id = frame.turn_id || activeTurnId;
        if (id) {
          inboxItems = inboxItems.filter(item => {
            if (succeeded && item.kind !== 'DESKTOP_TAKEOVER') return true;
            if (item.kind === 'UNKNOWN_RECONCILE') return true;
            const owner = item.turn_id || item.payload_json?.turn_id || item.lineage_json?.turn_id;
            return owner ? owner !== id : item.thread_id !== tid;
          });
          if (failed) messages = appendFailure(messages, id, frame.seq, payload.reason);
          const reply = succeeded && (extractText(payload).trim() || messages.slice().reverse().find(
            (m) => m.turnId === id && m.role === 'assistant' && !m.failed && !m.toolOutput && m.content.trim(),
          )?.content.trim());
          lastFinishedTurn = { id, reply: reply || null };
        }
        activeTurnId = null;
        activeTurnStatus = failed ? 'FAILED' : 'IDLE';
      }

      return {
        ...(inboxItems !== state.inboxItems && inboxUpdate(state, inboxItems)),
        unreadByBot: frame.seq > existing.appliedSeq && /^assistant[._]message$/.test(kind) ? threadActivity(state, tid) : state.unreadByBot,
        threads: {
          ...state.threads,
          [tid]: {
            ...existing,
            captures,
            appliedSeq: nextSeq,
            ...(activeTurnId && activeTurnId !== existing.activeTurnId && { turnStartedAt: Date.parse(frame.occurred_at || '') || Date.now() }),
            ...(foreign && startsTurn && { retiredTurns: retire(existing.retiredTurns, existing.activeTurnId),
              deltaTurnId: frame.turn_id, deltaCursor: '0-0', cloudWaking: false, livePhase: undefined }),
            messages,
            streamingText,
            streamingThinking,
            activeTurnId,
            activeTurnRevision,
            activeTurnStatus,
            ...((activeTurnStatus === 'IDLE' || activeTurnStatus === 'FAILED' || activeTools.length > 0) && { cloudWaking: false, livePhase: undefined }),
            finishedAt,
            ...(resetSwarm && { swarmWorkers: [], swarmRunId: undefined }),
            lastFinishedTurn,
            ...(lastFinishedTurn && lastFinishedTurn !== existing.lastFinishedTurn && {
              finishedTurns: [lastFinishedTurn, ...(existing.finishedTurns ?? []).slice(0, 31)],
            }),
            activeTools,
            usage,
          },
        },
      };
    });
  },

  applyPlane2Delta: (threadId, delta) =>
    set((state) => {
      const existing = state.threads[threadId] || createEmptyThreadProjection(threadId);
      const token = delta.kind === 'assistant.text.delta' || delta.kind === 'assistant.thinking.delta';
      const turn = delta.turn_id || existing.activeTurnId || undefined;
      const switched = !!turn && !!existing.activeTurnId && turn !== existing.activeTurnId;
      if ((turn && retired(existing, turn)) || (switched && !token)) return state;
      const cursor = turn === existing.deltaTurnId ? existing.deltaCursor : '0-0';
      if (delta.delta_id && compareCursor(delta.delta_id, cursor) <= 0) return state;
      let usage = existing.usage;
      if (delta.kind === 'turn.usage') {
        const u = (delta.usage || delta.payload) as UsageSnapshot | undefined;
        if (u) usage = u;
      }
      return {
        threads: {
          ...state.threads,
          [threadId]: {
            ...existing,
            deltaCursor: delta.delta_id || cursor,
            deltaTurnId: turn,
            ...(token && turn !== existing.activeTurnId && { turnStartedAt: Date.now() }),
            ...(switched && { retiredTurns: retire(existing.retiredTurns, existing.activeTurnId),
              streamingText: '', streamingThinking: '', activeTools: [], activeTurnRevision: 0,
              cloudWaking: false, livePhase: undefined, swarmWorkers: [], swarmRunId: undefined }),
            ...(token && { activeTurnId: delta.turn_id || existing.activeTurnId, activeTurnStatus: 'RUNNING' as const }),
            ...(delta.kind === 'draft.reset' && { streamingText: '', streamingThinking: '' }),
            usage,
          },
        },
      };
    }),

  applyPlane1Event: (event) =>
    set((state) => {
      const kind = event.kind;
      const p = event.payload || {};

      if (kind === 'bot.progress' && typeof p.bot_id === 'string') {
        const id = p.bot_id;
        const previous = state.progressByBot[id];
        const seq = typeof p.last_reply_seq === 'number' && Number.isSafeInteger(p.last_reply_seq) ? p.last_reply_seq : 0;
        const advance = seq > (state.seenReplySeqByBot[id] ?? 0);
        const newReply = advance && state.bots.some(bot => bot.bot_id === id);
        const detail = p.progress_detail;
        const entry = mergeProgress(previous, {
          progress_detail: detail && typeof detail === 'object' && 'operation' in detail && typeof detail.operation === 'string'
            ? { operation: detail.operation, subject: 'subject' in detail && typeof detail.subject === 'string' ? detail.subject : undefined }
            : undefined,
          ...(advance && { last_reply_seq: seq, last_reply_at: typeof p.last_reply_at === 'string' ? p.last_reply_at : undefined }),
          updated_at: typeof p.updated_at === 'string' && Number.isFinite(Date.parse(p.updated_at))
            ? p.updated_at : event.occurred_at || event.created_at || new Date().toISOString(),
          turn_id: typeof p.turn_id === 'string' ? p.turn_id : undefined,
          status: typeof p.status === 'string' ? p.status : undefined,
          summary: typeof p.summary === 'string' ? p.summary : undefined,
          current_action: typeof p.current_action === 'string' ? p.current_action : undefined,
        }, event.feed_seq);
        if (entry === previous && !advance) return state;
        return {
          ...(advance && { seenReplySeqByBot: { ...state.seenReplySeqByBot, [id]: seq } }),
          ...(newReply && {
            celebrateNonceByBot: { ...state.celebrateNonceByBot, [id]: (state.celebrateNonceByBot[id] ?? 0) + 1 },
            unreadByBot: updateUnread(state, id, true),
          }),
          progressByBot: { ...state.progressByBot, [id]: entry },
          bots: state.bots.map(bot => bot.bot_id === id ? { ...bot, progress_json: entry.value } : bot) };
      }

      if (kind === 'bot.quarantined') {
        botVersion++;
        return { bots: state.bots.map(b => b.bot_id === p.bot_id ? { ...b, lifecycle_status: 'QUARANTINED_UNKNOWN', unresolved_count: Number(p.unknown_steps) } : b) };
      }

      if (kind === 'bot.removed' && typeof p.bot_id === 'string') {
        botVersion++;
        const pinPreferences = state.pinPreferences.filter(id => id !== p.bot_id);
        if (state.pinsCustomized && state.user) writeStorage(`lyon-bruv:pinnedBotIds:${state.user.user_id}`, pinPreferences);
        const bots = state.bots.filter((b) => b.bot_id !== p.bot_id);
        const progressByBot = { ...state.progressByBot };
        delete progressByBot[p.bot_id];
        return { ...botListState(state, bots), progressByBot, pinPreferences, unreadByBot: updateUnread(state, p.bot_id, false) };
      }

      if (kind === 'workspace.status' && typeof p.workspace_id === 'string') {
        const exists = state.workspaces.some((w) => w.workspace_id === p.workspace_id);
        const workspaces = exists
          ? state.workspaces.map((w) =>
              w.workspace_id === p.workspace_id
                ? { ...w, status: typeof p.status === 'string' ? p.status : w.status }
                : w,
            )
          : state.workspaces;
        return workspaceUpdate(state, workspaces);
      }

      if (kind === 'workspace.package.sync' && typeof p.package_id === 'string') {
        const pkgId = p.package_id;
        const status = typeof p.status === 'string' ? p.status : 'SYNCING';
        const error = typeof p.error === 'string' ? p.error : undefined;
        const workspaceId = typeof p.workspace_id === 'string' ? p.workspace_id : undefined;
        const packageSyncMap = {
          ...state.packageSyncMap,
          [pkgId]: { status, error, workspaceId, updatedAt: Date.now() },
        };
        const presets = state.presets.map((pr) =>
          pr.id === pkgId || pr.name === pkgId ? { ...pr, sync_status: status } : pr,
        );
        return { packageSyncMap, presets };
      }

      if (kind === 'inbox.opened' && typeof p.item_id === 'string') {
        if (state.inboxItems.some(i => i.item_id === p.item_id) || state.settledTakeovers.some(i => i.item_id === p.item_id)) return state;
        const item: InboxItem = {
          item_id: p.item_id,
          user_id: typeof p.user_id === 'string' ? p.user_id : state.user?.user_id || '',
          session_id: typeof p.session_id === 'string' ? p.session_id : event.session_id || '',
          thread_id: typeof p.thread_id === 'string' ? p.thread_id : '',
          bot_id: typeof p.bot_id === 'string' ? p.bot_id : undefined,
          kind: String(p.item_kind || p.kind || 'UNKNOWN'),
          hydration: 'pending',
          turn_id: typeof p.turn_id === 'string' ? p.turn_id : undefined,
          priority: typeof p.priority === 'number' ? p.priority : 0,
          title: typeof p.title === 'string' ? p.title : '',
          payload_json:
            p.payload_json && typeof p.payload_json === 'object'
              ? (p.payload_json as Record<string, unknown>)
              : p,
          status: 'OPEN',
          created_at: typeof p.created_at === 'string' ? p.created_at : event.created_at || event.occurred_at || new Date().toISOString(),
          seq: typeof p.seq === 'number' ? p.seq : undefined,
        };
        void hydrateInbox(item);
        return { inboxItems: [item, ...state.inboxItems] };
      }

      if ((kind === 'inbox.resolved' || kind === 'inbox.cancelled' || kind === 'inbox.superseded') && typeof p.item_id === 'string') {
        return closeInbox(state, p.item_id, kind === 'inbox.resolved' ? 'RESOLVED' : 'CANCELLED', typeof p.decision === 'string' ? p.decision : undefined);
      }

      if (kind === 'swarm.updated') {
        const targetTid =
          (typeof p.parent_thread_id === 'string' && p.parent_thread_id) ||
          (typeof p.thread_id === 'string' && p.thread_id) ||
          '';
        if (!targetTid) return state;
        const existing = state.threads[targetTid] || createEmptyThreadProjection(targetTid);
        const turnId = p.parent_turn_id || p.turn_id;
        if (turnId && (turnId === existing.lastFinishedTurn?.id || (existing.activeTurnId && existing.activeTurnId !== turnId))) return state;
        const runId = String(p.run_id || p.swarm_id || turnId || existing.activeTurnId || '');
        if (!runId) return state;
        const workers = Array.isArray(p.workers) || existing.swarmRunId !== runId ? [] : [...existing.swarmWorkers];

        if (Array.isArray(p.workers)) {
          for (const raw of p.workers) {
            if (!raw || typeof raw !== 'object') continue;
            const w = raw as Record<string, unknown>;
            const wid = String(w.worker_id || w.id || '');
            if (!wid) continue;
            const view: SwarmWorkerView = {
              workerId: wid,
              roleDesc: String(w.role_desc || w.role || '协作助手'),
              status: String(w.status || 'RUNNING'),
              summaryText: typeof w.summary_text === 'string' ? w.summary_text : undefined,
              reportArtifactId: typeof w.report_artifact_id === 'string' ? w.report_artifact_id : undefined,
            };
            const idx = workers.findIndex((x) => x.workerId === wid);
            if (idx >= 0) workers[idx] = view;
            else workers.push(view);
          }
        } else if (typeof p.worker_id === 'string') {
          const wid = p.worker_id;
          const status = typeof p.status === 'string' ? p.status : 'RUNNING';
          const summaryText = typeof p.summary_text === 'string' ? p.summary_text : undefined;
          const reportArtifactId = typeof p.report_artifact_id === 'string' ? p.report_artifact_id : undefined;
          const idx = workers.findIndex((x) => x.workerId === wid);
          if (idx >= 0) {
            workers[idx] = { ...workers[idx]!, status, reportArtifactId: reportArtifactId ?? workers[idx]!.reportArtifactId, summaryText: summaryText ?? workers[idx]!.summaryText };
          } else {
            workers.push({
              workerId: wid,
              roleDesc: typeof p.role_desc === 'string' ? p.role_desc : '协作助手',
              status,
              reportArtifactId,
              summaryText,
            });
          }
        }

        return {
          threads: {
            ...state.threads,
            [targetTid]: {
              ...existing,
              swarmRunId: runId, swarmWorkers: workers,
            },
          },
        };
      }

      // Rule 2: Unknown Plane-1 event kinds MUST be ignored gracefully
      return state;
    }),

  reconcileControl: (tid, id, control) => {
    const thread = get().threads[tid];
    if (thread?.activeTurnId !== id) return;
    if (control.status === 'CANCELLED') {
      get().applyPlane2Durable({ thread_id: tid, turn_id: id, kind: 'turn.cancelled', seq: thread.appliedSeq, payload: {} });
    } else if (control.revision && control.revision > thread.activeTurnRevision) {
      set({ threads: { ...get().threads, [tid]: { ...thread, activeTurnRevision: control.revision } } });
    }
  },

  resetSessionState: () => {
    sidebarSync.cancel();
    sidebarSync = sidebarQueue();
    set({
      ...loadPins(''),
      ...preferenceDefaults,
      sessionEpoch: get().sessionEpoch + 1,
      settingsOpen: false, createAssistantOpen: false,
      user: null,
      session: null,
      bots: [], progressByBot: {}, seenReplySeqByBot: {}, celebrateNonceByBot: {}, sidebarSections: [],
      workspacesLoaded: false,
      workspaces: [],
      inboxItems: [], settledTakeovers: [], inboxCursor: undefined, inboxUnavailable: false, inboxFocus: undefined,
      models: [],
      presets: [],
      packages: [],
      packageSyncMap: {},
      memories: [],
      schedulesByBot: {},
      threads: {},
      selectedBotId: null,
      delegation: null,
      drawerOpen: false,
      fullscreenFile: null, fullscreenPreviewVersion: get().fullscreenPreviewVersion + 1,
      drawerTab: 'activity',
      searchOpen: false,
      manageBotId: null,
      marketplaceTarget: undefined,
      marketplaceOpen: false,
      needsYouOpen: false,
    });
  },
}));

function compareCursor(a: string, b: string) {
  if (!/^\d+-\d+$/.test(a) || !/^\d+-\d+$/.test(b)) return a === b ? 0 : 1;
  const [at, ai] = a.split('-').map(BigInt), [bt, bi] = b.split('-').map(BigInt);
  return at === bt ? Number(ai - bi) : Number(at - bt);
}

export function inSession(w: Workspace, session: Session | null) {
  return w.execution_kind === 'CLOUD' && session?.cloud_workspace_id ? w.workspace_id === session.cloud_workspace_id
    : !w.session_id || w.session_id === session?.session_id;
}

function workspaceUpdate(state: AppState, workspaces: Workspace[]) {
  const ready = workspaces.some((w) => w.execution_kind === 'CLOUD' && ['RUNNING', 'AWAKE'].includes(w.status) &&
    inSession(w, state.session));
  if (!ready) return { workspaces };
  const threads = { ...state.threads };
  for (const [id, thread] of Object.entries(threads)) {
    if (thread.cloudWaking) threads[id] = { ...thread, cloudWaking: false, livePhase: 'preparing' };
  }
  return { workspaces, threads };
}

// Keep pre-warming on the send path, never on hydration, navigation or workspace reads.
export async function submitChatTurn(threadId: string, input: Parameters<typeof api.submitTurn>[1], attachments?: ChatArtifactRef[]) {
  const { session, workspaces, threads, appendOptimisticUserMessage } = useAppStore.getState();
  const queued = threads[threadId] && !['IDLE', 'FAILED'].includes(threads[threadId].activeTurnStatus);
  if (queued && input.targetWorkspaceId) throw new Error('Turn already active');
  const requestId = input.requestId ?? uuidv7();
  appendOptimisticUserMessage(threadId, input.text, undefined, attachments, input.reply_to, { id: requestId, preserveTurn: !!queued });
  const pending = useAppStore.getState().threads[threadId].messages.at(-1);
  const cloud = workspaces.find((w) => w.execution_kind === 'CLOUD' && w.status !== 'DELETED' &&
    inSession(w, session));
  if (!queued && cloud && ['SLEEPING', 'OFFLINE', 'CREATING', 'WAKING'].includes(cloud.status) && needsCloudComputer(input.text)) {
    const alreadyWaking = Object.values(useAppStore.getState().threads).some((thread) => thread.cloudWaking);
    useAppStore.setState(({ threads }) => ({ threads: {
      ...threads, [threadId]: { ...threads[threadId], cloudWaking: true },
    } }));
    if (!alreadyWaking && ['SLEEPING', 'OFFLINE'].includes(cloud.status)) {
      void api.wakeCloudComputer(session?.session_id).then((workspace) => {
        const state = useAppStore.getState();
        if (state.session !== session) return;
        state.setWorkspaces(state.workspaces.map((w) => w.workspace_id === cloud.workspace_id ? workspace : w));
      }).catch(() => {
        // The turn can still execute via the server's tool-triggered wake.
        const state = useAppStore.getState();
        if (state.session !== session) return;
        const threads = { ...state.threads };
        for (const [id, thread] of Object.entries(threads)) {
          if (thread.cloudWaking) threads[id] = { ...thread, cloudWaking: false };
        }
        useAppStore.setState({ threads });
      });
    }
  }
  try {
    const receipt = await api.submitTurn(threadId, { ...input, requestId, executionHint: 'CLOUD' });
    useAppStore.setState(state => {
      const thread = state.threads[threadId];
      if (!thread || state.session !== session || !receipt?.turn_id || !pending || !thread.messages.includes(pending) ||
        thread.finishedTurns?.some(t => t.id === receipt.turn_id)) return state;
      return { threads: { ...state.threads, [threadId]: { ...thread,
        activeTurnId: queued ? thread.activeTurnId : thread.activeTurnId || receipt.turn_id,
        messages: thread.messages.map(m => m === pending ? { ...m, turnId: receipt.turn_id } : m),
      } } };
    });
    return receipt;
  } catch (error) {
    useAppStore.setState(({ threads }) => {
      const thread = threads[threadId];
      if (!thread || !pending || !thread.messages.includes(pending)) return {};
      const current = !queued && thread.activeTurnStatus === 'QUEUED';
      return { threads: { ...threads, [threadId]: {
        ...thread, messages: thread.messages.filter(m => m !== pending),
        ...(current && { activeTurnStatus: 'FAILED' as const, cloudWaking: false, livePhase: undefined }),
      } } };
    });
    throw error;
  }
}

export function setReplyTarget(threadId: string, replyTarget?: ReplyTarget) {
  useAppStore.setState(({ threads }) => {
    const thread = threads[threadId];
    if (!thread || (replyTarget && replyTarget.threadId !== threadId)) return {};
    return { threads: { ...threads, [threadId]: { ...thread, replyTarget } } };
  });
}

function commitReaction(message: ChatMessage, reaction: Reaction): ChatMessage {
  const reactions = (message.reactions ?? []).filter(r => r.user_id !== reaction.user_id || r.emoji !== reaction.emoji);
  if (reaction.active) reactions.push(reaction);
  const pendingReactions = { ...message.pendingReactions };
  if (pendingReactions[reaction.emoji]?.user_id === reaction.user_id) delete pendingReactions[reaction.emoji];
  return { ...message, reactions, pendingReactions };
}

export function visibleReactions(message: ChatMessage) {
  return Object.values(message.pendingReactions ?? {}).reduce(commitReaction, message).reactions?.filter(r => r.active) ?? [];
}

export async function toggleReaction(tid: string, message_id: string, emoji: string) {
  const state = useAppStore.getState();
  const user_id = state.user?.user_id;
  const message = state.threads[tid]?.messages.find(m => m.message_id === message_id);
  if (!user_id || !message || message.pendingReactions?.[emoji]) return;
  const pending = { message_id, emoji, user_id, active: !message.reactions?.some(r => r.active && r.emoji === emoji && r.user_id === user_id) };
  function update(change: (m: ChatMessage) => ChatMessage) {
    useAppStore.setState(({ threads, sessionEpoch }) => {
      const thread = threads[tid];
      if (!thread || sessionEpoch !== state.sessionEpoch) return {};
      const messages = thread.messages.map(m => m.message_id === message_id ? change(m) : m);
      return { threads: { ...threads, [tid]: { ...thread, messages } } };
    });
  }
  update(m => ({ ...m, pendingReactions: { ...m.pendingReactions, [emoji]: pending } }));
  try {
    const result = await api.toggleMessageReaction(tid, message_id, emoji);
    if (result.message_id !== message_id || result.user_id !== user_id || result.emoji !== emoji) throw new Error('Invalid reaction');
    update(m => m.pendingReactions?.[emoji] === pending ? commitReaction(m, result) : m);
  } catch (error) {
    update(m => {
      if (m.pendingReactions?.[emoji] !== pending) return m;
      const pendingReactions = { ...m.pendingReactions };
      delete pendingReactions[emoji];
      return { ...m, pendingReactions };
    });
    throw error;
  }
}
