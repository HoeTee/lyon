import { spawn, type ChildProcessWithoutNullStreams } from 'node:child_process';
import { createHash, randomUUID } from 'node:crypto';
import { readFile } from 'node:fs/promises';
import { createInterface } from 'node:readline';
import { Context, Service, type Fiber } from '@deepseek-ai/cordis';
import { formatExposedToolName } from './tool-registry.js';
import type {
  CallerChain,
  CLICommandSpec,
  CommandReq,
  CommandResp,
  HandshakeResult,
  InvokeReq,
  InvokeResp,
  PluginManifest,
} from './types.js';

declare module '@deepseek-ai/cordis' {
  interface Context {
    goPlugins: GoPluginLoaderService;
  }
}

interface PendingRPC {
  resolve: (value: unknown) => void;
  reject: (err: Error) => void;
  timer: NodeJS.Timeout;
}

/**
 * Low-level NDJSON JSON-RPC 2.0 client managing a single out-of-process Go plugin binary.
 */
export class GoPluginProcess {
  readonly artifactSha256: string;
  readonly binaryPath: string;
  readonly instanceId: string;
  private proc: ChildProcessWithoutNullStreams | null = null;
  private nextId = 1;
  private readonly pending = new Map<number, PendingRPC>();
  private closed = false;
  private exited = false;
  private stderrLines: string[] = [];
  private onUnexpectedExit?: (code: number | null, signal: NodeJS.Signals | null) => void;

  constructor(
    binaryPath: string,
    artifactSha256: string,
    private readonly args: string[] = [],
    private readonly env: Record<string, string> = {},
  ) {
    this.binaryPath = binaryPath;
    this.artifactSha256 = artifactSha256;
    this.instanceId = `goproc_${randomUUID()}`;
  }

  async start(
    onUnexpectedExit?: (code: number | null, signal: NodeJS.Signals | null) => void,
  ): Promise<HandshakeResult> {
    this.onUnexpectedExit = onUnexpectedExit;
    const child = spawn(this.binaryPath, this.args, {
      stdio: ['pipe', 'pipe', 'pipe'],
      env: { ...process.env, ...this.env },
    });
    this.proc = child;

    const rl = createInterface({ input: child.stdout });
    rl.on('line', (line) => {
      if (!line.trim()) return;
      try {
        const msg = JSON.parse(line) as {
          id?: number;
          result?: unknown;
          error?: { code: number; message: string };
        };
        if (typeof msg.id !== 'number') return;
        const p = this.pending.get(msg.id);
        if (!p) return;
        this.pending.delete(msg.id);
        clearTimeout(p.timer);
        if (msg.error) {
          p.reject(new Error(`RPC(${msg.error.code}): ${msg.error.message}`));
        } else {
          p.resolve(msg.result);
        }
      } catch {
        // Ignore malformed non-RPC noise
      }
    });

    child.stdin.on('error', () => {
      // Handled via stdin.write callback and process exit/error handlers (prevents unhandled EPIPE)
    });

    child.stderr.on('data', (chunk: Buffer) => {
      this.stderrLines.push(chunk.toString('utf8'));
      if (this.stderrLines.length > 50) this.stderrLines.shift();
    });

    child.on('error', (err) => {
      this.exited = true;
      rl.close();
      for (const [id, p] of this.pending.entries()) {
        clearTimeout(p.timer);
        p.reject(new Error(`Go plugin spawn/process error while awaiting RPC #${id}: ${err.message}`));
      }
      this.pending.clear();
    });

    child.on('exit', (code, signal) => {
      this.exited = true;
      rl.close();
      for (const [id, p] of this.pending.entries()) {
        clearTimeout(p.timer);
        p.reject(new Error(`Go plugin exited (${code ?? signal}) while awaiting RPC #${id}`));
      }
      this.pending.clear();
      if (!this.closed && this.onUnexpectedExit) {
        this.onUnexpectedExit(code, signal);
      }
    });

    const hs = await this.call<HandshakeResult>('plugin.handshake', {}, 10_000);
    if (!hs || hs.protocol_version !== 'lyon-go-plugin/v1' || !hs.ready || !hs.manifest?.id) {
      await this.shutdown(1000);
      throw new Error(`Invalid Go plugin handshake from ${this.binaryPath}`);
    }
    return hs;
  }

