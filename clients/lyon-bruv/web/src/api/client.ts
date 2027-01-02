import { uuidv7 } from './uuidv7';
import type { AudioVoice, PointContext, SpeechCapabilities, VoiceCall } from './types';
import type {
  APIErrorBody,
  AccountUsage, Preferences, SidebarPreferences, McpBinding, McpBindingUpdate,
  AccountSkill, McpServer, AudioRoute, BotBundles, BotBundleUpdate, CreateSpeechProvider, SpeechCatalog, SpeechModel, SpeechProvider,
  AuthLoginResp,
  AuthMethodsResp,
  Bot,
  BotProfile,
  BotTemplateCategory, BotTemplateSummary, BotTemplateDetail, BotTemplateInstallReq,
  BotTemplateInstallResp, BotDuplicateReq, BotCreationResp,
  CapabilitiesResp,
  ControlTurnResp,
  CreateSessionResp,
  CreateTurnResp,
  FSReadResp,
  FSTreeEntry,
  HistoryResp, Reaction, ReplyTo, SpeechProviderPatch, SpeechProviderTestResult,
  ArtifactKind,
  ThreadArtifactsPage,
  InboxItem,
  InstalledPackage,
  LLMProvider,
  LocalPairResp,
  MarketPreset,
  ModelInfo,
  OAuthPollResp,
  PresignUploadResp,
  ProbeProviderResp,
  ProviderPreset,
  RoutineSchedule,
  Session,
  ThreadSnapshotResp,
  UserMemory,
  UserProfile,
  UserWebhook,
  Workspace,
} from './types';

export class APIError extends Error {
  readonly preferences?: Preferences;
  readonly status: number;
  readonly code: string;
  readonly traceId?: string;
  readonly field?: string;

  constructor(status: number, body: Partial<APIErrorBody>, fallbackMessage?: string) {
    super(body.message || fallbackMessage || `HTTP ${status}`);
    this.name = 'APIError';
    this.preferences = body.preferences;
    this.status = status;
    this.code = body.code || (status === 401 ? 'UNAUTHORIZED' : 'HTTP_ERROR');
    this.traceId = body.trace_id;
    this.field = body.field;
  }
}

export interface ClientConfig {
  baseUrl?: string;
  bearerToken?: string;
}

export class LyonClient {
  private baseUrl: string;
  private bearerToken: string | null;
  private capabilities: CapabilitiesResp | null = null;
  private cookieAuthSupported = false;

  constructor(config: ClientConfig = {}) {
    this.baseUrl = (config.baseUrl || '').replace(/\/+$/, '');
    this.bearerToken = config.bearerToken || null;
  }

  setBaseUrl(url: string): void {
    this.baseUrl = url.replace(/\/+$/, '');
  }

  getBaseUrl(): string {
    return this.baseUrl;
  }

  setBearerToken(token: string | null): void {
    this.bearerToken = token;
  }

  getBearerToken(): string | null {
    return this.bearerToken;
  }

  getCachedCapabilities(): CapabilitiesResp | null {
    return this.capabilities;
  }

  buildUrl(path: string): string {
    return `${this.baseUrl}${path}`;
  }

  buildAuthHeaders(extra?: Record<string, string>): Record<string, string> {
    const headers: Record<string, string> = { ...extra };
    if (this.bearerToken) {
      headers['Authorization'] = `Bearer ${this.bearerToken}`;
    }
    return headers;
  }

  private async request<T>(
    method: string,
    path: string,
    options?: {
      body?: unknown;
      ifMatch?: string;
      onETag?: (etag: string) => void;
      formData?: FormData;
      signal?: AbortSignal;
      keepalive?: boolean;
    },
  ): Promise<T> {
    const headers = this.buildAuthHeaders();
    if (options?.ifMatch) headers['If-Match'] = options.ifMatch;
    let payload: BodyInit | undefined;

    if (options?.formData) {
      payload = options.formData;
    } else if (options?.body !== undefined) {
      headers['Content-Type'] = 'application/json';
      payload = JSON.stringify(options.body);
    }

    const res = await fetch(this.buildUrl(path), {
      method,
      headers,
      body: payload,
      credentials: 'include',
      signal: options?.signal,
      keepalive: options?.keepalive,
    });

    if (res.status === 204) {
      return undefined as T;
    }

    const text = await res.text();
    let parsed: unknown = null;
    if (text) {
      try {
        parsed = JSON.parse(text);
      } catch {
        parsed = null;
      }
    }

    if (!res.ok) {
      const errBody = (parsed && typeof parsed === 'object' ? parsed : {}) as Partial<APIErrorBody>;
      throw new APIError(res.status, errBody, text || res.statusText);
    }

    options?.onETag?.(res.headers.get('ETag') || '');
    return parsed as T;
  }

