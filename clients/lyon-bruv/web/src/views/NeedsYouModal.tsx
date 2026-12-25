import { useDialogExit } from './useDialogExit';
import { useState } from 'react';
import { X, CheckCircle2 } from 'lucide-react';
import { useAppStore } from '../state/store';
import { getMessages } from '../i18n';
import { InboxItemCard } from '../components/chat/InteractiveCards';
import { botDisplayName } from '../components/common/Avatar';

type InboxFilter = 'all' | 'approvals' | 'questions' | 'proposals';

export function NeedsYouModal() {
  const open = useAppStore((s) => s.needsYouOpen);
  const setOpen = useAppStore((s) => s.setNeedsYouOpen);
  const inboxItems = useAppStore((s) => s.inboxItems);
  const bots = useAppStore((s) => s.bots);
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);
  const [filter, setFilter] = useState<InboxFilter>('all');

  const visible = useDialogExit(open);
  if (!visible) return null;

  const openItems = inboxItems.filter((i) => i.status === 'OPEN');
  const filteredItems = openItems.filter((i) => {
    if (filter === 'all') return true;
    if (filter === 'approvals') return i.kind === 'APPROVAL' || i.kind === 'MCP_TRUST';
    if (filter === 'questions') return i.kind === 'QUESTION';
    return i.kind !== 'APPROVAL' && i.kind !== 'MCP_TRUST' && i.kind !== 'QUESTION';
  });

  const filters: Array<{ id: InboxFilter; label: string }> = [
    { id: 'all', label: t.needsYou.filterAll },
    { id: 'approvals', label: t.needsYou.filterApprovals },
    { id: 'questions', label: t.needsYou.filterQuestions },
    { id: 'proposals', label: t.needsYou.filterProposals },
  ];

  return (
    <div
      inert={!open}
      className="grok-backdrop fixed inset-0 z-50 flex items-center justify-center bg-black/45 p-4 backdrop-blur-xs"
      onClick={() => setOpen(false)}
    >
      <div
        role="dialog" aria-modal="true" aria-label={t.needsYou.title}
        className="grok-dialog flex max-h-[82vh] w-full max-w-xl flex-col overflow-hidden rounded-[20px] bg-white shadow-2xl ring-1 ring-black/10 dark:bg-[#181818] dark:ring-white/10"
        onClick={(e) => e.stopPropagation()}
      >
        <div className="flex items-start justify-between gap-4 border-b border-[var(--border-hairline)] px-5 py-4">
          <div>
            <h2 className="text-lg font-semibold text-[var(--text-primary)]">{t.needsYou.title}</h2>
            <p className="mt-0.5 text-xs text-[var(--text-muted)]">{t.needsYou.subtitle}</p>
          </div>
          <button
            type="button"
            onClick={() => setOpen(false)}
            aria-label={t.common.close}
            className="rounded-lg p-1.5 text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
          >
            <X className="h-4 w-4" />
          </button>
        </div>

        {openItems.length > 0 && (
          <div className="flex gap-1 overflow-x-auto whitespace-nowrap border-b border-[var(--border-hairline)] px-5 py-2.5">
            {filters.map((f) => (
              <button
                key={f.id}
                type="button"
                aria-pressed={filter === f.id}
                onClick={() => setFilter(f.id)}
                className={`transition-colors rounded-full px-3 py-1.5 text-xs font-medium ${
                  filter === f.id
                    ? 'bg-[var(--bg-active)] text-[var(--text-primary)]'
                    : 'text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]'
                }`}
              >
                {f.label}
              </button>
            ))}
          </div>
        )}

        <div className="flex-1 space-y-3 overflow-y-auto p-5">
          {filteredItems.length === 0 ? (
            <div className="flex flex-col items-center gap-2 py-12 text-center">
              <div className="flex h-10 w-10 items-center justify-center rounded-full bg-emerald-500/15 text-emerald-400">
                <CheckCircle2 className="h-5 w-5" />
              </div>
              <p className="text-sm font-medium text-[var(--text-primary)]">{t.needsYou.emptyTitle}</p>
              <p className="text-xs text-[var(--text-muted)]">{t.needsYou.emptyDesc}</p>
            </div>
          ) : (
            filteredItems.map((item) => {
              const sourceBot = bots.find(
                (b) => b.bot_id === item.bot_id || b.main_thread_id === item.thread_id,
              );
              return (
                <div key={item.item_id} className="space-y-2 rounded-2xl p-2 transition-colors hover:bg-[var(--bg-hover)]">
                  {sourceBot && (
                    <div className="px-1 text-[11px] text-[var(--text-muted)]">
                      {t.needsYou.fromAssistant}: {botDisplayName(sourceBot)}
                    </div>
                  )}
                  <InboxItemCard item={item} />
                </div>
              );
            })
          )}
        </div>
      </div>
    </div>
  );
}
