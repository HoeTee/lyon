export interface APIErrorBody {
  preferences?: Preferences;
  code: string;
  message: string;
  trace_id?: string;
  field?: string;
}

export interface CapabilitiesResp {
  api_major: number;
  contract_version: string;
  runtime_version?: string;
  features: {
    cloud_desktop?: boolean;
    message_request_id?: boolean;
    reply_to?: boolean;
    message_reactions?: boolean;
    speech_provider_patch?: boolean;
    speech_provider_test?: boolean;
    voice_call_v2?: boolean;
    cookie_auth?: boolean;
    session_delete?: boolean;
    peer_bots?: boolean;
    bot_templates?: boolean;
    swarm?: boolean;
    cloud?: boolean;
    local?: boolean;
    inbox?: boolean;
    memories?: boolean;
    schedules?: boolean;
    history?: boolean;
    turn_options?: boolean;
    voice_mode?: boolean;
    realtime_ws?: boolean;
    [key: string]: boolean | undefined;
  };
  routing?: {
    default_model?: string;
    vision?: string;
    web_search?: string;
  };
  budgets?: {
    max_steps?: number;
    max_tool_calls?: number;
  };
  streams?: {
    user_feed?: boolean;
    delta_resume?: boolean;
    usage_counters?: number;
  };
}

export interface AuthMethodItem {
  id: 'password' | 'register' | 'github' | 'google' | 'oidc' | string;
  label: string;
  flow: 'password' | 'device' | 'oauth_poll' | string;
  enabled: boolean;
}

export interface AuthMethodsResp {
  allow_register: boolean;
  cookie_auth?: boolean;
  methods: AuthMethodItem[];
}

export interface UserProfile {
  user_id: string;
  admin?: boolean;
  is_admin?: boolean;
  username: string;
  display_name?: string;
  email?: string;
  role: string;
  status?: string;
  identities?: Array<{ provider: string; username?: string; email?: string }>;
}

export interface AuthLoginResp {
  token_id?: string;
  token?: string;
  expires_at?: string;
  user: UserProfile;
}

export interface Session {
  session_id: string;
  user_id: string;
  default_workspace_id?: string;
  cloud_workspace_id?: string;
  status: string;
  last_feed_seq: number;
  created_at: string;
}

export interface Workspace {
  workspace_id: string;
  user_id: string;
  session_id?: string;
  execution_kind: 'LOCAL' | 'CLOUD' | string;
  provisioner: string;
  status: 'CREATING' | 'RUNNING' | 'DRAINING' | 'SLEEPING' | 'OFFLINE' | 'DELETED' | string;
  local_root_hint?: string;
  os_arch?: string;
  policy_profile?: string;
  last_seen_at?: string;
  created_at: string;
}

export interface AccountSkill {
  skill_id: string;
  name: string;
  description?: string;
  summary?: string;
  source?: string;
  owner_user_id?: string;
  package_id?: string;
  status?: string;
  enabled?: boolean;
}

export interface SidebarPreferences {
  revision: number;
  sections: { id: string; name: string; bot_ids: string[]; collapsed?: boolean }[];
  pinned_bot_ids: string[];
}

export interface Preferences {
  sidebar?: SidebarPreferences;
  timezone: string;
  accent: string;
  language: 'auto' | 'zh-CN' | 'en-US';
  spell_check: boolean;
}

export interface UsageGroup {
  source?: 'you' | 'routines' | 'bot';
  bot_id?: string;
  display_name?: string;
  tokens: number;
  turns: number;
}

export interface AccountUsage {
  window_start: string;
  window_end: string;
  total_tokens: number;
  input_tokens: number;
  output_tokens: number;
  turns: number;
  by_source: UsageGroup[];
  by_bot: UsageGroup[];
  daily: Array<{ date: string; you_tokens: number; routines_tokens: number; bot_tokens: number; total_tokens: number }>;
}

