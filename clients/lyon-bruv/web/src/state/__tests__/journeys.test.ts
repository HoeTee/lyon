import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { api } from '../../api/client';
import type { Bot, Session, ThreadSnapshotResp } from '../../api/types';
import { buildBotSlug } from '../../utils/botSlug';
import { inSession, isBotWorking, refreshBots, removeBot, submitChatTurn, useAppStore } from '../store';

const state = useAppStore.getState;
const chat = () => state().threads.chat;
const bot: Bot = { bot_id: 'a', user_id: 'u', session_id: 's', thread_id: 'chat', main_thread_id: 'chat',
  is_primary: false, slug: 'a', hidden: false, lifecycle_status: 'ACTIVE', created_at: '' };
const emit = (seq: number, kind: string, payload = {}, turn_id = 't') => state().applyPlane2Durable({ thread_id: 'chat', turn_id, seq, kind, payload });
const snapshot = (turn_id: string) => state().applyThreadSnapshot('chat', { turn_id, status: 'RUNNING',
  applied_seq: 2, revision: 2, delta_cursor: '0-0' } as ThreadSnapshotResp);
const delta = (delta_id: string, turn_id = 't', kind = 'assistant.text.delta') => state().applyPlane2Delta('chat', { delta_id, turn_id, kind });
beforeEach(() => state().resetSessionState());
afterEach(() => { vi.restoreAllMocks(); vi.unstubAllGlobals(); });

it('binds an idle receipt, then reconciles the echo once', async () => {
  vi.spyOn(api, 'submitTurn').mockResolvedValue({ turn_id: 't', thread_id: 'chat', status: 'QUEUED', cursor: 0 });
  await submitChatTurn('chat', { text: 'one' });
  expect(chat().activeTurnId).toBe('t');
  emit(1, 'user_message', { content: 'one', revision: 1 });
  expect(chat().messages).toHaveLength(1);
  expect(chat()).toMatchObject({ activeTurnId: 't', activeTurnRevision: 1, activeTurnStatus: 'RUNNING' });
});

it('does not resurrect a turn when its HTTP receipt arrives after SSE completion', async () => {
  vi.spyOn(api, 'submitTurn').mockImplementation(async () => {
    emit(1, 'user_message', { content: 'one' });
    emit(2, 'turn.succeeded');
    return { turn_id: 't', thread_id: 'chat', status: 'QUEUED', cursor: 0 };
  });
  await submitChatTurn('chat', { text: 'one' });
  expect(chat().activeTurnId).toBeNull();
});

it('keeps draft, tools and watermark together on replay, drops them for another turn', () => {
  snapshot('t');
  delta('20-10');
  state().flushStreamingDelta('chat', 'oldnew', 'thought');
  emit(3, 'tool_started', { name: 'exec' });
  snapshot('t');
  emit(4, 'turn.succeeded', {}, 'prior');
  delta('20-9');
  delta('21-0', 'prior', 'draft.reset');
  expect(chat()).toMatchObject({ activeTurnId: 't', streamingText: 'oldnew', streamingThinking: 'thought', deltaCursor: '20-10' });
  expect(chat().activeTools).toHaveLength(1);
  snapshot('next');
  expect(chat()).toMatchObject({ activeTurnId: 'next', streamingText: '', streamingThinking: '', activeTools: [], deltaCursor: '0-0' });
});

it('replaying historical messages cannot rewind a revision, clear a newer draft or reopen a terminal snapshot', () => {
  snapshot('t');
  state().flushStreamingDelta('chat', 'new draft', '');
  emit(1, 'user_message', { content: 'one', revision: 1 });
  emit(2, 'assistant_message', { content: 'earlier answer' });
  expect(chat()).toMatchObject({ activeTurnRevision: 2, streamingText: 'new draft' });
  state().applyThreadSnapshot('chat', { turn_id: 't', status: 'SUCCEEDED', applied_seq: 3 } as ThreadSnapshotResp);
  emit(1, 'user_message', { content: 'one' });
  expect(chat().activeTurnId).toBeNull();
});

