import { describe, it, expect } from 'vitest';
import { highlightCode, isDiffLanguage } from '../highlight';

describe('highlightCode', () => {
  it('escapes HTML tags to prevent XSS', () => {
    const out = highlightCode('<script>alert("x")</script>', 'html');
    expect(out).not.toContain('<script>');
    expect(out).toContain('&lt;script&gt;');
  });

  it('highlights keywords and strings in TypeScript', () => {
    const out = highlightCode('const greeting = "hello";', 'ts');
    expect(out).toContain('class="tok-kw"');
    expect(out).toContain('class="tok-str"');
  });

  it('detects and styles unified diff additions and removals', () => {
    const sample = '@@ -1,2 +1,2 @@\n-old line\n+new line';
    expect(isDiffLanguage('diff', sample)).toBe(true);
    expect(isDiffLanguage(undefined, sample)).toBe(true);
    const out = highlightCode(sample, 'diff');
    expect(out).toContain('--diff-add-bg');
    expect(out).toContain('--diff-del-bg');
  });
});
