import { createHash, randomUUID } from 'node:crypto';
import { Context, Service } from '@deepseek-ai/cordis';
import type {
  CallerChain,
  CLICommandSpec,
  ExposedToolDef,
  InvocationProvenance,
  InvokeResp,
  ToolContract,
  ToolSnapshot,
} from './types.js';

declare module '@deepseek-ai/cordis' {
  interface Context {
    tools: ToolRegistryService;
  }
}

export type ToolExecutor = (args: unknown, caller: CallerChain) => Promise<InvokeResp>;

export interface RegisteredToolEntry {
  exposedName: string;
  pluginId: string;
  toolName: string;
  version: string;
  artifactSha256: string;
  fiberUid: string;
  realm: string; // "global" or "user:<id>"
  isBuiltin: boolean;
  contract: ToolContract;
  execute: ToolExecutor;
}

export interface SnapshotOptions {
  realm: string;
  policyName?: string;
  blockedTools?: Set<string>;
  loadedOnDemandPlugins?: Set<string>;
  includeBuiltin?: boolean;
}

/**
 * Canonical 27 baseline model tools aligned with king-ly01/lyon-business@53ce674.
 * Deliberately excludes generic plugin indirection (tools_search / tools_describe / plugin_invoke).
 */
export const LYON_BUSINESS_BASE_TOOL_CONTRACTS: readonly ToolContract[] = [
  { name: 'read_file', description: 'Read a file inside the workspace', read_only_hint: true },
  { name: 'read_tool_output', description: 'Read spilled large tool output by reference', read_only_hint: true },
  { name: 'view_image', description: 'Inspect an image file multimodally', read_only_hint: true },
  { name: 'write_file', description: 'Write a file atomically inside the workspace' },
  { name: 'office_create', description: 'Create an Office document or slide deck' },
  { name: 'edit_file', description: 'Apply targeted edits to an existing file' },
  { name: 'apply_patch', description: 'Apply a multi-file structured patch with rollback' },
  { name: 'list_dir', description: 'List directory entries inside the workspace', read_only_hint: true },
  { name: 'find_files', description: 'Find workspace files by glob pattern', read_only_hint: true },
  { name: 'grep_search', description: 'Search file contents by regex or keyword', read_only_hint: true },
  { name: 'shell', description: 'Execute a command in the bound workspace sandbox' },
  { name: 'desktop_windows', description: 'List visible desktop windows', read_only_hint: true },
  { name: 'desktop_observe', description: 'Observe active desktop screen state', read_only_hint: true },
  { name: 'desktop_act', description: 'Perform a guarded desktop reflex action', risk_level: 'confirm' },
  { name: 'background_run', description: 'Start a background command task in the workspace' },
  { name: 'manage_task', description: 'Inspect, interact with, or kill a background task' },
  { name: 'web_fetch', description: 'Fetch a web page via SSRF-protected egress gateway', read_only_hint: true },
  { name: 'web_search', description: 'Search the web via the platform gateway', read_only_hint: true },
  { name: 'browser', description: 'Automate browser navigation and inspection' },
  { name: 'ask_question', description: 'Ask the human user a clarifying question' },
  { name: 'update_tasks', description: 'Update the active task/todo checklist' },
  { name: 'read_tasks', description: 'Read the active task/todo checklist', read_only_hint: true },
  { name: 'load_skill', description: 'Load full Markdown instructions of an active skill', read_only_hint: true },
  { name: 'remember', description: 'Save a lightweight durable memory entry' },
  { name: 'recall_memory', description: 'Recall lightweight durable memory entries', read_only_hint: true },
  { name: 'delegate', description: 'Delegate one or more sub-tasks to scoped workers' },
  { name: 'orchestrate', description: 'Orchestrate multi-stage multi-agent workflows' },
];

export function formatExposedToolName(pluginId: string, toolName: string): string {
  const norm = pluginId.replace(/[^a-zA-Z0-9]+/g, '__').replace(/^_+|_+$/g, '');
  return `${norm}__${toolName}`;
}

export function sha256Digest(value: unknown): string {
  const raw = typeof value === 'string' ? value : JSON.stringify(value ?? null);
  return createHash('sha256').update(raw).digest('hex');
}

/**
 * Cordis Service managing model tool registration (as disposable Cordis effects),
 * immutable per-step tool snapshots (DSH-style), plugin CLI command declarations,
 * and full invocation provenance records.
 */
