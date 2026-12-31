import { toast } from 'sonner';
import { api } from '../api/client';
import { uuidv7 } from '../api/uuidv7';
import type { Plane2DurableFrame, VoiceCall, VoiceUtterance } from '../api/types';
import { startSSEStream } from '../sse/stream';
import { createEmptyThreadProjection, retireVoiceCaptures, settleVoiceCall, upsertVoiceCall, useAppStore, type ThreadProjection } from '../state/store';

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

export function voiceEcho(thread: Pick<ThreadProjection, 'messages' | 'voiceSubmission'>) {
  const pending = thread.voiceSubmission;
  if (!pending) return;
  return thread.messages.find(m => m.seq > pending.afterSeq && m.role === 'user' && m.request_id === pending.requestId);
}

// Allow for the gateway's explicit zero fields and Go JSON escaping.
function boundedTranscript(lines: VoiceUtterance[]) {
  const encoder = new TextEncoder();
  let remaining = 128 * 1024 - 2;
  const result = [];
  for (const line of lines.slice(0, 500)) {
    const json = JSON.stringify({ interrupted: false, played_ms: 0, ...line }).replace(/[<>&\u2028\u2029]/g, 'xxxxxx');
    remaining -= encoder.encode(json).length + 1;
    if (remaining < 0) break;
    result.push(line);
  }
  return result;
}

export type TranscriptLine = Omit<VoiceUtterance, 'id'> & { id?: string; insertBefore?: string; remove?: boolean };

