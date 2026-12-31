import { afterEach, describe, expect, it, vi } from 'vitest';
import { api } from '../../../api/client';
import type { VoiceCall } from '../../../api/types';
import { loadVoiceCalls, useAppStore, upsertVoiceCall, type ChatMessage } from '../../../state/store';
import { createVoiceCall, recoverHistoryTurns } from '../../../utils/voiceCall';
import { messageGrouping } from '../../../utils/messageGrouping';
import { realtimeTasks } from '../../../utils/realtimeTasks';
import { callDuration, saveCallFeedback, voiceTimeline } from '../voiceTimeline';

const at = (seconds: number) => new Date(Date.UTC(2026, 0, 1, 0, 0, seconds)).toISOString();
const call: VoiceCall = {
  call_id: 'abc', thread_id: 't', bot_id: 'bot', started_at: at(10), ended_at: at(45), duration_sec: 35,
  status: 'completed', title: '', summary: '', feedback: '', turn_ids: ['a', 'b'],
};
function message(seq: number, turnId?: string, role: ChatMessage['role'] = 'user'): ChatMessage {
  return { id: `m${seq}`, seq, createdAt: at(seq), content: 'same text', role, turnId };
}
const source = {
  threadId: 't', activeTurnId: null, streamingText: '', streamingThinking: '', nextBeforeSeq: 0,
  voiceCalls: [call], messages: [message(1), message(11, 'a'), message(12, 'a', 'assistant'),
    message(20, 'typed'), message(30, 'b'), message(32, 'b', 'assistant'), message(50)],
};

