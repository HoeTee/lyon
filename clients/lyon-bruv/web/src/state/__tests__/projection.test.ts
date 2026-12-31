import { describe, it, expect, beforeEach, vi } from 'vitest';
import { isBotWorking, submitChatTurn, useAppStore } from '../store';
import { api } from '../../api/client';

describe('Lyon Bruv state projection store', () => {
  beforeEach(() => {
    useAppStore.getState().resetSessionState();
  });

  it('projects Plane-1 bot progress, workspace status, package sync, and inbox updates', () => {
    const store = useAppStore.getState();
    store.setBots([
      {
        bot_id: 'bot_1',
        user_id: 'u_1',
        session_id: 's_1',
        thread_id: 'th_1',
        main_thread_id: 'th_1',
        slug: 'main',
        is_primary: true,
        hidden: false,
        lifecycle_status: 'ACTIVE',
        created_at: '2026-12-22T00:00:00Z',
      },
    ]);
    store.setWorkspaces([
      {
        workspace_id: 'ws_cld_1',
        user_id: 'u_1',
        execution_kind: 'CLOUD',
        provisioner: 'k8s-pod',
        status: 'SLEEPING',
        created_at: '2026-12-22T00:00:00Z',
      },
    ]);

    store.applyPlane1Event({
      feed_seq: 1,
      kind: 'bot.progress',
      payload: { bot_id: 'bot_1', status: 'RUNNING', summary: '正在整理调研摘要' },
    });
    expect(useAppStore.getState().bots[0]?.progress_json?.summary).toBe('正在整理调研摘要');

    store.applyPlane1Event({
      feed_seq: 2,
      kind: 'workspace.status',
      payload: { workspace_id: 'ws_cld_1', status: 'RUNNING' },
    });
    expect(useAppStore.getState().workspaces[0]?.status).toBe('RUNNING');

    store.applyPlane1Event({
      feed_seq: 3,
      kind: 'workspace.package.sync',
      payload: { package_id: 'browser', workspace_id: 'ws_cld_1', status: 'SYNCED' },
    });
    expect(useAppStore.getState().packageSyncMap['browser']?.status).toBe('SYNCED');

    store.applyPlane1Event({
      feed_seq: 4,
      kind: 'inbox.opened',
      payload: { item_id: 'inb_1', kind: 'APPROVAL', title: '确认发送邮件', thread_id: 'th_1' },
    });
    expect(useAppStore.getState().inboxItems).toHaveLength(1);

    store.applyPlane1Event({
      feed_seq: 5,
      kind: 'inbox.resolved',
      payload: { item_id: 'inb_1' },
    });
    expect(useAppStore.getState().inboxItems).toHaveLength(0);

    // Unknown event kinds must be ignored without throwing
    store.applyPlane1Event({
      feed_seq: 6,
      kind: 'future.unknown.event',
      payload: { foo: 'bar' },
    });
    expect(useAppStore.getState().bots).toHaveLength(1);
  });

  it('projects Plane-2 streaming deltas, durable messages, tools, and downward snapshot override', () => {
    const store = useAppStore.getState();

    store.appendOptimisticUserMessage('th_1', '帮我总结今天的要点', 'tn_1');
    expect(useAppStore.getState().threads['th_1']?.messages).toHaveLength(1);

    // Durable user message reconciles optimistic message cleanly without duplicating
    store.applyPlane2Durable({
      seq: 20,
      thread_id: 'th_1',
      turn_id: 'tn_1',
      kind: 'user.message',
      payload: { content: '帮我总结今天的要点' },
    });
    expect(useAppStore.getState().threads['th_1']?.messages).toHaveLength(1);
    expect(useAppStore.getState().threads['th_1']?.messages[0]?.seq).toBe(20);

    store.applyPlane2Durable({
      seq: 21,
      thread_id: 'th_1',
      turn_id: 'tn_1',
      step_id: 'st_1',
      kind: 'tool.started',
      payload: { tool_name: 'web_search', args: { query: 'AI news' } },
    });
    store.applyPlane2Durable({
      seq: 22,
      thread_id: 'th_1',
      turn_id: 'tn_1',
      step_id: 'st_1',
      kind: 'tool.completed',
      payload: { tool_name: 'web_search', summary: 'Found 5 sources' },
    });

    store.flushStreamingDelta('th_1', '这是今天的', '先梳理重点');
    store.flushStreamingDelta('th_1', '三大要点。', '');
    expect(useAppStore.getState().threads['th_1']?.streamingText).toBe('这是今天的三大要点。');

    store.applyPlane2Durable({
      seq: 23,
      thread_id: 'th_1',
      turn_id: 'tn_1',
      kind: 'assistant.message',
      payload: { content: '这是今天的三大要点。' },
    });
    const thAfterMsg = useAppStore.getState().threads['th_1']!;
    expect(thAfterMsg.messages).toHaveLength(2);
    expect(thAfterMsg.messages[1]?.tools).toHaveLength(1);
    expect(thAfterMsg.streamingText).toBe('');
    expect(thAfterMsg.appliedSeq).toBe(23);

    // Snapshot with lower applied_seq MUST override appliedSeq downward!
    store.applyThreadSnapshot('th_1', {
      thread_id: 'th_1',
      session_id: 's_1',
      applied_seq: 10,
      last_seq: 10,
      status: 'IDLE',
      delta_cursor: '999-0',
    });
    const thAfterSnap = useAppStore.getState().threads['th_1']!;
    expect(thAfterSnap.appliedSeq).toBe(10);
    expect(thAfterSnap.deltaCursor).toBe('999-0');
    expect(thAfterSnap.activeTurnStatus).toBe('IDLE');
  });
});

