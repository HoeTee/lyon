import type { Bot } from '../../api/types';
import { botDisplayName } from '../common/Avatar';
import type { Mention } from './mentions';

export function shiftTokens(tokens: Mention[], offset: number) {
  return tokens.map(t => ({ ...t, start: t.start + offset, end: t.end + offset }));
}

// The native textarea measures a one-em spacer for each overlaid avatar. Track only
// explicitly picked spans; typed/pasted lookalikes never acquire a target ID.
export function rebaseTokens(tokens: Mention[], old: string, value: string, caret: number) {
  let left = 0;
  while (left < caret && left < old.length && old[left] === value[left]) left++;
  let right = 0;
  while (right < value.length - left && right < old.length - left && old[old.length - right - 1] === value[value.length - right - 1]) right++;
  const diff = value.length - old.length;
  return tokens.flatMap(t => t.end <= left ? [t] : t.start >= old.length - right
    ? [{ ...t, start: t.start + diff, end: t.end + diff }] : []);
}

export function serializeDraft(value: string, tokens: Mention[], bots: Bot[], self: string) {
  let text = '';
  let offset = 0;
  const mentions = [];
  for (const token of tokens) {
    const peer = bots.find(b => b.bot_id === token.bot.bot_id && b.bot_id !== self && !b.hidden && b.lifecycle_status === 'ACTIVE');
    if (!peer || !peer.slug || peer.slug !== token.bot.slug || token.start < offset || token.end > value.length ||
      value.slice(token.start, token.end) !== `\u2003${botDisplayName(token.bot)}`) continue;
    text += value.slice(offset, token.start);
    const start = text.length;
    text += `@${peer.slug}`;
    mentions.push({ bot_id: peer.bot_id, slug: peer.slug, start, end: text.length });
    offset = token.end;
  }
  return { text: text + value.slice(offset), mentions };
}
