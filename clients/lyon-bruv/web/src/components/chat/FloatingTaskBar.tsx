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
    <div className="mx-auto mb-2 flex w-full max-w-3xl items-center justify-between gap-3 rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-3 py-1.5 text-xs">
      <div className="flex items-center gap-2 text-[var(--text-secondary)]">
        {status === 'WAITING' ? (
          <AlertCircle className="h-3.5 w-3.5 text-orange-400" />
        ) : status === 'PAUSED' ? (
          <PauseCircle className="h-3.5 w-3.5 text-[var(--text-muted)]" />
        ) : (
          <Loader2 className="h-3.5 w-3.5 animate-spin text-[var(--accent-blue)]" />
        )}
        <span>{label}</span>
      </div>
      <button
        type="button"
        disabled={stopping}
        onClick={onStop}
        className="sand-transition inline-flex items-center gap-1 rounded-lg px-2 py-0.5 text-[11px] font-medium text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-rose-400 disabled:opacity-40"
      >
        <Square className="h-2.5 w-2.5 fill-current" />
        <span>{t.chat.stop}</span>
      </button>
    </div>
  );
}