  call<T>(method: string, params: unknown, timeoutMs = 30_000): Promise<T> {
    if (!this.proc || this.proc.killed || this.exited) {
      return Promise.reject(new Error(`Go plugin process is not running (${this.binaryPath})`));
    }
    const id = this.nextId++;
    const payload = JSON.stringify({ jsonrpc: '2.0', id, method, params }) + '\n';
    return new Promise<T>((resolve, reject) => {
      const timer = setTimeout(() => {
        this.pending.delete(id);
        reject(new Error(`RPC timeout after ${timeoutMs}ms calling ${method}`));
      }, timeoutMs);
      this.pending.set(id, {
        resolve: resolve as (v: unknown) => void,
        reject,
        timer,
      });
      this.proc!.stdin.write(payload, (err) => {
        if (err) {
          clearTimeout(timer);
          this.pending.delete(id);
          reject(err);
        }
      });
    });
  }

  async drain(timeoutMs = 5000): Promise<{ drained: boolean; remaining: number }> {
    return this.call('plugin.drain', { timeout_ms: timeoutMs }, timeoutMs + 2000);
  }

  async shutdown(timeoutMs = 5000): Promise<void> {
    if (this.closed) return;
    this.closed = true;
    const child = this.proc;
    if (!child) return;
    try {
      await this.call('plugin.shutdown', { timeout_ms: timeoutMs }, timeoutMs + 1000);
    } catch {
      // Force kill below if graceful shutdown fails
    }
    if (child.exitCode === null && !child.killed) {
      child.kill('SIGTERM');
    }
  }

  getStderr(): string {
    return this.stderrLines.join('');
  }
}

export interface LoadGoPluginOptions {
  binaryPath: string;
  args?: string[];
  env?: Record<string, string>;
  realm?: string; // "global" or "user:<id>"
  /**
   * Optional predicate controlling whether this plugin's tools are currently exposed
   * (e.g., only expose Freefall desktop control tools when user's local Freefall bridge is online).
   */
  exposeTools?: boolean;
}

export type PluginLifecycleStatus = 'INACTIVE' | 'LOADING' | 'ACTIVE' | 'DRAINING' | 'FAILED';

export interface LoadedGoPluginRecord {
  pluginId: string;
  version: string;
  artifactSha256: string;
  binaryPath: string;
  realm: string;
  fiberUid: string;
  status: PluginLifecycleStatus;
  provides: string[];
  requires: string[];
  tools: string[];
  cliCommands: CLICommandSpec[];
  pid: number;
  error?: string;
}

interface InternalPluginSlot {
  record: LoadedGoPluginRecord;
  manifest: PluginManifest;
  process: GoPluginProcess;
  fiber: Fiber;
  options: LoadGoPluginOptions;
}

async function computeFileSha256(filePath: string): Promise<string> {
  const bytes = await readFile(filePath);
  return createHash('sha256').update(bytes).digest('hex');
}

/**
 * Cordis Service that hosts out-of-process Go plugin binaries as first-class Cordis fibers.
 * - Enforces provides/requires capability dependencies
 * - Registers tools and `/` CLI commands inside the owning fiber's LIFO cleanup stack
 * - Performs zero-downtime hot upgrades (start v2 -> swap active fiber -> drain & exit v1)
 * - Cleans up all resources automatically on unload or crash
 */
export class GoPluginLoaderService extends Service {
  static inject = ['tools'];

  private readonly slots = new Map<string, InternalPluginSlot>();
  private readonly providedCapabilities = new Map<string, Set<string>>();

  constructor(ctx: Context) {
    super(ctx, 'goPlugins');
    // Register core built-in capabilities that Go plugins may declare in `requires`.
    this.registerCapability('lyon/core@v1', 'core');
    this.registerCapability('lyon/http-egress@v1', 'core');
    this.registerCapability('lyon/secrets@v1', 'core');
  }

  registerCapability(capability: string, providerId: string): void {
    let set = this.providedCapabilities.get(capability);
    if (!set) {
      set = new Set();
      this.providedCapabilities.set(capability, set);
    }
    set.add(providerId);
  }

  private unregisterCapabilities(providerId: string): string[] {
    const lost: string[] = [];
    for (const [cap, providers] of this.providedCapabilities.entries()) {
      if (providers.delete(providerId) && providers.size === 0) {
        this.providedCapabilities.delete(cap);
        lost.push(cap);
      }
    }
    return lost;
  }

  hasCapability(capability: string): boolean {
    const providers = this.providedCapabilities.get(capability);
    return Boolean(providers && providers.size > 0);
  }

