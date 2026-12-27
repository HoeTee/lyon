import { loadLocale } from '..';

await Promise.all([loadLocale('zh-CN'), loadLocale('en-US')]);
