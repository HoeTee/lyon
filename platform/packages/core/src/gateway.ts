import { createServer, type IncomingMessage, type Server, type ServerResponse } from 'node:http';
import type { Context } from '@deepseek-ai/cordis';
import type { CLICommandSpec } from './types.js';

/**
 * Canonical slash command routing matrix aligned with king-ly01/lyon-business@53ce674
 * while strictly preserving Brain / Hands / Harness separation.
 */
export const ALIGNED_SLASH_COMMANDS: readonly CLICommandSpec[] = [
  // 1. Harness-local UI & local peripheral commands
  { name: '/help', aliases: ['/?'], description: 'Show command help', route: 'LOCAL_UI', args_mode: 'none' },
  { name: '/exit', aliases: ['/quit', '/q'], description: 'Exit CLI session', route: 'LOCAL_UI', args_mode: 'none' },
  { name: '/clear', description: 'Clear screen while keeping active session', route: 'LOCAL_UI', args_mode: 'none' },
  { name: '/theme', description: 'Switch UI theme (edge | sigil)', route: 'LOCAL_UI', args_mode: 'optional' },
  { name: '/density', description: 'Switch density (rich | compact | plain)', route: 'LOCAL_UI', args_mode: 'optional' },
  { name: '/language', aliases: ['/lang'], description: 'Switch UI language', route: 'LOCAL_UI', args_mode: 'optional' },
  { name: '/verbose', description: 'Toggle verbose tool detail', route: 'LOCAL_UI', args_mode: 'none' },
  { name: '/copy', description: 'Copy last/code/thinking/all output', route: 'LOCAL_UI', args_mode: 'optional' },
  { name: '/copy-mode', description: 'Toggle terminal copy mode', route: 'LOCAL_UI', args_mode: 'optional' },
  { name: '/export', description: 'Export thread transcript locally', route: 'LOCAL_UI', args_mode: 'optional' },
  { name: '/update', description: 'Check or apply CLI binary updates', route: 'LOCAL_UI', args_mode: 'optional' },
  { name: '/voice', description: 'Local voice capture (Alt+V) bridging text to Brain', route: 'LOCAL_BRIDGE', args_mode: 'optional' },
  { name: '/desktop', description: 'Local desktop perception/reflex bridge', route: 'LOCAL_BRIDGE', args_mode: 'optional' },

  // 2. Brain control commands (Harness thin shell -> /v1 -> Brain)
  { name: '/new', description: 'Start a new thread', route: 'BRAIN', args_mode: 'none' },
  { name: '/sessions', aliases: ['/list'], description: 'List sessions/threads', route: 'BRAIN', args_mode: 'optional' },
  { name: '/resume', description: 'Resume an existing thread', route: 'BRAIN', args_mode: 'optional' },
  { name: '/fork', description: 'Fork the current thread', route: 'BRAIN', args_mode: 'optional' },
  { name: '/rename', description: 'Rename the current thread', route: 'BRAIN', args_mode: 'optional' },
  { name: '/compact', description: 'Compact thread context on Brain', route: 'BRAIN', args_mode: 'none' },
  { name: '/handoff', description: 'Generate session handoff summary', route: 'BRAIN', args_mode: 'optional' },
  { name: '/pin', description: 'Pin context item on Brain', route: 'BRAIN', args_mode: 'required' },
  { name: '/unpin', description: 'Unpin context item on Brain', route: 'BRAIN', args_mode: 'required' },
  { name: '/btw', description: 'Ask a side question without polluting main thread', route: 'BRAIN', args_mode: 'required' },
  { name: '/timeline', description: 'Show thread event timeline', route: 'BRAIN', args_mode: 'none' },
  { name: '/context', description: 'Inspect current context budget', route: 'BRAIN', args_mode: 'none' },
  { name: '/usage', description: 'Inspect token and cost usage', route: 'BRAIN', args_mode: 'none' },
  { name: '/status', description: 'Show thread and platform status', route: 'BRAIN', args_mode: 'none' },
  { name: '/models', aliases: ['/model'], description: 'Select or set default model', route: 'BRAIN', args_mode: 'optional' },
  { name: '/effort', description: 'Set reasoning effort level', route: 'BRAIN', args_mode: 'optional' },
  { name: '/thinking', aliases: ['/think'], description: 'Toggle thinking visibility', route: 'BRAIN', args_mode: 'optional' },
  { name: '/mode', description: 'Switch interaction mode (auto | plan | ask)', route: 'BRAIN', args_mode: 'optional' },
  { name: '/boost', description: 'Boost reasoning budget for next turn', route: 'BRAIN', args_mode: 'optional' },
  { name: '/connect', description: 'Connect platform account / managed provider credentials', route: 'BRAIN', args_mode: 'none' },
  { name: '/permissions', aliases: ['/perm'], description: 'Manage execution permission policy', route: 'BRAIN', args_mode: 'optional' },
  { name: '/trust', description: 'Manage workspace trust policy on Brain', route: 'BRAIN', args_mode: 'optional' },
  { name: '/memory', description: 'Inspect lightweight saved memories on Brain', route: 'BRAIN', args_mode: 'optional' },
  { name: '/remember', description: 'Save a memory entry on Brain', route: 'BRAIN', args_mode: 'required' },
  { name: '/forget', description: 'Remove a memory entry on Brain', route: 'BRAIN', args_mode: 'required' },
  { name: '/skills', aliases: ['/skill'], description: 'List or manage skills', route: 'BRAIN', args_mode: 'optional' },
  { name: '/mcps', aliases: ['/mcp'], description: 'List or manage MCP servers', route: 'BRAIN', args_mode: 'optional' },
  { name: '/plugins', aliases: ['/market'], description: 'Manage hot-pluggable Go plugins', route: 'BRAIN', args_mode: 'optional' },
  { name: '/hooks', description: 'Inspect active hooks', route: 'BRAIN', args_mode: 'optional' },
  { name: '/agents', aliases: ['/bot', '/bots'], description: 'Manage peer Bots / sub-agents', route: 'BRAIN', args_mode: 'optional' },
  { name: '/swarm', description: 'Run or inspect swarm workers', route: 'BRAIN', args_mode: 'optional' },
  { name: '/workflow', description: 'Run or resume DAG workflows', route: 'BRAIN', args_mode: 'optional' },
  { name: '/review', description: 'Request code review from Brain', route: 'BRAIN', args_mode: 'optional' },

  // 3. Hands workspace commands (Harness -> /v1 -> Brain -> ws-daemon / object store)
  { name: '/diff', description: 'Show workspace diff via Brain/Hands (read-only no-wake)', route: 'HANDS', args_mode: 'none' },
  { name: '/cd', description: 'Change active workspace directory via Brain/Hands', route: 'HANDS', args_mode: 'optional' },
  { name: '/add-dir', aliases: ['/add_dir'], description: 'Attach extra workspace directory via Brain/Hands', route: 'HANDS', args_mode: 'optional' },
  { name: '/worktrees', aliases: ['/worktree'], description: 'List or manage git worktrees via Brain/Hands', route: 'HANDS', args_mode: 'optional' },
  { name: '/undo', description: 'Revert last turn workspace file edits via Brain/Hands', route: 'HANDS', args_mode: 'none' },
  { name: '/redo', description: 'Re-apply reverted workspace file edits via Brain/Hands', route: 'HANDS', args_mode: 'none' },
  { name: '/tasks', description: 'Inspect background workspace tasks via Brain/Hands', route: 'HANDS', args_mode: 'optional' },
  { name: '/sandbox', description: 'Inspect or trial workspace sandbox via Brain/Hands', route: 'HANDS', args_mode: 'optional' },

  // 4. Cross-plane diagnostic
  { name: '/doctor', description: 'Aggregate Harness + Brain + Hands diagnostics', route: 'AGGREGATE', args_mode: 'none' },
];