export type ToolRule = 'ASK' | 'ALLOW' | 'DENY';
export interface McpBindingUpdate {
  enabled: boolean;
  placement_override?: string;
  disabled_tools?: string[];
  tool_permissions: Record<string, ToolRule>;
}
export interface McpBinding extends Omit<McpBindingUpdate, 'tool_permissions'> {
  bot_id: string;
  server_id: string;
  tool_permissions_json?: Record<string, ToolRule>;
}

export interface McpServer {
  has_credentials?: boolean;
  auth_hint?: string;
  secret_hint?: string;
  secret_ref?: string;
  has_secret?: boolean;
  tools?: Array<{ tool_name: string }>;
  server_id: string;
  name: string;
  display_name?: string;
  package_id?: string;
  enabled?: boolean;
}

export interface BotTemplateCategory { id: string; label: string; count?: number }
export interface BotTemplateSummary {
  id: string;
  slug: string;
  display_name: string;
  author: string;
  author_badge?: string;
  category: string;
  teams?: string[];
  featured: boolean;
  avatar_shape?: string;
  avatar_color?: string;
  accent_tint?: string;
  description: string;
  required_apps?: string[];
  updated_at?: string;
  version?: string;
}
export interface BotTemplateDetail extends BotTemplateSummary {
  instructions: string;
  seed_memories?: string[];
  playbooks?: { name?: string; instructions?: string }[];
  routines?: { name?: string; cron?: string; timezone?: string; prompt?: string }[];
  guardrails_note?: string;
}
export interface BotDuplicateReq { request_id: string; display_name?: string }
export interface BotTemplateInstallReq extends BotDuplicateReq { enable_routines?: boolean }
export interface BotCreationBot {
  id: string;
  display_name: string;
  main_thread_id?: string;
  instructions?: string;
  avatar_shape?: string;
  avatar_color?: string;
  accent_tint?: string;
  model?: string;
  reasoning_effort?: string;
}
export interface BotCreationResp { bot: BotCreationBot; thread_id: string }
export interface BotTemplateInstallResp extends BotCreationResp {
  missing_apps: string[];
  installed_skills: string[];
  created_routines: number;
}

export interface BotProfile {
  description?: string;
  shape?: string;
  hue_id?: string;
  model?: string;
  reasoning_effort?: string;
  instructions?: string;
  system_prompt?: string;
  display_name?: string;
  [key: string]: unknown;
}

export interface BotProgress {
  progress_detail?: { operation: string; subject?: string };
  last_reply_seq?: number;
  last_reply_at?: string;
  turn_id?: string;
  status?: string;
  summary?: string;
  current_action?: string;
  updated_at?: string;
  [key: string]: unknown;
}

export interface PointContext {
  selection_mode: 'snap' | 'rectangle';
  app_name: string;
  window_title?: string;
  control_type?: string;
  control_name?: string;
  accessible_text?: string;
}

export interface Bot {
  unresolved_count?: number;
  bot_id: string;
  user_id: string;
  session_id: string;
  thread_id: string;
  main_thread_id: string;
  slug: string;
  is_primary: boolean;
  hidden: boolean;
  lifecycle_status: string;
  profile_json?: BotProfile | null;
  progress_json?: BotProgress | null;
  budget_micros?: number | null;
  created_at: string;
}

export interface CreateSessionResp {
  session_id: string;
  bot_id: string;
  thread_id: string;
  workspace_id?: string;
  session: Session;
  bot: Bot;
  workspace?: Workspace;
}

export interface UsageSnapshot {
  prompt_tokens?: number;
  cached_tokens?: number;
  completion_tokens?: number;
  reasoning_tokens?: number;
  total_tokens?: number;
}

export type ArtifactKind = 'all' | 'media' | 'files';

export interface ArtifactRecord {
  point_context?: PointContext;
  source?: string;
  artifact_id: string;
  filename?: string;
  mime_type?: string;
  size_bytes?: number;
  kind?: Exclude<ArtifactKind, 'all'>;
}

