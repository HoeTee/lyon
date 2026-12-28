import { toast } from 'sonner';
import { api } from '../api/client';
import { uuidv7 } from '../api/uuidv7';
import type { Plane2DurableFrame } from '../api/types';
import { startSSEStream } from '../sse/stream';
import { upsertVoiceCall, useAppStore } from '../state/store';

// Plan 018 history pages carry seq but omit turn_id. Replay only the missing
// range; never apply old payloads or move the live thread's SSE cursors.
export function recoverHistoryTurns(threadId: string, first: number, last: number) {
  const turns = new Map<number, string>();
  const stop = startSSEStream({
    initialCursor: first - 1,
    buildUrl: ({ cursor }) => api.buildUrl(`/v1/threads/${encodeURIComponent(threadId)}/events?cursor=${cursor}`),
    headers: () => api.buildAuthHeaders(),
    onEvent(message) {
      if (message.event === 'resync') return finish();
      if (message.event !== 'durable') return;
      let frame: Plane2DurableFrame;
      try { frame = JSON.parse(message.data); } catch { return; }
      if (frame.thread_id !== threadId) return;
      if (frame.turn_id && frame.seq <= last) turns.set(frame.seq, frame.turn_id);
      if (frame.seq >= last) finish();
    },
  });
  const timeout = setTimeout(finish, 15000);
  let closed = false;
  function close() {
    closed = true;
    clearTimeout(timeout);
    stop();
  }
  function finish() {
    if (closed) return;
    close();
    if (!turns.size) return;
    useAppStore.setState(({ threads }) => {
      const thread = threads[threadId];
      if (!thread) return {};
      const messages = thread.messages.map(m => !m.turnId && turns.has(m.seq) ? { ...m, turnId: turns.get(m.seq) } : m);
      return { threads: { ...threads, [threadId]: { ...thread, messages } } };
    });
  }
  return close;
}

export function createVoiceCall(threadId: string) {
  const account = useAppStore.getState().user?.user_id;
  const call_id = uuidv7();
  const started_at = new Date().toISOString();
  const turns = new Set<string>();
  let summary = '';
  let ended_at: string | undefined;
  let pending = Promise.resolve();

  // A closing keepalive must start synchronously, even during a pending membership POST.
  function persist(closeNow = false) {
    if (!turns.size && !summary) return pending;
    const body = { call_id, started_at, ended_at, turn_ids: [...turns], ...(summary && { summary }) };
    async function save() {
      if (body.ended_at !== ended_at || account !== useAppStore.getState().user?.user_id) return;
      const call = await api.saveVoiceCall(threadId, body);
      if (body.ended_at === ended_at && account === useAppStore.getState().user?.user_id) upsertVoiceCall(call);
    }
    pending = (closeNow ? save() : pending.then(save)).catch(() => {
      if (body.ended_at !== ended_at) return;
      toast.error(useAppStore.getState().locale === 'zh-CN' ? '无法保存语音通话' : 'Could not save voice chat');
    });
    return pending;
  }

  return {
    id: call_id,
    summarize(text: string) {
      // The gateway caps summary at 32 KiB, including multibyte scripts.
      const bytes = new TextEncoder().encode(text);
      summary = bytes.length <= 32768 ? text : new TextDecoder().decode(bytes.subarray(0, 32760)) + '…';
    },
    member(turn: string) {
      if (turns.has(turn)) return pending;
      turns.add(turn);
      return persist();
    },
    finish() {
      if (ended_at) return pending;
      ended_at = new Date().toISOString();
      return persist(true);
    },
  };
}
