import { api } from '../../api/client';
import type { VoiceCall } from '../../api/types';
import { voiceEcho } from '../../utils/voiceCall';
import { upsertVoiceCall, useAppStore, type ChatMessage, type ThreadProjection } from '../../state/store';

export function supportsCallComments() {
  const caps = api.getCachedCapabilities();
  return !caps || !!caps.features.voice_call_v2;
}

export async function saveCallFeedback(call: VoiceCall, value: 'up' | 'down', comment?: string) {
  const account = useAppStore.getState().user?.user_id;
  const feedback = comment === undefined && call.feedback === value ? '' : value;
  const feedback_comment = feedback === '' ? '' : comment;
  const receipt = await api.updateVoiceCall(call.thread_id, call.call_id, { feedback,
    ...(feedback_comment !== undefined && supportsCallComments() && { feedback_comment }),
  });
  if (account === useAppStore.getState().user?.user_id) upsertVoiceCall(receipt);
}

export interface CallRow {
  id: string;
  role: 'system';
  createdAt: string;
  call: VoiceCall;
  transcript: ChatMessage[];
}

export function callDuration(call: VoiceCall) {
  const seconds = call.ended_at
    ? Math.floor((Date.parse(call.ended_at) - Date.parse(call.started_at)) / 1000)
    : call.duration_sec;
  return [Math.floor(seconds / 60), seconds % 60].map(n => String(n).padStart(2, '0')).join(':');
}

type TimelineSource = Pick<ThreadProjection, 'threadId' | 'messages' | 'voiceCalls' | 'activeTurnId' |
  'streamingText' | 'streamingThinking' | 'nextBeforeSeq' | 'voiceSubmission' | 'voiceRequestByTurn'>;

export function voiceTimeline(thread: TimelineSource, unreadAfter?: string, hiddenCallId?: string) {
  const calls = new Map<string, CallRow>();
  for (const call of thread.voiceCalls ?? []) {
    if (call.thread_id !== thread.threadId || (!call.turn_ids.length && !call.summary && !call.utterances?.length &&
        !call.job_turn_ids?.length && !(call.ended_at && (call.revision || call.utterances)))) continue;
    calls.set(call.call_id, {
      id: `call-${call.call_id}`, role: 'system', createdAt: call.started_at, call, transcript: [],
    });
  }
  const jobs = new Set([...calls.values()].flatMap(row => row.call.job_turn_ids ?? []));
  const byTurn = new Map<string, CallRow>();
  for (const row of calls.values()) {
    for (const id of row.call.turn_ids) if (!jobs.has(id)) byTurn.set(id, row);
  }

  const rows: (ChatMessage | CallRow)[] = [];
  const pending = thread.voiceSubmission;
  const echo = voiceEcho(thread);
  // Persisted calls only list turn IDs. The initial user row starts the turn;
  // subsequent user rows with distinct request IDs are Composer steers.
  const requests = new Map(Object.entries(thread.voiceRequestByTurn ?? {}));
  if (echo?.turnId && pending) requests.set(echo.turnId, pending.requestId);
  let anchor = unreadAfter;
  function append(message: ChatMessage) {
    if (message.role === 'assistant' && !message.content.trim() &&
        !message.artifacts?.length && !message.thinking?.trim() && !message.failed && !message.peer) return;
    const row = !message.peer && !message.failure && message.turnId && byTurn.get(message.turnId);
    if (!row) {
      if (pending && !jobs.has(message.turnId ?? '') && !message.peer && message.seq > pending.afterSeq &&
          (message.request_id === pending.requestId ||
           (message.role === 'assistant' && echo?.turnId && message.turnId === echo.turnId))) return;
      rows.push(message);
      return;
    }
    if (message.role === 'user' && message.turnId) {
      const turn = message.turnId;
      if (message.optimistic || (message.request_id && requests.has(turn) && requests.get(turn) !== message.request_id)) {
        rows.push(message);
        return;
      }
      if (!requests.has(turn)) requests.set(turn, message.request_id ?? '');
    }
    if (!row.transcript.length) rows.push(row);
    row.transcript.push(message);
    if (message.id === unreadAfter) anchor = row.id;
  }
  thread.messages.forEach(append);
  if (thread.activeTurnId && byTurn.has(thread.activeTurnId) && (thread.streamingText || thread.streamingThinking)) {
    append({ id: 'stream', seq: 0, role: 'assistant', turnId: thread.activeTurnId ?? undefined,
      content: thread.streamingText, thinking: thread.streamingThinking });
  }

  // Metadata can arrive before history. Don't pull older pages of calls into this page.
  const oldest = Date.parse(thread.messages[0]?.createdAt ?? '');
  for (const row of calls.values()) {
    if (row.transcript.length) continue;
    const started = Date.parse(row.createdAt);
    if (thread.nextBeforeSeq > 0 && !(started >= oldest)) continue;
    const index = rows.findIndex(m => Date.parse(m.createdAt ?? '') > started);
    rows.splice(index < 0 ? rows.length : index, 0, row);
  }
  // A failed hangup can leave ended_at null indefinitely, including after reload.
  const visible = rows.filter(row => !('call' in row) || row.call.call_id !== hiddenCallId);
  const previousIndex = visible.findIndex(row => row.id === anchor);
  return { rows: visible, jobs, pendingTurn: echo?.turnId, divider: previousIndex < 0 ? -1 : previousIndex + 1 };
}