  private slotKey(pluginId: string, realm: string): string {
    return `${realm}::${pluginId}`;
  }

  async load(opts: LoadGoPluginOptions): Promise<LoadedGoPluginRecord> {
    const realm = opts.realm ?? 'global';
    const sha = await computeFileSha256(opts.binaryPath);
    const proc = new GoPluginProcess(opts.binaryPath, sha, opts.args, opts.env);
    const hs = await proc.start((code, signal) => {
      const slot = this.slots.get(this.slotKey(hs.manifest.id, realm));
      if (slot && slot.process === proc) {
        slot.record.status = 'FAILED';
        slot.record.error = `process crashed (${code ?? signal})`;
        void this.disposeSlot(this.slotKey(hs.manifest.id, realm), false);
      }
    });

    const missingDeps = (hs.manifest.requires ?? []).filter((req) => !this.hasCapability(req));
    if (missingDeps.length > 0) {
      await proc.shutdown(1000);
      throw new Error(
        `UNSATISFIED_DEPENDENCIES for ${hs.manifest.id}: missing [${missingDeps.join(', ')}]`,
      );
    }

    const key = this.slotKey(hs.manifest.id, realm);
    if (this.slots.has(key)) {
      await proc.shutdown(1000);
      throw new Error(`Plugin ${hs.manifest.id} is already loaded in realm ${realm}; use upgrade()`);
    }

    return this.mountProcess(key, realm, proc, hs, opts);
  }

  /**
   * Zero-downtime hot upgrade:
   * 1) Spawn and handshake v2 binary first (if v2 fails, v1 keeps serving untouched).
   * 2) Mount v2 fiber and atomically swap active slot so new calls route to v2 immediately.
   * 3) Drain v1 process so all in-flight v1 calls finish cleanly, then dispose v1 fiber & exit v1.
   */
  async upgrade(
    pluginId: string,
    newOpts: LoadGoPluginOptions,
    drainTimeoutMs = 5000,
  ): Promise<LoadedGoPluginRecord> {
    const realm = newOpts.realm ?? 'global';
    const key = this.slotKey(pluginId, realm);
    const oldSlot = this.slots.get(key);
    if (!oldSlot) {
      return this.load(newOpts);
    }

    const sha = await computeFileSha256(newOpts.binaryPath);
    const nextProc = new GoPluginProcess(newOpts.binaryPath, sha, newOpts.args, newOpts.env);
    const hs = await nextProc.start((code, signal) => {
      const slot = this.slots.get(key);
      if (slot && slot.process === nextProc) {
        slot.record.status = 'FAILED';
        slot.record.error = `process crashed (${code ?? signal})`;
        void this.disposeSlot(key, false);
      }
    });
    if (hs.manifest.id !== pluginId) {
      await nextProc.shutdown(1000);
      throw new Error(`Upgrade manifest mismatch: expected ${pluginId}, got ${hs.manifest.id}`);
    }

    const missingDeps = (hs.manifest.requires ?? []).filter((req) => !this.hasCapability(req));
    if (missingDeps.length > 0) {
      await nextProc.shutdown(1000);
      throw new Error(
        `UNSATISFIED_DEPENDENCIES for ${hs.manifest.id}: missing [${missingDeps.join(', ')}]`,
      );
    }

    // Mount v2 immediately so tools & CLI commands point to v2 without any gap.
    const nextRecord = this.mountProcess(key, realm, nextProc, hs, newOpts);

    // Gracefully drain and stop v1 in background/await after swap.
    oldSlot.record.status = 'DRAINING';
    await oldSlot.process.drain(drainTimeoutMs);
    await oldSlot.fiber.dispose();
    await oldSlot.process.shutdown(1000);

    return nextRecord;
  }

  async unload(pluginId: string, realm = 'global', drainTimeoutMs = 5000): Promise<void> {
    const key = this.slotKey(pluginId, realm);
    const slot = this.slots.get(key);
    if (!slot || slot.record.status === 'DRAINING') return;

    slot.record.status = 'DRAINING';

    // First unload any dependents whose `requires` would lose its last provider.
    const lostCapabilities = new Set(
      slot.record.provides.filter((cap) => {
        const providers = this.providedCapabilities.get(cap);
        return !providers || providers.size <= 1;
      }),
    );
    if (lostCapabilities.size > 0) {
      for (const [depKey, depSlot] of [...this.slots.entries()]) {
        if (depKey === key) continue;
        if (depSlot.record.requires.some((r) => lostCapabilities.has(r))) {
          await this.unload(depSlot.record.pluginId, depSlot.record.realm, drainTimeoutMs);
        }
      }
    }

    await slot.process.drain(drainTimeoutMs);
    await this.disposeSlot(key, true);
  }