export interface ThreadArtifact extends ArtifactRecord {
  origin: string;
  seq: number;
  turn_id: string;
  created_at: string;
}

export interface ThreadArtifactsPage {
  thread_id: string;
  items: ThreadArtifact[];
  has_more: boolean;
  next_before_seq?: number;
}

export interface PeerMarker {
  kind: 'message_to_bot' | 'message_from_bot';
  peer_bot_id?: string;
  peer_slug?: string;
  peer_display_name?: string;
  delivery_id?: string;
}

export interface ReplyTo { message_id: string; excerpt: string }
export interface Reaction { message_id: string; emoji: string; user_id: string; active: boolean }

export interface HistoryMessage extends Partial<PeerMarker> {
  attachment_artifact_ids?: string[];
  client_request_id?: string;
  request_id?: string;
  message_id?: string;
  reply_to?: ReplyTo;
  reactions?: Reaction[];
  private?: boolean;
  subtype?: string;
  seq: number;
  role: 'user' | 'assistant' | 'bot' | string;
  content: string;
  created_at?: string;
  occurred_at?: string;
  turn_id?: string;
  bot_id?: string;
  failed?: boolean;
  artifacts?: ArtifactRecord[];
}

export interface HistoryResp {
  thread_id: string;
  items: HistoryMessage[];
  next_before_seq: number;
}

export interface ThreadSnapshotResp {
  messages?: HistoryMessage[];
  thread_id: string;
  session_id: string;
  applied_seq: number;
  last_seq: number;
  turn_id?: string;
  revision?: number;
  status: string;
  turn_status?: string;
  lifecycle_status?: string;
  blocked_unknown?: boolean;
  delta_cursor: string;
  snapshot?: Record<string, unknown>;
}

export interface CreateTurnResp {
  turn_id: string;
  thread_id: string;
  status: string;
  cursor: number;
}

export interface ControlTurnResp {
  turn_id: string;
  thread_id: string;
  kind: string;
  status: string;
  revision: number;
  serial: number;
}

export interface InboxItem {
  seq?: number;
  decision?: string;
  item_kind?: string;
  turn_id?: string;
  hydration?: 'pending' | 'failed';
  item_id: string;
  user_id: string;
  session_id: string;
  thread_id: string;
  bot_id?: string;
  kind:
    | 'DESKTOP_TAKEOVER'
    | 'APPROVAL'
    | 'QUESTION'
    | 'MCP_TRUST'
    | 'UNKNOWN_RECONCILE'
    | 'BOT_ESCALATION'
    | 'BOT_CREATE_PROPOSAL'
    | 'ROUTINE_CREATE_PROPOSAL'
    | 'SKILL_CREATE_PROPOSAL'
    | string;
  priority: number;
  title: string;
  payload_json?: Record<string, unknown>;
  lineage_json?: Record<string, unknown>;
  status: 'OPEN' | 'RESOLVED' | 'CANCELLED' | string;
  resolved_by?: string;
  created_at: string;
  resolved_at?: string;
}

export interface UserMemory {
  kind?: 'FACT' | 'RULE';
  memory_id: string;
  user_id: string;
  scope: 'USER' | 'BOT' | string;
  bot_id?: string;
  key: string;
  content: string;
  revision: number;
  created_at: string;
  updated_at: string;
}

export interface RoutineSchedule {
  routine_id: string;
  user_id: string;
  bot_id: string;
  cron_expr: string;
  timezone: string;
  execution_hint: string;
  prompt: string;
  enabled: boolean;
  next_fire_at: string;
  last_fire_at?: string;
  revision: number;
  created_at: string;
}

export interface ModelInfo {
  id: string;
  provider: string;
  display_name?: string;
  provider_name?: string;
  is_default?: boolean;
  context_window?: number;
}