  // ---- Capabilities & Auth ----

  async getCapabilities(signal?: AbortSignal): Promise<CapabilitiesResp> {
    const caps = await this.request<CapabilitiesResp>('GET', '/v1/capabilities', { signal });
    this.capabilities = caps;
    return caps;
  }

  async getAuthMethods(): Promise<AuthMethodsResp> {
    const res = await this.request<AuthMethodsResp>('GET', '/v1/auth/methods');
    if (typeof res.cookie_auth === 'boolean') {
      this.cookieAuthSupported = res.cookie_auth;
    }
    return res;
  }

  async login(input: { username: string; password: string; device_name?: string }): Promise<AuthLoginResp> {
    const useCookieOnly =
      (this.cookieAuthSupported || Boolean(this.capabilities?.features?.cookie_auth)) && !this.bearerToken;
    const body: Record<string, unknown> = {
      username: input.username,
      password: input.password,
      device_name: input.device_name || 'Lyon Bruv Web',
    };
    if (useCookieOnly) {
      body.cookie_only = true;
    }
    return this.request<AuthLoginResp>('POST', '/v1/auth/login', { body });
  }

  async register(input: {
    username: string;
    password: string;
    display_name?: string;
    email?: string;
    invite_code?: string;
  }): Promise<AuthLoginResp> {
    const useCookieOnly =
      (this.cookieAuthSupported || Boolean(this.capabilities?.features?.cookie_auth)) && !this.bearerToken;
    const body: Record<string, unknown> = {
      username: input.username,
      password: input.password,
      display_name: input.display_name || undefined,
      email: input.email || undefined,
      invite_code: input.invite_code || undefined,
      device_name: 'Lyon Bruv Web',
    };
    if (useCookieOnly) {
      body.cookie_only = true;
    }
    return this.request<AuthLoginResp>('POST', '/v1/auth/register', { body });
  }

  async getMe(): Promise<UserProfile> {
    return this.request<UserProfile>('GET', '/v1/auth/me');
  }

  async logout(): Promise<void> {
    const pending = this.request<void>('POST', '/v1/auth/logout');
    this.bearerToken = null;
    await pending;
  }

  async startOAuth(
    provider: string,
    deviceName = 'web',
  ): Promise<{ auth_url?: string; authorize_url?: string; state?: string }> {
    return this.request('POST', `/v1/auth/oauth/${encodeURIComponent(provider)}/start`, {
      body: { device_name: deviceName },
    });
  }

  async pollOAuth(state: string): Promise<OAuthPollResp> {
    return this.request<OAuthPollResp>('GET', `/v1/auth/oauth-poll/${encodeURIComponent(state)}`);
  }

  // ---- Sessions & Assistants ----

  async listSessions(): Promise<Session[]> {
    const res = await this.request<{ sessions: Session[] }>('GET', '/v1/sessions');
    return res.sessions || [];
  }

  /**
   * Web client ALWAYS creates new sessions with explicit `execution_kind: "CLOUD"`
   * so browser users never inherit TUI's LOCAL default.
   */
  async createSession(opts?: { wake_cloud?: boolean; instructions?: string }): Promise<CreateSessionResp> {
    return this.request<CreateSessionResp>('POST', '/v1/sessions', {
      body: {
        request_id: uuidv7(),
        execution_kind: 'CLOUD',
        wake_cloud: opts?.wake_cloud ?? false,
        instructions: opts?.instructions || undefined,
      },
    });
  }

  listBotTemplates(params: { category?: string; q?: string; featured?: boolean } = {}) {
    const query = new URLSearchParams();
    for (const [key, value] of Object.entries(params)) if (value !== undefined) query.set(key, String(value));
    return this.request<{ templates: BotTemplateSummary[]; categories: BotTemplateCategory[] }>(
      'GET', `/v1/bot-templates${query.size ? `?${query}` : ''}`);
  }

  getBotTemplate(id: string) {
    return this.request<BotTemplateDetail>('GET', `/v1/bot-templates/${encodeURIComponent(id)}`);
  }

  installBotTemplate(id: string, body: BotTemplateInstallReq) {
    return this.request<BotTemplateInstallResp>('POST', `/v1/bot-templates/${encodeURIComponent(id)}/install`, { body });
  }

  duplicateBot(botId: string, body: BotDuplicateReq = { request_id: uuidv7() }) {
    return this.request<BotCreationResp>('POST', `/v1/bots/${encodeURIComponent(botId)}/duplicate`, { body });
  }

  async listBots({ includeHidden = false } = {}): Promise<Bot[]> {
    const res = await this.request<{ bots: Bot[] }>('GET', includeHidden ? '/v1/bots?include_hidden=true' : '/v1/bots');
    return res.bots || [];
  }

