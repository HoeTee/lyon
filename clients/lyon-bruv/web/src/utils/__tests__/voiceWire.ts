import { vi } from 'vitest';
import { api } from '../../api/client';
import { finalReply } from '../../components/chat/VoiceSession';
import { createEmptyThreadProjection, useAppStore } from '../../state/store';
import { realtimeVoice, type VoicePhase } from '../realtimeVoice';

export class Audio {
  state = 'running';
  sampleRate = 48000;
  createAnalyser() { return {}; }
  createScriptProcessor() { return { connect() {}, disconnect() {} }; }
  createMediaStreamSource() { return this.createScriptProcessor(); }
}

export async function wire() {
  vi.stubGlobal('AudioContext', Audio);
  vi.stubGlobal('cancelAnimationFrame', () => {});
  const sent: { type: string; response?: { instructions: string }; item?: { output: string }; session?: { instructions: string } }[] = [];
  const socket = { readyState: 1, close() {}, onopen() {}, onmessage(_event: { data: string }) {},
    send(data: string) { sent.push(JSON.parse(data)); } };
  vi.spyOn(api, 'realtimeSocket').mockReturnValue(socket as unknown as WebSocket);
  const run = new AbortController();
  const thread = () => useAppStore.getState().threads.t;
  useAppStore.setState({ threads: { t: createEmptyThreadProjection('t') } });
  const phases: VoicePhase[] = [];
  let retry: (() => void) | undefined;
  const done = realtimeVoice({ model: 'gpt-realtime', provider_id: 'p' }, { getTracks: () => [] } as unknown as MediaStream,
    run.signal, { threadId: 't', callId: 'live', botId: 'b', finalReply, job() {}, speaking() {}, meter() {}, transcript() {},
      connected(_interrupt, _mute, recover) { retry = recover; }, phase: p => phases.push(p) });
  const frame = (type: string, data = {}) => socket.onmessage({ data: JSON.stringify({ type, ...data }) });
  socket.onopen();
  frame('session.updated');
  await Promise.resolve();
  let serial = 0;
  function speak(transcript: string) {
    const item_id = `u${++serial}`;
    frame('input_audio_buffer.speech_started', { item_id });
    frame('input_audio_buffer.speech_stopped', { item_id });
    frame('conversation.item.input_audio_transcription.completed', { item_id, transcript });
    frame('response.created', { response: { id: `r${serial}` } });
  }
  function tool(name: string, args: object, call_id = `c${++serial}`) {
    frame('response.function_call_arguments.done', { name, arguments: JSON.stringify(args), call_id });
  }
  function finish(reply: string | null, id = 'job') {
    useAppStore.setState({ threads: { t: { ...thread(), activeTurnId: null, activeTurnStatus: reply ? 'IDLE' : 'FAILED',
      lastFinishedTurn: { id, reply } } } });
  }
  const announcements = () => sent.flatMap(e => e.response?.instructions ?? []);
  async function close() {
    run.abort();
    await done.catch(error => { if (error !== run.signal.reason) throw error; });
  }
  return { speak, frame, tool, thread, finish, announcements, phases, sent, retry, close };
}
