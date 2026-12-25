import { PinOff } from 'lucide-react';
import type { Bot } from '../../api/types';
import { getMessages } from '../../i18n';
import { useAppStore } from '../../state/store';
import { AssistantAvatar, botDisplayName } from '../common/Avatar';

export function PinnedBotGrid({ bots, onSelect }: { bots: Bot[]; onSelect: (bot: Bot) => void }) {
  const t = getMessages(useAppStore((s) => s.locale));
  const togglePin = useAppStore((s) => s.togglePinBot);
  const unread = useAppStore((s) => s.unreadByBot);
  const selected = useAppStore((s) => s.selectedBotId);
  return (
    <div className="grid grid-cols-4 px-3 pt-2 pb-1">
      {bots.map((bot) => (
        <div key={bot.bot_id} className="group relative min-w-0"
          onContextMenu={(e) => { e.preventDefault(); togglePin(bot.bot_id); }}>
          <button type="button" onClick={() => onSelect(bot)} title={botDisplayName(bot)}
            aria-current={selected === bot.bot_id}
            className="flex h-[104px] w-full flex-col items-center gap-1.5 rounded-xl px-1 pt-3 hover:bg-[var(--bg-hover)] [&>svg]:size-14">
            <AssistantAvatar bot={bot} size="lg" working={bot.progress_json?.status === 'RUNNING'} />
            <span className="w-full truncate text-[12.5px]">{botDisplayName(bot)}</span>
            {unread[bot.bot_id] === true && <span className="sidebar-unread absolute top-4 right-1" aria-label={t.sidebar.unread} />}
          </button>
          <button type="button" className="sidebar-action absolute top-1 right-0" title={t.sidebar.unpin}
            onClick={() => togglePin(bot.bot_id)}><PinOff size={14} /></button>
        </div>
      ))}
    </div>
  );
}
