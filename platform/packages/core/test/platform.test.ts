import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { existsSync, mkdirSync, mkdtempSync, rmSync, writeFileSync } from 'node:fs';
import { tmpdir } from 'node:os';
import { join, resolve } from 'node:path';
import { describe, it } from 'node:test';
import {
  ALIGNED_SLASH_COMMANDS,
  createLyonPlatform,
  createV1GatewayServer,
  LYON_BUSINESS_BASE_TOOL_CONTRACTS,
  StaleLeaseError,
} from '../src/index.js';

const REPO_ROOT = resolve(import.meta.dirname, '../../../../..');
const GO_SDK_DIR = join(REPO_ROOT, 'sdk');
const GO_ENV = {
  ...process.env,
  PATH: `/usr/local/go/bin:${process.env.PATH ?? ''}`,
  GOWORK: 'off',
};

const EXPECTED_27_BASE_TOOLS = [
  'apply_patch',
  'ask_question',
  'background_run',
  'browser',
  'delegate',
  'desktop_act',
  'desktop_observe',
  'desktop_windows',
  'edit_file',
  'find_files',
  'grep_search',
  'list_dir',
  'load_skill',
  'manage_task',
  'office_create',
  'orchestrate',
  'read_file',
  'read_tasks',
  'read_tool_output',
  'recall_memory',
  'remember',
  'shell',
  'update_tasks',
  'view_image',
  'web_fetch',
  'web_search',
  'write_file',
] as const;

function writeGoModule(dir: string, moduleName: string, mainGo: string): void {
  mkdirSync(dir, { recursive: true });
  writeFileSync(
    join(dir, 'go.mod'),
    `module ${moduleName}\n\ngo 1.24\n\nrequire github.com/king-ly01/lyon-sdk v0.0.0\n\nreplace github.com/king-ly01/lyon-sdk => ${GO_SDK_DIR}\n`,
    'utf8',
  );
  writeFileSync(join(dir, 'main.go'), mainGo, 'utf8');
}

/**
 * Compiles the real `plugins/freefall` Go binary when present in the repo.
 * When running in a parallel zone branch where `plugins/freefall/main.go` has not merged yet,
 * writes and compiles a real minimal Go plugin using `sdk/pluginv1` inside `tmpDir` so the
 * test suite ALWAYS exercises a real compiled Go subprocess over NDJSON JSON-RPC 2.0.
 */
function buildFreefallOrFallbackBinary(tmpDir: string): string {
  const binPath = join(tmpDir, 'lyon-freefall');
  const repoFreefallDir = join(REPO_ROOT, 'plugins/freefall');
  if (existsSync(join(repoFreefallDir, 'main.go'))) {
    execFileSync('go', ['build', '-o', binPath, '.'], {
      cwd: repoFreefallDir,
      env: GO_ENV,
      stdio: 'pipe',
    });
    return binPath;
  }

  const fallbackDir = join(tmpDir, 'fallback-freefall');
  writeGoModule(
    fallbackDir,
    'lyon-fallback-freefall',
    `package main

import (
	"context"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/king-ly01/lyon-sdk/pluginv1"
)

type observeReq struct {
	IncludeScreenshot bool \`json:"include_screenshot"\`
	SimulateDelayMS   int  \`json:"simulate_delay_ms"\`
}

type observeResp struct {
	PluginVersion     string \`json:"plugin_version"\`
	UserID            string \`json:"user_id"\`
	IncludeScreenshot bool   \`json:"include_screenshot"\`
}

func main() {
	version := os.Getenv("LYON_FREEFALL_VERSION")
	if version == "" {
		version = "1.0.0"
	}

	srv := pluginv1.NewServer(pluginv1.PluginManifest{
		ID:          "lyon/freefall",
		Name:        "freefall",
		Version:     version,
		Kind:        pluginv1.PackageKindToolPack,
		Description: "Minimal compiled Go fallback plugin for parallel platform tests",
		Provides:    []string{"lyon/freefall@v1"},
		Requires:    []string{"lyon/core@v1"},
	})

	_ = srv.RegisterTool(pluginv1.ToolContract{
		Name:         "observe",
		Description:  "Observe desktop state via Freefall bridge",
		ReadOnlyHint: true,
	}, pluginv1.Handle(func(ctx context.Context, req observeReq) (observeResp, error) {
		if req.SimulateDelayMS > 0 {
			select {
			case <-time.After(time.Duration(req.SimulateDelayMS) * time.Millisecond):
			case <-ctx.Done():
				return observeResp{}, ctx.Err()
			}
		}
		meta, _ := pluginv1.InvocationMetaFromContext(ctx)
		return observeResp{
			PluginVersion:     version,
			UserID:            meta.UserID,
			IncludeScreenshot: req.IncludeScreenshot,
		}, nil
	}))

	_ = srv.RegisterCommand(pluginv1.CLICommandSpec{
		Name:        "/freefall",
		Aliases:     []string{"/ff"},
		Description: "Control local Freefall voice & desktop bridge",
		Route:       "LOCAL_BRIDGE",
		ArgsMode:    "optional",
	}, func(_ context.Context, req pluginv1.CommandReq) (pluginv1.CommandResp, error) {
		args := strings.TrimSpace(req.Args)
		return pluginv1.CommandResp{
			Output: fmt.Sprintf("freefall(%s) ok: %s", version, args),
		}, nil
	})

	if err := srv.ServeStdio(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
`,
  );

  execFileSync('go', ['build', '-o', binPath, '.'], {
    cwd: fallbackDir,
    env: GO_ENV,
    stdio: 'pipe',
  });
  return binPath;
}

