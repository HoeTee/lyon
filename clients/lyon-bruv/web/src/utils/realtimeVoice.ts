import { api } from '../api/client';
import { useAppStore } from '../state/store';
import { audioContext, audioSchedule } from './audioOutput';
import { deadline } from './speechRoute';

type Route = { provider_id: string; model?: string; voice?: string };
export type TranscriptLine = { role: 'user' | 'assistant'; text: string; id?: string };

export async function realtimeRoute(signal: AbortSignal): Promise<Route | undefined> {
  const state = useAppStore.getState();
  if (state.voiceEngine === 'browser' || state.browserStt || state.browserTts || state.localStt || state.localTts) return;
  if (state.speechProviderId) {
    const { providers } = await api.listSpeechProviders(deadline(signal, 15000)).catch(error => {
      if (state.realtimeProviderId === state.speechProviderId || signal.aborted) throw error;
      return { providers: [] };
    });
    const provider = providers.find(p => p.id === state.speechProviderId);
    if (provider?.protocol === 'realtime_ws') {
      return { provider_id: provider.id, model: provider.realtime_model, voice: provider.voice };
    }
    return;
  }
  if (state.voiceProviderId) return;
  const caps = await api.getSpeechCapabilities(deadline(signal, 15000)).catch(() => undefined);
  if (caps?.realtime?.ready) return caps.realtime;
}

// Carry fractional sample positions across callbacks (including 44.1 kHz).
function pcmEncoder(inputRate: number, rate: number, send: (audio: string) => void) {
  const bytes = new Uint8Array(rate / 25); // 20 ms, signed little endian
  let offset = 0;
  let phase = 0;
  let sum = 0;
  let count = 0;
  return (samples: Float32Array) => {
    for (const sample of samples) {
      sum += sample;
      count++;
      phase += rate;
      if (phase < inputRate) continue;
      phase -= inputRate;
      const value = Math.max(-32768, Math.min(32767, Math.round(sum / count * 32768)));
      sum = count = 0;
      bytes[offset++] = value;
      bytes[offset++] = value >> 8;
      if (offset === bytes.length) {
        send(btoa(String.fromCharCode(...bytes)));
        offset = 0;
      }
    }
  };
}

function decode(ctx: AudioContext, audio: string) {
  const bytes = atob(audio);
  if (!bytes.length || bytes.length % 2) throw new Error('Invalid PCM16');
  const buffer = ctx.createBuffer(1, bytes.length / 2, 24000);
  const data = buffer.getChannelData(0);
  for (let i = 0; i < data.length; i++) {
    const value = bytes.charCodeAt(i * 2) | bytes.charCodeAt(i * 2 + 1) << 8;
    data[i] = (value << 16 >> 16) / 32768;
  }
  return buffer;
}

async function capture(ctx: AudioContext, stream: MediaStream, signal: AbortSignal, frame: (data: Float32Array) => void) {
  let node: AudioWorkletNode | ScriptProcessorNode | undefined;
  if (ctx.audioWorklet) {
    try {
      await ctx.audioWorklet.addModule('/voice-pcm.js');
      signal.throwIfAborted();
      node = new AudioWorkletNode(ctx, 'voice-pcm', { channelCount: 1, channelCountMode: 'explicit' });
      node.port.onmessage = e => frame(e.data);
    } catch { signal.throwIfAborted(); }
  }
  if (!node) {
    node = ctx.createScriptProcessor(1024, 1, 1);
    node.onaudioprocess = e => frame(e.inputBuffer.getChannelData(0));
  }
  const source = ctx.createMediaStreamSource(stream);
  signal.addEventListener('abort', () => {
    source.disconnect();
    node.disconnect();
    if ('port' in node) node.port.close();
    else node.onaudioprocess = null;
  }, { once: true });
  source.connect(node);
  node.connect(ctx.destination); // Both processors leave their output silent.
}

type Call = {
  meter: (level: number) => void;
  speaking: (active: boolean) => void;
  transcript: (line: TranscriptLine) => void;
  connected: (interrupt: () => void) => void;
};

