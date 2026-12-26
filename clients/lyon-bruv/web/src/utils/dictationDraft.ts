export type Selection = {
  start: number;
  end: number;
  direction?: 'forward' | 'backward' | 'none';
};

export function separator(left: string, right: string) {
  if (!/[\p{L}\p{N}]$/u.test(left) || !/^[\p{L}\p{N}]/u.test(right)) return '';
  return /[\p{Script=Latin}\p{N}]$/u.test(left) || /^[\p{Script=Latin}\p{N}]/u.test(right) ? ' ' : '';
}

// All offsets are textarea offsets (UTF-16). Only [start, end) belongs to recognition.
export class DictationDraft {
  private start: number;
  private end: number;
  private original: string;
  private snapshot = '';
  private retired = '';
  private stable = '';
  private owns = false;

  get originalStart() {
    return !this.owns && this.original ? this.start : undefined;
  }

  constructor(public value: string, selection: Selection) {
    this.start = selection.start;
    this.end = selection.end;
    this.original = value.slice(this.start, this.end);
  }

  edit(next: string, caret: number, before?: Selection) {
    const old = this.value;
    if (next === old) return;
    const delta = next.length - old.length;
    let from = 0, to = old.length;
    while (from < old.length && from < next.length && old[from] === next[from]) from++;
    while (to > from && to + delta > from && old[to - 1] === next[to + delta - 1]) to--;
    // Identical adjacent characters make a pure string diff ambiguous.
    if (before && before.end + delta >= before.start && old.slice(0, before.start) === next.slice(0, before.start)
      && old.slice(before.end) === next.slice(before.end + delta)) {
      from = before.start;
      to = before.end;
    }
    this.value = next;
    if (to <= this.start) {
      this.start += delta;
      this.end += delta;
    } else if (from < this.end) {
      this.retired = this.snapshot;
      this.start = this.end = caret;
      this.owns = false;
      this.original = '';
    }
  }

  apply(snapshot: string, final: boolean, selection: Selection) {
    this.snapshot = snapshot.trim();
    let speech = this.snapshot;
    if (this.retired) {
      // A correction inside a hypothesis owns that phrase. Only resume after a
      // reliable boundary, never replay the provider's revised cumulative prefix.
      const suffix = speech.slice(this.retired.length);
      if (speech.startsWith(this.retired) && (this.retired === this.stable || /^[\s\p{P}]|^\p{Script=Han}/u.test(suffix))) {
        speech = suffix.trimStart();
      } else {
        if (final) this.stable = this.retired = speech;
        return selection;
      }
    }
    if (final) this.stable = this.snapshot;
    return this.replace(speech, selection);
  }

  cancel(selection: Selection) {
    // Finalized phrases stay in the editor. Only roll back the live hypothesis.
    if (this.stable && !this.retired) return this.replace(this.stable, selection);
    return this.replace('', selection);
  }

  private replace(speech: string, selection: Selection): Selection {
    if (!speech && !this.owns) return selection;
    const left = this.value.slice(0, this.start), right = this.value.slice(this.end);
    const insertion = speech ? separator(left, speech) + speech + separator(speech, right) : this.original;
    const end = left.length + insertion.length;
    const map = (pos: number) => pos >= this.end ? end + pos - this.end : Math.min(pos, end);
    const selected = !this.owns && selection.start === this.start && selection.end === this.end;
    const mapped = selected ? { start: end, end } : { ...selection, start: map(selection.start), end: map(selection.end) };
    this.owns = Boolean(speech);
    this.value = left + insertion + right;
    this.end = end;
    return mapped;
  }
}
