import { audioContext } from './audioOutput';

function play(notes: number[], duration: number, signal?: AbortSignal) {
  if (signal?.aborted) return;
  try {
    const ctx = audioContext();
    if (ctx.state !== 'running') return;
    const start = ctx.currentTime;
    for (const [i, frequency] of notes.entries()) {
      const oscillator = ctx.createOscillator();
      const gain = ctx.createGain();
      const at = start + i * .09;
      const end = start + (i ? duration : .125);
      oscillator.frequency.value = frequency;
      gain.gain.setValueAtTime(0, at);
      gain.gain.linearRampToValueAtTime(.055, at + .012);
      gain.gain.exponentialRampToValueAtTime(.0001, end);
      oscillator.connect(gain);
      gain.connect(ctx.destination);
      const stop = () => oscillator.stop();
      oscillator.onended = () => {
        signal?.removeEventListener('abort', stop);
        oscillator.disconnect();
        gain.disconnect();
      };
      oscillator.start(at);
      oscillator.stop(end);
      signal?.addEventListener('abort', stop, { once: true });
    }
  } catch { /* Calls can still work with browser speech and no Web Audio. */ }
}

export function voiceChimes() {
  let connected = false;
  let ended = false;
  return {
    ready(signal: AbortSignal) {
      if (connected || ended || signal.aborted) return;
      connected = true;
      play([660, 988], .25, signal);
    },
    hangup() {
      if (ended) return;
      ended = true;
      play([988, 660], .225);
    },
  };
}