  async createBot(input: { slug: string; profile_json?: BotProfile; instructions?: string; model?: string }): Promise<Bot> {
    return this.request<Bot>('POST', '/v1/bots', {
      body: {
        request_id: uuidv7(),
        slug: input.slug,
        profile_json: input.profile_json,
        instructions: input.instructions || undefined,
        model: input.model || undefined,
      },
    });
  }

  async botRevision(id: string) {
    let etag = '';
    const bot = await this.request<Bot>('GET', `/v1/bots/${encodeURIComponent(id)}`, { onETag: value => { etag = value; } });
    return { bot, etag };
  }

  async patchBot(
    botId: string,
    patch: { profile_json?: BotProfile; instructions?: string; model?: string; reasoning_effort?: string; hidden?: boolean },
    ifMatch?: string,
  ): Promise<Bot> {
    return this.request<Bot>('PATCH', `/v1/bots/${encodeURIComponent(botId)}`, {
      body: patch, ifMatch,
    });
  }

  async deleteBot(botId: string) {
    return this.request<{ lifecycle_status: string; unresolved_count: number }>('DELETE', `/v1/bots/${encodeURIComponent(botId)}`);
  }

  // ---- Conversations & Turns ----

  async listThreadArtifacts(
    threadId: string,
    opts: { kind?: ArtifactKind; q?: string; limit?: number; beforeSeq?: number } = {},
  ): Promise<ThreadArtifactsPage> {
    const query = new URLSearchParams();
    if (opts.kind) query.set('kind', opts.kind);
    if (opts.q) query.set('q', opts.q);
    if (opts.limit !== undefined) query.set('limit', String(opts.limit));
    if (opts.beforeSeq !== undefined) query.set('before_seq', String(opts.beforeSeq));
    const suffix = query.size ? `?${query}` : '';
    return this.request('GET', `/v1/threads/${encodeURIComponent(threadId)}/artifacts${suffix}`);
  }

  async getThreadHistory(
    threadId: string,
    opts?: { beforeSeq?: number; limit?: number },
  ): Promise<HistoryResp> {
    const qs = new URLSearchParams();
    if (opts?.beforeSeq) qs.set('before_seq', String(opts.beforeSeq));
    if (opts?.limit) qs.set('limit', String(opts.limit));
    const suffix = qs.toString() ? `?${qs.toString()}` : '';
    return this.request<HistoryResp>('GET', `/v1/threads/${encodeURIComponent(threadId)}/history${suffix}`);
  }

  async getThreadSnapshot(threadId: string): Promise<ThreadSnapshotResp> {
    return this.request<ThreadSnapshotResp>('GET', `/v1/threads/${encodeURIComponent(threadId)}/snapshot`);
  }

  toggleMessageReaction(threadId: string, messageId: string, emoji: string) {
    return this.request<Reaction>('POST', `/v1/threads/${encodeURIComponent(threadId)}/messages/${encodeURIComponent(messageId)}/reactions/toggle`, {
      body: { emoji, request_id: uuidv7() },
    });
  }

  async submitTurn(
    threadId: string,
    input: {
      text: string;
      requestId?: string;
      reply_to?: ReplyTo;
      executionHint?: 'AUTO' | 'CLOUD' | 'LOCAL';
      targetWorkspaceId?: string;
      attachmentArtifactIds?: string[];
      options?: Record<string, unknown>;
    },
    signal?: AbortSignal,
  ): Promise<CreateTurnResp> {
    const body: Record<string, unknown> = {
      request_id: input.requestId ?? uuidv7(),
      input: input.text,
      execution_hint: input.executionHint || 'CLOUD',
    };
    if (input.reply_to) {
      const caps = this.capabilities ?? await this.getCapabilities(signal);
      if (!caps.features.reply_to) throw new Error('Replies are unavailable');
      body.reply_to = input.reply_to;
    }
    if (input.targetWorkspaceId) body.target_workspace_id = input.targetWorkspaceId;
    if (input.attachmentArtifactIds?.length) {
      body.attachment_artifact_ids = input.attachmentArtifactIds;
    }
    if (input.options && Object.keys(input.options).length > 0) {
      body.options = input.options;
    }
    return this.request<CreateTurnResp>('POST', `/v1/threads/${encodeURIComponent(threadId)}/turns`, {
      body, signal,
    });
  }

  async controlTurn(
    threadId: string,
    turnId: string,
    input: { requestId?: string; kind: 'STEER' | 'CANCEL' | 'PAUSE' | 'RESUME'; text?: string; expectedRevision?: number },
  ): Promise<ControlTurnResp> {
    const body: Record<string, unknown> = {
      request_id: input.requestId ?? uuidv7(),
      kind: input.kind,
    };
    if (input.text !== undefined) body.text = input.text;
    if (input.expectedRevision !== undefined) body.expected_revision = input.expectedRevision;
    return this.request<ControlTurnResp>(
      'POST',
      `/v1/threads/${encodeURIComponent(threadId)}/turns/${encodeURIComponent(turnId)}/control`,
      { body },
    );
  }