it('resumes from waiting and paused with transition revisions', () => {
  delta('5-0');
  expect(chat().activeTurnId).toBe('t');
  emit(1, 'turn.waiting', { revision: 3 });
  expect(chat()).toMatchObject({ activeTurnStatus: 'WAITING', activeTurnRevision: 3 });
  delta('6-0');
  expect(chat().activeTurnStatus).toBe('RUNNING');
  emit(2, 'turn.paused', { revision: 5 });
  delta('7-0');
  expect(chat()).toMatchObject({ activeTurnRevision: 5, activeTurnStatus: 'RUNNING' });
});

it('rejects a Computer instruction without disturbing live output', async () => {
  snapshot('t');
  state().flushStreamingDelta('chat', 'answer', '');
  const send = vi.spyOn(api, 'submitTurn');
  await expect(submitChatTurn('chat', { text: 'run', targetWorkspaceId: 'ws' })).rejects.toThrow();
  expect(send).not.toHaveBeenCalled();
  expect(chat().streamingText).toBe('answer');
});

it('uses an account cloud ID but keeps other local sessions isolated', () => {
  const session = { cloud_workspace_id: 'shared', session_id: 'new' } as Session;
  const ws = { workspace_id: 'shared', execution_kind: 'CLOUD', session_id: 'old', status: 'RUNNING', user_id: 'u', created_at: '', provisioner: '' };
  expect(inSession(ws, session)).toBe(true);
  expect(inSession({ ...ws, execution_kind: 'LOCAL' }, session)).toBe(false);
});

it('keeps the exhausted page frontier and one enriched output after a head refresh', () => {
  emit(2, 'tool_result', { is_error: true, name: 'exec', artifact_id: 'x' });
  expect(chat().activeTools[0]).toMatchObject({ status: 'failed', toolName: 'exec' });
  emit(3, 'assistant_message', { content: 'answer' });
  state().hydrateThreadHistory('chat', [{ role: 'user', content: 'start', seq: 1 }], 0, true);
  state().hydrateThreadHistory('chat', [{ role: 'tool', content: '', seq: 2,
    artifacts: [{ artifact_id: 'x', filename: 'out.csv' }] }], 2);
  expect(chat().nextBeforeSeq).toBe(0);
  expect(chat().messages.flatMap(m => m.artifacts ?? [])).toMatchObject([{ filename: 'out.csv' }]);
});

it('restores a failed snapshot row once without reviving a retired turn', () => {
  state().hydrateThreadHistory('chat', [{ seq: 1, turn_id: 't', role: 'user', content: 'hello' }], 0);
  state().applyThreadSnapshot('chat', { turn_id: 't', turn_status: 'FAILED', applied_seq: 1 } as ThreadSnapshotResp);
  const finishedAt = chat().finishedAt;
  emit(2, 'turn.failed', { reason: 'timeout' });
  emit(2, 'turn.failed');
  emit(3, 'turn.started');
  delta('5-0');
  expect(chat().messages).toMatchObject([{ content: 'hello' }, { failure: 'timeout', turnId: 't' }]);
  expect(chat()).toMatchObject({ activeTurnStatus: 'FAILED', activeTurnId: null, finishedAt, appliedSeq: 3 });
  snapshot('next');
  emit(2, 'turn.failed');
  expect(chat().activeTurnId).toBe('next');
});