describe('REQ-UI-002 user message reconciliation', () => {
  const content = '[From human:usr_3e277b72-0ce · submit · HUMAN_ORIGIN]\n你好';
  const store = useAppStore.getState();
  const messages = () => useAppStore.getState().threads.chat?.messages;
  const history = () => store.hydrateThreadHistory('chat', [{ role: 'user', seq: 7, content }], 0);
  const live = (kind = 'user.message') => store.applyPlane2Durable({
    thread_id: 'chat', seq: 7, kind, payload: { content },
  });

  beforeEach(() => store.resetSessionState());

  it.each(['history', 'user.message', 'user_message'])('renders one clean bubble with %s first', (first) => {
    store.appendOptimisticUserMessage('chat', ' 你好\n');
    if (first === 'history') history();
    else live(first);
    expect(messages()).toMatchObject([{ role: 'user', seq: 7, content: '你好' }]);
    live();
    history();
    expect(messages()).toMatchObject([{ role: 'user', seq: 7, content: '你好' }]);
  });

  it('reconciles an optimistic bubble even when the durable event arrived before hydration', () => {
    live();
    store.appendOptimisticUserMessage('chat', '你好');
    store.appendOptimisticUserMessage('chat', '再见');
    store.hydrateThreadHistory('chat', [], 0);
    expect(messages()).toMatchObject([{ seq: 7, content: '你好' }, { optimistic: true, content: '再见' }]);
  });

  it('retains independent durable sends of the same message', () => {
    live();
    store.appendOptimisticUserMessage('chat', '你好');
    store.hydrateThreadHistory('chat', [{ role: 'user', seq: 8, content }], 0);
    expect(messages()).toMatchObject([{ seq: 7, content: '你好' }, { seq: 8, content: '你好' }]);
  });

  it('reconciles a replay and strips internal bot headers from live replies', () => {
    history();
    store.appendOptimisticUserMessage('chat', '你好');
    live();
    store.applyPlane2Durable({
      thread_id: 'chat', seq: 8, kind: 'bot.message', payload: { text: '[From bot:helper]\n欢迎' },
    });
    expect(messages()).toMatchObject([{ seq: 7, content: '你好' }, { seq: 8, content: '欢迎' }]);
  });
});

describe('turn continuity', () => {
  const state = useAppStore.getState;
  const thread = () => state().threads.chat;
  const emit = (seq: number, kind: string, payload = {}) => state().applyPlane2Durable({
    thread_id: 'chat', turn_id: 'turn', step_id: 'step', seq, kind, payload,
  });
  beforeEach(() => state().resetSessionState());

  it('retains all same-name outputs of a live encoded tool result', () => {
    const artifacts = ['a', 'b'].map(artifact_id => ({ artifact_id, filename: 'clip.mp4' }));
    emit(1, 'tool.completed', { result: JSON.stringify({ artifacts }) });
    expect(thread().activeTools[0].artifacts?.map(a => a.artifactId)).toEqual(['a', 'b']);
    emit(2, 'turn.succeeded');
    expect(thread().messages[0].artifacts?.map(a => a.artifactId)).toEqual(['a', 'b']);
  });

  it('keeps a running step live across an acknowledgement and publishes its file once without prose', () => {
    emit(1, 'tool.started', { tool_name: 'report' });
    emit(2, 'assistant.message', { text: 'Checking' });
    expect(thread().messages[0].tools).toBeUndefined();
    expect(thread().activeTools[0].status).toBe('running');
    emit(3, 'tool.completed', { artifact_id: 'file', filename: 'report.csv' });
    emit(4, 'turn.succeeded');
    expect(thread().activeTools).toEqual([]);
    expect(thread().messages[1].tools).toMatchObject([{ toolName: 'report', status: 'completed' }]);
    expect(thread().messages.flatMap(m => m.artifacts ?? [])).toMatchObject([{ artifactId: 'file', filename: 'report.csv' }]);
  });

  it.each(['turn.failed', 'turn.cancelled', 'snapshot'])('marks partial output interrupted on %s', kind => {
    emit(1, 'turn.started');
    emit(2, 'tool.completed', { artifact_id: 'file' });
    state().flushStreamingDelta('chat', 'partial', '');
    if (kind === 'snapshot') state().applyThreadSnapshot('chat', {
      thread_id: 'chat', session_id: 's', status: 'FAILED', applied_seq: 3, last_seq: 3, delta_cursor: '0-0',
    });
    else emit(3, kind);
    expect(thread().messages[0]).toMatchObject({ content: 'partial', failed: true, artifacts: [{ artifactId: 'file' }] });
    expect(thread().messages.filter(m => m.failure)).toHaveLength(kind === 'turn.cancelled' ? 0 : 1);
    expect(thread().streamingText).toBe('');
    expect(thread().activeTurnId).toBeNull();
  });

  it('separates swarm snapshots by owner and run and ignores unowned updates', () => {
    const update = (payload: Record<string, unknown>) => state().applyPlane1Event({ feed_seq: 1, kind: 'swarm.updated', payload });
    update({ thread_id: 'chat', run_id: 'a', workers: [{ worker_id: 'first' }] });
    update({ thread_id: 'other', run_id: 'a', worker_id: 'second' });
    update({ thread_id: 'chat', run_id: 'b', worker_id: 'third' });
    update({ worker_id: 'unowned' });
    expect(thread().swarmWorkers).toMatchObject([{ workerId: 'third' }]);
    expect(state().threads.other.swarmWorkers).toMatchObject([{ workerId: 'second' }]);
    emit(1, 'turn.succeeded');
    expect(thread().swarmWorkers).toEqual([]);
  });

  it('removes only the rejected optimistic send', async () => {
    state().hydrateThreadHistory('chat', [{ seq: 1, role: 'user', content: 'earlier' }], 0);
    const send = vi.spyOn(api, 'submitTurn').mockRejectedValue(new Error('offline'));
    try {
      await expect(submitChatTurn('chat', { text: 'draft', attachmentArtifactIds: ['file'] })).rejects.toThrow('offline');
      expect(thread().messages.map(m => m.content)).toEqual(['earlier']);
    } finally { send.mockRestore(); }
  });
});

