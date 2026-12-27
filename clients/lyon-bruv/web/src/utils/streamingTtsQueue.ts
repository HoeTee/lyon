import { markdownToSpeech, speechChunks } from './markdownToSpeech';

// A draft is cumulative. Keep the raw cursor separate from cleaned speech so
// Markdown removal never shifts the next boundary or replays a spoken prefix.
export function sentenceSplitter(emit: (text: string) => void) {
  let previous = '';
  let start = 0;
  let first = true;
  let fence = '';
  return (draft: string, final = false) => {
    draft = draft.trimStart();
    if (!draft.startsWith(previous)) {
      const prefix = previous.slice(0, start);
      start = draft.startsWith(prefix) ? prefix.length : 0;
      previous = draft.slice(0, start);
      fence = '';
    }
    const cut = (end: number, clause = false) => {
      const text = markdownToSpeech(draft.slice(start, end));
      const length = text.match(/[\p{L}\p{N}]/gu)?.length ?? 0;
      if (clause && length < 10) return;
      start = end;
      if (!length) return;
      first = false;
      for (const chunk of speechChunks(text)) emit(chunk);
    };
    // A token may end right after a period, before the distinguishing space.
    const resume = previous.endsWith('.') ? Math.max(start, previous.length - 1) : previous.length;
    for (let i = resume; i < draft.length; i++) {
      const ch = draft[i];
      const period = ch === '.' && /\s/.test(draft[i + 1] ?? '');
      if (ch === '\n' || (!fence && (period || /[。！？!?；;，,、]/.test(ch)))) {
        const line = draft.slice(draft.lastIndexOf('\n', i - 1) + 1, i);
        const marker = /^\s*(`{3,}|~{3,})/.exec(line)?.[1];
        if (fence || marker) {
          if (ch !== '\n') continue;
          if (!fence) fence = marker!;
          else if (marker?.startsWith(fence) && line.trim() === marker) fence = '';
          start = i + 1;
        } else if (ch !== '\n' && /(?:https?:\/\/|www\.)[^\s<>，。！？]*$/iu.test(line) && /[!?;,]/.test(ch)) continue;
        else if (!/[，,、]/.test(ch)) cut(i + 1);
        else if (first) cut(i + 1, true);
      }
    }
    previous = draft;
    if (final && !fence && start < draft.length) cut(draft.length);
  };
}

type Play = () => Promise<void>;

export function streamingTtsQueue(parent: AbortSignal, prepare: (text: string, signal: AbortSignal) => Promise<Play>) {
  const run = new AbortController();
  const signal = AbortSignal.any([parent, run.signal]);
  const pending: string[] = [];
  let active = 0;
  let tail = Promise.resolve();
  let finished = false;
  let resolve!: () => void;
  let reject!: (reason: unknown) => void;
  const done = new Promise<void>((ok, fail) => { resolve = ok; reject = fail; });
  const interrupt = () => run.abort();
  const abort = () => { pending.length = 0; reject(signal.reason); };
  if (signal.aborted) abort();
  else signal.addEventListener('abort', abort, { once: true });

  function pump() {
    if (signal.aborted) return;
    while (active < 2 && pending.length) {
      active++;
      const ready = prepare(pending.shift()!, signal);
      // Observe failures even if an earlier sentence is still playing.
      void ready.then(() => { active--; pump(); }, error => run.abort(error));
      tail = Promise.all([tail, ready]).then(([, play]) => {
        signal.throwIfAborted();
        return play();
      }).catch(error => run.abort(error));
    }
    if (finished && !active) void tail.then(resolve);
  }
  const split = sentenceSplitter(text => { pending.push(text); pump(); });
  return {
    update(draft: string) { if (!finished && !signal.aborted) split(draft); },
    finish(reply: string) {
      if (!finished && !signal.aborted) split(reply, true);
      finished = true;
      pump();
      return done;
    },
    done, interrupt,
  };
}
