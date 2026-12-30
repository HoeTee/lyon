import { readdirSync, readFileSync } from 'node:fs';
import { expect, it } from 'vitest';

it('keeps warning triangle icons out of web UI sources', () => {
  const sources = readdirSync('src', { recursive: true, encoding: 'utf8' })
    .filter(path => /\.tsx?$/.test(path));
  expect(sources).toContain('views/MarketplaceModal.tsx');
  for (const path of sources) {
    const source = readFileSync(`src/${path}`, 'utf8');
    expect(source, path).not.toMatch(/alert-?triangle|triangle-?alert/i);
    expect(source, path).not.toMatch(/<\/?(?:details|summary)\b/i);
    const ui = path.endsWith('/EmojiPicker.tsx') ? source.replace(/const base = [^;]+;/, '') : source;
    expect(ui, path).not.toMatch(/[\u26a0\u25b8\u25be\u25b6\u25bc\u25b2\u25b3]/);
  }
});
