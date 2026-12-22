import { Loader2, Square, PauseCircle, AlertCircle } from 'lucide-react';
import { useAppStore } from '../../state/store';
import { getMessages } from '../../i18n';

export function FloatingTaskBar({
  status,
  stopping,
  onStop,
}: {
  status: 'IDLE' | 'QUEUED' | 'RUNNING' | 'WAITING' | 'PAUSED' | 'FAILED';
  stopping: boolean;
  onStop: () => void;
}) {
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);

  if (status === 'IDLE' || status === 'FAILED') return null;

  const label =
    status === 'WAITING'
      ? t.chat.waitingYou
      : status === 'PAUSED'
        ? t.chat.taskPaused
        : t.chat.workingNow;

  return (
    <div className="mx-auto mb-2 flex w-full max-w-3xl items-center justify-between gap-3 rounded-2xl border border-[var(--border-hairline)] bg-[var(--bg-surface)]/95 px-3.5 py-2 shadow-sm backdrop-blur-sm">
      <div className="flex items-center gap-2 text-xs font-medium text-[var(--text-primary)]">
        {status === 'WAITING' ? (
          <AlertCircle className="h-4 w-4 text-orange-500" />
        ) : status === 'PAUSED' ? (
          <PauseCircle className="h-4 w-4 text-amber-500" />
        ) : (
          <Loader2 className="h-4 w-4 animate-spin text-amber-500" />
        )}
        <span>{label}</span>
      </div>
      <button
        type="button"
        disabled={stopping}
        onClick={onStop}
        className="inline-flex items-center gap-1 rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-subtle)] px-2.5 py-1 text-xs font-medium text-[var(--text-primary)] transition hover:bg-rose-50 hover:text-rose-600 dark:hover:bg-rose-500/15 dark:hover:text-rose-400 disabled:opacity-50"
      >
        <Square className="h-3 w-3 fill-current" />
        {t.chat.stop}
      </button>
    </div>
  );
}
