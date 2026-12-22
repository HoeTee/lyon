import { describe, it, expect } from 'vitest';
import { uuidv7 } from '../uuidv7';

const UUIDV7_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;

describe('uuidv7', () => {
  it('generates valid RFC 9562 UUIDv7 strings', () => {
    const id = uuidv7();
    expect(id).toMatch(UUIDV7_RE);
  });

  it('produces unique and lexicographically non-decreasing IDs in a tight burst', () => {
    const seen = new Set<string>();
    let prev = '';
    for (let i = 0; i < 200; i++) {
      const next = uuidv7();
      expect(next).toMatch(UUIDV7_RE);
      expect(seen.has(next)).toBe(false);
      seen.add(next);
      if (prev) {
        expect(next > prev).toBe(true);
      }
      prev = next;
    }
  });
});