/**
 * Compiles a configurable real Go plugin backed by `sdk/pluginv1` for lifecycle hardening tests
 * (missing dependency rejection, cascading unload, and failed-upgrade rollback).
 */
function buildLifecycleTestPluginBinary(tmpDir: string): string {
  const srcDir = join(tmpDir, 'lifecycle-plugin');
  const binPath = join(tmpDir, 'lyon-lifecycle-test');

  writeGoModule(
    srcDir,
    'lyon-lifecycle-test',
    `package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/king-ly01/lyon-sdk/pluginv1"
)

func splitCSV(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

type pingReq struct {
	Message string \`json:"message"\`
}

type pingResp struct {
	PluginID string \`json:"plugin_id"\`
	Version  string \`json:"version"\`
	Message  string \`json:"message"\`
}

func main() {
	if os.Getenv("LYON_TEST_CRASH_ON_START") == "1" {
		fmt.Fprintln(os.Stderr, "simulated fatal crash on startup")
		os.Exit(2)
	}

	if os.Getenv("LYON_TEST_BAD_HANDSHAKE") == "1" {
		scanner := bufio.NewScanner(os.Stdin)
		if scanner.Scan() {
			var req pluginv1.RPCRequest
			_ = json.Unmarshal(scanner.Bytes(), &req)
			bad := pluginv1.RPCResponse{
				JSONRPC: "2.0",
				ID:      req.ID,
				Result: map[string]any{
					"protocol_version": "unsupported/v0",
					"ready":            false,
				},
			}
			b, _ := json.Marshal(bad)
			fmt.Println(string(b))
		}
		return
	}

	pluginID := os.Getenv("LYON_TEST_PLUGIN_ID")
	if pluginID == "" {
		pluginID = "lyon/test-plugin"
	}
	version := os.Getenv("LYON_TEST_VERSION")
	if version == "" {
		version = "1.0.0"
	}
	toolName := os.Getenv("LYON_TEST_TOOL_NAME")
	if toolName == "" {
		toolName = "ping"
	}
	cmdName := os.Getenv("LYON_TEST_CMD_NAME")

	srv := pluginv1.NewServer(pluginv1.PluginManifest{
		ID:       pluginID,
		Name:     pluginID,
		Version:  version,
		Kind:     pluginv1.PackageKindToolPack,
		Provides: splitCSV(os.Getenv("LYON_TEST_PROVIDES")),
		Requires: splitCSV(os.Getenv("LYON_TEST_REQUIRES")),
	})

	_ = srv.RegisterTool(pluginv1.ToolContract{
		Name:         toolName,
		Description:  "Lifecycle test tool",
		ReadOnlyHint: true,
	}, pluginv1.Handle(func(_ context.Context, req pingReq) (pingResp, error) {
		return pingResp{
			PluginID: pluginID,
			Version:  version,
			Message:  req.Message,
		}, nil
	}))

	if cmdName != "" {
		_ = srv.RegisterCommand(pluginv1.CLICommandSpec{
			Name:        cmdName,
			Description: "Lifecycle test command",
			Route:       "BRAIN",
			ArgsMode:    "optional",
		}, func(_ context.Context, req pluginv1.CommandReq) (pluginv1.CommandResp, error) {
			return pluginv1.CommandResp{Output: pluginID + ":" + version + ":" + req.Args}, nil
		})
	}

	if err := srv.ServeStdio(context.Background()); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}
`,
  );

  execFileSync('go', ['build', '-o', binPath, '.'], {
    cwd: srcDir,
    env: GO_ENV,
    stdio: 'pipe',
  });
  return binPath;
}

