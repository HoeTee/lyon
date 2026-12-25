import { describe, it, expect, beforeEach } from 'vitest';
import { useAppStore } from '../store';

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