  // ---- Needs-You Inbox (Human-Only Actions) ----

  async getInboxItem(id: string) {
    const item = await this.request<InboxItem>('GET', `/v1/inbox/${encodeURIComponent(id)}`);
    return { ...item, kind: item.kind || item.item_kind || 'UNKNOWN' };
  }

  async listInbox(status: 'OPEN' | 'RESOLVED' | 'ALL' = 'OPEN', cursor?: string) {
    const query = new URLSearchParams({ status });
    if (cursor) query.set('cursor', cursor);
    const res = await this.request<{ items: InboxItem[]; next_cursor?: string }>('GET', `/v1/inbox?${query}`);
    return { next_cursor: res.next_cursor, items: (res.items || []).map(item => ({ ...item, kind: item.kind || item.item_kind || 'UNKNOWN' })) };
  }

  reconcileStep(threadId: string, stepId: string, outcome: 'COMPLETED' | 'FAILED') {
    return this.request('POST', `/v1/threads/${encodeURIComponent(threadId)}/steps/${encodeURIComponent(stepId)}/reconcile`, {
      body: { request_id: uuidv7(), outcome },
    });
  }

  async resolveInboxItem(
    itemId: string,
    resolution: { decision?: string; comment?: string; answer?: string; config_sha256?: string },
  ): Promise<void> {
    const result = await this.request<{status: string}>('POST', `/v1/inbox/${encodeURIComponent(itemId)}/resolve`, {
      body: {
        request_id: uuidv7(),
        ...resolution,
      },
    });
    if (result?.status && result.status !== 'RESOLVED') throw new Error('Item already closed');
  }

  // ---- Memories ----

  getPreferences() {
    return this.request<Preferences>('GET', '/v1/me/preferences');
  }

  updatePreferences(patch: Partial<Omit<Preferences, 'sidebar'>> & {
    sidebar?: Omit<SidebarPreferences, 'revision'>; expected_sidebar_revision?: number;
  }) {
    return this.request<Preferences>('PUT', '/v1/me/preferences', { body: { ...patch, request_id: uuidv7() } });
  }

  getAccountUsage(days = 7) {
    return this.request<AccountUsage>('GET', `/v1/me/usage?days=${days}`);
  }

  upsertBotMcpBinding(botId: string, serverId: string, body: McpBindingUpdate | { enabled: true; tool_permissions?: never }) {
    return this.request<McpBinding>('PUT', `/v1/bots/${encodeURIComponent(botId)}/mcp/${encodeURIComponent(serverId)}`, { body });
  }

  async listMemories(opts?: { scope?: string; botId?: string; q?: string; kind?: UserMemory['kind'] }): Promise<UserMemory[]> {
    const qs = new URLSearchParams();
    if (opts?.kind) qs.set('kind', opts.kind);
    if (opts?.scope) qs.set('scope', opts.scope);
    if (opts?.botId) qs.set('bot_id', opts.botId);
    if (opts?.q) qs.set('q', opts.q);
    const suffix = qs.toString() ? `?${qs.toString()}` : '';
    const res = await this.request<{ memories: UserMemory[] }>('GET', `/v1/me/memories${suffix}`);
    return res.memories || [];
  }

