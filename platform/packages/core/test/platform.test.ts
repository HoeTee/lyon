import assert from 'node:assert/strict';
import { execFileSync } from 'node:child_process';
import { mkdtempSync, rmSync } from 'node:fs';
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

  it('exposes lyon-business 27 baseline tools without generic plugin_invoke indirection', async () => {
    const ctx = await createLyonPlatform();
    const snap = ctx.tools.createSnapshot({ realm: 'user:u1' });

    assert.equal(LYON_BUSINESS_BASE_TOOL_CONTRACTS.length, 27);
    assert.equal(snap.tools.length, 27);
    const names = new Set(snap.tools.map((t) => t.exposedName));
    assert.ok(names.has('read_file'));
    assert.ok(names.has('remember'));
    assert.ok(names.has('recall_memory'));
    assert.ok(names.has('desktop_observe'));
    assert.equal(names.has('plugin_invoke'), false);
    assert.equal(names.has('tools_search'), false);
    assert.equal(names.has('tools_describe'), false);
  });

  it('loads real compiled Go lyon/freefall plugin, records provenance, zero-downtime hot-upgrades, and cleans up on unload', async () => {
    const tmp = mkdtempSync(join(tmpdir(), 'lyon-go-plugin-test-'));
    const binPath = join(tmp, 'lyon-freefall');
    const ctx = await createLyonPlatform();
    const server = createV1GatewayServer(ctx);

    try {
      // Compile real Go plugin binary (zero external deps, only sdk/pluginv1)
      execFileSync('go', ['build', '-o', binPath, '.'], {
        cwd: join(REPO_ROOT, 'plugins/freefall'),
        env: { ...process.env, PATH: `/usr/local/go/bin:${process.env.PATH ?? ''}`, GOWORK: 'off' },
        stdio: 'pipe',
      });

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
      const caps = (await capResp.json()) as { slash_commands: Array<{ name: string; route?: string }> };
      assert.ok(caps.slash_commands.length >= ALIGNED_SLASH_COMMANDS.length + 1);
      assert.ok(caps.slash_commands.some((c) => c.name === '/freefall' && c.route === 'LOCAL_BRIDGE'));
      assert.ok(caps.slash_commands.some((c) => c.name === '/clear' && c.route === 'LOCAL_UI'));
      assert.ok(caps.slash_commands.some((c) => c.name === '/diff' && c.route === 'HANDS'));

      // 3. Per-step snapshot includes lyon__freefall__observe; real cross-process invoke records provenance
      const snapV1 = ctx.tools.createSnapshot({ realm: 'user:alice' });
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
      await ctx.goPlugins.shutdownAll();
      rmSync(tmp, { recursive: true, force: true });
    }
  });
});
