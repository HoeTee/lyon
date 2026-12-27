interface Recognition {
  lang: string;
  interimResults: boolean;
  continuous: boolean;
  onaudiostart?: (() => void) | null;
  onresult: ((event: { results: SpeechRecognitionResultList }) => void) | null;
  onerror: ((event: { error: string }) => void) | null;
  onend: (() => void) | null;
  start(): void;
  stop(): void;
  abort(): void;
}

type Constructor = new () => Recognition;
function recognition() {
  if (typeof window === 'undefined') return;
  const host = window as Window & {
    SpeechRecognition?: Constructor;
    webkitSpeechRecognition?: Constructor;
  };
  return host.SpeechRecognition ?? host.webkitSpeechRecognition;
}

export function isBrowserSttSupported() {
  return typeof recognition() === 'function';
}

export function isBrowserTtsSupported() {
  return (
    typeof window !== 'undefined' &&
    !!window.speechSynthesis &&
    typeof window.SpeechSynthesisUtterance === 'function'
  );
}

export function startBrowserDictation(
  locale: string,
  signal: AbortSignal,
  onText?: (text: string, final?: boolean, stable?: string) => void,
  continuous = false,
  mediaReady?: () => void,
) {
  signal.throwIfAborted();
  const Speech = recognition();
  if (!Speech) throw new DOMException('Speech recognition unavailable', 'NotSupportedError');
  const mic = new Speech();
  mic.lang = locale;
  mic.interimResults = true;
  mic.continuous = continuous;
  let text = '';
  let stopped = false;
  let confirmed = false;
  let timer: ReturnType<typeof setTimeout>;
  let fail: (reason: unknown) => void;
  const result = new Promise<string>((resolve, reject) => {
    const clear = () => {
      stopped = true;
      clearTimeout(timer);
      mic.onaudiostart = null;
      mic.onresult = mic.onerror = mic.onend = null;
      signal.removeEventListener('abort', abort);
    };
    fail = (reason) => {
      clear();
      reject(reason);
      mic.abort();
    };
    const abort = () => fail(signal.reason);
    timer = setTimeout(() => fail(new DOMException('Recognition timed out', 'TimeoutError')), continuous ? 600000 : 90000);
    signal.addEventListener('abort', abort);
    mic.onaudiostart = mediaReady;
    mic.onresult = ({ results }) => {
      // Some engines omit audiostart. A recognition result also proves capture.
      mediaReady?.();
      const parts = Array.from(results);
      text = parts.map(r => r[0].transcript).join('').trim();
      const interim = parts.findIndex(result => result.isFinal === false);
      confirmed = interim === -1;
      if (interim > 0) onText?.(text, false, parts.slice(0, interim).map(r => r[0].transcript).join('').trim());
      else onText?.(text, confirmed);
    };
    mic.onerror = ({ error }) => {
      clear();
      reject(
        new DOMException(error, error === 'not-allowed' ? 'NotAllowedError' : 'OperationError'),
      );
    };
    mic.onend = () => {
      clear();
      if (text && !confirmed) reject(new DOMException('Unconfirmed speech', 'OperationError'));
      else resolve(text);
    };
    try {
      mic.start();
    } catch (error) {
      clear();
      reject(error);
    }
  });
  return {
    result,
    stop() {
      if (!stopped) {
        stopped = true;
        clearTimeout(timer);
        timer = setTimeout(() => fail(new DOMException('Recognition did not stop', 'TimeoutError')), 5000);
        try { mic.stop(); } catch (error) { fail(error); }
      }
    },
  };
}

let cancelSpeech: (() => void) | undefined;
export async function speakWithBrowserTts(text: string, locale: string, signal: AbortSignal, speed = 1, voice?: string, started?: () => void) {
  signal.throwIfAborted();
  if (!isBrowserTtsSupported())
    throw new DOMException('Speech synthesis unavailable', 'NotSupportedError');
  cancelSpeech?.();
  const synth = window.speechSynthesis;
  const utterance = new window.SpeechSynthesisUtterance(text);
  utterance.lang = locale;
  utterance.rate = speed;
  if (synth.paused) synth.resume();
  if (!synth.getVoices().length && synth.addEventListener) {
    await new Promise<void>((resolve, reject) => {
      const done = () => {
        clearTimeout(timer);
        synth.removeEventListener('voiceschanged', done);
        signal.removeEventListener('abort', done);
        if (cancelSpeech === cancel) cancelSpeech = undefined;
        if (signal.aborted) reject(signal.reason);
        else resolve();
      };
      const cancel = () => { reject(new DOMException('Replaced', 'AbortError')); done(); };
      cancelSpeech = cancel;
      const timer = setTimeout(done, 800);
      synth.addEventListener('voiceschanged', done);
      signal.addEventListener('abort', done);
    });
    signal.throwIfAborted();
  }
  const voices = synth.getVoices();
  utterance.voice =
    voices.find((v) => voice && v.voiceURI === voice) ??
    voices.find((v) => voice && v.name === voice) ??
    voices.find((v) => v.lang.toLowerCase().replace('_', '-') === locale.toLowerCase()) ??
    voices.find((v) => v.lang.toLowerCase().startsWith(locale.slice(0, 2))) ??
    null;
  if (utterance.voice) utterance.lang = utterance.voice.lang;
  return new Promise<void>((resolve, reject) => {
    let timer: ReturnType<typeof setTimeout>;
    const clear = () => {
      clearTimeout(timer);
      utterance.onstart = utterance.onend = utterance.onerror = null;
      signal.removeEventListener('abort', cancel);
      cancelSpeech = undefined;
    };
    const cancel = () => {
      clear();
      synth.cancel();
      reject(signal.reason ?? new DOMException('Replaced', 'AbortError'));
    };
    cancelSpeech = cancel;
    const expired = () => {
      clear();
      synth.cancel();
      reject(new DOMException('Speech timed out', 'TimeoutError'));
    };
    timer = setTimeout(expired, 8000);
    utterance.onstart = () => {
      clearTimeout(timer);
      timer = setTimeout(expired, 15000 + text.length * 550 / speed);
      started?.();
    };
    signal.addEventListener('abort', cancel);
    utterance.onend = () => {
      clear();
      resolve();
    };
    utterance.onerror = (event) => {
      clear();
      reject(event.error === 'not-allowed' ? new DOMException('Playback blocked', 'NotAllowedError') : event);
    };
    try {
      synth.speak(utterance);
    } catch (error) {
      clear();
      reject(error);
    }
  });
}
