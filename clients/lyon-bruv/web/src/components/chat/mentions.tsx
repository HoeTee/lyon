import { createContext, useContext, type ReactNode } from 'react';
import type { Bot, PeerMarker } from '../../api/types';
import { useAppStore } from '../../state/store';
import { botAppearance } from '../../utils/botAppearance';
import { AssistantAvatar, botDisplayName } from '../common/Avatar';

export const NavigatePeer = createContext<(bot: Bot) => void>(bot => useAppStore.getState().selectBot(bot.bot_id));
const prefix = /(?:^|[\s\p{Script=Han}\p{Script=Hangul}\p{Script=Hiragana}\p{Script=Katakana}])@([^\s@]*)$/u;
export function mentionQueryAt(text: string, caret: number) {
  const match = text.slice(0, caret).match(prefix);
  return match && { start: caret - match[1].length - 1, query: match[1] };
}

export type Mention = { start: number; end: number; bot: Bot };
export function mentions(text: string, bots: Bot[]): Mention[] {
  if (!text.includes('@')) return [];
  const aliases = new Map<string, Bot | null>();
  for (const bot of bots) {
    if (bot.hidden || !bot.slug || bot.lifecycle_status !== 'ACTIVE') continue;
    for (const name of [bot.slug, botDisplayName(bot)]) {
      const key = name.toLowerCase();
      if (aliases.has(key) && aliases.get(key) !== bot) aliases.set(key, null);
      else aliases.set(key, bot);
    }
  }
  const keys = [...aliases.keys()].sort((a,b) => b.length - a.length);
  const found: Mention[] = [];
  for (const match of text.matchAll(/@/g)) {
    const start = match.index!;
    if ((found.at(-1)?.end ?? 0) > start || !/(?:^|[^\p{L}\p{N}_@]|[\p{Script=Han}\p{Script=Hangul}\p{Script=Hiragana}\p{Script=Katakana}])$/u.test(text.slice(0, start))) continue;
    const rest = text.slice(start + 1);
    const key = keys.find(k => rest.slice(0,k.length).toLowerCase() === k && !/^(?:[\p{L}\p{N}_-]|\.[\w])/u.test(rest.slice(k.length)));
    const bot = key && aliases.get(key);
    if (bot && key) found.push({ start, end: start + 1 + key.length, bot });
  }
  return found;
}

export function Blob({ bot }: { bot: Bot }) {
  return <AssistantAvatar size="mention" bot={{ ...bot, profile_json: { ...bot.profile_json, shape: 'blob' } }} />;
}

export function InlineMentions({ text }: { text: string }) {
  const bots = useAppStore(s => s.bots);
  const select = useContext(NavigatePeer);
  const nodes: ReactNode[] = [];
  let offset = 0;
  for (const { start, end, bot } of mentions(text, bots)) {
    nodes.push(text.slice(offset, start), <button type="button" className="inline-flex cursor-pointer items-center gap-1 align-middle font-semibold text-white [&_svg]:rounded-full [&_svg]:ring-1 [&_svg]:ring-white/40"
      key={start} title={botDisplayName(bot)} onClick={() => select(bot)}><Blob bot={bot} />{botDisplayName(bot)}</button>);
    offset = end;
  }
  return <>{nodes}{text.slice(offset)}</>;
}

export function RelayRow({ peer }: { peer: PeerMarker }) {
  const bot = useAppStore(s => s.bots.find(b => b.bot_id === peer.peer_bot_id && !b.hidden));
  const zh = useAppStore(s => s.locale === 'zh-CN');
  const select = useContext(NavigatePeer);
  const name = peer.peer_display_name || (bot && botDisplayName(bot)) || peer.peer_slug || 'Bot';
  const sent = peer.kind === 'message_to_bot';
  return <div className="flex items-center justify-center gap-1 py-[19px] text-[11.5px] text-[#aaa]">
    {sent ? (zh ? '已私信' : 'Messaged') : (zh ? '收到来自' : 'Message from')}
    {bot ? <button type="button" title={name} className="inline-flex max-w-[65%] cursor-pointer items-center gap-1 [&_svg]:size-[14px]"
      onClick={() => select(bot)}><Blob bot={bot} /><span className="truncate">{name}</span></button> : name}
    {zh && !sent && '的消息'}
  </div>;
}

export function tokenStyle(bot: Bot) {
  return { color: botAppearance(bot).accent };
}
