import { randomUUID } from 'node:crypto';
import { Context, Service } from '@deepseek-ai/cordis';
import { sha256Digest } from './tool-registry.js';
import type {
  EffectRecord,
  EffectStatus,
  LeaseGuard,
  TaskState,
  ThreadEvent,
} from './types.js';

declare module '@deepseek-ai/cordis' {
  interface Context {
    state: CoreStateService;
  }
}

export class StaleLeaseError extends Error {
  constructor(threadId: string, expected: number, actual: number) {
    super(`STALE_LEASE_EPOCH on ${threadId}: expected=${expected}, got=${actual}`);
    this.name = 'StaleLeaseError';
  }
}

const VALID_TRANSITIONS: Record<TaskState, readonly TaskState[]> = {
  PENDING: ['QUEUED', 'RUNNING', 'CANCELLED'],
  QUEUED: ['RUNNING', 'CANCELLED'],
  RUNNING: ['WAITING_INPUT', 'SUCCEEDED', 'FAILED', 'CANCELLED'],
  WAITING_INPUT: ['RUNNING', 'CANCELLED', 'FAILED'],
  SUCCEEDED: [],
  FAILED: [],
  CANCELLED: [],
};

/**
 * Cordis Service preserving Lyon's reliability invariants:
 * - 7-state task state machine
 * - Distributed Thread Lease + monotonic LeaseEpoch fencing tokens (anti-split-brain)
 * - EffectSandwich ledger (PENDING -> SUCCEEDED | FAILED | UNKNOWN + explicit reconcile)
 * - Append-only thread event log with fork support
 */
export class CoreStateService extends Service {
  private readonly leases = new Map<string, LeaseGuard>();
  private readonly epochCounters = new Map<string, number>();
  private readonly tasks = new Map<string, TaskState>();
  private readonly effects = new Map<string, EffectRecord>();
  private readonly events = new Map<string, ThreadEvent[]>();
  private readonly eventListeners = new Set<(event: ThreadEvent) => void>();

  constructor(ctx: Context) {
    super(ctx, 'state');
  }

  onThreadEvent(listener: (event: ThreadEvent) => void): () => void {
    this.eventListeners.add(listener);
    return () => {
      this.eventListeners.delete(listener);
    };
  }

  claimLease(threadId: string, ownerNode: string, ttlMs = 30_000, nowMs = Date.now()): LeaseGuard {
    const existing = this.leases.get(threadId);
    if (existing && existing.expiresAtMs > nowMs && existing.ownerNode !== ownerNode) {
      throw new Error(`LEASE_HELD on ${threadId} by ${existing.ownerNode}`);
    }
    const nextEpoch = (this.epochCounters.get(threadId) ?? 0) + 1;
    this.epochCounters.set(threadId, nextEpoch);
    const guard: LeaseGuard = {
      threadId,
      ownerNode,
      leaseEpoch: nextEpoch,
      expiresAtMs: nowMs + ttlMs,
    };
    this.leases.set(threadId, guard);
    return { ...guard };
  }

  assertLease(guard: LeaseGuard, nowMs = Date.now()): void {
    const cur = this.leases.get(guard.threadId);
    if (!cur || cur.ownerNode !== guard.ownerNode || cur.leaseEpoch !== guard.leaseEpoch) {
      throw new StaleLeaseError(guard.threadId, cur?.leaseEpoch ?? 0, guard.leaseEpoch);
    }
    if (cur.expiresAtMs <= nowMs) {
      throw new StaleLeaseError(guard.threadId, cur.leaseEpoch, guard.leaseEpoch);
    }
  }

  releaseLease(guard: LeaseGuard): void {
    const cur = this.leases.get(guard.threadId);
    if (cur && cur.ownerNode === guard.ownerNode && cur.leaseEpoch === guard.leaseEpoch) {
      this.leases.delete(guard.threadId);
    }
  }

