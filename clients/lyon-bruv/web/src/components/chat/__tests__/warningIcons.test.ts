import { readdirSync, readFileSync } from 'node:fs';
import { expect, it } from 'vitest';

it('keeps warning triangle icons out of web UI sources', () => {
  const sources = readdirSync('src', { recursive: true, encoding: 'utf8' })
    .filter(path => /\.tsx?$/.test(path) && !path.includes('__tests__/'));
  expect(sources).toContain('views/MarketplaceModal.tsx');
  for (const path of sources) {
    const source = readFileSync(`src/${path}`, 'utf8');
    expect(source, path).not.toMatch(/alert-?triangle|triangle-?alert/i);
    if (!path.endsWith('/EmojiPicker.tsx')) expect(source, path).not.toContain('\u26a0');
  }
});