export interface ProviderPreset {
  id: string;
  name: string;
  base_url: string;
  api_type?: string;
  default_models?: string[];
  docs_url?: string;
}

export interface LLMProvider {
  provider_id: string;
  slug: string;
  name: string;
  preset?: string;
  scope: string;
  base_url: string;
  api_type: string;
  key_hint?: string;
  enabled: boolean;
}

export interface ProbeProviderResp {
  ok: boolean;
  method?: string;
  latency_ms?: number;
  discovered_models?: string[];
  error?: string;
  note?: string;
}

export interface UserWebhook {
  webhook_id: string;
  channel: string;
  url: string;
  secret_ref?: string;
  enabled: boolean;
}

export interface OAuthPollResp {
  status: 'pending' | 'completed' | 'failed';
  token?: string;
  user?: UserProfile;
}

export interface MarketPreset {
  id: string;
  name: string;
  display_name?: string;
  kind: 'SKILL_PACK' | 'TOOL_PACK' | string;
  description?: string;
  source_ref?: string;
  version?: string;
  tags?: string[];
  featured?: boolean;
  builtin?: boolean;
  installed: boolean;
  installed_version?: string;
  skill_count?: number;
  sync_status?: string;
}

export interface WorkspacePackageSync {
  workspace_id: string;
  user_id: string;
  package_id: string;
  status: 'PENDING' | 'SYNCING' | 'SYNCED' | 'FAILED' | string;
  last_error?: string;
  updated_at: string;
}

export interface InstalledPackage {
  package_id: string;
  kind: string;
  scope: string;
  display_name: string;
  source_ref: string;
  version: string;
  skill_count: number;
  created_at: string;
  updated_at: string;
  workspace_syncs?: WorkspacePackageSync[];
}

export interface FSTreeEntry {
  name: string;
  path: string;
  is_dir?: boolean;
  type?: 'file' | 'dir' | string;
  size?: number;
}

export interface FSReadResp {
  path: string;
  content: string;
  etag?: string;
  size?: number;
  truncated?: boolean;
}

export interface PresignUploadResp {
  artifact_id: string;
  oss_key: string;
  upload_url: string;
  method: string;
  expires_in_seconds: number;
}

export interface LocalPairResp {
  workspace_id: string;
  tunnel_endpoint: string;
  pair_token: string;
  expires_in_seconds: number;
}

export interface Plane1Event {
  user_id?: string;
  feed_seq: number;
  kind: string;
  payload: Record<string, unknown>;
  created_at?: string;
  occurred_at?: string;
  session_id?: string;
}

export interface Plane2DurableFrame {
  seq: number;
  thread_id: string;
  turn_id?: string;
  run_id?: string;
  step_id?: string;
  kind: string;
  payload: Record<string, unknown>;
  occurred_at?: string;
}

export interface Plane2DeltaFrame {
  delta_id?: string;
  turn_id?: string;
  step_id?: string;
  kind: string;
  payload?: Record<string, unknown>;
  text?: string;
  content?: string;
  usage?: UsageSnapshot;
}

export interface ResyncFrame {
  reason: string;
  snapshot_url: string;
}

export interface SpeechModel {
  id: string;
  name: string;
  kind: 'stt' | 'tts';
  engine: string;
  quality: string;
  size_bytes: number;
  languages: string[];
  description: string;
  status: 'not_downloaded' | 'downloading' | 'ready' | 'in_use' | 'error';
  progress: number;
  downloaded_bytes: number;
  error?: string;
  local_endpoint_ready: boolean;
  active: boolean;
}

export interface SpeechCatalog {
  local_sidecar?: SpeechCapabilities['local_sidecar'];
  stt?: SpeechLeg;
  tts?: SpeechLeg;
  models: SpeechModel[];
  active_stt_id: string;
  active_tts_id: string;
  language: string;
  local_endpoint_ready: boolean;
  local_endpoint_error?: string;
}