describe('voice feedback', () => {
  it('reconstructs voice steers from durable IDs while preserving typed steers after reload', () => {
    const typed = '01923456-7890-7000-8000-000000000001';
    const state = useAppStore.getState();
    useAppStore.setState({ threads: {} });
    state.hydrateThreadHistory('t', [
      { seq: 1, role: 'user', content: 'same', turn_id: 'job', client_request_id: `vsteer_${typed}` },
      { seq: 2, role: 'user', content: 'same', turn_id: 'job', request_id: typed },
      { seq: 3, role: 'user', content: 'same', turn_id: 'job', request_id: `vsteer_${typed}2` },
    ], 0);
    const thread = useAppStore.getState().threads.t;
    expect(thread.voiceSteerByRequest).toBeUndefined();
    expect(voiceTimeline(thread).rows).toEqual([expect.objectContaining({ request_id: typed })]);
    const page = { ...thread, voiceCalls: [{ ...call, job_turn_ids: ['job'] }] };
    expect(voiceTimeline(page, undefined, call.call_id).rows).toEqual([expect.objectContaining({ request_id: typed })]);
  });

  const original = useAppStore.getState().threads;
  afterEach(() => {
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
    useAppStore.setState({ threads: original });
  });

  it('shows a paginated steer after a job reply even when the initial instruction is unloaded', () => {
    const messages = [message(20, 'a', 'assistant'), message(21, 'a')];
    const page = { ...source, messages, nextBeforeSeq: 19, voiceCalls: [{ ...call, job_turn_ids: ['a'] }] };
    expect(voiceTimeline(page).rows).toEqual(messages);
    expect(voiceTimeline({ ...page, voiceJobByRequest: { reused: 'a' },
      messages: [messages[0], { ...messages[1], request_id: 'reused' }] }).rows).toHaveLength(2);
  });

  it('bounds timed-out requests and associates a late durable echo with the voice job', async () => {
    useAppStore.setState({ threads: {} });
    const run = new AbortController();
    const job = vi.fn();
    const task = realtimeTasks({ threadId: 't', job, finalReply: () => undefined }, run.signal, vi.fn(), vi.fn());
    const submit = vi.spyOn(api, 'submitTurn').mockRejectedValue(new Error('timeout'));
    const thread = () => useAppStore.getState().threads.t;
    try {
      for (let i = 0; i < 65; i++) await task('run_bot_task', { instruction: 'lookup' });
      expect(Object.keys(thread().voiceJobByRequest!)).toEqual(submit.mock.calls.slice(1).map(([, body]) => body.requestId));
      const requestId = submit.mock.calls[64][1].requestId!;
      useAppStore.getState().applyPlane2Durable({ thread_id: 't', turn_id: 'job', seq: 1, kind: 'user.message',
        payload: { text: 'lookup', client_request_id: requestId } });
      expect(job).toHaveBeenCalledWith('job');
      expect(thread().voiceJobByRequest?.[requestId]).toBe('job');
      expect(voiceTimeline(thread()).rows).toEqual([]);
    } finally { run.abort(); }
  });

  it('recovers missing history membership from durable seq without replaying deltas or moving live cursors', async () => {
    const state = useAppStore.getState();
    state.hydrateThreadHistory('t', [11, 12, 20].map(seq => ({ seq, role: 'user' as const, content: 'same text' })), 0);
    vi.spyOn(api, 'listVoiceCalls').mockResolvedValue({ calls: [call] });
    await loadVoiceCalls('t', new AbortController().signal);
    const frames = [[11, 'a'], [12, 'a'], [20, 'typed'], [25, 'other']].map(([seq, turn_id]) =>
      `id: ${seq}\nevent: durable\ndata: ${JSON.stringify({ seq, turn_id, thread_id: 't' })}\n\n`);
    const fetch = vi.fn(async (_url: string, _init: RequestInit) => new Response(`event: delta\ndata: {"text":"unexpected"}\n\n${frames.join('')}`));
    vi.stubGlobal('fetch', fetch);
    const close = recoverHistoryTurns('t', 11, 20);
    try {
      await vi.waitFor(() => expect(fetch.mock.calls[0][1].signal?.aborted).toBe(true));
      expect(fetch.mock.calls[0][0]).toContain('/threads/t/events?cursor=10');
      const thread = useAppStore.getState().threads.t;
      expect(thread).toMatchObject({ appliedSeq: 20, streamingText: '' });
      expect(voiceTimeline(thread).rows.map(row => row.id)).toEqual(['call-abc', 'seq-20']);
    } finally { close(); }
  });

  it('never claims identical typed text or a pre-submission echo on failure or hangup', async () => {
    const save = vi.spyOn(api, 'saveVoiceCall');
    const state = useAppStore.getState();
    state.hydrateThreadHistory('t', [{ seq: 1, role: 'user', content: 'same text', request_id: 'voice', turn_id: 'old' }], 0);
    const session = createVoiceCall('t');
    session.submitting('same text', 'voice');
    state.applyPlane2Durable({ thread_id: 't', turn_id: 'typed', seq: 2, kind: 'user_message', payload: { text: 'same text' } });
    await session.finish();
    session.submitted('voice');
    expect(save).not.toHaveBeenCalled();
    expect(voiceTimeline(useAppStore.getState().threads.t).rows.map(m => m.id)).toEqual(['seq-1', 'seq-2']);
  });

  it('keeps same-turn typed steers outside the call even before the spoken echo arrives', async () => {
    const session = createVoiceCall('t');
    vi.spyOn(api, 'saveVoiceCall').mockRejectedValue(new Error('offline'));
    session.submitting('same text', 'voice');
    session.submitted('voice', 'a');
    const thread = useAppStore.getState().threads.t;
    const steer = { ...message(2, 'a'), request_id: 'typed' };
    const spoken = { ...message(1, 'a'), request_id: 'voice' };
    for (const messages of [[steer], [spoken, steer, message(3, 'a', 'assistant')]]) {
      expect(voiceTimeline({ ...thread, messages }, undefined, session.id).rows).toEqual([steer]);
    }
    await session.finish();
  });

  it('lets history replace and remove an optimistic call after failed saves', async () => {
    const session = createVoiceCall('t');
    vi.spyOn(api, 'saveVoiceCall').mockRejectedValue(new Error('offline'));
    await session.member('a');
    await session.finish();
    const server = { ...call, call_id: session.id, title: 'server' };
    vi.spyOn(api, 'listVoiceCalls').mockResolvedValueOnce({ calls: [server] }).mockResolvedValue({ calls: [] });
    await loadVoiceCalls('t', new AbortController().signal);
    expect(useAppStore.getState().threads.t.voiceCalls).toEqual([server]);
    await loadVoiceCalls('t', new AbortController().signal);
    expect(useAppStore.getState().threads.t.voiceCalls).toEqual([]);
  });

  it('does not save empty calls and includes late receipts once with the original end time', async () => {
    const save = vi.spyOn(api, 'saveVoiceCall').mockResolvedValue(call);
    const session = createVoiceCall('t');
    await session.finish();
    expect(save).not.toHaveBeenCalled();
    await session.member('a');
    await session.member('a');
    await session.finish();
    expect(save).toHaveBeenCalledExactlyOnceWith('t', expect.objectContaining({ ended_at: expect.any(String), turn_ids: ['a'] }));
  });

  it('publishes membership synchronously and resists stale saves and history through hangup', async () => {
    const session = createVoiceCall('t');
    const local = () => useAppStore.getState().threads.t.voiceCalls;
    let release!: () => void;
    const receipt = { ...call, call_id: session.id, title: 'Saved call' };
    const stale = { ...receipt, turn_ids: ['a'], ended_at: null };
    vi.spyOn(api, 'saveVoiceCall').mockImplementationOnce(() => new Promise(resolve => {
      release = () => resolve(stale);
    })).mockResolvedValue(receipt);
    const first = session.member('a');
    expect(local()).toMatchObject([{ turn_ids: ['a'] }]);
    await Promise.resolve();
    const second = session.member('b');
    vi.spyOn(api, 'listVoiceCalls').mockResolvedValue({ calls: [stale] });
    await loadVoiceCalls('t', new AbortController().signal);
    expect(local()).toMatchObject([{ turn_ids: ['a', 'b'] }]);
    await session.finish();
    release();
    await Promise.all([first, second]);
    expect(local()).toEqual([receipt]);
  });

  it.each([['', 'up', 'up'], ['up', 'down', 'down'], ['down', 'down', '']] as const)(
    'changes %s via %s and publishes only the authoritative receipt', async (before, value, feedback) => {
      const prior = { ...call, feedback: before };
      upsertVoiceCall(prior);
      const receipt = { ...call, feedback, summary: 'Updated' };
      const patch = vi.spyOn(api, 'updateVoiceCall').mockResolvedValue(receipt);
      const result = saveCallFeedback(prior, value);
      expect(useAppStore.getState().threads.t.voiceCalls).toEqual([prior]);
      await result;
      expect(patch).toHaveBeenCalledWith('t', 'abc', feedback ? { feedback } : { feedback: '', feedback_comment: '' });
      expect(useAppStore.getState().threads.t.voiceCalls).toEqual([receipt]);
    },
  );

  it('keeps the previous feedback on failure', async () => {
    upsertVoiceCall(call);
    vi.spyOn(api, 'updateVoiceCall').mockRejectedValue(new Error('offline'));
    await expect(saveCallFeedback(call, 'up')).rejects.toThrow('offline');
    expect(useAppStore.getState().threads.t.voiceCalls).toEqual([call]);
  });
});

