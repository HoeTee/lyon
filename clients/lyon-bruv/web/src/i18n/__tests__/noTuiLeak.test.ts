import { describe, it, expect } from 'vitest';
import { zhCN } from '../zh-CN';
import { enUS } from '../en-US';

/**
 * Forbidden TUI / internal protocol jargon that MUST NEVER leak into
 * user-facing Lyon Bruv graphical client copy.
 */
const FORBIDDEN_PATTERNS: Array<{ label: string; regex: RegExp }> = [
  { label: 'ws-daemon', regex: /ws-daemon/i },
  { label: '/compact', regex: /\/compact\b/i },
  { label: '/steer', regex: /\/steer\b/i },
  { label: '/drawer', regex: /\/drawer\b/i },
  { label: '/yolo', regex: /\/yolo\b/i },
  { label: 'TOOL_PACK', regex: /TOOL_PACK/ },
  { label: 'SKILL_PACK', regex: /SKILL_PACK/ },
  { label: 'ETag', regex: /\bETag\b/i },
  { label: 'delta_cursor', regex: /delta_cursor/i },
  { label: 'UNKNOWN_RECONCILE', regex: /UNKNOWN_RECONCILE/ },
  { label: 'Primary Bot', regex: /Primary\s+Bot/i },
  { label: 'Peer Bot', regex: /Peer\s+Bot/i },
  { label: 'SLUG', regex: /\bSLUG\b/i },
  { label: 'Turn', regex: /\bTurn\b/ },
  { label: 'Thread', regex: /\bThread\b/ },
];

function collectStrings(node: unknown, path = ''): Array<{ path: string; value: string }> {
  if (typeof node === 'string') {
    return [{ path, value: node }];
  }
  if (Array.isArray(node)) {
    return node.flatMap((item, idx) => collectStrings(item, `${path}[${idx}]`));
  }
  if (node && typeof node === 'object') {
    return Object.entries(node).flatMap(([k, v]) =>
      collectStrings(v, path ? `${path}.${k}` : k),
    );
  }
  return [];
}

describe('i18n zero-TUI-leakage guardrail', () => {
  const catalogs = [
    { name: 'zh-CN', dict: zhCN },
    { name: 'en-US', dict: enUS },
  ];

  for (const { name, dict } of catalogs) {
    it(`${name} contains zero forbidden TUI or wire-protocol jargon`, () => {
      const entries = collectStrings(dict);
      expect(entries.length).toBeGreaterThan(50);

      const violations: string[] = [];
      for (const { path, value } of entries) {
        for (const { label, regex } of FORBIDDEN_PATTERNS) {
          if (regex.test(value)) {
            violations.push(`${name}:${path} matched forbidden "${label}" in "${value}"`);
          }
        }
      }
      expect(violations).toEqual([]);
    });
  }
});