interface SpeechConfig {
  preset?: '' | 'custom' | 'qwen_realtime' | 'glm_realtime' | 'openai_realtime';
  name: string;
  protocol: 'openai_compatible' | 'volcengine_doubao' | 'cliproxy_relay' | 'realtime_ws';
  realtime_model?: string;
  app_id?: string;
  resource_id?: string;
  asr_resource_id?: string;
  tts_resource_id?: string;
  cluster?: string;
  stt_model?: string;
  tts_model?: string;
  voice?: string;
}

export interface SpeechProviderTestResult {
  ok: boolean;
  latency_ms: number;
  protocol?: string;
  model?: string;
  detail?: string;
  error?: string;
}

export interface SpeechProvider extends SpeechConfig {
  id: string;
  base_url: string;
  is_default: boolean;
  has_secret: boolean;
  secret_hint: string;
  created_at: string;
}

export interface CreateSpeechProvider extends SpeechConfig {
  base_url?: string;
  is_default?: boolean;
  api_key?: string;
  access_token?: string;
}

export type SpeechProviderPatch = Partial<Omit<CreateSpeechProvider, 'protocol' | 'resource_id' | 'cluster'>>;

export interface AudioRoute {
  providerId?: string;
  speechProviderId?: string;
  mode?: 'local' | 'cloud' | 'dedicated' | 'llm';
  signal?: AbortSignal;
}

export interface AudioVoice {
  id: string;
  name: string;
  gender?: string;
  language?: string;
  speaker_id?: number;
  description?: string;
}

export interface SpeechLeg {
  ready: boolean;
  effective_engine: 'local' | 'dedicated' | 'llm' | 'none';
  active_provider_id: string;
  provider_name: string;
  active_model_id: string;
  reason: string;
}

export interface SpeechCapabilities {
  realtime?: { ready: boolean; provider_id: string; provider_name: string; model: string; voice: string; ws_path: string };
  stt: SpeechLeg;
  tts: SpeechLeg & { voices: AudioVoice[]; default_voice: string };
  local_sidecar: {
    configured: boolean;
    reachable: boolean;
    provider_device: string;
    models: Record<string, { installed: boolean; loadable: boolean; execution_provider: string; loaded_generation: string }>;
  };
}

export interface VoiceUtterance {
  request_id?: string;
  message_id?: string;
  id: string;
  role: 'user' | 'assistant';
  text: string;
  interrupted?: boolean;
  played_ms?: number;
  offset_ms?: number;
}

export interface VoiceCall {
  request_id?: string;
  utterances?: VoiceUtterance[];
  feedback_comment?: string;
  title_status?: 'pending' | 'ready' | 'failed';
  revision?: number;
  job_turn_ids?: string[];
  call_id: string;
  thread_id: string;
  bot_id: string;
  started_at: string;
  ended_at: string | null;
  duration_sec: number;
  status: string;
  title: string;
  summary: string;
  turn_ids: string[];
  feedback: '' | 'up' | 'down';
}

export interface BotBundleView {
  inherited?: boolean;
  placement_override?: string;
  tool_permissions_json?: Record<string, ToolRule>;
  tool_permissions?: Record<string, ToolRule>;
  id: string;
  kind: 'package' | 'skill' | 'mcp' | 'reference' | 'document';
  display_name: string;
  description: string;
  version: string;
  isolated: boolean;
  tools_count: number;
  tool_names?: string[];
  enabled: boolean;
  mode: 'ATTACHED' | 'PINNED_ALWAYS' | 'DISABLED';
  disabled_tools?: string[];
  updated_at?: string;
}

export type BotBundleUpdate = Pick<BotBundleView, 'enabled'> & Partial<Pick<BotBundleView, 'mode' | 'disabled_tools'>>;

export interface BotBundles {
  bot_id: string;
  mounted: BotBundleView[];
  available: BotBundleView[];
  bundle?: BotBundleView;
}
