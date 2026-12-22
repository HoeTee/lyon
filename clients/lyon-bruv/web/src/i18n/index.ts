import { zhCN, type Messages } from './zh-CN';
import { enUS } from './en-US';

export type Locale = 'zh-CN' | 'en-US';

export function getMessages(locale: Locale): Messages {
  return (locale === 'en-US' ? enUS : zhCN) as Messages;
}

export function formatMsg(template: string, vars: Record<string, string | number>): string {
  return template.replace(/\{(\w+)\}/g, (_, key: string) =>
    vars[key] !== undefined ? String(vars[key]) : `{${key}}`,
  );
}

export { zhCN, enUS };
export type { Messages };
