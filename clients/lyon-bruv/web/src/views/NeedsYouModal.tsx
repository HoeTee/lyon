import { X, CheckCircle2 } from 'lucide-react';
import { useAppStore } from '../state/store';
import { getMessages } from '../i18n';
import { InboxItemCard } from '../components/chat/InteractiveCards';
import { botDisplayName } from '../components/common/Avatar';

export function NeedsYouModal() {
  const open = useAppStore((s) => s.needsYouOpen);
  const setOpen = useAppStore((s) => s.setNeedsYouOpen);
  const inboxItems = useAppStore((s) => s.inboxItems);
  const bots = useAppStore((s) => s.bots);
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);

  if (!open) return null;

  const openItems = inboxItems.filter((i) => i.status === 'OPEN');

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center bg-black/45 p-4 backdrop-blur-xs"
      onClick={() => setOpen(false)}
    >
      <div
        className="flex max-h-[82vh] w-full max-w-xl flex-col overflow-hidden rounded-3xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] shadow-2xl"
        onClick={(e) => e.stopPropagation()}
      >
        <div className="flex items-start justify-between gap-4 border-b border-[var(--border-hairline)] px-6 py-4">
          <div>
            <h2 className="text-base font-semibold text-[var(--text-primary)]">{t.needsYou.title}</h2>
            <p className="text-xs text-[var(--text-secondary)]">{t.needsYou.subtitle}</p>
          </div>
          <button
            type="button"
            onClick={() => setOpen(false)}
            className="rounded-xl p-1.5 text-[var(--text-muted)] hover:bg-[var(--bg-subtle)]"
          >
            <X className="h-4 w-4" />
          </button>
        </div>

        <div className="flex-1 space-y-3 overflow-y-auto p-5">
          {openItems.length === 0 ? (
            <div className="flex flex-col items-center gap-2 py-12 text-center">
              <div className="flex h-11 w-11 items-center justify-center rounded-full bg-emerald-500/15 text-emerald-500">
                <CheckCircle2 className="h-6 w-6" />
              </div>
              <p className="text-sm font-medium text-[var(--text-primary)]">{t.needsYou.emptyTitle}</p>
              <p className="text-xs text-[var(--text-muted)]">{t.needsYou.emptyDesc}</p>
            </div>
          ) : (
            openItems.map((item) => {
              const sourceBot = bots.find(
                (b) => b.bot_id === item.bot_id || b.main_thread_id === item.thread_id,
              );
              return (
                <div key={item.item_id} className="space-y-1">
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