  async invokeCommand(
    pluginId: string,
    req: CommandReq,
    realm = 'global',
  ): Promise<CommandResp> {
    const slot =
      this.slots.get(this.slotKey(pluginId, realm)) ??
      this.slots.get(this.slotKey(pluginId, 'global'));
    if (!slot) {
      throw new Error(`Plugin ${pluginId} is not loaded`);
    }
    return slot.process.call<CommandResp>('command.invoke', req);
  }

  listPlugins(realm?: string): LoadedGoPluginRecord[] {
    const out: LoadedGoPluginRecord[] = [];
    for (const slot of this.slots.values()) {
      if (!realm || slot.record.realm === 'global' || slot.record.realm === realm) {
        out.push({ ...slot.record });
      }
    }
    return out.sort((a, b) => a.pluginId.localeCompare(b.pluginId));
  }

  async shutdownAll(): Promise<void> {
    for (const key of [...this.slots.keys()]) {
      await this.disposeSlot(key, true);
    }
  }

  private mountProcess(
    key: string,
    realm: string,
    proc: GoPluginProcess,
    hs: HandshakeResult,
    opts: LoadGoPluginOptions,
  ): LoadedGoPluginRecord {
    const pluginId = hs.manifest.id;
    const version = hs.manifest.version ?? '0.0.0';
    const exposedNames: string[] = [];
    const cliCommands: CLICommandSpec[] = (hs.cli_commands ?? hs.manifest.cli_commands ?? []).map(
      (c) => ({ ...c, plugin_id: pluginId }),
    );
    const shouldExposeTools = opts.exposeTools !== false;

    const fiber = this.ctx.plugin({
      name: `go-plugin:${pluginId}@${version}`,
      apply: (pluginCtx: Context) => {
        const fiberUid = String(pluginCtx.fiber.uid);

        if (shouldExposeTools) {
          for (const contract of hs.tools ?? []) {
            const exposedName = formatExposedToolName(pluginId, contract.name);
            exposedNames.push(exposedName);
            this.ctx.tools.registerTool(pluginCtx, {
              exposedName,
              pluginId,
              toolName: contract.name,
              version,
              artifactSha256: proc.artifactSha256,
              fiberUid,
              realm,
              isBuiltin: false,
              contract,
              execute: async (args: unknown, caller: CallerChain): Promise<InvokeResp> => {
                const invokeReq: InvokeReq = {
                  user_id: caller.userId,
                  session_id: caller.sessionId,
                  thread_id: caller.threadId,
                  turn_id: caller.turnId,
                  step_id: caller.stepId,
                  workspace_id: caller.workspaceId,
                  trace_id: caller.traceId,
                  plugin_id: pluginId,
                  tool_name: contract.name,
                  arguments: args,
                };
                return proc.call<InvokeResp>('tool.invoke', invokeReq, contract.timeout_ms ?? 30_000);
              },
            });
          }
        }

        for (const cmd of cliCommands) {
          this.ctx.tools.registerCLICommand(pluginCtx, cmd, realm, fiberUid);
        }

        for (const cap of hs.manifest.provides ?? []) {
          this.registerCapability(cap, `${key}:${fiberUid}`);
        }

        pluginCtx.effect(() => {
          return () => {
            this.unregisterCapabilities(`${key}:${fiberUid}`);
          };
        });
      },
    });

    const record: LoadedGoPluginRecord = {
      pluginId,
      version,
      artifactSha256: proc.artifactSha256,
      binaryPath: opts.binaryPath,
      realm,
      fiberUid: String(fiber.uid),
      status: 'ACTIVE',
      provides: hs.manifest.provides ?? [],
      requires: hs.manifest.requires ?? [],
      tools: exposedNames,
      cliCommands,
      pid: hs.pid,
    };

    this.slots.set(key, {
      record,
      manifest: hs.manifest,
      process: proc,
      fiber,
      options: opts,
    });

    return { ...record };
  }

  private async disposeSlot(key: string, shutdownProc: boolean): Promise<void> {
    const slot = this.slots.get(key);
    if (!slot) return;
    this.slots.delete(key);
    await slot.fiber.dispose();
    if (shutdownProc) {
      await slot.process.shutdown(1000);
    }
  }
}