export class ToolRegistryService extends Service {
  private readonly entries = new Map<string, RegisteredToolEntry>();
  private readonly cliCommands = new Map<string, CLICommandSpec & { fiberUid: string; realm: string }>();
  private readonly snapshots = new Map<string, { snapshot: ToolSnapshot; policyName: string }>();
  private readonly provenanceLedger: InvocationProvenance[] = [];

  constructor(ctx: Context) {
    super(ctx, 'tools');
  }

  /**
   * Register a tool inside the calling Cordis context's LIFO cleanup stack.
   * When the owning fiber unloads or crashes, the tool disappears automatically.
   */
  registerTool(callerCtx: Context, entry: RegisteredToolEntry): () => void {
    const key = `${entry.realm}::${entry.exposedName}`;
    return callerCtx.effect(() => {
      this.entries.set(key, entry);
      return () => {
        const current = this.entries.get(key);
        if (current && current.fiberUid === entry.fiberUid) {
          this.entries.delete(key);
        }
      };
    });
  }

  /**
   * Register a human-facing `/` slash command contributed by a plugin.
   * Slash commands are never injected into the LLM tool snapshot.
   */
  registerCLICommand(
    callerCtx: Context,
    spec: CLICommandSpec,
    realm = 'global',
    fiberUid = callerCtx.fiber?.uid ? String(callerCtx.fiber.uid) : randomUUID(),
  ): () => void {
    const key = `${realm}::${spec.name}`;
    return callerCtx.effect(() => {
      this.cliCommands.set(key, { ...spec, fiberUid, realm });
      return () => {
        const cur = this.cliCommands.get(key);
        if (cur && cur.fiberUid === fiberUid) {
          this.cliCommands.delete(key);
        }
      };
    });
  }

  listCLICommands(realm = 'global'): CLICommandSpec[] {
    const byName = new Map<string, CLICommandSpec>();
    for (const cmd of this.cliCommands.values()) {
      if (cmd.realm === 'global' || cmd.realm === realm) {
        byName.set(cmd.name, {
          name: cmd.name,
          aliases: cmd.aliases,
          description: cmd.description,
          route: cmd.route,
          args_mode: cmd.args_mode,
          plugin_id: cmd.plugin_id,
        });
      }
    }
    return [...byName.values()].sort((a, b) => a.name.localeCompare(b.name));
  }

  /**
   * Build an immutable per-step tool snapshot ordered for prompt-cache stability:
   * fixed built-in tools first, followed by active plugin tools sorted by name.
   */
  createSnapshot(opts: SnapshotOptions): ToolSnapshot {
    const builtins: ExposedToolDef[] = [];
    const plugins: ExposedToolDef[] = [];
    const seen = new Set<string>();

    // Prefer tenant-scoped overrides over global registrations when both exist.
    const orderedEntries = [...this.entries.values()].sort((a, b) => {
      if (a.realm === opts.realm && b.realm !== opts.realm) return -1;
      if (b.realm === opts.realm && a.realm !== opts.realm) return 1;
      return a.exposedName.localeCompare(b.exposedName);
    });

    for (const entry of orderedEntries) {
      if (entry.realm !== 'global' && entry.realm !== opts.realm) continue;
      if (opts.blockedTools?.has(entry.exposedName)) continue;
      if (entry.contract.risk_level === 'blocked') continue;
      if (
        entry.contract.tool_loading === 'on-demand' &&
        !opts.loadedOnDemandPlugins?.has(entry.pluginId)
      ) {
        continue;
      }
      if (seen.has(entry.exposedName)) continue;
      seen.add(entry.exposedName);

      const def: ExposedToolDef = {
        exposedName: entry.exposedName,
        pluginId: entry.pluginId,
        toolName: entry.toolName,
        description: entry.contract.description ?? '',
        inputSchema: entry.contract.input_schema ?? { type: 'object', properties: {} },
        riskLevel: entry.contract.risk_level ?? 'safe',
        readOnlyHint: Boolean(entry.contract.read_only_hint),
        destructiveHint: Boolean(entry.contract.destructive_hint),
        isBuiltin: entry.isBuiltin,
        fiberUid: entry.fiberUid,
        version: entry.version,
        artifactSha256: entry.artifactSha256,
      };
      if (entry.isBuiltin) {
        builtins.push(def);
      } else {
        plugins.push(def);
      }
    }

    if (opts.includeBuiltin !== false) {
      for (const base of LYON_BUSINESS_BASE_TOOL_CONTRACTS) {
        if (seen.has(base.name) || opts.blockedTools?.has(base.name)) continue;
        builtins.push({
          exposedName: base.name,
          pluginId: 'lyon/builtin',
          toolName: base.name,
          description: base.description ?? '',
          inputSchema: base.input_schema ?? { type: 'object', properties: {} },
          riskLevel: base.risk_level ?? 'safe',
          readOnlyHint: Boolean(base.read_only_hint),
          destructiveHint: Boolean(base.destructive_hint),
          isBuiltin: true,
          fiberUid: 'builtin',
          version: 'lyon-business@53ce674',
          artifactSha256: 'builtin',
        });
      }
    }

    plugins.sort((a, b) => a.exposedName.localeCompare(b.exposedName));

    const snapshot: ToolSnapshot = {
      snapshotId: `snap_${randomUUID()}`,
      realm: opts.realm,
      createdAt: new Date().toISOString(),
      tools: Object.freeze([...builtins, ...plugins]),
    };
    this.snapshots.set(snapshot.snapshotId, {
      snapshot,
      policyName: opts.policyName ?? 'default',
    });
    return snapshot;
  }

