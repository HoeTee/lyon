import { afterEach, expect, it, vi } from 'vitest';
import { applyUiScale, formatUiScalePercent, getUiScale, resetUiScale, stepUiScale } from '../uiScale';

afterEach(() => vi.unstubAllGlobals());

it('steps in five percent increments and clamps at both ends', () => {
  expect(stepUiScale(1.1, 1)).toBe(1.15);
  expect(stepUiScale(1, -1)).toBe(0.95);
  expect(stepUiScale(1.3, 1)).toBe(1.3);
  expect(stepUiScale(1, -20)).toBe(0.85);
  expect(formatUiScalePercent(1.15)).toBe('115%');
});

it('applies, restores after reload, and resets the root scale', () => {
  const root = { style: {}, dataset: {} };
  const values = new Map();
  vi.stubGlobal('document', { documentElement: root });
  vi.stubGlobal('localStorage', { setItem: values.set.bind(values), getItem: values.get.bind(values) });
  applyUiScale(1.15);
  expect(root).toMatchObject({ style: { fontSize: '18.4px' }, dataset: { uiScale: '1.15' } });
  root.dataset = {};
  expect(getUiScale()).toBe(1.15);
  resetUiScale();
  expect(values.get('lyon-bruv:uiScale')).toBe('1');
  expect(root.style).toEqual({ fontSize: '16px' });
});
