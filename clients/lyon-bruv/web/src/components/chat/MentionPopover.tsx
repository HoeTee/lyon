import { useEffect } from 'react';
import { useFloating, offset, flip, shift, autoUpdate } from '@floating-ui/react-dom';
import { Puzzle } from 'lucide-react';
import { useAppStore } from '../../state/store';
import { getMessages } from '../../i18n';
import { AssistantAvatar, botDisplayName } from '../common/Avatar';

export interface MentionOption {
  id: string;
  kind: 'assistant' | 'plugin';
  insertText: string;
  label: string;
  sublabel?: string;
  syncStatus?: string;
  bot?: { is_primary: boolean; slug: string; profile_json?: Record<string, unknown> | null };
}

export function MentionPopover({
  anchorEl,
  query,
  open,
  activeIndex,
  onSelect,
  onOptionsChange,
}: {
  anchorEl: HTMLElement | null;
  query: string;
  open: boolean;
  activeIndex: number;
  onSelect: (opt: MentionOption) => void;
  onOptionsChange?: (opts: MentionOption[]) => void;
}) {
  const bots = useAppStore((s) => s.bots);
  const packages = useAppStore((s) => s.packages);
  const packageSyncMap = useAppStore((s) => s.packageSyncMap);
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);

  const { refs, floatingStyles } = useFloating({
    placement: 'top-start',
    middleware: [offset(8), flip(), shift({ padding: 12 })],
    whileElementsMounted: autoUpdate,
  });

  useEffect(() => {
    refs.setReference(anchorEl);
  }, [anchorEl, refs]);

  const q = query.trim().toLowerCase();

  const assistantOpts: MentionOption[] = bots
    .filter((b) => {
      const name = botDisplayName(b).toLowerCase();
      return !q || name.includes(q) || b.slug.toLowerCase().includes(q);
    })
    .map((b) => ({
      id: `bot:${b.bot_id}`,
      kind: 'assistant',
      insertText: `@${b.slug} `,
      label: botDisplayName(b),
      sublabel: b.is_primary ? undefined : `@${b.slug}`,
      bot: b,
    }));

  const pluginOpts: MentionOption[] = packages
    .filter((p) => {
      const name = (p.display_name || p.package_id).toLowerCase();
      return !q || name.includes(q) || p.package_id.toLowerCase().includes(q);
    })
    .map((p) => {
      const live = packageSyncMap[p.package_id]?.status || p.workspace_syncs?.[0]?.status || 'SYNCED';
      return {
        id: `pkg:${p.package_id}`,
        kind: 'plugin',
        insertText: `@${p.package_id} `,
        label: p.display_name || p.package_id,
        syncStatus: live,
      };
    });

  const allOptions = [...assistantOpts, ...pluginOpts];

  useEffect(() => {
    onOptionsChange?.(allOptions);
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [query, bots.length, packages.length, open]);

  if (!open) return null;

  const syncBadge = (status?: string) => {
    const up = (status || 'SYNCED').toUpperCase();
    if (up === 'SYNCING' || up === 'PENDING') {
      return (
        <span className="rounded-full bg-amber-500/15 px-2 py-0.5 text-[10px] font-medium text-amber-600 dark:text-amber-400">
          {t.chat.syncSyncing}
        </span>
      );
    }
    if (up === 'FAILED') {
      return (
        <span className="rounded-full bg-rose-500/15 px-2 py-0.5 text-[10px] font-medium text-rose-600 dark:text-rose-400">
          {t.chat.syncFailed}
        </span>
      );
    }
    return (
      <span className="rounded-full bg-emerald-500/15 px-2 py-0.5 text-[10px] font-medium text-emerald-600 dark:text-emerald-400">
        {t.chat.syncSynced}
      </span>
    );
  };

  return (
    <div
      ref={refs.setFloating}
      style={floatingStyles}
      className="z-50 max-h-64 w-72 overflow-y-auto rounded-2xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] p-1.5 shadow-xl"
    >
      {allOptions.length === 0 ? (
        <p className="px-3 py-4 text-center text-xs text-[var(--text-muted)]">{t.chat.mentionEmpty}</p>
      ) : (
        <div className="space-y-1">
          {assistantOpts.length > 0 && (
            <>
              <div className="px-2.5 py-1 text-[11px] font-medium text-[var(--text-muted)]">
                {t.chat.mentionAssistants}
              </div>
              {assistantOpts.map((opt, idx) => (
                <button
                  key={opt.id}
                  type="button"
                  onMouseDown={(e) => {
                    e.preventDefault();
                    onSelect(opt);
                  }}
                  className={`flex w-full items-center gap-2.5 rounded-xl px-2.5 py-1.5 text-left text-xs transition ${
                    idx === activeIndex ? 'bg-[var(--bg-hover)]' : 'hover:bg-[var(--bg-subtle)]'
                  }`}
                >
                  {opt.bot && <AssistantAvatar bot={opt.bot} size="sm" />}
                  <div className="min-w-0 flex-1">
                    <div className="truncate font-medium text-[var(--text-primary)]">{opt.label}</div>
                    {opt.sublabel && (
                      <div className="truncate text-[11px] text-[var(--text-muted)]">{opt.sublabel}</div>
                    )}
                  </div>
                </button>
              ))}
            </>
          )}

          {pluginOpts.length > 0 && (
            <>
              <div className="px-2.5 pt-1.5 pb-1 text-[11px] font-medium text-[var(--text-muted)]">
                {t.chat.mentionPlugins}
              </div>
              {pluginOpts.map((opt, idx) => {
                const flatIdx = assistantOpts.length + idx;
                return (
                  <button
                    key={opt.id}
                    type="button"
                    onMouseDown={(e) => {
                      e.preventDefault();
                      onSelect(opt);
                    }}
                    className={`flex w-full items-center justify-between gap-2 rounded-xl px-2.5 py-1.5 text-left text-xs transition ${
                      flatIdx === activeIndex ? 'bg-[var(--bg-hover)]' : 'hover:bg-[var(--bg-subtle)]'
                    }`}
                  >
                    <div className="flex min-w-0 items-center gap-2">
                      <div className="flex h-7 w-7 shrink-0 items-center justify-center rounded-lg bg-[var(--bg-subtle)] text-[var(--text-secondary)]">
                        <Puzzle className="h-3.5 w-3.5" />
                      </div>
                      <span className="truncate font-medium text-[var(--text-primary)]">{opt.label}</span>
                    </div>
                    {syncBadge(opt.syncStatus)}
                  </button>
                );
              })}
            </>
          )}
        </div>
      )}
    </div>
  );
}