async function readJsonBody(req: IncomingMessage): Promise<Record<string, unknown>> {
  const chunks: Buffer[] = [];
  for await (const chunk of req) {
    chunks.push(Buffer.isBuffer(chunk) ? chunk : Buffer.from(chunk));
  }
  const raw = Buffer.concat(chunks).toString('utf8').trim();
  if (!raw) return {};
  return JSON.parse(raw) as Record<string, unknown>;
}

function sendJson(res: ServerResponse, status: number, body: unknown): void {
  const raw = JSON.stringify(body);
  res.writeHead(status, {
    'Content-Type': 'application/json; charset=utf-8',
    'Content-Length': Buffer.byteLength(raw),
  });
  res.end(raw);
}

export interface V1GatewayOptions {
  /** Heartbeat interval for SSE connections in milliseconds (default: 15000). */
  sseHeartbeatMs?: number;
}

function writeSSEFrame(
  res: ServerResponse,
  event: string,
  data: unknown,
  id?: string | number,
): void {
  if (res.writableEnded || res.destroyed) return;
  let frame = '';
  if (id !== undefined) {
    frame += `id: ${id}\n`;
  }
  frame += `event: ${event}\n`;
  frame += `data: ${JSON.stringify(data)}\n\n`;
  res.write(frame);
}