it('shows only the primary pin and uses fresh progress even with an idle conversation', () => {
  const state = useAppStore.getState;
  state().resetSessionState();
  const bot = {
    bot_id: 'main', is_primary: true, slug: 'main', thread_id: 't', main_thread_id: 't',
    user_id: 'u', session_id: 's', lifecycle_status: 'ACTIVE', hidden: false, created_at: '',
    progress_json: { status: 'RUNNING', updated_at: '2025-01-01T00:00:00Z' },
  };
  state().setBots([bot, { ...bot, bot_id: 'other', is_primary: false, main_thread_id: 'other' }]);
  expect(state().pinnedBotIds).toEqual(['main']);
  state().hydrateThreadHistory('t', [], 0);
  expect(isBotWorking(bot, state().threads.t)).toBe(true);
  state().applyPlane2Durable({ thread_id: 't', seq: 2, kind: 'turn.completed', payload: {} });
  expect(isBotWorking(bot, state().threads.t)).toBe(false);
  state().appendOptimisticUserMessage('other', 'hello');
  expect(isBotWorking({ ...bot, progress_json: { status: 'IDLE' } }, state().threads.other)).toBe(true);
});

it('hydrates file-only replies and preserves attachment names across a send acknowledgement', () => {
  const state = useAppStore.getState;
  state().resetSessionState();
  state().hydrateThreadHistory('chat', [{ seq: 1, role: 'assistant', content: '', created_at: '2026-01-01T00:00:00Z',
    artifacts: [{ artifact_id: 'report', filename: 'report.csv' }] }], 0);
  state().appendOptimisticUserMessage('chat', 'caption', undefined, [{ artifactId: 'image', filename: 'photo.png' }]);
  state().applyPlane2Durable({ thread_id: 'chat', seq: 2, kind: 'user.message', payload: { text: 'caption' } });
  expect(state().threads.chat.messages).toMatchObject([
    { createdAt: '2026-01-01T00:00:00Z', artifacts: [{ filename: 'report.csv' }] },
    { content: 'caption', artifacts: [{ filename: 'photo.png' }] },
  ]);
});


it('hydrates dated tool-only history and merges a partial replay by id rather than filename', () => {
  const store = useAppStore.getState();
  const created_at = '2026-12-26T23:58:00Z';
  const artifacts = ['first', 'second'].map(artifact_id => ({ artifact_id, filename: 'demo.mp4', mime_type: 'video/mp4', size_bytes: 120 }));
  store.applyPlane2Durable({ thread_id: 'library', seq: 2, kind: 'assistant.message', payload: { artifacts: artifacts.slice(0, 1) } });
  store.hydrateThreadHistory('library', [
    { role: 'tool', seq: 1, content: '', created_at, artifacts: [{ artifact_id: 'notes', filename: 'notes.md' }] },
    { role: 'assistant', seq: 2, content: '', created_at, artifacts },
  ], 0);
  expect(useAppStore.getState().threads.library.messages).toMatchObject([
    { role: 'assistant', createdAt: created_at, artifacts: [{ artifactId: 'notes', filename: 'notes.md' }] },
    { createdAt: created_at, artifacts: artifacts.map(a => ({ artifactId: a.artifact_id, filename: 'demo.mp4', mimeType: 'video/mp4', sizeBytes: 120 })) },
  ]);
});