export function createVoiceCall(threadId: string) {
  const account = useAppStore.getState().user?.user_id;
  const call_id = uuidv7();
  const botId = useAppStore.getState().selectedBotId;
  const jobs = new Set<string>();
  const utterances: VoiceUtterance[] = [];
  // Keep the original slots: late ASR can still separate two identical answers.
  function transcript() {
    return utterances.filter(u => u.text.trim()).filter((line, i, lines) =>
      line.role !== 'assistant' || lines[i - 1]?.role !== 'assistant' || lines[i - 1].text !== line.text);
  }
  let ready = false;
  let started_at = new Date().toISOString();
  const turns = new Set<string>();
  let summary = '';
  let ended_at: string | undefined;
  let pending = Promise.resolve();
  let revision = 0;
  const saving = new Set<VoiceCall>();
  let latest: VoiceCall;

  // A closing keepalive must start synchronously, even during a pending membership POST.
  function persist(closeNow = false) {
    const state = useAppStore.getState();
    if ((!ready && !turns.size && !jobs.size && !summary) || account !== state.user?.user_id) return pending;
    const version = ++revision;
    const caps = api.getCachedCapabilities();
    const body = { call_id, started_at, ended_at, turn_ids: [...turns], ...(summary && { summary }),
      ...((!caps || caps.features.voice_call_v2) && { job_turn_ids: [...jobs], utterances: boundedTranscript(transcript()) }),
    };
    const previous = state.threads[threadId]?.voiceCalls?.find(c => c.call_id === call_id);
    const optimistic: VoiceCall = {
      ...body, thread_id: threadId, bot_id: previous?.bot_id ?? botId ?? '',
      ended_at: ended_at ?? null, status: ended_at ? 'completed' : 'active', duration_sec: 0,
      title: previous?.title ?? '', feedback: previous?.feedback ?? '', summary,
    };
    latest = optimistic;
    saving.add(optimistic);
    upsertVoiceCall(optimistic, true);
    async function save() {
      if (body.ended_at !== ended_at || account !== useAppStore.getState().user?.user_id) return;
      const call = await api.saveVoiceCall(threadId, body);
      if (version === revision && account === useAppStore.getState().user?.user_id &&
          call.call_id === call_id && call.thread_id === threadId && (!ended_at || call.ended_at) &&
          body.turn_ids.every(id => call.turn_ids.includes(id))) upsertVoiceCall(call);
    }
    pending = (closeNow ? save() : pending.then(save)).catch(() => {
      if (version !== revision || account !== useAppStore.getState().user?.user_id) return;
      toast.error(useAppStore.getState().locale === 'zh-CN' ? '无法保存语音通话' : 'Could not save voice chat');
    }).finally(() => {
      // Hangup can race an earlier membership save for the same call.
      saving.delete(optimistic);
      if (!saving.size) settleVoiceCall(latest);
    });
    return pending;
  }

  function member(turn: string) {
    if (turns.has(turn)) return pending;
    turns.add(turn);
    return persist();
  }

  function accept(requestId: string, turnId: string) {
    useAppStore.setState(({ threads }) => {
      const thread = threads[threadId];
      const voiceRequestByTurn = { ...thread.voiceRequestByTurn, [turnId]: requestId };
      const unresolvedVoice = thread.unresolvedVoice?.filter(item => item.requestId !== requestId);
      return { threads: { ...threads, [threadId]: { ...thread, voiceRequestByTurn, unresolvedVoice } } };
    });
    void member(turnId);
  }

  return {
    id: call_id,
    markReady() {
      if (!ready && !revision) started_at = new Date().toISOString();
      ready = true;
      return Date.parse(started_at);
    },
    job(id: string) {
      if (jobs.has(id)) return pending;
      jobs.add(id);
      return persist();
    },
    record({ insertBefore, remove, ...line }: TranscriptLine) {
      const id = line.id || uuidv7();
      const index = utterances.findIndex(u => u.id === id && u.role === line.role);
      if (remove) {
        if (index >= 0) utterances.splice(index, 1);
      } else {
        const anchor = insertBefore ? utterances.findIndex(u => u.role === 'assistant' && u.id === insertBefore) : -1;
        const offset_ms = utterances[index]?.offset_ms ?? utterances[anchor]?.offset_ms ?? Math.max(0, Date.now() - Date.parse(started_at));
        const next = { ...line, text: line.role === 'assistant' ? line.text.trim() : line.text, id, offset_ms };
        if (index >= 0) utterances[index] = next;
        else if (anchor >= 0) utterances.splice(anchor, 0, next);
        else utterances.push(next);
      }
      return transcript();
    },
    submitting(text: string, requestId: string) {
      useAppStore.setState(({ threads }) => {
        const thread = threads[threadId] ?? createEmptyThreadProjection(threadId);
        const voiceSubmission = { callId: call_id, requestId, afterSeq: thread.appliedSeq, text };
        return { threads: { ...threads, [threadId]: { ...thread, voiceSubmission } } };
      });
    },
    submitted(requestId: string, turnId?: string) {
      const thread = useAppStore.getState().threads[threadId];
      const submission = thread?.voiceSubmission;
      if (submission?.requestId !== requestId) return;
      // An aborted POST may already have been accepted and echoed over SSE.
      const echo = voiceEcho(thread);
      const id = turnId || echo?.turnId;
      if (id) accept(requestId, id);
      useAppStore.setState(({ threads }) => {
        const current = threads[threadId];
        if (current?.voiceSubmission !== submission) return {};
        const messages = id && echo && !echo.turnId ? current.messages.map(m => m === echo ? { ...m, turnId: id } : m) : current.messages;
        const unresolvedVoice = id ? current.unresolvedVoice : [...(current.unresolvedVoice ?? []), {
          requestId, afterSeq: submission.afterSeq, accept: (turn: string) => accept(requestId, turn),
        }];
        return { threads: { ...threads, [threadId]: { ...current, messages, unresolvedVoice, voiceSubmission: undefined } } };
      });
    },
    summarize(text: string) {
      // The gateway caps summary at 32 KiB, including multibyte scripts.
      const bytes = new TextEncoder().encode(text);
      summary = bytes.length <= 32768 ? text : new TextDecoder().decode(bytes.subarray(0, 32760)) + '…';
    },
    member,
    finish() {
      if (ended_at) return pending;
      retireVoiceCaptures(threadId, call_id);
      const thread = useAppStore.getState().threads[threadId];
      const echo = thread?.voiceSubmission?.callId === call_id && voiceEcho(thread);
      if (echo && echo.turnId) turns.add(echo.turnId);
      ended_at = new Date().toISOString();
      return persist(true);
    },
  };
}