/**
 * /v1 HTTP Gateway backed by the Cordis platform core.
 * Strictly additive to contracts/v1/openapi.yaml.
 */
export function createV1GatewayServer(ctx: Context, opts: V1GatewayOptions = {}): Server {
  const sseHeartbeatMs = opts.sseHeartbeatMs ?? 15_000;
  const activeSSECleanups = new Set<() => void>();
  let accountFeedSeq = 0;

  const server = createServer(async (req, res) => {
    const url = new URL(req.url ?? '/', 'http://127.0.0.1');
    const method = req.method ?? 'GET';

    try {
      if (method === 'GET' && url.pathname === '/healthz') {
        sendJson(res, 200, {
          status: 'ok',
          runtime: 'lyon-platform-ts-cordis',
          plugins_active: ctx.goPlugins.listPlugins().length,
          active_sse_streams: activeSSECleanups.size,
        });
        return;
      }

      if (method === 'GET' && url.pathname === '/v1/events/stream') {
        const threadId = url.searchParams.get('thread_id') ?? undefined;
        const requestedPlane = url.searchParams.get('plane');
        const plane: 'account' | 'thread' =
          requestedPlane === 'thread' || (requestedPlane !== 'account' && Boolean(threadId))
            ? 'thread'
            : 'account';
        const realm = url.searchParams.get('realm') ?? 'global';
        const rawCursor =
          url.searchParams.get('cursor') ??
          (typeof req.headers['last-event-id'] === 'string' ? req.headers['last-event-id'] : '0');
        const parsedCursor = Number.parseInt(rawCursor, 10);
        const cursor = Number.isFinite(parsedCursor) && parsedCursor > 0 ? parsedCursor : 0;

        res.writeHead(200, {
          'Content-Type': 'text/event-stream; charset=utf-8',
          'Cache-Control': 'no-cache, no-transform',
          Connection: 'keep-alive',
          'X-Accel-Buffering': 'no',
        });
        res.flushHeaders?.();

        let closed = false;
        let lastSentThreadSeq = cursor;

        writeSSEFrame(res, 'connected', {
          plane,
          thread_id: threadId ?? null,
          realm,
          cursor,
          runtime: 'lyon-platform-ts-cordis',
          timestamp: new Date().toISOString(),
        });

        // Replay durable events on Plane 2 after the caller's cursor.
        if (plane === 'thread' && threadId) {
          for (const ev of ctx.state.getEvents(threadId)) {
            if (ev.seq > lastSentThreadSeq) {
              lastSentThreadSeq = ev.seq;
              writeSSEFrame(res, 'durable', ev, ev.seq);
            }
          }
        }

        const unsubscribe = ctx.state.onThreadEvent((ev) => {
          if (closed) return;
          if (plane === 'thread') {
            if (threadId && ev.threadId === threadId && ev.seq > lastSentThreadSeq) {
              lastSentThreadSeq = ev.seq;
              writeSSEFrame(res, 'durable', ev, ev.seq);
            }
          } else {
            accountFeedSeq += 1;
            writeSSEFrame(
              res,
              'user_feed',
              {
                feed_seq: accountFeedSeq,
                kind: ev.kind,
                thread_id: ev.threadId,
                event_id: ev.eventId,
                payload: ev.payload,
                created_at: ev.createdAt,
              },
              accountFeedSeq,
            );
          }
        });

        const heartbeatTimer = setInterval(() => {
          if (closed) return;
          writeSSEFrame(res, 'heartbeat', {
            plane,
            timestamp: new Date().toISOString(),
          });
        }, sseHeartbeatMs);
        heartbeatTimer.unref?.();

        const cleanup = (): void => {
          if (closed) return;
          closed = true;
          clearInterval(heartbeatTimer);
          unsubscribe();
          activeSSECleanups.delete(cleanup);
          if (!res.writableEnded) {
            res.end();
          }
        };

        activeSSECleanups.add(cleanup);
        req.on('close', cleanup);
        req.on('aborted', cleanup);
        res.on('close', cleanup);
        res.on('error', cleanup);
        return;
      }

      if (method === 'GET' && url.pathname === '/v1/capabilities') {
        const realm = url.searchParams.get('realm') ?? 'global';
        const dynamicCmds = ctx.tools.listCLICommands(realm);
        sendJson(res, 200, {
          api_major: 1,
          contract_version: '1.1.0',
          runtime_version: 'lyon-platform-ts-cordis',
          api_version: 'v1',
          platform_core: 'ts-cordis',
          plugin_runtime: 'go-subprocess',
          decoupling_mode: 'brain-hands-harness',
          features: {
            go_plugins: true,
            native_tool_snapshots: true,
            slash_commands_v2: true,
            dual_plane_sse: true,
          },
          slash_commands: [...ALIGNED_SLASH_COMMANDS, ...dynamicCmds],
          active_plugins: ctx.goPlugins.listPlugins(realm).map((p) => ({
            id: p.pluginId,
            version: p.version,
            status: p.status,
            tools: p.tools,
            cli_commands: p.cliCommands,
          })),
        });
        return;
      }

      if (method === 'GET' && url.pathname === '/v1/plugins') {
        const realm = url.searchParams.get('realm') ?? undefined;
        sendJson(res, 200, { plugins: ctx.goPlugins.listPlugins(realm) });
        return;
      }

      if (method === 'POST' && url.pathname === '/v1/plugins/load') {
        const body = await readJsonBody(req);
        const rec = await ctx.goPlugins.load({
          binaryPath: String(body.binary_path ?? ''),
          realm: body.realm ? String(body.realm) : 'global',
          exposeTools: body.expose_tools !== false,
        });
        sendJson(res, 200, { plugin: rec });
        return;
      }

      if (method === 'POST' && url.pathname === '/v1/plugins/upgrade') {
        const body = await readJsonBody(req);
        const rec = await ctx.goPlugins.upgrade(String(body.plugin_id ?? ''), {
          binaryPath: String(body.binary_path ?? ''),
          realm: body.realm ? String(body.realm) : 'global',
          exposeTools: body.expose_tools !== false,
        });
        sendJson(res, 200, { plugin: rec });
        return;
      }

      if (method === 'POST' && url.pathname === '/v1/plugins/unload') {
        const body = await readJsonBody(req);
        await ctx.goPlugins.unload(
          String(body.plugin_id ?? ''),
          body.realm ? String(body.realm) : 'global',
        );
        sendJson(res, 200, { unloaded: true });
        return;
      }

      const cmdMatch = url.pathname.match(/^\/v1\/threads\/([^/]+)\/commands$/);
      if (method === 'POST' && cmdMatch) {
        const threadId = decodeURIComponent(cmdMatch[1]!);
        const body = await readJsonBody(req);
        const command = String(body.command ?? '');
        const args = String(body.args ?? '');
        const realm = body.realm ? String(body.realm) : 'global';

        const matched = ctx.tools
          .listCLICommands(realm)
          .find((c) => c.name === command || c.aliases?.includes(command));
        if (!matched?.plugin_id) {
          sendJson(res, 404, { error: 'UNKNOWN_PLUGIN_COMMAND', command });
          return;
        }
        const resp = await ctx.goPlugins.invokeCommand(
          matched.plugin_id,
          {
            command,
            args,
            thread_id: threadId,
            user_id: body.user_id ? String(body.user_id) : undefined,
          },
          realm,
        );
        sendJson(res, 200, resp);
        return;
      }

      sendJson(res, 404, { error: 'NOT_FOUND', path: url.pathname });
    } catch (err) {
      const msg = err instanceof Error ? err.message : String(err);
      sendJson(res, 500, { error: 'INTERNAL_ERROR', message: msg });
    }
  });

  server.on('close', () => {
    for (const cleanup of [...activeSSECleanups]) {
      cleanup();
    }
  });

  return server;
}
