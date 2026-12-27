import { api } from '../api/client';
import { useAppStore } from '../state/store';
import { audioContext, audioSchedule } from './audioOutput';
import { deadline } from './speechRoute';

export type Route = { provider_id: string; provider_name?: string; model: string; voice?: string; openAI?: boolean };
export type TranscriptLine = { role: 'user' | 'assistant'; text: string; id?: string };

export async function realtimeRoute(signal: AbortSignal): Promise<Route | undefined> {
  const state = useAppStore.getState();
  if (state.voiceEngine === 'browser' || state.browserStt || state.browserTts || state.localStt || state.localTts) return;
  const id = state.speechProviderId;
  if (!id && (state.voiceProviderId || state.voiceEngine !== 'auto')) return;
  const probe = deadline(signal, 15000);
  const caps = await api.getSpeechCapabilities(probe, id || undefined).catch(() => undefined);
  const rt = caps?.realtime;
  if (!id && (!rt?.ready || [caps?.stt, caps?.tts].some(leg => leg?.ready && leg.effective_engine === 'local'))) return;
  // Older gateways also advertise a ready non-default provider as a fallback.
  const list = await api.listSpeechProviders(probe).catch(() => undefined);
  const provider = list?.providers.find(p => p.id === (id || rt?.provider_id));
  if (!id && !provider?.is_default) return;
  if (provider?.protocol !== 'realtime_ws') {
    if (id && id === state.realtimeProviderId) throw new Error('Realtime provider unavailable');
    return;
  }
  if (!rt?.ready || rt.provider_id !== provider.id || !rt.model) throw new Error('Realtime provider unavailable');
  return { ...rt, provider_name: rt.provider_name || provider.name, openAI: /^wss?:\/\/api\.openai\.com[:/]/i.test(provider.base_url) };
}

function sessionConfig(route: Route, ga: boolean, qwen: boolean) {
  const instructions = 'Have a natural phone conversation. Reply briefly in the language of the caller.';
  const turn_detection = { type: 'server_vad' };
  const voice = route.voice || undefined;
  const format = { type: 'audio/pcm', rate: 24000 };
  if (ga) return {
    type: 'realtime', output_modalities: ['audio', 'text'], instructions,
    audio: { input: { format, turn_detection, transcription: { model: 'whisper-1' } }, output: { format, voice } },
  };
  return {
    modalities: ['text', 'audio'], voice, instructions, turn_detection,
    input_audio_format: 'pcm16', output_audio_format: 'pcm16',
    ...(!/^(glm|qwen3\.8-omni-flash-realtime)/i.test(route.model) && { input_audio_transcription: { model: qwen ? 'gummy-realtime-v1' : 'whisper-1' } }),
  };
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
  connected: (interrupt: () => void, mute: (muted: boolean) => void) => void;
};

// Own the microphone until abort, transport failure or remote close.
export async function realtimeVoice(route: Route, stream: MediaStream, parent: AbortSignal, call: Call) {
  const run = new AbortController();
  const signal = AbortSignal.any([run.signal, parent]);
  let socket: WebSocket | undefined;
  let timer: ReturnType<typeof setTimeout> | undefined;
  try {
    signal.throwIfAborted();
    const ctx = audioContext();
    const playback = audioSchedule(ctx, call.meter, () => call.speaking(false));
    signal.addEventListener('abort', playback.clear, { once: true });
    const ws = socket = api.realtimeSocket(route.provider_id);
    const send = (type: string, payload = {}) => {
      if (!signal.aborted && ws.readyState === WebSocket.OPEN) ws.send(JSON.stringify({ type, ...payload }));
    };
    const ga = !!route.openAI || /^gpt-realtime/i.test(route.model);
    const qwen = !ga && /^qwen/i.test(route.model);
    let muted = false;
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
      let inputRate = qwen ? 16000 : 24000;
      const encoder = () => pcmEncoder(ctx.sampleRate, inputRate, audio => {
        if (muted) return;
        if (ws.bufferedAmount >= 64 * 1024) return fail();
        send('input_audio_buffer.append', { audio });
      });
      let encode = encoder();
      const mute = (value: boolean) => {
        if (muted === value) return;
        muted = value;
        stream.getTracks().forEach(track => { track.enabled = !value; });
        encode = encoder(); // Discard any partial frame across a mute boundary.
      };
      let started = false;
      const start = () => {
        if (started || signal.aborted) return;
        started = true;
        clearTimeout(timer);
        void capture(ctx, stream, signal, data => {
          if (signal.aborted || muted || !data.length) return;
          if (!playback.playing) call.meter(Math.min(1, 9 * Math.sqrt(data.reduce((sum, n) => sum + n * n, 0) / data.length)));
          encode(data);
        }).then(() => { if (!signal.aborted) call.connected(() => interrupt(true), mute); }, reject);
      };
      ws.onopen = () => {
        send('session.update', { session: sessionConfig(route, ga, qwen) });
        if (!ga) start();
      };
      ws.onmessage = event => {
        if (signal.aborted) return;
        try {
          const msg = JSON.parse(event.data);
          if (msg.type === 'session.updated' || msg.type === 'session.created') {
            const rate = msg.session?.input_audio_sample_rate ?? msg.session?.audio?.input?.format?.rate;
            if (qwen && (rate === 16000 || rate === 24000) && rate !== inputRate) {
              inputRate = rate;
              encode = encoder();
            }
            if (msg.type === 'session.updated') start();
            return;
          }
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
          } else if (/^response\.(output_)?(audio_transcript|text)\.(delta|done)$/.test(msg.type)) {
            assistant = msg.transcript ?? msg.text ?? assistant + (msg.delta ?? '');
            if (!assistant) return;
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