  transitionTask(taskId: string, next: TaskState): TaskState {
    const cur = this.tasks.get(taskId) ?? 'PENDING';
    if (cur === next) return cur;
    if (!VALID_TRANSITIONS[cur].includes(next)) {
      throw new Error(`INVALID_TASK_TRANSITION: ${taskId} ${cur} -> ${next}`);
    }
    this.tasks.set(taskId, next);
    return next;
  }

  getTaskState(taskId: string): TaskState {
    return this.tasks.get(taskId) ?? 'PENDING';
  }

  beginEffect(
    guard: LeaseGuard,
    params: { turnId: string; stepId: string; toolName: string; args: unknown },
  ): EffectRecord {
    this.assertLease(guard);
    const rec: EffectRecord = {
      effectId: `eff_${randomUUID()}`,
      threadId: guard.threadId,
      turnId: params.turnId,
      stepId: params.stepId,
      leaseEpoch: guard.leaseEpoch,
      toolName: params.toolName,
      argsDigest: sha256Digest(params.args),
      status: 'PENDING',
      createdAt: new Date().toISOString(),
    };
    this.effects.set(rec.effectId, rec);
    return { ...rec };
  }

  settleEffect(
    guard: LeaseGuard,
    effectId: string,
    status: Exclude<EffectStatus, 'PENDING'>,
    resultOrError?: unknown,
  ): EffectRecord {
    this.assertLease(guard);
    const rec = this.effects.get(effectId);
    if (!rec) throw new Error(`UNKNOWN_EFFECT: ${effectId}`);
    rec.status = status;
    rec.settledAt = new Date().toISOString();
    if (status === 'SUCCEEDED') {
      rec.resultDigest = sha256Digest(resultOrError);
    } else if (resultOrError !== undefined) {
      rec.errorMessage = String(resultOrError);
    }
    return { ...rec };
  }

  reconcileUnknownEffect(
    effectId: string,
    resolvedStatus: 'SUCCEEDED' | 'FAILED',
    note: string,
  ): EffectRecord {
    const rec = this.effects.get(effectId);
    if (!rec) throw new Error(`UNKNOWN_EFFECT: ${effectId}`);
    if (rec.status !== 'UNKNOWN') {
      throw new Error(`EFFECT_NOT_UNKNOWN: ${effectId} is ${rec.status}`);
    }
    rec.status = resolvedStatus;
    rec.settledAt = new Date().toISOString();
    rec.errorMessage = resolvedStatus === 'FAILED' ? note : undefined;
    rec.resultDigest = resolvedStatus === 'SUCCEEDED' ? sha256Digest(note) : undefined;
    return { ...rec };
  }

  appendEvent(
    guard: LeaseGuard,
    kind: string,
    payload: Record<string, unknown>,
  ): ThreadEvent {
    this.assertLease(guard);
    let list = this.events.get(guard.threadId);
    if (!list) {
      list = [];
      this.events.set(guard.threadId, list);
    }
    const ev: ThreadEvent = {
      seq: list.length + 1,
      eventId: `evt_${randomUUID()}`,
      threadId: guard.threadId,
      kind,
      payload,
      createdAt: new Date().toISOString(),
    };
    list.push(ev);
    for (const listener of [...this.eventListeners]) {
      try {
        listener(ev);
      } catch {
        // Never allow an observer failure to break authoritative event append
      }
    }
    return ev;
  }

  getEvents(threadId: string): readonly ThreadEvent[] {
    return this.events.get(threadId) ?? [];
  }

  forkThread(sourceThreadId: string, newThreadId: string, upToSeq?: number): number {
    const src = this.events.get(sourceThreadId) ?? [];
    const slice = upToSeq === undefined ? src : src.filter((e) => e.seq <= upToSeq);
    const copied = slice.map((e, idx) => ({
      ...e,
      seq: idx + 1,
      eventId: `evt_${randomUUID()}`,
      threadId: newThreadId,
    }));
    this.events.set(newThreadId, copied);
    return copied.length;
  }
}