interface ParsedSSEEvent {
  id?: string;
  event: string;
  data: Record<string, unknown>;
}

async function readSSEUntil(
  reader: ReadableStreamDefaultReader<Uint8Array>,
  predicate: (events: ParsedSSEEvent[]) => boolean,
  timeoutMs = 3000,
): Promise<ParsedSSEEvent[]> {
  const decoder = new TextDecoder();
  const events: ParsedSSEEvent[] = [];
  let buffer = '';

  const deadline = Date.now() + timeoutMs;
  while (Date.now() < deadline) {
    const remaining = Math.max(1, deadline - Date.now());
    let timer: NodeJS.Timeout | undefined;
    const timeoutPromise = new Promise<never>((_, reject) => {
      timer = setTimeout(() => reject(new Error(`SSE timed out after ${timeoutMs}ms`)), remaining);
    });
    let result: Awaited<ReturnType<typeof reader.read>>;
    try {
      result = await Promise.race([reader.read(), timeoutPromise]);
    } finally {
      if (timer) clearTimeout(timer);
    }
    const { value, done } = result;
    if (done) break;
    buffer += decoder.decode(value, { stream: true });

    let sepIdx = buffer.indexOf('\n\n');
    while (sepIdx !== -1) {
      const rawBlock = buffer.slice(0, sepIdx);
      buffer = buffer.slice(sepIdx + 2);
      sepIdx = buffer.indexOf('\n\n');

      let eventName = 'message';
      let id: string | undefined;
      const dataLines: string[] = [];
      for (const line of rawBlock.split('\n')) {
        if (line.startsWith('event:')) eventName = line.slice(6).trim();
        else if (line.startsWith('id:')) id = line.slice(3).trim();
        else if (line.startsWith('data:')) dataLines.push(line.slice(5).trim());
      }
      if (dataLines.length > 0) {
        events.push({
          id,
          event: eventName,
          data: JSON.parse(dataLines.join('\n')) as Record<string, unknown>,
        });
      }
    }

    if (predicate(events)) return events;
  }

  return events;
}

