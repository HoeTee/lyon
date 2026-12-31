import { api } from '../api/client';
import { uuidv7 } from '../api/uuidv7';
import { resolveProgress } from '../components/chat/FloatingTaskBar';
import { createEmptyThreadProjection, retired, takeVoiceCaptures, useAppStore, type ThreadProjection } from '../state/store';

const string = { type: 'string' };
export const voiceTools = [
  { type: 'function', name: 'run_bot_task',
    description: 'Start a new background task or retry a finished/failed search with corrected spelling.',
    parameters: { type: 'object', properties: { instruction: string }, required: ['instruction'] } },
  { type: 'function', name: 'steer_bot_task',
    description: 'Correct an active task. For speech-only changes supply speech_constraint and an empty instruction. Never repeat a search just to change speech.',
    parameters: { type: 'object', properties: { instruction: string, speech_constraint: string, target_turn_id: string }, required: ['instruction'] } },
  { type: 'function', name: 'check_task_status', description: 'Inspect actual progress or a finished result.',
    parameters: { type: 'object', properties: { target_turn_id: string } } },
  { type: 'function', name: 'save_voice_rule', description: 'Save an explicitly requested lasting preference for this bot.',
    parameters: { type: 'object', properties: { rule: string }, required: ['rule'] } },
];

export type SpeechPolicy = { generation: number; constraint: string };

export type TaskOwner = {
  callId?: string;
  threadId: string;
  botId?: string;
  ruleSaved?: (rule: string) => void;
  supersede?: (id: string, policy: SpeechPolicy) => void;
  job: (id: string) => void;
  finalReply: (thread: ThreadProjection | undefined, id: string) => string | null | undefined;
};

function brief(text: string) {
  return text.slice(0, 2000).replace(/[\uD800-\uDBFF]$/, '');
}

