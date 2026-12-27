import type { Messages } from './zh-CN';

export type Locale = 'zh-CN' | 'en-US';

const loaded: Partial<Record<Locale, Messages>> = {};

export async function loadLocale(locale: Locale) {
  loaded[locale] ??= locale === 'en-US'
    ? (await import('./en-US')).enUS as Messages
    : (await import('./zh-CN')).zhCN;
}

export function getMessages(locale: Locale): Messages {
  const messages = loaded[locale];
  if (!messages) throw new Error(`Locale not loaded: ${locale}`);
  return messages;
}

export function formatMsg(template: string, vars: Record<string, string | number>): string {
  return template.replace(/\{(\w+)\}/g, (_, key: string) =>
    vars[key] !== undefined ? String(vars[key]) : `{${key}}`,
  );
}

export type { Messages };
