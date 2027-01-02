// @vitest-environment jsdom
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { api, APIError } from '../../api/client';
import type { UserMemory } from '../../api/types';
import { retireVoiceCaptures, updateCaptures, useAppStore } from '../../state/store';
import { wire } from './voiceWire';

let w: Awaited<ReturnType<typeof wire>>;
const settle = () => vi.advanceTimersByTimeAsync(0);
beforeEach(async () => {
  vi.useFakeTimers();
  w = await wire();
});
afterEach(async () => {
  await w.close();
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

it('surfaces an unfulfilled commitment even when ASR finishes after response.done', () => {
  w.frame('input_audio_buffer.speech_started', { item_id: 'u' });
  w.frame('input_audio_buffer.speech_stopped', { item_id: 'u' });
  w.frame('response.created', { response: { id: 'r' } });
  w.frame('response.output_audio_transcript.done', { transcript: '我来查一下' });
  w.frame('response.done', { response: { id: 'r', output: [] } });
  w.frame('conversation.item.input_audio_transcription.completed', { item_id: 'u', transcript: '帮我查天气' });
  expect(w.phases.at(-1)).toBe('stalled');
});

it('replays three consecutive Chinese spelling corrections after failed lookups, without losing or duplicating tool calls', async () => {
  const submit = vi.spyOn(api, 'submitTurn').mockImplementation(async (thread_id, { text }) => ({ thread_id, turn_id: text, status: 'QUEUED', cursor: 1 }));
  const names = ['是里昂，重新查', '拼错了，是利昂，再查一遍', '是 Lyon，再试一次'];
  for (const [i, instruction] of names.entries()) {
    w.speak(instruction);
    w.frame('response.audio_transcript.delta', { delta: '我查一下' });
    const item = { id: `i${i}`, type: 'function_call', call_id: `call${i}`, name: 'run_bot_task' };
    const args = JSON.stringify({ instruction });
    if (i) {
      w.frame('response.output_item.added', { item });
      for (const delta of [args.slice(0, 5), args.slice(5)]) w.frame('response.function_call_arguments.delta', { item_id: item.id, delta });
    }
    w.frame('response.done', { response: { output: i === 1 ? [] : [{ ...item, arguments: args }] } });
    await settle();
    w.finish(null, instruction);
    w.frame('response.created'); w.frame('response.done');
  }
  expect(submit.mock.calls.map(([, body]) => body.text)).toEqual(names);
  expect(w.phases).not.toContain('stalled');
  w.speak('再查一次');
  w.frame('response.done', { response: { output: [{ type: 'message', content: [{ transcript: '再查一遍' }] }] } });
  expect(w.phases.at(-1)).toBe('stalled');
});

it('keeps search alive through casual chat, steers by revision and applies a late voice-only correction', async () => {
  const submit = vi.spyOn(api, 'submitTurn').mockResolvedValue({ thread_id: 't', turn_id: 'job', status: 'QUEUED', cursor: 0 });
  const control = vi.spyOn(api, 'controlTurn').mockResolvedValue({ thread_id: 't', turn_id: 'job', status: 'RUNNING', kind: 'STEER', revision: 4, serial: 1 });
  w.speak('搜索推文'); w.tool('run_bot_task', { instruction: '搜索推文' }); w.frame('response.done'); await settle();
  useAppStore.setState({ threads: { t: { ...w.thread(), activeTurnRevision: 3, activeTurnStatus: 'RUNNING' } } });
  w.speak('你好吗'); w.frame('response.text.done', { text: '很好' }); w.frame('response.done');
  expect(control).not.toHaveBeenCalled();
  w.speak('改查 Lyon'); w.tool('steer_bot_task', { instruction: '改查 Lyon', target_turn_id: 'job' }); w.frame('response.done'); await settle();
  expect(control).toHaveBeenCalledWith('t', 'job', expect.objectContaining({ kind: 'STEER', requestId: expect.stringMatching(/^vsteer_/), expectedRevision: 3, text: '改查 Lyon' }));
  w.speak('只说第一条'); w.finish('1. Paris\n2. Tokyo\n3. London');
  w.tool('steer_bot_task', { instruction: '', speech_constraint: 'only top 1 in one sentence' }); w.frame('response.done'); await settle();
  expect(w.announcements()).toHaveLength(1);
  expect(w.announcements()[0]).toContain('only top 1 in one sentence');
  expect(w.announcements()[0]).toContain('Paris');
  expect(w.announcements()[0]).not.toMatch(/Tokyo|London/);
  expect(submit).toHaveBeenCalledOnce();
  expect(control).toHaveBeenCalledOnce();
});

it('submits a mixed idle correction once and constrains the new result', async () => {
  const submit = vi.spyOn(api, 'submitTurn').mockResolvedValue({ thread_id: 't', turn_id: 'new', status: 'QUEUED', cursor: 0 });
  w.finish(null, 'old');
  w.tool('steer_bot_task', { instruction: '改查 Lyon', speech_constraint: '只说第一条' });
  await settle();
  expect(submit).toHaveBeenCalledOnce();
  expect(submit.mock.calls[0][1].text).toBe('改查 Lyon');
  w.finish('1. Lyon\n2. Paris', 'new');
  expect(w.announcements()).toEqual([expect.stringMatching(/只说第一条.*Lyon/)]);
  expect(w.announcements()[0]).not.toContain('Paris');
});

it.each(['steer_bot_task', 'save_voice_rule'])('holds the result through a stall until delayed %s settles', async name => {
  vi.spyOn(api, 'submitTurn').mockResolvedValue({ thread_id: 't', turn_id: 'job', status: 'QUEUED', cursor: 0 });
  vi.spyOn(api, 'createMemory').mockResolvedValue({ scope: 'BOT', bot_id: 'b', kind: 'RULE' } as UserMemory);
  w.tool('run_bot_task', { instruction: 'lookup' }); await settle();
  const item_id = 'caller';
  w.frame('input_audio_buffer.speech_started', { item_id });
  w.finish('1. Lyon\n2. Paris\n3. London');
  w.frame('input_audio_buffer.speech_stopped', { item_id });
  w.frame('conversation.item.input_audio_transcription.completed', { item_id, transcript: '只说第一条' });
  await vi.advanceTimersByTimeAsync(12000);
  expect(w.phases.at(-1)).toBe('stalled');
  expect(w.announcements()).toHaveLength(0);
  w.frame('response.created', { response_id: 'decision' });
  w.tool(name, name === 'save_voice_rule' ? { rule: '以后只说第一条' } : { instruction: '', speech_constraint: '只说第一条' });
  w.frame('response.done', { response_id: 'decision' });
  expect(w.announcements()).toHaveLength(0);
  await settle();
  if (name === 'save_voice_rule') w.frame('response.done');
  expect(w.announcements()).toEqual([expect.stringMatching(/只说第一条.*Lyon/)]);
  expect(w.announcements()[0]).not.toMatch(/Paris|London/);
  w.frame('response.done');
  w.tool('steer_bot_task', { instruction: '', speech_constraint: '一句话' }); await settle();
  expect(w.announcements()).toHaveLength(1);
});

it.each(['以后语音只用粤语', 'Always announce results in French'])('applies %s to the session and queued result', async rule => {
  vi.spyOn(api, 'submitTurn').mockResolvedValue({ thread_id: 't', turn_id: 'job', status: 'QUEUED', cursor: 0 });
  vi.spyOn(api, 'createMemory').mockResolvedValue({ scope: 'BOT', bot_id: 'b', kind: 'RULE' } as UserMemory);
  w.tool('run_bot_task', { instruction: 'lookup' }); await settle();
  w.speak(rule); w.finish('Lyon');
  w.tool('save_voice_rule', { rule }); w.frame('response.done'); await settle();
  expect(w.sent.filter(e => e.session).at(-1)?.session?.instructions).toContain(rule);
  w.frame('response.done');
  expect(w.announcements()).toEqual([expect.stringContaining(rule)]);
});

async function queueBehindCorrection() {
  vi.spyOn(api, 'submitTurn').mockResolvedValue({ thread_id: 't', turn_id: 'job', status: 'QUEUED', cursor: 0 });
  w.tool('run_bot_task', { instruction: 'lookup' }); await settle();
  const item_id = 'caller';
  w.frame('input_audio_buffer.speech_started', { item_id });
  w.frame('input_audio_buffer.speech_stopped', { item_id });
  w.frame('conversation.item.input_audio_transcription.completed', { item_id, transcript: '只说第一条' });
  w.finish('1. Lyon\n2. Paris');
  expect(w.announcements()).toHaveLength(0);
}

it.each(['failed', 'incomplete'])('holds a queued result after a delayed %s response', async status => {
  await queueBehindCorrection();
  await vi.advanceTimersByTimeAsync(12000);
  expect(w.phases.at(-1)).toBe('stalled');
  w.frame('response.created', { response: { id: 'late' } });
  w.frame('response.done', { response: { id: 'late', status } });
  await settle();
  expect(w.announcements()).toHaveLength(0);
  w.frame('response.created', { response: { id: 'retry' } });
  w.tool('steer_bot_task', { instruction: '', speech_constraint: '只说第一条' });
  w.frame('response.done', { response: { id: 'retry', status: 'completed' } });
  await settle();
  expect(w.announcements()).toEqual([expect.stringMatching(/只说第一条.*Lyon/)]);
  expect(w.announcements()[0]).not.toContain('Paris');
});

it('retires the previous speech watchdog but holds the queued result on transport reconnect', async () => {
  await queueBehindCorrection();
  w.frame('error', { error: { code: 'server_error' } });
  await vi.advanceTimersByTimeAsync(500);
  w.frame('session.updated');
  await vi.advanceTimersByTimeAsync(12000);
  expect(w.phases).not.toContain('stalled');
  expect(w.announcements()).toHaveLength(0);
  w.speak('只说第一条');
  w.tool('steer_bot_task', { instruction: '', speech_constraint: '只说第一条' });
  w.frame('response.done'); await settle();
  expect(w.announcements()).toEqual([expect.stringMatching(/只说第一条.*Lyon/)]);
  expect(w.announcements()[0]).not.toContain('Paris');
});

it.each(['我查查天气', '我查给你看', '我帮你查', '我查一下', '我来查', '我去查', '我这就查', '我再查', '再查一遍', '马上查', '正在查',
  'let me check', 'I will check', "I'll check", 'checking now', 'searching now', "I'm searching", 'I am checking'])('flags an unfulfilled commitment: %s', text => {
  w.speak('帮我查天气');
  w.frame('response.text.done', { text });
  w.frame('response.done');
  expect(w.phases.at(-1)).toBe('stalled');
});

it.each([
  ...['我查清楚了', '我查明了', '我查的时候', '我查过了', '我查了一下', '已经查过了', '之前查了',
    'I was searching earlier', 'I was checking'].map(text => ['帮我查天气', text]),
  ['你不用查了', '好的，我查过了，今天星期四'], ['别查了', '我来查一下'], ['cancel search', 'Let me check'],
  ['帮我查天气', '我查过了，已经查完了'], ['查一下今天星期几', '今天星期四'], ['帮我查天气', '我不再查天气了'],
])('does not infer an unfulfilled lookup from %s / %s', async (caller, text) => {
  w.speak(caller);
  w.frame('response.text.done', { text });
  w.frame('response.done');
  await vi.advanceTimersByTimeAsync(12000);
  expect(w.phases).not.toContain('stalled');
});

it('applies restored speech rules to results in a new call', async () => {
  await w.close();
  vi.spyOn(api, 'getCachedCapabilities').mockReturnValue({ api_major: 1, contract_version: '1', features: { memories: true } });
  vi.spyOn(api, 'listMemories').mockResolvedValue([{ scope: 'BOT', bot_id: 'b', kind: 'RULE', content: '只说第一条' } as UserMemory]);
  vi.spyOn(api, 'submitTurn').mockResolvedValue({ thread_id: 't', turn_id: 'job', status: 'QUEUED', cursor: 0 });
  w = await wire();
  w.tool('run_bot_task', { instruction: 'lookup' }); await settle();
  w.finish('1. Lyon\n2. Paris');
  expect(w.announcements()).toEqual([expect.stringMatching(/只说第一条.*Lyon/)]);
  expect(w.announcements()[0]).not.toContain('Paris');
});

it('updates instructions before confirming a durable bot rule and keeps them for the next turn', async () => {
  const save = vi.spyOn(api, 'createMemory').mockResolvedValue({ scope: 'BOT', bot_id: 'b', kind: 'RULE' } as UserMemory);
  const rule = '以后只说一句话';
  w.speak(rule); w.tool('save_voice_rule', { rule }); w.frame('response.done'); await settle();
  expect(save).toHaveBeenCalledWith(expect.objectContaining({ kind: 'RULE', scope: 'BOT', botId: 'b', content: rule }));
  expect(w.sent.map(e => e.type)).toEqual(['session.update', 'session.update', 'conversation.item.create', 'response.create']);
  w.frame('response.done'); w.speak('你好');
  expect(w.sent[1].session?.instructions).toContain(rule);
});

it('does not invent an active task on an idle call', async () => {
  w.speak('查到哪了'); w.tool('check_task_status', {}); w.frame('response.done'); await settle();
  expect(JSON.parse(w.sent.find(e => e.item)!.item!.output)).toMatchObject({ status: 'IDLE', active: false, active_tools: [] });
});

it('ignores 75 seconds of silence but offers recovery after 12 seconds of detected speech without response', async () => {
  await vi.advanceTimersByTimeAsync(75000);
  expect(w.phases).not.toContain('stalled');
  w.frame('input_audio_buffer.speech_started');
  await vi.advanceTimersByTimeAsync(11999);
  expect(w.phases.at(-1)).toBe('speech_detected');
  await vi.advanceTimersByTimeAsync(1);
  expect(w.phases.at(-1)).toBe('stalled');
  w.retry!();
  expect(w.phases.at(-1)).toBe('listening');
});

it('reports tools only for the correlated running turn and refuses mismatched controls', async () => {
  const control = vi.spyOn(api, 'controlTurn');
  const submit = vi.spyOn(api, 'submitTurn');
  useAppStore.setState({ threads: { t: { ...w.thread(), activeTurnId: 'job', activeTurnStatus: 'RUNNING',
    activeTools: [{ stepId: 'a', toolName: 'web_search', status: 'running' }], lastFinishedTurn: { id: 'old', reply: null } } } });
  for (const target_turn_id of ['job', 'old']) {
    w.tool('check_task_status', { target_turn_id }); await settle(); w.frame('response.done');
  }
  w.tool('steer_bot_task', { instruction: 'correct', target_turn_id: 'old' }); await settle();
  expect(w.sent.flatMap(e => e.item ? JSON.parse(e.item.output) : [])).toMatchObject([
    { status: 'RUNNING', active_tools: ['web_search'], generation: 0 }, { status: 'failed', active_tools: [] }, { status: 'error' },
  ]);
  expect(control).not.toHaveBeenCalled();
  expect(submit).not.toHaveBeenCalled();
});

it('does not activate or confirm a failed memory write', async () => {
  vi.spyOn(api, 'createMemory').mockRejectedValue(new Error('rejected'));
  w.tool('save_voice_rule', { rule: 'only English' }); await settle();
  expect(w.sent.filter(e => e.session)).toHaveLength(1);
  expect(JSON.parse(w.sent.find(e => e.item)!.item!.output).status).toBe('error');
});

it('pairs ASR arriving without VAD with the preceding answer instead of arming a false timeout', async () => {
  w.frame('response.created', { response_id: 'early' });
  w.frame('response.text.done', { text: 'Hello!' });
  w.frame('response.done', { response_id: 'early' });
  w.frame('conversation.item.input_audio_transcription.completed', { item_id: 'late', transcript: 'Hello' });
  await vi.advanceTimersByTimeAsync(12000);
  expect(w.phases).not.toContain('stalled');
});

it('notifies realtime of a screen and sends its artifact only on the next run_bot_task', async () => {
  const post = vi.fn().mockImplementation(async () => Response.json({ thread_id: 't', turn_id: 'job', status: 'QUEUED', cursor: 0 }));
  vi.stubGlobal('fetch', post);
  const file = { artifactId: 'screen', filename: 'point-and-chat-1.png', createdAt: '', pending: true, callId: 'live' };
  useAppStore.setState({ threads: { t: { ...w.thread(), activeVoiceCallId: 'live', captures: [file, { ...file, artifactId: 'old', callId: 'previous' }] } } });
  expect(w.sent).toContainEqual(expect.objectContaining({ type: 'conversation.item.create', item: expect.objectContaining({
    content: [{ type: 'input_text', text: expect.stringMatching(/Point and Chat.*run_bot_task/) }],
  }) }));
  for (const instruction of ['read this', 'next']) {
    w.speak(instruction); w.tool('run_bot_task', { instruction }); w.frame('response.done'); await settle();
    w.finish('ok'); w.frame('response.created'); w.frame('response.done');
  }
  expect(post.mock.calls.map(([, req]) => JSON.parse(req.body).attachment_artifact_ids)).toEqual([['screen'], undefined]);
  expect(w.thread().captures?.map(f => f.pending)).toEqual([false, true]);
});

it('restores the pending screen after a rejected task for a subsequent retry', async () => {
  const submit = vi.spyOn(api, 'submitTurn').mockRejectedValueOnce(new APIError(422, {}))
    .mockResolvedValue({ thread_id: 't', turn_id: 'retry', status: 'QUEUED', cursor: 0 });
  const file = { artifactId: 'image', filename: 'point-and-chat-2.png', createdAt: '', pending: true, callId: 'live' };
  useAppStore.setState({ threads: { t: { ...w.thread(), activeVoiceCallId: 'live', captures: [file] } } });
  for (const instruction of ['inspect', 'retry']) {
    w.speak(instruction); w.tool('run_bot_task', { instruction }); w.frame('response.done'); await settle();
  }
  expect(submit.mock.calls.map(([, req]) => req.attachmentArtifactIds)).toEqual([['image'], ['image']]);
  expect(w.thread().captures?.[0].pending).toBe(false);
});

const screen = { artifactId: 'A', filename: 'point-and-chat-1.png', createdAt: '', pending: true, callId: 'live' };
it('immediately requests one spoken response per selection without a speech frame', () => {
  const file = { ...screen, selectionId: 'sel', appName: 'Editor', windowTitle: 'Document', controlType: 'Button', voiceImage: 'data:image/png;base64,AQID' };
  updateCaptures('t', () => [file]);
  expect(w.sent.slice(-2)).toEqual([
    expect.objectContaining({ type: 'conversation.item.create', item: { type: 'message', role: 'user', content: [
      { type: 'input_text', text: expect.stringMatching(/Editor.*Document.*Button/) }, { type: 'input_image', image_url: file.voiceImage },
    ] } }), { type: 'response.create' },
  ]);
  w.frame('response.created'); w.frame('response.done');
  updateCaptures('t', () => [{ ...file, artifactId: 'duplicate' }]);
  expect(w.sent.filter(e => e.type === 'response.create')).toHaveLength(1);
});
function share() {
  useAppStore.setState({ threads: { t: { ...w.thread(), activeVoiceCallId: 'live', captures: [screen] } } });
}
async function ask(instruction: string) {
  w.speak(instruction);
  w.tool('run_bot_task', { instruction });
  w.frame('response.done');
  await settle();
}

it('announces only new screen IDs, even when removing, restoring or rebuilding captures', () => {
  const notes = () => w.sent.filter(e => e.type === 'conversation.item.create' && JSON.stringify(e.item).includes('Point and Chat'));
  share();
  expect(notes()).toHaveLength(1);
  updateCaptures('t', files => [...files, { ...screen, artifactId: 'B' }]);
  expect(notes()).toHaveLength(2);
  updateCaptures('t', files => files.filter(f => f.artifactId !== 'B'));
  expect(notes()).toHaveLength(2);
  updateCaptures('t', () => [{ ...screen, pending: false }]);
  updateCaptures('t', () => [{ ...screen }]);
  updateCaptures('t', files => files.map(f => ({ ...f })));
  expect(notes()).toHaveLength(2);
});

it.each(['hangup', 'echo'])('does not resurrect a reserved capture on rejection after %s', async mode => {
  let reject!: (reason: Error) => void;
  const submit = vi.spyOn(api, 'submitTurn').mockImplementation(() => new Promise((_, fail) => { reject = fail; }));
  share();
  await ask('look');
  expect(submit.mock.calls[0][1].attachmentArtifactIds).toEqual(['A']);
  if (mode === 'hangup') retireVoiceCaptures('t', 'live');
  else useAppStore.getState().applyPlane2Durable({ thread_id: 't', seq: 1, kind: 'user_message',
    payload: { content: 'look', attachment_artifact_ids: ['A'] } });
  reject(new APIError(500, { code: 'TURN_REJECTED' }));
  await settle();
  expect(w.thread().captures?.filter(f => f.pending)).toEqual([]);
});

it.each(['timeout', 'abort', 'rejection'])('consumes a delayed durable echo after %s before the next task', async mode => {
  const error = mode === 'rejection' ? new APIError(422, {}) : new DOMException('', mode === 'timeout' ? 'TimeoutError' : 'AbortError');
  const submit = vi.spyOn(api, 'submitTurn').mockRejectedValueOnce(error)
    .mockResolvedValue({ thread_id: 't', turn_id: 'next', status: 'QUEUED', cursor: 0 });
  share();
  await ask('inspect');
  const request_id = submit.mock.calls[0][1].requestId;
  expect(w.thread().captures?.[0]).toMatchObject({ pending: mode === 'rejection', reservationId: request_id });
  useAppStore.getState().applyPlane2Durable({ thread_id: 't', turn_id: 'first', seq: 1, kind: 'user_message',
    payload: { content: 'inspect', request_id } });
  expect(w.thread().captures?.[0].pending).toBe(false);
  expect(w.thread().captures?.[0].reservationId).toBeUndefined();
  w.finish('ok', 'first');
  w.frame('response.created'); w.frame('response.done');
  await ask('another');
  expect(submit.mock.calls.map(([, body]) => body.attachmentArtifactIds)).toEqual([['A'], undefined]);
});

it.each([500, 502, 503, 504])('does not retry a screen after an ambiguous HTTP %i', async status => {
  vi.spyOn(api, 'submitTurn').mockRejectedValueOnce(new APIError(status, {}));
  share();
  await ask('inspect');
  expect(w.thread().captures?.[0].pending).toBe(false);
});

it.each(['request', 'artifact'])('reconciles a restored screen when history recovers the %s ID', async mode => {
  const submit = vi.spyOn(api, 'submitTurn').mockRejectedValueOnce(new APIError(503, { code: 'TURN_REJECTED' }));
  share();
  await ask('inspect');
  expect(w.thread().captures?.[0].pending).toBe(true);
  useAppStore.getState().hydrateThreadHistory('t', [{ role: 'user', seq: 1, content: 'inspect',
    ...(mode === 'request' ? { request_id: submit.mock.calls[0][1].requestId } : { attachment_artifact_ids: ['A'] }) }], 0);
  expect(w.thread().captures?.[0].pending).toBe(false);
});
