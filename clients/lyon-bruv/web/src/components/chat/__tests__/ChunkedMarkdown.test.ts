import { describe, it, expect } from 'vitest';
import { splitFrozenChunks } from '../ChunkedMarkdown';

describe('ChunkedMarkdown splitFrozenChunks', () => {
  it('splits paragraphs while keeping fenced code blocks intact', () => {
    const src = [
      'First paragraph line 1',
      'First paragraph line 2',
      '',
      'Second paragraph',
      '',
      '```ts',
      'const a = 1;',
      '',
      'const b = 2;',
      '```',
      '',
      'Trailing text',
    ].join('\n');

    const chunks = splitFrozenChunks(src);
    expect(chunks).toEqual([
      { type: 'markdown', content: 'First paragraph line 1\nFirst paragraph line 2' },
      { type: 'markdown', content: 'Second paragraph' },
      { type: 'code', lang: 'ts', content: 'const a = 1;\n\nconst b = 2;' },
      { type: 'markdown', content: 'Trailing text' },
    ]);
  });
});

it.each(['ts title=foo', 'json'])('preserves prose after a fence with %s', info => {
  expect(splitFrozenChunks(['```' + info, '{}', '```', '', 'After **code**'].join('\n'))).toEqual([
    { type: 'code', lang: info.split(' ')[0], content: '{}' },
    { type: 'markdown', content: 'After **code**' },
  ]);
});