  /**
   * Invoke a tool strictly against a prior step snapshot, recording full provenance.
   */
  async invoke(
    snapshotId: string,
    exposedName: string,
    args: unknown,
    caller: CallerChain,
  ): Promise<{ response: InvokeResp; provenance: InvocationProvenance }> {
    const snapEntry = this.snapshots.get(snapshotId);
    if (!snapEntry) {
      throw new Error(`UNKNOWN_SNAPSHOT: ${snapshotId}`);
    }
    const { snapshot, policyName } = snapEntry;
    const snapDef = snapshot.tools.find((t) => t.exposedName === exposedName);
    const liveEntry =
      this.entries.get(`${snapshot.realm}::${exposedName}`) ??
      this.entries.get(`global::${exposedName}`);

    const start = Date.now();
    const argsDigest = sha256Digest(args);

    if (!snapDef || !liveEntry) {
      const available = snapshot.tools.map((t) => t.exposedName).join(', ');
      const response: InvokeResp = {
        plugin_id: snapDef?.pluginId ?? 'unknown',
        tool_name: exposedName,
        output: `UNKNOWN_TOOL: "${exposedName}" is unavailable in snapshot ${snapshotId}. Available tools: [${available}]`,
        is_error: true,
        error_code: 'UNKNOWN_TOOL',
        duration_ms: Date.now() - start,
      };
      const provenance: InvocationProvenance = {
        call_id: `call_${randomUUID()}`,
        timestamp: new Date().toISOString(),
        tool_step_snapshot_id: snapshotId,
        exposed_name: exposedName,
        fiber_uid: snapDef?.fiberUid ?? 'none',
        plugin_id: snapDef?.pluginId ?? 'unknown',
        version: snapDef?.version ?? 'unknown',
        artifact_sha256: snapDef?.artifactSha256 ?? 'none',
        realm: snapshot.realm,
        policy_applied: policyName,
        caller_chain: caller,
        args_digest: argsDigest,
        result_digest: sha256Digest(response.output),
        duration_ms: response.duration_ms ?? 0,
        is_error: true,
        error_code: 'UNKNOWN_TOOL',
      };
      this.provenanceLedger.push(provenance);
      return { response, provenance };
    }

    const response = await liveEntry.execute(args, caller);
    const durationMs = response.duration_ms ?? Date.now() - start;
    const provenance: InvocationProvenance = {
      call_id: `call_${randomUUID()}`,
      timestamp: new Date().toISOString(),
      tool_step_snapshot_id: snapshotId,
      exposed_name: exposedName,
      fiber_uid: liveEntry.fiberUid,
      plugin_id: liveEntry.pluginId,
      version: liveEntry.version,
      artifact_sha256: liveEntry.artifactSha256,
      realm: snapshot.realm,
      policy_applied: policyName,
      caller_chain: caller,
      args_digest: argsDigest,
      result_digest: sha256Digest(response.data ?? response.output),
      duration_ms: durationMs,
      is_error: Boolean(response.is_error),
      error_code: response.error_code,
    };
    this.provenanceLedger.push(provenance);
    return { response, provenance };
  }

  getProvenanceLedger(): readonly InvocationProvenance[] {
    return this.provenanceLedger;
  }
}