// Own the microphone until abort, transport failure or remote close.
export async function realtimeVoice(threadId: string, route: Route, stream: MediaStream, parent: AbortSignal, call: Call) {
  const run = new AbortController();
  const signal = AbortSignal.any([run.signal, parent]);
  let socket: WebSocket | undefined;
  let timer: ReturnType<typeof setTimeout> | undefined;
  try {
    signal.throwIfAborted();
    const ctx = audioContext();
    const playback = audioSchedule(ctx, call.meter, () => call.speaking(false));
    signal.addEventListener('abort', playback.clear, { once: true });
    const ws = socket = api.realtimeSocket(threadId, route.provider_id, route.model, route.voice);
    const send = (type: string, payload = {}) => {
      if (!signal.aborted && ws.readyState === WebSocket.OPEN) ws.send(JSON.stringify({ type, ...payload }));
    };
    const rate = /^(qwen|glm)/i.test(route.model ?? '') ? 16000 : 24000;
    const encode = pcmEncoder(ctx.sampleRate, rate, audio => send('input_audio_buffer.append', { audio }));
    let response = '';
    let ignored = false;
    let responding = false;
    const cancelled = new Set<string>();
    let serial = 0;
    let assistant = '';
    const interrupt = (manual: boolean) => {
      if (response) cancelled.add(response);
      ignored = responding;
      playback.clear();
      call.speaking(false);
      if (manual) send('response.cancel');
    };
    await new Promise<never>((_, reject) => {
      signal.addEventListener('abort', () => reject(signal.reason), { once: true });
      const fail = () => reject(new Error('Realtime voice disconnected'));
      timer = setTimeout(fail, 15000);
      ws.onerror = ws.onclose = fail;
      ws.onopen = () => {
        if (signal.aborted) return;
        clearTimeout(timer);
        send('session.update', { session: {
          modalities: ['text', 'audio'], voice: route.voice,
          instructions: 'Have a natural phone conversation. Reply briefly in the language of the caller.',
          turn_detection: { type: 'server_vad' }, input_audio_format: 'pcm16', output_audio_format: 'pcm16',
          ...(!/^glm/i.test(route.model ?? '') && {
            input_audio_transcription: { model: rate === 24000 ? 'whisper-1' : 'gummy-realtime-v1' },
          }),
        } });
        void capture(ctx, stream, signal, data => {
          if (signal.aborted || !data.length) return;
          if (!playback.playing) call.meter(Math.min(1, 9 * Math.sqrt(data.reduce((sum, n) => sum + n * n, 0) / data.length)));
          encode(data);
        }).then(() => { if (!signal.aborted) call.connected(() => interrupt(true)); }, reject);
      };
      ws.onmessage = event => {
        if (signal.aborted) return;
        try {
          const msg = JSON.parse(event.data);
          const id = msg.response_id || msg.response?.id;
          if (id && cancelled.has(id)) return;
          if (msg.type === 'error') {
            // Audio can still be scheduled after response.done on the wire.
            if (msg.error?.code === 'response_cancel_not_active') return;
            return fail();
          }
          if (msg.type === 'input_audio_buffer.speech_started') return interrupt(false);
          if (msg.type === 'conversation.item.input_audio_transcription.completed') {
            if (typeof msg.transcript === 'string') call.transcript({ role: 'user', id: msg.item_id, text: msg.transcript });
            return;
          }
          if (msg.type === 'response.created' || (id && id !== response)) {
            responding = true;
            response = id || '';
            ignored = false;
            assistant = '';
            serial++;
          }
          if (msg.type === 'response.done') {
            if (msg.response?.status === 'failed') return fail();
            responding = false;
            ignored = false;
            assistant = '';
            serial++;
            return;
          }
          if (ignored) return;
          if (msg.type.startsWith('response.')) responding = true;
          if (msg.type === 'response.audio.delta' || msg.type === 'response.output_audio.delta') {
            if (!playback.playing) call.speaking(true);
            playback.play(decode(ctx, msg.delta));
          } else if (/^response\.(output_)?audio_transcript\.(delta|done)$/.test(msg.type)) {
            assistant = msg.transcript ?? assistant + (msg.delta ?? '');
            call.transcript({ role: 'assistant', id: msg.item_id || response || `answer-${serial}`, text: assistant });
          }
        } catch { fail(); }
      };
    });
  } finally {
    clearTimeout(timer);
    run.abort();
    if (socket) {
      socket.onopen = socket.onmessage = socket.onclose = socket.onerror = null;
      socket.close();
    }
    stream.getTracks().forEach(track => track.stop());
  }
}
