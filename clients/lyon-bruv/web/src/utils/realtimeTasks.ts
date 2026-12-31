import { api } from '../api/client';
import { uuidv7 } from '../api/uuidv7';
import { resolveProgress } from '../components/chat/FloatingTaskBar';
import { createEmptyThreadProjection, retired, useAppStore, type ThreadProjection } from '../state/store';

export const voiceTools = [
  {
    type: 'function', name: 'run_bot_task',
    description: "Run a real task with Lyon's full tools (web search, reading/writing files on the cloud computer, running commands, MCP/skills, or delegating to peer bots). Always give a brief spoken acknowledgment first before or while invoking. Use mode='wait' for quick lookups like web search; use mode='background' for longer cloud-computer or multi-step work so you can keep talking.",
    parameters: { type: 'object', properties: {
      instruction: { type: 'string' }, mode: { type: 'string', enum: ['wait', 'background'] },
    }, required: ['instruction'] },
  },
  {
    type: 'function', name: 'check_task_status',
    description: 'Check the current progress or latest completed result of any running or recently finished task in this chat.',
    parameters: { type: 'object', properties: {} },
  },
];

export type TaskOwner = {
  threadId: string;
  job: (id: string) => void;
  finalReply: (thread: ThreadProjection | undefined, id: string) => string | null | undefined;
};

function brief(text: string) {
  return text.slice(0, 2000).replace(/[\uD800-\uDBFF]$/, '');
}

export function realtimeTasks(owner: TaskOwner, signal: AbortSignal, notify: (id: string, result: string) => void,
  typed: (text: string) => void) {
  const thread = () => useAppStore.getState().threads[owner.threadId];
  const jobs = new Set<string>();
  const background = new Set<string>();
  let latestResult: { id: string; reply: string | null } | undefined;
  const requests = new Set<string>();
  // Only claim late echoes submitted by this call, not a prior call on the thread.
  const unresolved = new Set<string>();
  const seen = new Set<number>();
  function observe() {
    const current = thread();
    for (const id of background) {
      const reply = owner.finalReply(current, id);
      if (reply === undefined) continue;
      background.delete(id);
      latestResult = { id, reply };
      notify(id, reply ? brief(reply) : 'Task ended without a reply. Check chat.');
    }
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
        continue;
      }
      if (!requests.delete(requestId) || seen.has(m.seq)) continue;
      seen.add(m.seq);
      if (m.content.trim()) typed(brief(m.content));
    }
  });
  signal.addEventListener('abort', unsubscribe, { once: true });

  function status() {
    const current = thread();
    const latest = latestResult ?? current?.finishedTurns?.find(t => jobs.has(t.id)) ?? current?.lastFinishedTurn;
    const step = current?.activeTools.find(t => t.status === 'running');
    return { status: current?.activeTurnStatus ?? 'IDLE', turn_id: current?.activeTurnId,
      progress: current?.activeTurnId ? resolveProgress(current, useAppStore.getState().locale).label : undefined,
      tool: step?.toolName, latest: latest && { turn_id: latest.id, result: brief(latest.reply ?? '') } };
  }

  function wait(id: string) {
    return new Promise<string | null | undefined>(resolve => {
      const stop = useAppStore.subscribe(check);
      const timer = setTimeout(finish, 45000);
      function finish() {
        stop();
        clearTimeout(timer);
        signal.removeEventListener('abort', finish);
        resolve(owner.finalReply(thread(), id));
      }
      function check() {
        if (owner.finalReply(thread(), id) !== undefined) finish();
      }
      signal.addEventListener('abort', finish, { once: true });
      check();
    });
  }

  return async (name: string, raw: unknown) => {
    let args;
    try { args = typeof raw === 'string' ? JSON.parse(raw) : raw; }
    catch { return { status: 'error', error: 'Invalid JSON' }; }
    if (!args || typeof args !== 'object' || Array.isArray(args)) return { status: 'error', error: 'Expected an object' };
    if (name === 'check_task_status') return status();
    const instruction = args.instruction ?? args.task ?? args.query ?? args.prompt;
    if (name !== 'run_bot_task' || typeof instruction !== 'string' || !instruction.trim()) {
      return { status: 'error', error: 'Invalid task or arguments' };
    }
    const mode = args.mode === 'background' ? 'background' : 'wait';
    // The receipt may arrive after hangup. Only cancel the local wait, never the turn.
    const { sessionEpoch } = useAppStore.getState();
    const requestId = uuidv7();
    const before = thread() ?? createEmptyThreadProjection(owner.threadId);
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
    const receipt = await api.submitTurn(owner.threadId, { text: instruction.trim(), requestId }).catch(() => undefined);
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
    const duplicate = jobs.has(turn_id);
    jobs.add(turn_id);
    if (mode === 'wait') {
      const result = await wait(turn_id);
      if (signal.aborted) return;
      if (result !== undefined) {
        latestResult = { id: turn_id, reply: result };
        return { status: result === null ? 'failed' : 'completed', turn_id, result: brief(result ?? '') };
      }
    }
    if (!duplicate) background.add(turn_id);
    observe();
    return mode === 'background'
      ? { status: 'started', turn_id, message: 'Task started in background; results will appear in chat.' }
      : { status: 'running', turn_id, progress: status().progress ?? 'Queued' };
  };
}
