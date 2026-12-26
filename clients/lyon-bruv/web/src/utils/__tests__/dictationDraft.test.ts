import { describe, expect, it } from 'vitest';
import { DictationDraft } from '../dictationDraft';

const range = (start: number, end = start) => ({ start, end });

describe('editable dictation range', () => {
  it.each([
    ['a old b', 2, 5, 'new', 'a new b'],
    ['one three', 4, 4, 'two', 'one two three'],
    ['A\n', 2, 2, 'B', 'A\nB'],
    ['   ', 3, 3, 'hello', '   hello'],
    ['你吗？', 1, 1, '好', '你好吗？'],
    ['中文', 2, 2, 'Hello.', '中文 Hello.'],
    ['Hello!', 5, 5, 'world', 'Hello world!'],
    ['😀 x', 3, 4, 'yes', '😀 yes'],
  ] as const)('anchors inside %s at %i:%i', (original, start, end, phrase, expected) => {
    const caret = range(start, end);
    const draft = new DictationDraft(original, caret);
    draft.apply('', false, caret);
    expect(draft.value).toBe(original);
    let cursor = draft.apply(phrase.slice(0, 1), false, caret);
    cursor = draft.apply(phrase, true, cursor);
    draft.apply(phrase, true, cursor);
    expect(draft.value).toBe(expected);
    expect(cursor.start).toBe(cursor.end);
    draft.cancel(cursor);
    expect(draft.value).toBe(expected);
  });

  it('tracks changes on either side and maps backward selections', () => {
    const draft = new DictationDraft('left old right', range(5, 8));
    expect(draft.apply('hel', false, range(5, 8))).toEqual(range(8));
    draft.edit('> left hel right', 2);
    draft.edit('> left hel right!', 17);
    const caret = draft.apply('hello!', false, { ...range(11, 16), direction: 'backward' });
    expect(caret).toEqual({ ...range(14, 19), direction: 'backward' });
    expect(draft.value).toBe('> left hello! right!');
    draft.cancel(caret);
    expect(draft.value).toBe('> left old right!');
  });

  it('keeps committed phrases while rolling back only a later interim', () => {
    const draft = new DictationDraft('a old b', range(2, 5));
    let cursor = draft.apply('stable', true, range(2, 5));
    cursor = draft.apply('stable provisional', false, cursor);
    draft.cancel(cursor);
    expect(draft.value).toBe('a stable b');
  });

  it('retires a manually corrected interim until a fresh boundary', () => {
    const draft = new DictationDraft('', range(0));
    draft.apply('hel', false, range(0));
    draft.edit('hey', 3);
    draft.apply('hello', true, range(3));
    expect(draft.value).toBe('hey');
    draft.apply('hello world', false, range(3));
    expect(draft.value).toBe('hey world');
    draft.cancel(range(9));
    expect(draft.value).toBe('hey');
  });

  it('uses the actual insertion point for repeated adjacent characters', () => {
    const draft = new DictationDraft('', range(0));
    draft.apply('哈', false, range(0));
    draft.edit('哈哈', 1, range(0));
    draft.apply('好', true, range(1));
    expect(draft.value).toBe('哈好');
  });
});
