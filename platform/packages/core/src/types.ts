export type SlashRoutePlane = 'LOCAL_UI' | 'LOCAL_BRIDGE' | 'BRAIN' | 'HANDS' | 'AGGREGATE';

export type ArgsMode = 'none' | 'optional' | 'required';

export interface CLICommandSpec {
  name: string;
  aliases?: string[];
  description?: string;
  route?: SlashRoutePlane;
  args_mode?: ArgsMode;
  plugin_id?: string;
}

export interface ToolContract {
  name: string;
  description?: string;
  input_schema?: Record<string, unknown>;
  output_schema?: Record<string, unknown>;
  tool_loading?: 'eager' | 'on-demand';
  risk_level?: 'safe' | 'confirm' | 'blocked';
  read_only_hint?: boolean;
  destructive_hint?: boolean;
  timeout_ms?: number;
}

export interface PluginManifest {
  id: string;
  name: string;
  display_name?: string;
  version?: string;
  kind?: 'SKILL_PACK' | 'TOOL_PACK';
  description?: string;
  provides?: string[];
  requires?: string[];
  placement?: 'shared' | 'tenant';
  egress_allowlist?: string[];
  secret_refs?: string[];
  cli_commands?: CLICommandSpec[];
  tags?: string[];
  checksum_sha?: string;
}

export interface HandshakeResult {
  protocol_version: string;
  manifest: PluginManifest;
  tools: ToolContract[];
  cli_commands?: CLICommandSpec[];
  pid: number;
  ready: boolean;
}

export interface InvokeReq {
  user_id?: string;
  session_id?: string;
  thread_id?: string;
  turn_id?: string;
  step_id?: string;
  workspace_id?: string;
  workspace?: 'AUTO' | 'LOCAL' | 'CLOUD';
  target?: string;
  plugin_id?: string;
  tool_name: string;
  arguments?: unknown;
  trace_id?: string;
}

export interface InvokeResp {
  plugin_id?: string;
  tool_name?: string;
  output: string;
  data?: unknown;
  is_error?: boolean;
  error_code?: string;
  artifact_id?: string;
  duration_ms?: number;
}

export interface CommandReq {
  command: string;
  args?: string;
  user_id?: string;
  session_id?: string;
  thread_id?: string;
  workspace_id?: string;
  trace_id?: string;
}

export interface CommandResp {
  output: string;
  data?: unknown;
  is_error?: boolean;
}

export interface CallerChain {
  userId: string;
  sessionId?: string;
  threadId: string;
  turnId: string;
  stepId: string;
  workspaceId?: string;
  traceId?: string;
  upstreamCallId?: string;
}

export interface InvocationProvenance {
  call_id: string;
  timestamp: string;
  tool_step_snapshot_id: string;
  exposed_name: string;
  fiber_uid: string;
  plugin_id: string;
  version: string;
  artifact_sha256: string;
  realm: string;
  policy_applied: string;
  caller_chain: CallerChain;
  args_digest: string;
  result_digest: string;
  duration_ms: number;
  is_error: boolean;
  error_code?: string;
}

export interface ExposedToolDef {
  exposedName: string;
  pluginId: string;
  toolName: string;
  description: string;
  inputSchema: Record<string, unknown>;
  riskLevel: 'safe' | 'confirm' | 'blocked';
  readOnlyHint: boolean;
  destructiveHint: boolean;
  isBuiltin: boolean;
  fiberUid: string;
  version: string;
  artifactSha256: string;
}

export interface ToolSnapshot {
  snapshotId: string;
  realm: string;
  createdAt: string;
  tools: readonly ExposedToolDef[];
}

export type TaskState =
  | 'PENDING'
  | 'QUEUED'
  | 'RUNNING'
  | 'WAITING_INPUT'
  | 'SUCCEEDED'
  | 'FAILED'
  | 'CANCELLED';

export interface LeaseGuard {
  threadId: string;
  ownerNode: string;
  leaseEpoch: number;
  expiresAtMs: number;
}

export type EffectStatus = 'PENDING' | 'SUCCEEDED' | 'FAILED' | 'UNKNOWN';

export interface EffectRecord {
  effectId: string;
  threadId: string;
  turnId: string;
  stepId: string;
  leaseEpoch: number;
  toolName: string;
  argsDigest: string;
  status: EffectStatus;
  resultDigest?: string;
  errorMessage?: string;
  createdAt: string;
  settledAt?: string;
}

export interface ThreadEvent {
  seq: number;
  eventId: string;
  threadId: string;
  kind: string;
  payload: Record<string, unknown>;
  createdAt: string;
}