it('merges buffered reaction additions and removals into only the matching older page', () => {
  const original = { message_id: '4', emoji: '👍', user_id: 'a', active: true };
  const other = { ...original, user_id: 'b' };
  const star = { ...original, emoji: '⭐' };
  const item = { seq: 4, role: 'assistant', content: 'old', message_id: '4', reactions: [original] };
  emit(11, 'message.reaction', original);
  emit(12, 'message.reaction', other);
  emit(13, 'message.reaction', { ...original, active: false });
  emit(11, 'message.reaction', original);
  emit(14, 'message.reaction', star);
  state().hydrateThreadHistory('other', [item], 0, true, 10);
  state().hydrateThreadHistory('chat', [{ ...item, seq: 7, message_id: '7', reactions: [] }], 7, true, 10);
  state().hydrateThreadHistory('chat', [item], 0, true, 10);
  expect(state().threads.other.messages[0].reactions).toEqual([original]);
  expect(chat().messages[1].reactions).toEqual([]);
  expect(chat().messages[0].reactions).toEqual([other, star]);
  state().hydrateThreadHistory('chat', [item], 0, false, 15);
  expect(chat().messages[0].reactions).toEqual([original]);
});

it('shows a failed snapshot after an acknowledgement and refines its reason on replay', () => {
  emit(1, 'turn.started');
  emit(2, 'assistant.message', { text: 'Checking' });
  state().applyThreadSnapshot('chat', { turn_id: 't', turn_status: 'FAILED', applied_seq: 3 } as ThreadSnapshotResp);
  expect(chat().messages).toMatchObject([{ content: 'Checking' }, { failure: 'failed' }]);
  emit(3, 'turn.failed', { reason: 'timeout' });
  expect(chat().messages).toMatchObject([{ content: 'Checking' }, { failure: 'timeout' }]);
});

it('keeps an acknowledgement separate from the terminal failure and never returns it as a reply', () => {
  emit(1, 'turn.started');
  emit(2, 'assistant.message', { text: 'I will check' });
  emit(3, 'turn.failed', { reason: 'timeout' });
  emit(4, 'turn.failed');
  expect(chat().messages).toMatchObject([{ content: 'I will check' }, { failed: true, failure: 'timeout' }]);
  expect(chat().lastFinishedTurn).toEqual({ id: 't', reply: null });
});

it('shows a safe keyed failure before any output, never raw upstream diagnostics', () => {
  emit(1, 'user_message', { content: 'hello' });
  emit(2, 'turn.failed', { reason: 'internal diagnostics' });
  emit(2, 'turn.failed');
  expect(chat().messages).toMatchObject([{ content: 'hello' }, { id: 'failure-t', failure: 'failed' }]);
});

it('keeps private relays out of previews, unread, order and draft while showing working status', () => {
  state().setBots([bot, { ...bot, bot_id: 'b', main_thread_id: 'b' }]);
  state().selectBot('b');
  state().hydrateThreadHistory('chat', [{ seq: 1, role: 'assistant', content: 'preview' }], 0);
  state().applyPlane1Event({ feed_seq: 1, kind: 'bot.progress', payload: { bot_id: 'a', status: 'RUNNING' } });
  expect(isBotWorking(state().bots[0], chat())).toBe(true);
  emit(2, 'bot_message', { subtype: 'batch', content: 'private' });
  emit(3, 'assistant_message', { private: true, content: 'private' });
  const marker = { peer_bot_id: 'b', delivery_id: 'sent', content: 'private' };
  emit(4, 'message_to_bot', marker);
  emit(5, 'message_to_bot', marker);
  expect(chat().messages).toMatchObject([{ content: 'preview' }, { role: 'system', content: '', peer: { delivery_id: 'sent' } }]);
  expect(state().unreadByBot.a).toBeFalsy();
  expect(state().bots.map(b => b.bot_id)).toEqual(['a', 'b']);
  expect(JSON.stringify(chat())).not.toContain('private');
});

it('preserves hidden pin preferences even while toggling another pin', () => {
  state().setBots([bot, { ...bot, bot_id: 'b' }]);
  state().togglePinBot('a');
  state().upsertBot({ ...bot, hidden: true });
  state().togglePinBot('b');
  state().upsertBot(bot);
  expect(state().pinnedBotIds).toEqual(['a', 'b']);
});

