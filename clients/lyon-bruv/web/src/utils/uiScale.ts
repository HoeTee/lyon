const key = 'lyon-bruv:uiScale';
const steps = [0.85, 0.9, 0.95, 1, 1.05, 1.1, 1.15, 1.2, 1.25, 1.3];
const listeners = new Set<() => void>();

export function stepUiScale(current: number, delta: number) {
  const value = Number.isFinite(current) ? current : 1;
  const index = Math.round((value - steps[0]) / 0.05);
  return steps[Math.max(0, Math.min(steps.length - 1, index + Math.trunc(delta)))];
}

export function getUiScale() {
  const applied = document.documentElement.dataset.uiScale;
  if (applied) return Number(applied);
  try {
    return stepUiScale(Number(localStorage.getItem(key) || 1), 0);
  } catch {
    return 1;
  }
}

export function subscribeUiScale(listener: () => void) {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
}

export function applyUiScale(value: number) {
  const scale = stepUiScale(value, 0);
  const root = document.documentElement;
  root.style.fontSize = `${Math.round(scale * 16 * 100) / 100}px`;
  root.dataset.uiScale = String(scale);
  try {
    localStorage.setItem(key, String(scale));
  } catch { /* The current window still supports zoom. */ }
  listeners.forEach(listener => listener());
  return scale;
}

export const resetUiScale = () => applyUiScale(1);
export const formatUiScalePercent = (scale: number) => `${Math.round(scale * 100)}%`;
