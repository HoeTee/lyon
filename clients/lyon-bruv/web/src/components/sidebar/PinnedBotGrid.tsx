import { PinOff } from 'lucide-react';
import type { Bot } from '../../api/types';
import { getMessages } from '../../i18n';
import { RequestBadge, type OpenBotMenu } from './BotContextMenu';
import { isBotWorking, useAppStore } from '../../state/store';
import { AssistantAvatar, botDisplayName } from '../common/Avatar';

export function PinnedBotGrid({ bots, onSelect, onMenu }: { onMenu: OpenBotMenu; bots: Bot[]; onSelect: (bot: Bot) => void }) {
  const t = getMessages(useAppStore((s) => s.locale));
  const togglePin = useAppStore((s) => s.togglePinBot);
  const threads = useAppStore(s => s.threads);
  const unread = useAppStore((s) => s.unreadByBot);
  const selected = useAppStore((s) => s.manageBotId ?? s.selectedBotId);
  return (
    <div className={`grid px-3 pt-2 pb-1 ${bots.length === 3 ? 'grid-cols-3' : 'grid-cols-4'}`}>
      {bots.map((bot) => {
        const working = isBotWorking(bot, threads[bot.main_thread_id || bot.thread_id]);
        return (
          <div key={bot.bot_id} className="group relative min-w-0"
            onContextMenu={e => onMenu(e, bot)}>
            <button type="button" onClick={() => onSelect(bot)} title={`${botDisplayName(bot)} · ${working ? t.sidebar.statusWorking : t.sidebar.statusIdle}`}
              aria-current={selected === bot.bot_id}
              className="flex aria-current:bg-[var(--bg-active)] h-[104px] w-full flex-col items-center gap-1.5 rounded-xl px-1 pt-3 hover:bg-[var(--bg-hover)] [&>svg]:size-14">
              <AssistantAvatar bot={bot} size="lg" working={working} />
              <span className="w-full truncate text-[12.5px]">{botDisplayName(bot)}</span>
              {unread[bot.bot_id] === true && <span className="sidebar-unread absolute top-12 right-1" aria-label={t.sidebar.unread} />}
            </button>
            <RequestBadge bot={bot} />
            <button type="button" className="sidebar-action absolute top-1 right-0" title={t.sidebar.unpin}
              onClick={() => togglePin(bot.bot_id)}><PinOff size={14} /></button>
          </div>
        );
      })}
    </div>
  );
}