export function realtimeTasks(owner: TaskOwner, signal: AbortSignal, notify: (id: string, result: string, policy: SpeechPolicy) => void,
  typed: (text: string) => void) {
  const thread = () => useAppStore.getState().threads[owner.threadId];
  const policies = new Map<string, SpeechPolicy>();
  let speechPolicy = { generation: 0, constraint: '' };
  const policy = (id: string) => policies.get(id) ?? speechPolicy;
  const background = new Set<string>();
  const delivered = new Set<string>();
  let latestResult: { id: string; reply: string | null } | undefined;
  const requests = new Set<string>();
  // Only claim late echoes submitted by this call, not a prior call on the thread.
  const unresolved = new Set<string>();
  const seen = new Set<number>();
  function observe(submitting?: string) {
    const current = thread();
    let immediate: { status: string; turn_id: string; result: string } | undefined;
    for (const id of background) {
      const reply = owner.finalReply(current, id);
      if (reply === undefined) continue;
      background.delete(id);
      if (delivered.has(id)) continue;
      delivered.add(id);
      latestResult = { id, reply };
      const result = reply ? brief(reply) : 'Task failed. Check chat for details.';
      notify(id, result, policy(id));
      if (id === submitting) immediate = { status: reply ? 'completed' : 'failed', turn_id: id, result };
    }
    return immediate;
  }
  const unsubscribe = useAppStore.subscribe((state, previous) => {
    const current = state.threads[owner.threadId];
    const before = previous.threads[owner.threadId];
    if (!current || current === before) return;
    observe();
    if (current.messages === before?.messages) return;
    // Only Composer appends an optimistic user row. Tool turns go directly to
    // submitTurn, so even a durable echo preceding their receipt is excluded.
    const last = current.messages.at(-1);
    if (last?.optimistic && last.request_id && last.role === 'user') requests.add(last.request_id);
    if (!requests.size && !unresolved.size) return;
    for (const m of current.messages) {
      if (m.role !== 'user' || m.optimistic || m.seq <= 0 || !m.request_id) continue;
      const requestId = m.request_id;
      const turnId = m.turnId;
      if (turnId && current.voiceJobByRequest?.[requestId] === null && unresolved.delete(requestId)) {
        useAppStore.setState(({ threads }) => {
          const t = threads[owner.threadId];
          return { threads: { ...threads, [owner.threadId]: {
            ...t, voiceJobByRequest: { ...t.voiceJobByRequest, [requestId]: turnId },
          } } };
        });
        owner.job(turnId);
        if (!delivered.has(turnId)) {
          background.add(turnId);
          observe();
        }
        continue;
      }
      if (!requests.delete(requestId) || seen.has(m.seq)) continue;
      seen.add(m.seq);
      if (m.content.trim()) typed(brief(m.content));
    }
  });
  signal.addEventListener('abort', unsubscribe, { once: true });

  async function status(target?: string) {
    let current = thread();
    const stale = current?.turnStartedAt && Date.now() - current.turnStartedAt > 30000;
    if ((target && target !== current?.activeTurnId && owner.finalReply(current, target) === undefined) || (stale && current?.activeTurnId)) {
      const snapshot = await api.getThreadSnapshot(owner.threadId).catch(() => undefined);
      if (snapshot && !signal.aborted && current === thread()) useAppStore.getState().applyThreadSnapshot(owner.threadId, snapshot);
      current = thread();
    }
    const latest = latestResult ?? current?.lastFinishedTurn;
    const id = target || current?.activeTurnId || latest?.id;
    const active = !!id && current?.activeTurnId === id && current.activeTurnStatus !== 'IDLE' && current.activeTurnStatus !== 'FAILED';
    const reply = id ? (id === latest?.id ? latest.reply : owner.finalReply(current, id)) : undefined;
    const tools = active ? current.activeTools.filter(t => t.status === 'running').map(t => t.toolName) : [];
    return { status: active ? current.activeTurnStatus : reply !== undefined ? (reply ? 'completed' : 'failed') :
        target ? 'unknown' : current?.activeTurnStatus === 'QUEUED' ? 'QUEUED' : 'IDLE',
      turn_id: id, active, active_tools: tools, generation: policy(id ?? '').generation,
      progress: active ? resolveProgress(current, useAppStore.getState().locale).label : undefined,
      latest: id && reply !== undefined ? { turn_id: id, result: brief(reply ?? '') } : undefined };
  }

  return async (name: string, raw: unknown) => {
    let args;
    try { args = typeof raw === 'string' ? JSON.parse(raw) : raw; }
    catch { return { status: 'error', error: 'Invalid JSON' }; }
    if (!args || typeof args !== 'object' || Array.isArray(args)) return { status: 'error', error: 'Expected an object' };
    const target = args.target_turn_id;
    if (target !== undefined && (typeof target !== 'string' || !target.trim())) return { status: 'error', error: 'Invalid target' };
    if (name === 'check_task_status') return status(target);
    const { sessionEpoch } = useAppStore.getState();
    const requestId = name === 'steer_bot_task' ? `vsteer_${uuidv7()}` : uuidv7();
    if (name === 'save_voice_rule') {
      if (!owner.botId || typeof args.rule !== 'string' || !args.rule.trim()) return { status: 'error', error: 'Missing bot or rule' };
      const content = args.rule.trim();
      const saved = await api.createMemory({ scope: 'BOT', botId: owner.botId, kind: 'RULE', key: `voice-${requestId}`, content });
      if (signal.aborted || sessionEpoch !== useAppStore.getState().sessionEpoch) return;
      if (saved.kind !== 'RULE' || saved.scope !== 'BOT' || saved.bot_id !== owner.botId) return { status: 'error', error: 'Rule not confirmed' };
      owner.ruleSaved?.(content);
      return { status: 'saved' };
    }
    const before = thread() ?? createEmptyThreadProjection(owner.threadId);
    const instruction = args.instruction ?? args.task ?? args.query ?? args.prompt;
    const steer = name === 'steer_bot_task';
    const constraint = steer && typeof args.speech_constraint === 'string' ? args.speech_constraint.trim() : '';
    if (instruction != null && typeof instruction !== 'string') return { status: 'error', error: 'Invalid instruction' };
    if ((!steer && name !== 'run_bot_task') || (!constraint && (typeof instruction !== 'string' || !instruction.trim()))) {
      return { status: 'error', error: 'Invalid task or arguments' };
    }
    if (steer) {
      const active = before.activeTurnStatus === 'IDLE' || before.activeTurnStatus === 'FAILED' ? null : before.activeTurnId;
      const id = target || active || latestResult?.id || before.lastFinishedTurn?.id;
      const reply = id ? owner.finalReply(before, id) : undefined;
      const speechOnly = constraint && !instruction?.trim();
      if (target && target !== active && (reply === undefined || (active && !speechOnly))) return { status: 'error', error: 'Unknown target' };
      speechPolicy = { generation: speechPolicy.generation + 1, constraint: constraint || speechPolicy.constraint };
      const { generation } = speechPolicy;
      if (id && (id === active || speechOnly)) {
        policies.set(id, speechPolicy);
        owner.supersede?.(id, speechPolicy);
      }
      if (active && active === id) {
        const voiceSteerByRequest = { ...before.voiceSteerByRequest, [requestId]: active };
        useAppStore.setState(({ threads }) => ({ threads: { ...threads, [owner.threadId]: { ...before, voiceSteerByRequest } } }));
        background.add(active);
        const receipt = await api.controlTurn(owner.threadId, active, { kind: 'STEER', text: instruction?.trim() || constraint,
          requestId, expectedRevision: before.activeTurnRevision || undefined });
        if (signal.aborted || sessionEpoch !== useAppStore.getState().sessionEpoch) return;
        if (receipt.turn_id !== active || receipt.thread_id !== owner.threadId || receipt.kind !== 'STEER') {
          return { status: 'error', error: 'Unconfirmed steer' };
        }
        useAppStore.getState().reconcileControl(owner.threadId, active, receipt);
        return { status: 'steered', turn_id: active, generation };
      }
      if (speechOnly) {
        return { status: 'policy_updated', turn_id: id, generation };
      }
      if (before.activeTurnStatus === 'QUEUED') return { status: 'error', error: 'Awaiting task receipt' };
    }
    const started = Date.now();
    const idle = (t: ThreadProjection) => !t.activeTurnId && (t.activeTurnStatus === 'IDLE' || t.activeTurnStatus === 'FAILED');
    const optimistic = idle(before);
    // Plane 2 can echo the instruction before the HTTP receipt.
    const tracked = { ...before.voiceJobByRequest, [requestId]: null };
    for (const oldest of Object.keys(tracked).slice(0, -64)) {
      delete tracked[oldest];
    }
    for (const id of unresolved) if (tracked[id] !== null) unresolved.delete(id);
    unresolved.add(requestId);
    useAppStore.setState(({ threads }) => ({ threads: { ...threads, [owner.threadId]: {
      ...before, voiceJobByRequest: tracked,
      ...(optimistic && { activeTurnStatus: 'QUEUED' as const, turnStartedAt: started }),
    } } }));
    const captures = !steer ? takeVoiceCaptures(owner.threadId, requestId, owner.callId) : undefined;
    const receipt = await api.submitTurn(owner.threadId, { text: instruction.trim(), requestId,
      ...(captures && { attachmentArtifactIds: captures.ids }) }).catch(error => { captures?.restore(error); return undefined; });
    if (useAppStore.getState().sessionEpoch !== sessionEpoch) return;
    const echoed = thread()?.voiceJobByRequest?.[requestId];
    const turn_id = receipt?.turn_id || echoed || thread()?.messages.find(m => m.role === 'user' && m.request_id === requestId)?.turnId;
    if (turn_id) unresolved.delete(requestId);
    useAppStore.setState(state => {
      const current = state.threads[owner.threadId];
      if (!current) return state;
      const next = { ...current };
      // A timeout is ambiguous. Keep the request until an echo or eviction.
      if (turn_id && current.voiceJobByRequest?.[requestId] === null) {
        next.voiceJobByRequest = { ...current.voiceJobByRequest, [requestId]: turn_id };
      }
      const pending = optimistic && !current.activeTurnId && current.activeTurnStatus === 'QUEUED' && current.turnStartedAt === started;
      if (!turn_id || retired(current, turn_id)) {
        if (pending) {
          next.activeTurnStatus = before.activeTurnStatus;
          next.turnStartedAt = before.turnStartedAt;
        }
      } else if (pending || idle(current)) {
        Object.assign(next, { activeTurnId: turn_id, activeTurnStatus: 'QUEUED', turnStartedAt: started, activeTurnRevision: 0,
          deltaTurnId: turn_id, deltaCursor: '0-0' });
      }
      return { threads: { ...state.threads, [owner.threadId]: next } };
    });
    if (!turn_id) return { status: 'error', error: 'Task submission failed', submissionFailed: true };
    if (turn_id !== echoed) owner.job(turn_id);
    if (signal.aborted) return;
    if (!policies.has(turn_id)) policies.set(turn_id, speechPolicy);
    if (delivered.has(turn_id)) return { status: 'already_reported', turn_id };
    background.add(turn_id);
    return observe(turn_id) ?? { status: 'started', turn_id, generation: policy(turn_id).generation,
      message: 'Task running in background. Continue conversing naturally with the caller; the result will be announced when ready.' };
  };
}