it('invalidates list reads across hide and account changes', async () => {
  vi.spyOn(api, 'listBots').mockResolvedValue([bot]);
  const before = refreshBots();
  state().upsertBot({ ...bot, hidden: true });
  await before;
  expect(state().bots[0].hidden).toBe(true);
  const old = refreshBots();
  state().resetSessionState();
  await old;
  expect(state().bots).toEqual([]);
});

it('retains quarantined bots and removes only confirmed tombstones', async () => {
  state().setBots([bot]);
  vi.spyOn(api, 'deleteBot').mockResolvedValueOnce({ lifecycle_status: 'QUARANTINED_UNKNOWN', unresolved_count: 3 })
    .mockResolvedValueOnce({ lifecycle_status: 'REMOVED', unresolved_count: 0 });
  await expect(removeBot(bot)).rejects.toThrow('3');
  expect(state().bots[0].unresolved_count).toBe(3);
  await removeBot(bot);
  expect(state().bots).toEqual([]);
});

it('hashes distinguishing non-ASCII text even beside digits', () => {
  expect(buildBotSlug('项目1')).not.toBe(buildBotSlug('助手1'));
});

it('clears the bearer even when server logout fails', async () => {
  vi.stubGlobal('fetch', vi.fn().mockRejectedValue(new Error('offline')));
  api.setBearerToken('fixture');
  await expect(api.logout()).rejects.toThrow('offline');
  expect(api.getBearerToken()).toBeNull();
});

it('accepts a new peer-return turn with a lower delta cursor and fences the prior draft', () => {
  snapshot('t');
  delta('20-10');
  state().flushStreamingDelta('chat', 'previous', 'old');
  emit(3, 'turn.started', {}, 'peer-return');
  delta('1-0', 'peer-return');
  delta('21-0', 't');
  expect(chat()).toMatchObject({ activeTurnId: 'peer-return', deltaCursor: '1-0', streamingText: '', streamingThinking: '' });
});

it('reconciles early feed progress, stale refreshes, out of order actions and terminal turns', () => {
  const progress = (n: number, turn_id: string, payload: object) => state().applyPlane1Event({
    feed_seq: n, kind: 'bot.progress', payload: { bot_id: 'a', turn_id, updated_at: `2026-01-01T00:00:0${n}Z`, ...payload },
  });
  const current = () => state().bots[0].progress_json;
  progress(2, 'first', { status: 'RUNNING', current_action: 'writing_file', summary: 'Public' });
  state().setBots([{ ...bot, progress_json: { status: 'IDLE' } }]);
  progress(1, 'first', { status: 'IDLE' });
  expect(current()).toMatchObject({ turn_id: 'first', current_action: 'writing_file', summary: 'Public' });
  progress(3, 'second', { status: 'RUNNING', summary: ' Public ' });
  expect(current()?.summary).toBeUndefined();
  expect(current()?.current_action).toBeUndefined();
  progress(4, 'second', { current_action: 'waiting_peers', summary: 'Public' });
  expect(current()?.summary).toBeUndefined();
  progress(5, 'first', { status: 'IDLE' });
  state().upsertBot({ ...bot, progress_json: { status: 'IDLE', updated_at: '2026-01-01T00:00:02Z' } });
  expect(current()).toMatchObject({ turn_id: 'second', current_action: 'waiting_peers' });
  progress(6, 'second', { status: 'IDLE' });
  expect(current()?.current_action).toBeUndefined();
  expect(current()?.summary).toBeUndefined();
  progress(7, 'third', { status: 'RUNNING', summary: 'Hello' });
  progress(8, 'third', { progress_detail: { operation: 'weather_lookup', subject: 'Paris' } });
  expect(current()).toMatchObject({ summary: 'Hello', progress_detail: { operation: 'weather_lookup', subject: 'Paris' } });
  progress(9, 'third', { summary: '', status: 'IDLE' });
  expect(current()?.summary).toBeUndefined();
  expect(current()?.progress_detail).toBeUndefined();
});
