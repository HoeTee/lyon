import { markdownToSpeech, speechChunks } from './markdownToSpeech';

// A draft is cumulative. Keep the raw cursor separate from cleaned speech so
// Markdown removal never shifts the next boundary or replays a spoken prefix.
export function sentenceSplitter(emit: (text: string) => void, canEmit = () => true) {
  let previous = '';
  const spoken: string[] = [];
  let chunks: string[] = [];
  const flush = () => {
    while (chunks.length && canEmit()) emit(chunks.pop()!);
    return !chunks.length;
  };
  let span = 0;
  let start = 0;
  let first = true;
  let fence = '';
  return (draft: string, final = false) => {
    if (!flush()) return false;
    if (!draft.startsWith(previous)) {
      // Reparse revisions, comparing cleaned spans rather than raw offsets.
      previous = '';
      start = span = 0;
      first = true;
      fence = '';
    }
    const cut = (end: number, clause = false) => {
      const text = markdownToSpeech(draft.slice(start, end));
      const length = text.match(/[\p{L}\p{N}]/gu)?.length ?? 0;
      if (clause && length < 10) return;
      start = end;
      if (!length) return;
      first = false;
      const key = text.normalize('NFKC').replace(/[。.!?;,、]+$/u, '').trimEnd();
      if (spoken[span] === key) { span++; return; }
      spoken.length = span;
      spoken[span++] = key;
      chunks = speechChunks(text).reverse();
      flush();
    };
    // A token may end right after a period, before the distinguishing space.
    const resume = previous.endsWith('.') ? Math.max(start, previous.length - 1) : previous.length;
    for (let i = resume; i < draft.length; i++) {
      if (!canEmit()) {
        previous = draft.slice(0, i);
        return false;
      }
      const ch = draft[i];
      const period = ch === '.' && /\s/.test(draft[i + 1] ?? '');
      if (ch === '\n' || (!fence && (period || /[。！？!?；;，,、]/.test(ch)))) {
        const line = draft.slice(draft.lastIndexOf('\n', i - 1) + 1, i);
        const marker = /^ {0,3}(`{3,}|~{3,})/.exec(line)?.[1];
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
    return !chunks.length;
  };
}

type Play = () => Promise<void>;

export function streamingTtsQueue(parent: AbortSignal, prepare: (text: string, signal: AbortSignal) => Promise<Play>, concurrency: 1 | 2 = 2) {
  const run = new AbortController();
  const signal = AbortSignal.any([parent, run.signal]);
  let draft = '';
  let outstanding = 0;
  let active = 0;
  let tail = Promise.resolve();
  let finished = false;
  let resolve!: () => void;
  let reject!: (reason: unknown) => void;
  const done = new Promise<void>((ok, fail) => { resolve = ok; reject = fail; });
  const interrupt = () => run.abort();
  const abort = () => { draft = ''; reject(signal.reason); };
  if (signal.aborted) abort();
  else signal.addEventListener('abort', abort, { once: true });

  // Keep the unparsed suffix as text. At most one playing and two prefetched
  // sentences may hold audio, even when the first request is slow.
  const capacity = () => active < concurrency && outstanding < 3;
  const split = sentenceSplitter(text => {
    active++;
    outstanding++;
    const ready = prepare(text, signal);
    // Observe failures even if an earlier sentence is still playing.
    void ready.then(() => { active--; pump(); }, error => run.abort(error));
    tail = Promise.all([tail, ready]).then(([, play]) => {
      signal.throwIfAborted();
      return play();
    }).then(() => { outstanding--; pump(); }, error => run.abort(error));
  }, capacity);
  function pump() {
    if (signal.aborted || !capacity()) return;
    const consumed = split(draft, finished);
    if (finished && consumed && !outstanding) resolve();
  }
  return {
    setConcurrency(limit: 1 | 2) { concurrency = limit; pump(); },
    update(text: string) { if (!finished && !signal.aborted) { draft = text; pump(); } },
    finish(reply: string) {
      if (!finished && !signal.aborted) draft = reply;
      finished = true;
      pump();
      return done;
    },
    done, interrupt,
  };
}
