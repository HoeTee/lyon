interface Recognition {
  lang: string;
  interimResults: boolean;
  continuous: boolean;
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
  onText?: (text: string) => void,
  continuous = false,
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
  const result = new Promise<string>((resolve, reject) => {
    const clear = () => {
      stopped = true;
      mic.onresult = mic.onerror = mic.onend = null;
      signal.removeEventListener('abort', abort);
    };
    const abort = () => {
      clear();
      reject(signal.reason);
      mic.abort();
    };
    signal.addEventListener('abort', abort);
    mic.onresult = ({ results }) => {
      text = Array.from(results, (r) => r[0].transcript)
        .join('')
        .trim();
      onText?.(text);
    };
    mic.onerror = ({ error }) => {
      clear();
      reject(
        new DOMException(error, error === 'not-allowed' ? 'NotAllowedError' : 'OperationError'),
      );
    };
    mic.onend = () => {
      clear();
      resolve(text);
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
        mic.stop();
      }
    },
  };
}

let cancelSpeech: (() => void) | undefined;
export async function speakWithBrowserTts(text: string, locale: string, signal: AbortSignal, speed = 1, voice?: string) {
  signal.throwIfAborted();
  if (!isBrowserTtsSupported())
    throw new DOMException('Speech synthesis unavailable', 'NotSupportedError');
  cancelSpeech?.();
  const synth = window.speechSynthesis;
  const utterance = new window.SpeechSynthesisUtterance(text);
  utterance.lang = locale;
  utterance.rate = speed;
  const voices = synth.getVoices();
  utterance.voice =
    voices.find((v) => voice && v.name === voice) ??
    voices.find((v) => v.lang.toLowerCase().replace('_', '-') === locale.toLowerCase()) ??
    voices.find((v) => v.lang.toLowerCase().startsWith(locale.slice(0, 2))) ??
    null;
  return new Promise<void>((resolve, reject) => {
    const clear = () => {
      utterance.onend = utterance.onerror = null;
      signal.removeEventListener('abort', cancel);
      cancelSpeech = undefined;
    };
    const cancel = () => {
      clear();
      synth.cancel();
      reject(signal.reason ?? new DOMException('Replaced', 'AbortError'));
    };
    cancelSpeech = cancel;
    signal.addEventListener('abort', cancel);
    utterance.onend = () => {
      clear();
      resolve();
    };
    utterance.onerror = (event) => {
      clear();
      reject(event);
    };
    try {
      synth.speak(utterance);
    } catch (error) {
      clear();
      reject(error);
    }
  });
}