describe('Lyon TS Cordis Platform Core', () => {
  it('enforces LeaseGuard monotonic epoch fencing, 7-state tasks, EffectSandwich, and fork', async () => {
    const ctx = await createLyonPlatform();

    const now = Date.now();
    const leaseA = ctx.state.claimLease('thr_1', 'node-A', 100, now);
    assert.equal(leaseA.leaseEpoch, 1);

    // Node B cannot steal active lease before expiry
    assert.throws(() => ctx.state.claimLease('thr_1', 'node-B', 100, now + 50), /LEASE_HELD/);

    // After expiry, node B takes over with epoch=2 (long TTL so subsequent assertLease passes)
    const leaseB = ctx.state.claimLease('thr_1', 'node-B', 60_000, now + 200);
    assert.equal(leaseB.leaseEpoch, 2);

    // Stale node A is physically blocked by fencing token
    assert.throws(
      () => ctx.state.appendEvent(leaseA, 'assistant_msg', { text: 'split brain' }),
      StaleLeaseError,
    );

    // Node B appends events, executes EffectSandwich with UNKNOWN reconciliation, and forks
    ctx.state.appendEvent(leaseB, 'user_msg', { text: 'hello' });
    ctx.state.appendEvent(leaseB, 'assistant_msg', { text: 'world' });
    assert.equal(ctx.state.forkThread('thr_1', 'thr_fork', 1), 1);
    assert.equal(ctx.state.getEvents('thr_fork').length, 1);

    assert.equal(ctx.state.transitionTask('task_1', 'QUEUED'), 'QUEUED');
    assert.equal(ctx.state.transitionTask('task_1', 'RUNNING'), 'RUNNING');
    assert.equal(ctx.state.transitionTask('task_1', 'SUCCEEDED'), 'SUCCEEDED');
    assert.throws(() => ctx.state.transitionTask('task_1', 'RUNNING'), /INVALID_TASK_TRANSITION/);

    const eff = ctx.state.beginEffect(leaseB, {
      turnId: 'trn_1',
      stepId: 'stp_1',
      toolName: 'lyon__freefall__run_task',
      args: { instruction: 'open calendar' },
    });
    assert.equal(eff.status, 'PENDING');
    const unknown = ctx.state.settleEffect(leaseB, eff.effectId, 'UNKNOWN', 'network timeout');
    assert.equal(unknown.status, 'UNKNOWN');
    const reconciled = ctx.state.reconcileUnknownEffect(eff.effectId, 'SUCCEEDED', 'verified on host');
    assert.equal(reconciled.status, 'SUCCEEDED');
  });

  it('exposes exact 27 lyon-business base tools and zero plugin_invoke/tools_search/tools_describe', async () => {
    const ctx = await createLyonPlatform();
    const snap = ctx.tools.createSnapshot({ realm: 'user:u1' });

    assert.equal(LYON_BUSINESS_BASE_TOOL_CONTRACTS.length, 27);
    assert.equal(snap.tools.length, 27);

    const actualSorted: string[] = snap.tools.map((t) => t.exposedName).sort();
    assert.deepEqual(actualSorted, [...EXPECTED_27_BASE_TOOLS]);

    const nameSet = new Set<string>(actualSorted);
    assert.equal(nameSet.size, 27);
    assert.equal(nameSet.has('plugin_invoke'), false);
    assert.equal(nameSet.has('tools_search'), false);
    assert.equal(nameSet.has('tools_describe'), false);
  });

  it('loads real compiled Go lyon/freefall plugin, records provenance, zero-downtime hot-upgrades, and cleans up on unload', async () => {
    const tmp = mkdtempSync(join(tmpdir(), 'lyon-go-plugin-test-'));
    const ctx = await createLyonPlatform();
    const server = createV1GatewayServer(ctx);

    try {
      const binPath = buildFreefallOrFallbackBinary(tmp);

      // 1. Load v1.0.0 Go plugin into TS Cordis core
      const recV1 = await ctx.goPlugins.load({
        binaryPath: binPath,
        env: { LYON_FREEFALL_VERSION: '1.0.0' },
        realm: 'global',
        exposeTools: true,
      });
      assert.equal(recV1.pluginId, 'lyon/freefall');
      assert.equal(recV1.version, '1.0.0');
      assert.equal(recV1.status, 'ACTIVE');
      assert.ok(recV1.tools.includes('lyon__freefall__observe'));
      assert.ok(recV1.cliCommands.some((c) => c.name === '/freefall' && c.aliases?.includes('/ff')));

      // 2. Verify /v1/capabilities exposes aligned slash commands + dynamic /freefall plugin command
      await new Promise<void>((res) => server.listen(0, '127.0.0.1', () => res()));
      const addr = server.address();
      assert.ok(addr && typeof addr === 'object');
      const capResp = await fetch(`http://127.0.0.1:${addr.port}/v1/capabilities`);
      assert.equal(capResp.status, 200);
      const caps = (await capResp.json()) as {
        features: Record<string, boolean>;
        slash_commands: Array<{ name: string; route?: string }>;
      };
      assert.equal(caps.features.dual_plane_sse, true);
      assert.ok(caps.slash_commands.length >= ALIGNED_SLASH_COMMANDS.length + 1);
      assert.ok(caps.slash_commands.some((c) => c.name === '/freefall' && c.route === 'LOCAL_BRIDGE'));
      assert.ok(caps.slash_commands.some((c) => c.name === '/clear' && c.route === 'LOCAL_UI'));
      assert.ok(caps.slash_commands.some((c) => c.name === '/diff' && c.route === 'HANDS'));

      // 3. Per-step snapshot keeps 27 builtins first, followed by sorted plugin tools
      const snapV1 = ctx.tools.createSnapshot({ realm: 'user:alice' });
      assert.ok(snapV1.tools.slice(0, 27).every((t) => t.isBuiltin));
      assert.ok(snapV1.tools.slice(27).every((t) => !t.isBuiltin));
      assert.ok(snapV1.tools.some((t) => t.exposedName === 'lyon__freefall__observe'));

      const caller = {
        userId: 'alice',
        threadId: 'thr_1',
        turnId: 'trn_1',
        stepId: 'stp_1',
      };
      const inv1 = await ctx.tools.invoke(
        snapV1.snapshotId,
        'lyon__freefall__observe',
        { include_screenshot: false },
        caller,
      );
      assert.equal(Boolean(inv1.response.is_error), false);
      const data1 = inv1.response.data as { plugin_version: string; user_id: string };
      assert.equal(data1.plugin_version, '1.0.0');
      assert.equal(data1.user_id, 'alice');
      assert.equal(inv1.provenance.plugin_id, 'lyon/freefall');
      assert.equal(inv1.provenance.version, '1.0.0');
      assert.equal(inv1.provenance.artifact_sha256, recV1.artifactSha256);

      // 4. Zero-downtime hot upgrade (v1.0.0 -> v1.1.0) while an in-flight v1 call is running
      const inFlightV1 = ctx.tools.invoke(
        snapV1.snapshotId,
        'lyon__freefall__observe',
        { simulate_delay_ms: 80 },
        { ...caller, stepId: 'stp_inflight' },
      );
      await new Promise((r) => setTimeout(r, 15));

      const recV2 = await ctx.goPlugins.upgrade('lyon/freefall', {
        binaryPath: binPath,
        env: { LYON_FREEFALL_VERSION: '1.1.0' },
        realm: 'global',
        exposeTools: true,
      });
      assert.equal(recV2.version, '1.1.0');
      assert.notEqual(recV2.fiberUid, recV1.fiberUid);

      // In-flight v1 call must complete cleanly without interruption!
      const inFlightRes = await inFlightV1;
      assert.equal(Boolean(inFlightRes.response.is_error), false);
      assert.equal((inFlightRes.response.data as { plugin_version: string }).plugin_version, '1.0.0');

      // New snapshot routes immediately to v1.1.0
      const snapV2 = ctx.tools.createSnapshot({ realm: 'user:alice' });
      const inv2 = await ctx.tools.invoke(snapV2.snapshotId, 'lyon__freefall__observe', {}, caller);
      assert.equal((inv2.response.data as { plugin_version: string }).plugin_version, '1.1.0');

      // 5. Invoke /ff command via /v1/threads/:id/commands
      const cmdResp = await fetch(`http://127.0.0.1:${addr.port}/v1/threads/thr_1/commands`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ command: '/ff', args: 'mode dry-run', user_id: 'alice' }),
      });
      assert.equal(cmdResp.status, 200);
      const cmdJson = (await cmdResp.json()) as { output: string };
      assert.match(cmdJson.output, /dry-run/);

      // 6. Unload plugin -> Cordis LIFO cleanup removes both tools & /freefall command
      await ctx.goPlugins.unload('lyon/freefall', 'global');
      const snapAfter = ctx.tools.createSnapshot({ realm: 'user:alice' });
      assert.equal(snapAfter.tools.some((t) => t.pluginId === 'lyon/freefall'), false);
      assert.equal(ctx.tools.listCLICommands().some((c) => c.name === '/freefall'), false);

      // Invoking removed tool against old snapshot returns UNKNOWN_TOOL with available tool list
      const afterUnload = await ctx.tools.invoke(snapV2.snapshotId, 'lyon__freefall__observe', {}, caller);
      assert.equal(afterUnload.response.is_error, true);
      assert.equal(afterUnload.response.error_code, 'UNKNOWN_TOOL');

      // 7. Dictation-only mode (exposeTools: false) adds /freefall command with ZERO model tools!
      await ctx.goPlugins.load({
        binaryPath: binPath,
        env: { LYON_FREEFALL_VERSION: '1.1.0' },
        realm: 'user:bob',
        exposeTools: false,
      });
      const bobSnap = ctx.tools.createSnapshot({ realm: 'user:bob' });
      assert.equal(bobSnap.tools.length, 27);
      assert.ok(ctx.tools.listCLICommands('user:bob').some((c) => c.name === '/freefall'));
    } finally {
      server.close();
      server.closeAllConnections?.();
      await ctx.goPlugins.shutdownAll();
      rmSync(tmp, { recursive: true, force: true });
    }
  });

  it('rejects Go plugins with missing requires (UNSATISFIED_DEPENDENCIES), cascades provider unloads, and rolls back failed upgrades', async () => {
    const tmp = mkdtempSync(join(tmpdir(), 'lyon-go-lifecycle-test-'));
    const ctx = await createLyonPlatform();

    try {
      const binPath = buildLifecycleTestPluginBinary(tmp);

      // 1. Dependency rejection: missing required capability must throw UNSATISFIED_DEPENDENCIES
      await assert.rejects(
        () =>
          ctx.goPlugins.load({
            binaryPath: binPath,
            env: {
              LYON_TEST_PLUGIN_ID: 'lyon/needs-missing',
              LYON_TEST_REQUIRES: 'lyon/core@v1,lyon/nonexistent-cap@v1',
            },
          }),
        /UNSATISFIED_DEPENDENCIES.*lyon\/nonexistent-cap@v1/,
      );
      assert.equal(ctx.goPlugins.listPlugins().some((p) => p.pluginId === 'lyon/needs-missing'), false);

      // 2. Cascading unload: load provider -> load dependent -> unload provider -> both disappear
      const providerRec = await ctx.goPlugins.load({
        binaryPath: binPath,
        env: {
          LYON_TEST_PLUGIN_ID: 'lyon/provider-alpha',
          LYON_TEST_VERSION: '1.0.0',
          LYON_TEST_PROVIDES: 'lyon/cap-alpha@v1',
          LYON_TEST_TOOL_NAME: 'provide',
          LYON_TEST_CMD_NAME: '/alpha-prov',
        },
      });
      assert.equal(providerRec.status, 'ACTIVE');
      assert.equal(ctx.goPlugins.hasCapability('lyon/cap-alpha@v1'), true);

      const consumerRec = await ctx.goPlugins.load({
        binaryPath: binPath,
        env: {
          LYON_TEST_PLUGIN_ID: 'lyon/consumer-beta',
          LYON_TEST_VERSION: '1.0.0',
          LYON_TEST_REQUIRES: 'lyon/cap-alpha@v1',
          LYON_TEST_TOOL_NAME: 'consume',
          LYON_TEST_CMD_NAME: '/beta-cons',
        },
      });
      assert.equal(consumerRec.status, 'ACTIVE');

      const snapBoth = ctx.tools.createSnapshot({ realm: 'user:u1' });
      assert.ok(snapBoth.tools.some((t) => t.exposedName === 'lyon__provider__alpha__provide'));
      assert.ok(snapBoth.tools.some((t) => t.exposedName === 'lyon__consumer__beta__consume'));
      assert.ok(ctx.tools.listCLICommands().some((c) => c.name === '/beta-cons'));

      // Unload provider -> dependent consumer MUST cascade-unload cleanly
      await ctx.goPlugins.unload('lyon/provider-alpha', 'global');
      assert.equal(ctx.goPlugins.hasCapability('lyon/cap-alpha@v1'), false);
      assert.equal(ctx.goPlugins.listPlugins().length, 0);

      const snapAfterCascade = ctx.tools.createSnapshot({ realm: 'user:u1' });
      assert.equal(snapAfterCascade.tools.length, 27);
      assert.equal(
        snapAfterCascade.tools.some((t) => t.pluginId === 'lyon/consumer-beta'),
        false,
      );
      assert.equal(ctx.tools.listCLICommands().some((c) => c.name === '/beta-cons'), false);

      // 3. Failed upgrade rollback: v2 crashes on startup OR fails handshake -> v1 stays ACTIVE & serving
      const stableV1 = await ctx.goPlugins.load({
        binaryPath: binPath,
        env: {
          LYON_TEST_PLUGIN_ID: 'lyon/stable-svc',
          LYON_TEST_VERSION: '1.0.0',
          LYON_TEST_TOOL_NAME: 'ping',
        },
      });
      assert.equal(stableV1.status, 'ACTIVE');

      // Case 3a: v2 crashes immediately on startup
      await assert.rejects(
        () =>
          ctx.goPlugins.upgrade('lyon/stable-svc', {
            binaryPath: binPath,
            env: {
              LYON_TEST_PLUGIN_ID: 'lyon/stable-svc',
              LYON_TEST_VERSION: '2.0.0',
              LYON_TEST_CRASH_ON_START: '1',
            },
          }),
        /exited|not running|EPIPE/i,
      );

      // Case 3b: v2 returns invalid handshake
      await assert.rejects(
        () =>
          ctx.goPlugins.upgrade('lyon/stable-svc', {
            binaryPath: binPath,
            env: {
              LYON_TEST_PLUGIN_ID: 'lyon/stable-svc',
              LYON_TEST_VERSION: '2.0.1',
              LYON_TEST_BAD_HANDSHAKE: '1',
            },
          }),
        /Invalid Go plugin handshake/,
      );

      // Case 3c: v2 requires an unsatisfied dependency
      await assert.rejects(
        () =>
          ctx.goPlugins.upgrade('lyon/stable-svc', {
            binaryPath: binPath,
            env: {
              LYON_TEST_PLUGIN_ID: 'lyon/stable-svc',
              LYON_TEST_VERSION: '2.0.2',
              LYON_TEST_REQUIRES: 'lyon/missing-v2-dep@v1',
            },
          }),
        /UNSATISFIED_DEPENDENCIES/,
      );

      // Verify v1 is completely untouched: still ACTIVE, same fiberUid and pid, still serving calls!
      const activeList = ctx.goPlugins.listPlugins();
      assert.equal(activeList.length, 1);
      assert.equal(activeList[0]?.pluginId, 'lyon/stable-svc');
      assert.equal(activeList[0]?.version, '1.0.0');
      assert.equal(activeList[0]?.status, 'ACTIVE');
      assert.equal(activeList[0]?.fiberUid, stableV1.fiberUid);
      assert.equal(activeList[0]?.pid, stableV1.pid);

      const snapStillV1 = ctx.tools.createSnapshot({ realm: 'user:u1' });
      const resStillV1 = await ctx.tools.invoke(
        snapStillV1.snapshotId,
        'lyon__stable__svc__ping',
        { message: 'still-alive' },
        { userId: 'u1', threadId: 'thr_rb', turnId: 'trn_1', stepId: 'stp_1' },
      );
      assert.equal(Boolean(resStillV1.response.is_error), false);
      assert.deepEqual(resStillV1.response.data, {
        plugin_id: 'lyon/stable-svc',
        version: '1.0.0',
        message: 'still-alive',
      });
    } finally {
      await ctx.goPlugins.shutdownAll();
      rmSync(tmp, { recursive: true, force: true });
    }
  });

  it('serves Dual-Plane SSE on GET /v1/events/stream with connected event, durable/user_feed events, heartbeat, and clean disconnect', async () => {
    const ctx = await createLyonPlatform();
    const server = createV1GatewayServer(ctx, { sseHeartbeatMs: 50 });

    try {
      await new Promise<void>((res) => server.listen(0, '127.0.0.1', () => res()));
      const addr = server.address();
      assert.ok(addr && typeof addr === 'object');
      const baseUrl = `http://127.0.0.1:${addr.port}`;

      const lease = ctx.state.claimLease('thr_sse', 'node-1', 60_000);
      ctx.state.appendEvent(lease, 'user.message', { text: 'initial message' });

      // Plane 2: Thread stream (connected + replay durable seq=1 + live durable seq=2 + heartbeat)
      const acThread = new AbortController();
      const respThread = await fetch(`${baseUrl}/v1/events/stream?plane=thread&thread_id=thr_sse`, {
        signal: acThread.signal,
      });
      assert.equal(respThread.status, 200);
      assert.match(respThread.headers.get('content-type') ?? '', /^text\/event-stream/i);
      assert.match(respThread.headers.get('cache-control') ?? '', /no-cache/i);
      assert.ok(respThread.body);

      const readerThread = respThread.body.getReader();
      const initialEvents = await readSSEUntil(
        readerThread,
        (evs) => evs.some((e) => e.event === 'connected') && evs.some((e) => e.event === 'durable'),
      );
      const connectedEv = initialEvents.find((e) => e.event === 'connected');
      assert.ok(connectedEv);
      assert.equal(connectedEv.data.plane, 'thread');
      assert.equal(connectedEv.data.thread_id, 'thr_sse');

      const replayedEv = initialEvents.find((e) => e.event === 'durable');
      assert.ok(replayedEv);
      assert.equal(replayedEv.id, '1');
      assert.equal(replayedEv.data.kind, 'user.message');

      // Emit a live event while connected and wait for both live durable event and heartbeat
      ctx.state.appendEvent(lease, 'assistant.message', { text: 'live reply' });
      const liveEvents = await readSSEUntil(
        readerThread,
        (evs) =>
          evs.some((e) => e.event === 'durable' && e.id === '2') &&
          evs.some((e) => e.event === 'heartbeat'),
      );
      assert.ok(liveEvents.some((e) => e.event === 'durable' && e.id === '2'));
      assert.ok(liveEvents.some((e) => e.event === 'heartbeat'));

      // Check active_sse_streams is 1 while connected
      const healthOpen = (await (await fetch(`${baseUrl}/healthz`)).json()) as {
        active_sse_streams: number;
      };
      assert.equal(healthOpen.active_sse_streams, 1);

      // Clean disconnect via AbortController
      acThread.abort();
      await readerThread.cancel().catch(() => {});

      // Wait briefly for server socket close cleanup
      for (let i = 0; i < 20; i++) {
        const healthClosed = (await (await fetch(`${baseUrl}/healthz`)).json()) as {
          active_sse_streams: number;
        };
        if (healthClosed.active_sse_streams === 0) break;
        await new Promise((r) => setTimeout(r, 20));
      }
      const healthAfterThread = (await (await fetch(`${baseUrl}/healthz`)).json()) as {
        active_sse_streams: number;
      };
      assert.equal(healthAfterThread.active_sse_streams, 0);

      // Plane 2 cursor resume via Last-Event-ID=1 (must skip seq=1 and replay only seq=2)
      const acResume = new AbortController();
      const respResume = await fetch(`${baseUrl}/v1/events/stream?plane=thread&thread_id=thr_sse`, {
        headers: { 'Last-Event-ID': '1' },
        signal: acResume.signal,
      });
      assert.equal(respResume.status, 200);
      assert.ok(respResume.body);
      const readerResume = respResume.body.getReader();
      const resumedEvents = await readSSEUntil(
        readerResume,
        (evs) => evs.some((e) => e.event === 'durable' && e.id === '2'),
      );
      assert.equal(
        resumedEvents.some((e) => e.event === 'durable' && e.id === '1'),
        false,
      );
      assert.ok(resumedEvents.some((e) => e.event === 'durable' && e.id === '2'));
      acResume.abort();
      await readerResume.cancel().catch(() => {});

      // Plane 1: Account stream (connected + live user_feed + clean disconnect)
      const acAccount = new AbortController();
      const respAccount = await fetch(`${baseUrl}/v1/events/stream?plane=account`, {
        signal: acAccount.signal,
      });
      assert.equal(respAccount.status, 200);
      assert.ok(respAccount.body);
      const readerAccount = respAccount.body.getReader();
      const acctConnected = await readSSEUntil(readerAccount, (evs) =>
        evs.some((e) => e.event === 'connected'),
      );
      assert.equal(acctConnected[0]?.data.plane, 'account');

      ctx.state.appendEvent(lease, 'bot.progress', { step: 'running' });
      const acctFeed = await readSSEUntil(readerAccount, (evs) =>
        evs.some((e) => e.event === 'user_feed'),
      );
      const feedEv = acctFeed.find((e) => e.event === 'user_feed');
      assert.ok(feedEv);
      assert.equal(feedEv.data.kind, 'bot.progress');
      assert.equal(feedEv.data.thread_id, 'thr_sse');

      acAccount.abort();
      await readerAccount.cancel().catch(() => {});
    } finally {
      server.close();
      server.closeAllConnections?.();
      await ctx.goPlugins.shutdownAll();
    }
  });
});
