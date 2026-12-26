import { separator } from './dictationDraft';

let active = false;
export const isDictating = () => active;
export function setDictating(value: boolean) { active = value; }

type Capture = {
  listening: (stop: () => void) => void;
  recorded: () => void;
  text?: (text: string, final?: boolean) => void;
  meter?: (level: number) => void;
};

const rate = 16000;
// The audio graph resamples the device and mixes down to one explicit input
// channel. Transfer 20 ms frames; acknowledge stop after the last short frame.
const processor = `class Dictation extends AudioWorkletProcessor {
  constructor() {
    super();
    this.frame = new Float32Array(320);
    this.used = 0;
    this.port.onmessage = () => {
      if (this.used) this.port.postMessage(this.frame.slice(0, this.used));
      this.done = true;
      this.port.postMessage(null);
    };
  }
  process(inputs) {
    if (this.done) return false;
    const samples = inputs[0][0];
    if (samples) for (const sample of samples) {
      this.frame[this.used++] = sample;
      if (this.used === this.frame.length) {
        this.port.postMessage(this.frame);
        this.used = 0;
      }
    }
    return true;
  }
}
registerProcessor('dictation', Dictation);`;

function wav(frames: Float32Array[]) {
  const bytes = frames.reduce((n, frame) => n + frame.length * 2, 0);
  const data = new DataView(new ArrayBuffer(44 + bytes));
  const tag = (at: number, text: string) => [...text].forEach((c, i) => data.setUint8(at + i, c.charCodeAt(0)));
  tag(0, 'RIFF');
  data.setUint32(4, bytes + 36, true);
  tag(8, 'WAVEfmt ');
  data.setUint32(16, 16, true);
  data.setUint16(20, 1, true);
  data.setUint16(22, 1, true);
  data.setUint32(24, rate, true);
  data.setUint32(28, rate * 2, true);
  data.setUint16(32, 2, true);
  data.setUint16(34, 16, true);
  tag(36, 'data');
  data.setUint32(40, bytes, true);
  let pos = 44;
  for (const frame of frames) for (const sample of frame) {
    data.setInt16(pos, Math.max(-32768, Math.min(32767, Math.round(sample * 32768))), true);
    pos += 2;
  }
  return new Blob([data.buffer], { type: 'audio/wav' });
}

export function joinWindow(left: string, right: string, overlap: boolean) {
  if (overlap) {
    const tokens = (s: string) => [...s.matchAll(/\p{Script=Han}|[\p{Script=Latin}\p{N}]+/gu)];
    const a = tokens(left).slice(-8), b = tokens(right);
    for (let count = Math.min(a.length, b.length); count > 0; count--) {
      if (a.slice(-count).every(([word], i) => word.toLowerCase() === b[i][0].toLowerCase())) {
        right = right.slice(b[count - 1].index! + b[count - 1][0].length).trimStart();
        if (/[\p{P}]$/u.test(left)) right = right.replace(/^\p{P}+\s*/u, '');
        break;
      }
    }
  }
  return left + separator(left, right) + right;
}

type Window = { frames: Float32Array[]; end: number; overlap: boolean; final: boolean };

