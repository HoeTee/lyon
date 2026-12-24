import type { Bot } from '../../api/types';
import { useAppStore, type ThreadProjection } from '../../state/store';
import { getMessages } from '../../i18n';
import { ToolProgressPill } from './ToolProgressPill';

export function FloatingTaskBar({ bot, thread }: { bot: Bot; thread: ThreadProjection }) {
  const t = getMessages(useAppStore((s) => s.locale));
  const status = thread.activeTurnStatus;
  const label =
    status === 'WAITING'
      ? t.chat.waitingYou
      : status === 'PAUSED'
        ? t.chat.taskPaused
        : t.chat.workingNow;

  return (
    <div className="pt-2">
      <ToolProgressPill tools={thread.activeTools} live={{ bot, label }} />
    </div>
  );
}