  private async writeMemory(method: 'POST' | 'PATCH', path: string, fields: Record<string, unknown>, kind?: UserMemory['kind']) {
    const send = (body: Record<string, unknown>) => this.request<UserMemory>(method, path, {
      body: { request_id: uuidv7(), ...body },
    });
    try {
      return await send({ ...fields, kind });
    } catch (error) {
      if (!kind || !(error instanceof APIError) || error.status !== 400) throw error;
      const unknownKind = /\bunknown field[\s:]+["'`]?kind\b/i.test(error.message) ||
        (error.field === 'kind' && (error.code === 'UNKNOWN_FIELD' || /\bunknown field\b/i.test(error.message)));
      if (!unknownKind) throw error;
      return send(fields);
    }
  }

  async createMemory(input: {
    kind?: UserMemory['kind'];
    key: string;
    content: string;
    scope?: 'USER' | 'BOT';
    botId?: string;
  }): Promise<UserMemory> {
    return this.writeMemory('POST', '/v1/me/memories', {
      scope: input.scope || 'USER',
      bot_id: input.scope === 'BOT' ? input.botId : undefined,
      key: input.key,
      content: input.content,
    }, input.kind);
  }

  async updateMemory(
    memoryId: string,
    input: { key?: string; content?: string; expectedRevision?: number; kind?: UserMemory['kind'] },
  ): Promise<UserMemory> {
    return this.writeMemory('PATCH', `/v1/me/memories/${encodeURIComponent(memoryId)}`, {
      key: input.key,
      content: input.content,
      expected_revision: input.expectedRevision,
    }, input.kind);
  }

  async deleteMemory(memoryId: string): Promise<void> {
    await this.request<void>('DELETE', `/v1/me/memories/${encodeURIComponent(memoryId)}`);
  }

  // ---- Schedules ----

  async listSchedules(botId: string): Promise<RoutineSchedule[]> {
    const res = await this.request<{ schedules: RoutineSchedule[] }>(
      'GET',
      `/v1/bots/${encodeURIComponent(botId)}/schedules`,
    );
    return res.schedules || [];
  }

  async createSchedule(
    botId: string,
    input: { cron_expr: string; timezone: string; prompt: string; execution_hint?: string },
  ): Promise<RoutineSchedule> {
    return this.request<RoutineSchedule>('POST', `/v1/bots/${encodeURIComponent(botId)}/schedules`, {
      body: {
        request_id: uuidv7(),
        cron_expr: input.cron_expr,
        timezone: input.timezone,
        prompt: input.prompt,
        execution_hint: input.execution_hint || 'CLOUD',
        enabled: true,
      },
    });
  }

  async updateSchedule(
    scheduleId: string,
    patch: { enabled?: boolean; prompt?: string; cron_expr?: string; expected_revision?: number },
  ): Promise<RoutineSchedule> {
    return this.request<RoutineSchedule>('PATCH', `/v1/schedules/${encodeURIComponent(scheduleId)}`, {
      body: {
        request_id: uuidv7(),
        ...patch,
      },
    });
  }

  async deleteSchedule(scheduleId: string): Promise<void> {
    await this.request<void>('DELETE', `/v1/schedules/${encodeURIComponent(scheduleId)}`);
  }

  // ---- Workspaces, Cloud Computer & Files ----

  async listWorkspaces(): Promise<Workspace[]> {
    const res = await this.request<{ workspaces: Workspace[] }>('GET', '/v1/workspaces');
    return res.workspaces || [];
  }

  async wakeCloudComputer(sessionId?: string): Promise<Workspace> {
    return this.request<Workspace>('POST', '/v1/me/computer/wake', {
      body: {
        request_id: uuidv7(),
        session_id: sessionId || undefined,
      },
    });
  }

  async pairLocalComputer(sessionId: string): Promise<LocalPairResp> {
    return this.request<LocalPairResp>('POST', '/v1/workspaces/local/pair', {
      body: {
        request_id: uuidv7(),
        session_id: sessionId,
      },
    });
  }

  async listWorkspaceTree(workspaceId: string, relPath = '') {
    const qs = new URLSearchParams();
    if (relPath) qs.set('path', relPath);
    qs.set('limit', '200');
    const res = await this.request<{ truncated?: boolean; entries?: FSTreeEntry[]; files?: FSTreeEntry[] }>(
      'GET',
      `/v1/workspaces/${encodeURIComponent(workspaceId)}/fs/tree?${qs.toString()}`,
    );
    return { entries: res.entries || res.files || [], truncated: !!res.truncated };
  }

  async readWorkspaceFile(workspaceId: string, relPath: string): Promise<FSReadResp> {
    const qs = new URLSearchParams({ path: relPath, limit: '262144' });
    const result = await this.request<FSReadResp & { rel_path?: string }>(
      'GET',
      `/v1/workspaces/${encodeURIComponent(workspaceId)}/fs/read?${qs.toString()}`,
    );
    return { ...result, path: result.path || result.rel_path || relPath, content: result.content ?? '' };
  }

  // ---- Uploads & Artifacts ----

  async presignUpload(file: File, sessionId?: string, pointContext?: PointContext): Promise<PresignUploadResp> {
    return this.request<PresignUploadResp>('POST', '/v1/uploads/presign', {
      body: {
        request_id: uuidv7(),
        filename: file.name,
        mime_type: file.type || 'application/octet-stream',
        size_bytes: file.size,
        session_id: sessionId || undefined,
        point_context: pointContext,
        kind: 'UPLOAD',
      },
    });
  }

  async uploadFile(file: File, sessionId?: string): Promise<string> {
    return this.uploadArtifact(file, sessionId);
  }

  async uploadArtifact(file: File, sessionId?: string, context?: PointContext): Promise<string> {
    const presign = await this.presignUpload(file, sessionId, context);
    const putRes = await fetch(presign.upload_url, {
      method: presign.method || 'PUT',
      body: file,
      headers: file.type ? { 'Content-Type': file.type } : undefined,
    });
    if (!putRes.ok) {
      throw new APIError(putRes.status, { code: 'UPLOAD_FAILED', message: putRes.statusText });
    }
    return presign.artifact_id;
  }

  artifactInlineUrl(artifactId: string): string {
    return this.buildUrl(`/v1/artifacts/${encodeURIComponent(artifactId)}/download?inline=1`);
  }

  artifactDownloadUrl(artifactId: string): string {
    return this.buildUrl(`/v1/artifacts/${encodeURIComponent(artifactId)}/download?raw=1`);
  }

  async fetchArtifactText(artifactId: string): Promise<string> {
    const res = await fetch(this.artifactDownloadUrl(artifactId), {
      credentials: 'include',
      headers: this.buildAuthHeaders(),
    });
    if (!res.ok) {
      throw new APIError(res.status, { code: 'ARTIFACT_FETCH_FAILED', message: res.statusText });
    }
    if (/^(audio|video|image)\//i.test(res.headers.get('Content-Type') || '')) {
      await res.body?.cancel();
      throw new APIError(415, { code: 'UNSUPPORTED_PREVIEW' });
    }
    return res.text();
  }

  // ---- Models & Providers (keys encrypted server-side) ----

  async listModels(): Promise<ModelInfo[]> {
    const res = await this.request<{ models: ModelInfo[] }>('GET', '/v1/models');
    return res.models || [];
  }

  async setDefaultModel(modelId: string): Promise<void> {
    const qs = new URLSearchParams({ id: modelId });
    await this.request('PATCH', `/v1/models/default?${qs.toString()}`);
  }

  async listProviderPresets(): Promise<ProviderPreset[]> {
    const res = await this.request<{ presets: ProviderPreset[] }>('GET', '/v1/providers/presets');
    return res.presets || [];
  }

  async listProviders(): Promise<LLMProvider[]> {
    const res = await this.request<{ providers: LLMProvider[] }>('GET', '/v1/providers');
    return res.providers || [];
  }

  async probeProvider(input: {
    base_url: string;
    api_key?: string;
    api_type?: string;
    test_model?: string;
  }): Promise<ProbeProviderResp> {
    return this.request<ProbeProviderResp>('POST', '/v1/providers/probe', { body: input });
  }

  async upsertProvider(input: {
    provider_id?: string;
    name: string;
    preset?: string;
    base_url: string;
    api_type?: string;
    api_key?: string;
    model_ids?: string[];
    set_default_model?: string;
  }): Promise<{ provider: LLMProvider }> {
    return this.request<{ provider: LLMProvider }>('POST', '/v1/providers', {
      body: {
        ...input,
        scope: 'USER',
      },
    });
  }

  async deleteProvider(providerId: string): Promise<void> {
    await this.request<void>('DELETE', `/v1/providers/${encodeURIComponent(providerId)}`);
  }

  // ---- Webhooks ----

  async listWebhooks(): Promise<UserWebhook[]> {
    const res = await this.request<{ webhooks: UserWebhook[] }>('GET', '/v1/me/webhooks');
    return res.webhooks || [];
  }

  async deleteWebhook(id: string) {
    await this.request<void>('DELETE', `/v1/me/webhooks/${encodeURIComponent(id)}`);
  }

  async upsertWebhook(input: {
    webhook_id?: string;
    channel: string;
    url: string;
    secret?: string;
    enabled?: boolean;
  }): Promise<UserWebhook> {
    return this.request<UserWebhook>('PUT', '/v1/me/webhooks', {
      body: {
        request_id: uuidv7(),
        ...input,
      },
    });
  }

  async listSkills() {
    const result = await this.request<{ skills: AccountSkill[] }>('GET', '/v1/skills');
    return result.skills ?? [];
  }

  async createSkill(input: { name: string; description: string; body_md?: string }) {
    const result = await this.request<AccountSkill | { skill: AccountSkill }>('POST', '/v1/skills', {
      body: { request_id: uuidv7(), ...input },
    });
    return 'skill' in result ? result.skill : result;
  }

  async listMcpServers() {
    const result = await this.request<{ servers: McpServer[] }>('GET', '/v1/mcp/servers');
    return result.servers ?? [];
  }

  getBotBundles(botId: string) {
    return this.request<BotBundles>('GET', `/v1/bots/${encodeURIComponent(botId)}/bundles`);
  }

  setBotBundle(botId: string, bundleId: string, body: BotBundleUpdate) {
    return this.request<BotBundles>('PUT', `/v1/bots/${encodeURIComponent(botId)}/bundles/${encodeURIComponent(bundleId)}`, { body });
  }

  listSpeechModels() {
    return this.request<SpeechCatalog>('GET', '/v1/speech/models');
  }

  downloadSpeechModel(id: string) {
    return this.request<SpeechModel>('POST', `/v1/speech/models/${encodeURIComponent(id)}/download`);
  }

  activateSpeechModel(id: string, language?: string) {
    return this.request<SpeechModel>('PUT', `/v1/speech/models/${encodeURIComponent(id)}/activate`, { body: { language } });
  }

  deleteSpeechModel(id: string) {
    return this.request<void>('DELETE', `/v1/speech/models/${encodeURIComponent(id)}`);
  }

  listSpeechProviders(signal?: AbortSignal) {
    return this.request<{ providers: SpeechProvider[] }>('GET', '/v1/speech/providers', { signal });
  }

  desktopConnection(wid: string, bot_id: string, session_id: string) {
    const url = new URL(this.buildUrl(`/v1/workspaces/${encodeURIComponent(wid)}/desktop/ws`), location.href);
    url.protocol = url.protocol === 'https:' ? 'wss:' : 'ws:';
    url.search = new URLSearchParams({ bot_id, session_id }).toString();
    return { url: url.href, wsProtocols: this.bearerToken ? ['bearer', this.bearerToken] : [] };
  }

  desktopControl(wid: string, bot_id: string, session_id: string, action: 'take' | 'release' | 'heartbeat') {
    return this.request<{ active: boolean; holder_session_id: string; expires_at: string }>(
      'POST', `/v1/workspaces/${encodeURIComponent(wid)}/desktop/control`, {
        body: { bot_id, session_id, action }, keepalive: action === 'release',
        signal: AbortSignal.timeout(5000),
      });
  }

  async desktopThumbnail(wid: string, bot_id: string, signal: AbortSignal) {
    const path = `/v1/workspaces/${encodeURIComponent(wid)}/desktop/thumbnail?${new URLSearchParams({ bot_id })}`;
    const res = await fetch(this.buildUrl(path), { headers: this.buildAuthHeaders(), credentials: 'include', cache: 'no-store', signal });
    if (res.status === 204) return null;
    if (!res.ok) throw new Error('Thumbnail unavailable');
    return res.blob();
  }

  realtimeSocket(providerId: string) {
    const url = new URL(this.buildUrl('/v1/audio/realtime'), location.href);
    url.protocol = url.protocol === 'https:' ? 'wss:' : 'ws:';
    url.searchParams.set('provider_id', providerId);
    const token = this.bearerToken;
    return new WebSocket(url.href, token ? ['bearer', token] : []);
  }

  testSpeechProvider(id: string, overrides?: SpeechProviderPatch) {
    return this.request<SpeechProviderTestResult>('POST', `/v1/speech/providers/${encodeURIComponent(id)}/test`, { body: overrides ?? {} });
  }

  testSpeechProviderConfig(body: CreateSpeechProvider) {
    return this.request<SpeechProviderTestResult>('POST', '/v1/speech/providers/test', { body });
  }

  createSpeechProvider(input: CreateSpeechProvider) {
    return this.request<SpeechProvider>('POST', '/v1/speech/providers', { body: input });
  }

  patchSpeechProvider(id: string, patch: SpeechProviderPatch) {
    return this.request<SpeechProvider>('PATCH', `/v1/speech/providers/${encodeURIComponent(id)}`, { body: patch });
  }

  deleteSpeechProvider(id: string) {
    return this.request<void>('DELETE', `/v1/speech/providers/${encodeURIComponent(id)}`);
  }

  getSpeechCapabilities(signal?: AbortSignal, providerId?: string) {
    const query = providerId ? `?provider_id=${encodeURIComponent(providerId)}` : '';
    return this.request<SpeechCapabilities>('GET', `/v1/speech/capabilities${query}`, { signal });
  }

  listAudioVoices(params: AudioRoute & { engine?: 'auto' | AudioRoute['mode'] } = {}, signal?: AbortSignal) {
    const query = new URLSearchParams();
    const engine = params.engine || params.mode;
    if (engine) query.set('engine', engine);
    if (params.speechProviderId) query.set('speech_provider_id', params.speechProviderId);
    if (params.providerId) query.set('provider_id', params.providerId);
    return this.request<{ voices: AudioVoice[]; default_voice: string; num_speakers: number }>(
      'GET', `/v1/audio/voices${query.size ? `?${query}` : ''}`, { signal: signal ?? params.signal },
    );
  }

  listVoiceCalls(threadId: string, signal?: AbortSignal) {
    return this.request<{ calls: VoiceCall[] }>('GET', `/v1/threads/${encodeURIComponent(threadId)}/voice-calls`, { signal });
  }

  saveVoiceCall(threadId: string, body: Pick<VoiceCall, 'call_id' | 'started_at' | 'turn_ids'> &
    Partial<Pick<VoiceCall, 'ended_at' | 'summary' | 'job_turn_ids'>> & {
      utterances?: Omit<NonNullable<VoiceCall['utterances']>[number], 'message_id' | 'request_id'>[];
    }) {
    return this.request<VoiceCall>('POST', `/v1/threads/${encodeURIComponent(threadId)}/voice-calls`, {
      keepalive: !!body.ended_at && new TextEncoder().encode(JSON.stringify(body)).length < 65000, signal: AbortSignal.timeout(15000),
      body: { ...body, request_id: uuidv7() },
    });
  }

  updateVoiceCall(threadId: string, callId: string, body: Partial<Pick<VoiceCall, 'feedback' | 'feedback_comment' | 'title' | 'summary'>>) {
    return this.request<VoiceCall>('PATCH', `/v1/threads/${encodeURIComponent(threadId)}/voice-calls/${encodeURIComponent(callId)}`, {
      body: { ...body, request_id: uuidv7() },
    });
  }

  private async checkAudioRoute(route?: AudioRoute) {
    route?.signal?.throwIfAborted();
    if (!route?.mode && !route?.speechProviderId) return;
    const caps = this.capabilities ?? await this.getCapabilities(route.signal);
    if (!caps.features.dedicated_speech) throw new APIError(503, { code: 'UNAVAILABLE' });
  }

  async transcribeAudio(
    audioBlob: Blob,
    opts?: AudioRoute & { model?: string; language?: string; filename?: string },
  ): Promise<{ text: string; model: string; provider?: string }> {
    await this.checkAudioRoute(opts);
    const formData = new FormData();
    const ext = audioBlob.type.includes('wav') ? 'wav' : audioBlob.type.includes('mp4') ? 'm4a' : audioBlob.type.includes('ogg') ? 'ogg' : 'webm';
    formData.append('file', audioBlob, opts?.filename || `voice.${ext}`);
    if (opts?.model) formData.append('model', opts.model);
    if (opts?.language) formData.append('language', opts.language);
    if (opts?.speechProviderId) formData.append('speech_provider_id', opts.speechProviderId);
    if (opts?.mode) formData.append('mode', opts.mode);
    if (opts?.providerId) formData.append('provider_id', opts.providerId);
    return this.request<{ text: string; model: string; provider?: string }>('POST', '/v1/audio/transcriptions', {
      formData, signal: opts?.signal,
    });
  }

  async synthesizeSpeech(input: AudioRoute & {
    text: string;
    language?: string;
    model?: string;
    voice?: string;
    responseFormat?: 'mp3' | 'opus' | 'wav';
  }): Promise<Blob> {
    await this.checkAudioRoute(input);
    const res = await fetch(this.buildUrl('/v1/audio/speech'), {
      signal: input.signal,
      method: 'POST',
      credentials: 'include',
      headers: this.buildAuthHeaders({ 'Content-Type': 'application/json' }),
      body: JSON.stringify({
        input: input.text,
        language: input.language,
        model: input.model,
        voice: input.voice,
        speech_provider_id: input.speechProviderId,
        mode: input.mode,
        response_format: input.responseFormat || 'mp3',
        provider_id: input.providerId || undefined,
      }),
    });
    if (!res.ok) {
      const text = await res.text();
      let parsed: Partial<APIErrorBody> = {};
      try {
        parsed = JSON.parse(text) as Partial<APIErrorBody>;
      } catch {
        // plain error text
      }
      throw new APIError(res.status, parsed, text || res.statusText);
    }
    return res.blob();
  }

  // ---- Plugins / Apps Marketplace ----

  async listMarketPresets(): Promise<MarketPreset[]> {
    const res = await this.request<{ presets: MarketPreset[] }>('GET', '/v1/market/presets');
    return res.presets || [];
  }

  async listMarketPackages(): Promise<InstalledPackage[]> {
    const res = await this.request<{ packages: InstalledPackage[] }>('GET', '/v1/market/packages');
    return res.packages || [];
  }

  async installMarketPreset(presetId: string): Promise<void> {
    await this.request('POST', '/v1/market/install', {
      body: {
        request_id: uuidv7(),
        preset_id: presetId,
        scope: 'USER',
      },
    });
  }

  async uploadMarketPackage(file: File, displayName?: string, scope: 'USER' | 'GLOBAL' = 'USER'): Promise<void> {
    const formData = new FormData();
    formData.append('request_id', uuidv7());
    formData.append('scope', scope);
    if (displayName?.trim()) {
      formData.append('display_name', displayName.trim());
    }
    formData.append('file', file, file.name);
    await this.request('POST', '/v1/market/upload', { formData });
  }

  async uninstallMarketPackage(packageId: string): Promise<void> {
    await this.request<void>('DELETE', `/v1/market/packages/${encodeURIComponent(packageId)}`);
  }
}

export const api = new LyonClient();