export function localDictation(stream: MediaStream, signal: AbortSignal, capture: Capture,
  transcribe: (wav: Blob) => Promise<string>): Promise<string> {
  return new Promise((resolve, reject) => {
    let context: AudioContext | undefined, node: AudioWorkletNode | undefined;
    let fallback: ScriptProcessorNode | undefined;
    let tail = new Float32Array(0);
    let released = false, stopping = false, sealed = false, done = false;
    let deadline: ReturnType<typeof setTimeout>, inference: ReturnType<typeof setTimeout>;
    let frames: Float32Array[] = [];
    let offset = 0, voicedEnd = 0, previewEnd = 0, overlap = false;
    let committed = '', running: Window | undefined, preview: Window | undefined;
    let decoded: { end: number; snapshot: string } | undefined;
    const finals: Window[] = [];
    const release = () => {
      if (released) return;
      released = true;
      stream.getTracks().forEach(track => track.stop());
    };
    const close = () => {
      release();
      node?.port.close();
      node = undefined;
      if (fallback) {
        fallback.onaudioprocess = null;
        fallback.disconnect();
        fallback = undefined;
      }
      void context?.close().catch(() => {});
      context = undefined;
    };
    const settle = (error?: unknown) => {
      if (done) return;
      done = true;
      clearTimeout(deadline);
      clearTimeout(inference);
      signal.removeEventListener('abort', abort);
      close();
      if (error || !committed) reject(error ?? new DOMException('No speech', 'NoSpeechError'));
      else resolve(committed);
    };
    const abort = () => settle(signal.reason ?? new DOMException('Aborted', 'AbortError'));
    const timeout = () => settle(new DOMException('Dictation timed out', 'TimeoutError'));
    const pump = async () => {
      if (running || done) return;
      const job = finals.shift() ?? preview;
      if (!job) {
        if (sealed) settle();
        return;
      }
      if (job === preview) preview = undefined;
      running = job;
      inference = setTimeout(timeout, 20000);
      try {
        const text = (await transcribe(wav(job.frames))).trim();
        if (done) return;
        clearTimeout(inference);
        if (job.final && !text) throw new DOMException('Unconfirmed speech', 'NoSpeechError');
        if (text && (job.final || !finals.length)) {
          const snapshot = joinWindow(committed, text, job.overlap);
          if (job.final) committed = snapshot;
          else decoded = { end: job.end, snapshot };
          capture.text?.(snapshot, job.final);
        }
        running = undefined;
        void pump();
      } catch (error) { settle(error); }
    };
    function enqueue(final: boolean) {
      const job = { frames: frames.slice(), end: offset, final, overlap };
      previewEnd = offset;
      if (final) {
        preview = undefined;
        if (decoded?.end === offset) {
          committed = decoded.snapshot;
          capture.text?.(committed, true);
        } else if (running?.end === offset) running.final = true;
        else finals.push(job);
        if (finals.length > 8) return settle(new DOMException('Recognition backlog', 'QuotaExceededError'));
      } else preview = job;
      void pump();
    }
    function frame(samples: Float32Array) {
      offset += samples.length;
      frames.push(samples);
      const rms = Math.sqrt(samples.reduce((sum, x) => sum + x * x, 0) / samples.length);
      capture.meter?.(Math.min(1, rms * 8));
      if (rms >= 0.012) voicedEnd = offset;
      if (!voicedEnd) {
        if (!previewEnd && offset >= 30 * rate) return settle(new DOMException('No speech', 'NoSpeechError'));
        if (frames.length > 10) frames.shift();
        return;
      }
      const quiet = offset - voicedEnd;
      const cut = frames.length >= 400 || (frames.length >= 325 && quiet >= rate * 0.1);
      if (quiet >= rate / 2 || cut) {
        enqueue(true);
        overlap = cut && quiet < rate * 0.1;
        frames = overlap ? frames.slice(-35) : [];
        voicedEnd = 0;
      } else if (!stopping && frames.length >= 35 && voicedEnd > previewEnd && offset - previewEnd >= rate * 0.65) {
        enqueue(false);
      }
    }
    function seal() {
      if (done || sealed) return;
      sealed = true;
      close();
      clearTimeout(deadline);
      if (voicedEnd) enqueue(true);
      void pump();
    }
    function stop() {
      if (stopping || done) return;
      stopping = true;
      preview = undefined;
      if (tail.length) frame(tail);
      clearTimeout(deadline);
      deadline = setTimeout(timeout, 1500);
      node?.port.postMessage('flush');
      release();
      capture.recorded();
      if (fallback) seal();
    }
    async function start() {
      signal.throwIfAborted();
      signal.addEventListener('abort', abort, { once: true });
      deadline = setTimeout(timeout, 15000);
      context = new AudioContext({ sampleRate: rate });
      await context.resume();
      if (done) return;
      const source = context.createMediaStreamSource(stream);
      if (context.audioWorklet && typeof AudioWorkletNode !== 'undefined') {
        try {
          const url = URL.createObjectURL(new Blob([processor], { type: 'text/javascript' }));
          try { await context.audioWorklet.addModule(url); }
          finally { URL.revokeObjectURL(url); }
          if (done) return;
          node = new AudioWorkletNode(context, 'dictation', { channelCount: 1, channelCountMode: 'explicit' });
        } catch {
          // Embedded browsers may expose audioWorklet but disallow blob modules.
          if (done) return;
        }
      }
      if (node) {
        node.onprocessorerror = () => settle(new Error('Audio processing failed'));
        node.port.onmessage = ({ data }: MessageEvent<Float32Array | null>) => {
          if (done || sealed) return;
          if (data) frame(data);
          else seal();
        };
        source.connect(node);
        node.connect(context.destination);
      } else {
        fallback = context.createScriptProcessor(1024, 1, 1);
        fallback.onaudioprocess = ({ inputBuffer }) => {
          if (done || stopping) return;
          const input = inputBuffer.getChannelData(0);
          const buffer = new Float32Array(tail.length + input.length);
          buffer.set(tail);
          buffer.set(input, tail.length);
          let i = 0;
          for (; i + 320 <= buffer.length; i += 320) frame(buffer.slice(i, i + 320));
          tail = buffer.slice(i);
        };
        source.connect(fallback);
        fallback.connect(context.destination);
      }
      clearTimeout(deadline);
      deadline = setTimeout(stop, 600000);
      capture.listening(stop);
    }
    void start().catch(settle);
  });
}
