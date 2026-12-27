import { expect, it, vi } from 'vitest';

it('boots with one dictionary and only publishes a language once synchronously readable', async () => {
  vi.resetModules();
  const { loadLocale, getMessages } = await import('..');
  const { useAppStore } = await import('../../state/store');
  await loadLocale('zh-CN');
  expect(getMessages('zh-CN').common.save).toBe('保存');
  expect(() => getMessages('en-US')).toThrow('Locale not loaded');
  const seen: string[] = [];
  const unsubscribe = useAppStore.subscribe(state => seen.push(getMessages(state.locale).common.save));
  try {
    await useAppStore.getState().setLocale('en-US');
    expect(seen).toEqual(['Save']);
    await Promise.all([useAppStore.getState().setLocale('zh-CN'), useAppStore.getState().setLocale('en-US')]);
    expect(useAppStore.getState().locale).toBe('en-US');
  } finally { unsubscribe(); }
});