describe('voice timeline', () => {
  it('omits blank assistant rows after history hydration without tool metadata', () => {
    const { threads, hydrateThreadHistory } = useAppStore.getState();
    try {
      hydrateThreadHistory('reload', [
        { seq: 1, role: 'assistant', content: '' },
        { seq: 2, role: 'assistant', content: ' \n\t' },
        { seq: 3, role: 'assistant', content: 'Done' },
      ], 0);
      const thread = useAppStore.getState().threads.reload;
      expect(voiceTimeline(thread).rows.map(row => row.id)).toEqual(['seq-3']);
    } finally {
      useAppStore.setState({ threads });
    }
  });

  it('shows both speakers after a failed hangup and reload, hiding only the local call', async () => {
    const { threads } = useAppStore.getState();
    const session = createVoiceCall('t');
    const orphan = { ...call, call_id: session.id, ended_at: null, status: 'active', turn_ids: ['a'] };
    const save = vi.spyOn(api, 'saveVoiceCall').mockResolvedValueOnce(orphan).mockRejectedValueOnce(new Error('offline'));
    try {
      await session.member('a');
      await session.finish();
      const messages = source.messages.slice(1, 3);
      const thread = { ...source, messages, voiceCalls: useAppStore.getState().threads.t.voiceCalls };
      expect(voiceTimeline(thread, undefined, session.id).rows).toEqual([]);
      expect(voiceTimeline(thread).rows).toMatchObject([{ transcript: messages }]);
      const reloaded = { ...thread, voiceCalls: [orphan, { ...call, turn_ids: ['b'] }] };
      expect(voiceTimeline(reloaded, undefined, call.call_id).rows).toMatchObject([{ transcript: messages }]);
    } finally {
      save.mockRestore();
      useAppStore.setState({ threads });
    }
  });

  it('folds only identified members, leaves typed rows in order and breaks adjacent bubble groups', () => {
    const { rows } = voiceTimeline(source);
    expect(rows.map(row => row.id)).toEqual(['m1', 'call-abc', 'm20', 'm50']);
    expect(rows[1]).toMatchObject({ call, transcript: [source.messages[1], source.messages[2], source.messages[4], source.messages[5]] });
    const groups = messageGrouping(rows);
    expect(groups[0].isLastInGroup).toBe(true);
    expect(groups[2].isFirstInGroup).toBe(true);
    expect(groups[3].isFirstInGroup).toBe(false);
  });

  it('maps old unread anchors to the same row after membership arrives or more history loads', () => {
    expect(voiceTimeline(source, 'm32').divider).toBe(2);
    expect(voiceTimeline(source, 'call-abc').divider).toBe(2);
    expect(voiceTimeline(source, 'm1').divider).toBe(1);
    expect(voiceTimeline(source, 'missing').divider).toBe(-1);
    const page = voiceTimeline({ ...source, nextBeforeSeq: 4, messages: source.messages.slice(4) }, 'm32');
    expect(page.rows.map(row => row.id)).toEqual(['call-abc', 'm50']);
    expect(page.divider).toBe(1);
    expect(voiceTimeline({ ...source, nextBeforeSeq: 4, messages: [message(50)] }).rows).toEqual([message(50)]);
  });

  it('absorbs only the matching live stream and replaces it with a delayed terminal message', () => {
    const live = { ...source, messages: source.messages.slice(0, 5), streamingText: 'partial', activeTurnId: 'b' };
    const { rows } = voiceTimeline(live);
    expect(rows.map(row => row.id)).toEqual(['m1', 'call-abc', 'm20']);
    expect(rows[1]).toMatchObject({ transcript: expect.arrayContaining([expect.objectContaining({ id: 'stream', content: 'partial' })]) });
    expect(voiceTimeline({ ...live, activeTurnId: 'typed' }).rows.at(-1)?.id).not.toBe('stream');
    expect(voiceTimeline({ ...live, activeTurnId: null, streamingText: '', streamingThinking: '…' }).rows.at(-1)?.id).not.toBe('stream');
    expect(voiceTimeline(source).rows[1]).toMatchObject({ id: rows[1].id, transcript: expect.not.arrayContaining([expect.objectContaining({ id: 'stream' })]) });
  });

  it('handles metadata-first hydration, duplicate updates, unrelated threads and empty starts', () => {
    const updated = { ...call, feedback: 'up' as const, summary: 'Saved' };
    const { rows } = voiceTimeline({ ...source, messages: [message(1), message(50)], voiceCalls: [call, updated] });
    expect(rows.map(row => row.id)).toEqual(['m1', 'call-abc', 'm50']);
    expect(rows[1]).toMatchObject({ call: updated, transcript: [] });
    expect(voiceTimeline({ ...source, voiceCalls: [{ ...call, thread_id: 'other' }, { ...call, turn_ids: [] }] }).rows).toEqual(source.messages);
    expect(voiceTimeline({ ...source, voiceCalls: undefined }).rows).toEqual(source.messages);
  });

  it.each([[31, '00:31'], [35, '00:35'], [164, '02:44'], [3605, '60:05']])('formats %i elapsed seconds from call boundaries', (seconds, expected) => {
    expect(callDuration({ ...call, ended_at: at(10 + seconds) })).toBe(expected);
  });
});

it('suppresses voice control echoes by request even on a page containing only a steer', () => {
  const rows = [{ ...message(50, 'job'), request_id: 'voice' }, { ...message(51, 'job'), request_id: 'typed' }];
  expect(voiceTimeline({ ...source, voiceCalls: [], messages: rows, voiceSteerByRequest: { voice: 'job' } }).rows).toEqual([rows[1]]);
});
