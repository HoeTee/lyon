import { AssistantAvatar } from '../components/common/Avatar';
import { botAppearance } from '../utils/botAppearance';
import React, { useState } from 'react';
import { X, Loader2 } from 'lucide-react';
import { toast } from 'sonner';
import { api } from '../api/client';
import { useAppStore } from '../state/store';
import { getMessages } from '../i18n';

export function CreateAssistantModal() {
  const open = useAppStore((s) => s.createAssistantOpen);
  const setOpen = useAppStore((s) => s.setCreateAssistantOpen);
  const upsertBot = useAppStore((s) => s.upsertBot);
  const selectBot = useAppStore((s) => s.selectBot);
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);

  const [name, setName] = useState('');
  const [instructions, setInstructions] = useState('');
  const [busy, setBusy] = useState(false);

  if (!open) return null;

  const preview = { slug: name.trim().toLowerCase(), is_primary: false };
  const appearance = botAppearance(preview);
  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    const cleaned = name
      .trim()
      .replace(/[^a-zA-Z0-9._-]/g, '-')
      .toLowerCase();
    if (!cleaned) return;
    setBusy(true);
    try {
      const bot = await api.createBot({
        slug: cleaned,
        instructions: instructions.trim() || undefined,
      });
      upsertBot(bot);
      selectBot(bot.bot_id);
      setName('');
      setInstructions('');
      setOpen(false);
      toast.success(t.createAssistant.created);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
    } finally {
      setBusy(false);
    }
  };

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center bg-black/45 p-4 backdrop-blur-xs"
      onClick={() => setOpen(false)}
    >
      <div
        className="max-h-[90vh] w-full max-w-md overflow-y-auto rounded-[20px] bg-white ring-1 ring-black/10 dark:bg-[#1C1C1C] dark:ring-white/[0.08] p-6"
        onClick={(e) => e.stopPropagation()}
      >
        <div className="flex items-start justify-between gap-3">
          <div>
            <h2 className="text-base font-semibold text-[var(--text-primary)]">{t.createAssistant.title}</h2>
            <p className="mt-0.5 text-xs text-[var(--text-secondary)]">{t.createAssistant.subtitle}</p>
          </div>
          <button
            type="button"
            onClick={() => setOpen(false)}
            className="rounded-xl p-1.5 text-[var(--text-muted)] hover:bg-[var(--bg-subtle)]"
          >
            <X className="h-4 w-4" />
          </button>
        </div>

        <div className="mt-4 flex flex-col items-center gap-2">
          <AssistantAvatar bot={preview} size="xl" />
          {name.trim() && (
            <span
              className="max-w-full truncate rounded-full px-4 py-1.5 text-sm text-white"
              style={{ backgroundColor: appearance.userBubbleBg }}
            >
              {name.trim()}
            </span>
          )}
        </div>
        <form onSubmit={handleSubmit} className="mt-5 space-y-3.5">
          <div className="space-y-1">
            <label className="block text-xs font-medium text-[var(--text-primary)]">
              {t.createAssistant.nameLabel}
            </label>
            <input
              type="text"
              required
              value={name}
              onChange={(e) => setName(e.target.value)}
              placeholder={t.createAssistant.namePlaceholder}
              className="w-full rounded-2xl border border-[var(--border-hairline)] bg-[var(--bg-canvas)] px-3.5 py-2 text-xs text-[var(--text-primary)] outline-none focus:border-amber-500"
            />
          </div>

          <div className="space-y-1">
            <label className="block text-xs font-medium text-[var(--text-primary)]">
              {t.createAssistant.instructionsLabel}
            </label>
            <textarea
              rows={3}
              value={instructions}
              onChange={(e) => setInstructions(e.target.value)}
              placeholder={t.createAssistant.instructionsPlaceholder}
              className="w-full rounded-2xl border border-[var(--border-hairline)] bg-[var(--bg-canvas)] p-3 text-xs text-[var(--text-primary)] outline-none focus:border-amber-500"
            />
          </div>

          <div className="flex justify-end gap-2 pt-2">
            <button
              type="button"
              onClick={() => setOpen(false)}
              className="rounded-xl border border-[var(--border-hairline)] px-4 py-2 text-xs font-medium text-[var(--text-secondary)] hover:bg-[var(--bg-subtle)]"
            >
              {t.common.cancel}
            </button>
            <button
              type="submit"
              disabled={busy || !name.trim()}
              className="inline-flex items-center gap-1.5 rounded-xl bg-[var(--accent)] px-4 py-2 text-xs font-medium text-[var(--accent-fg)] transition hover:opacity-90 disabled:opacity-40"
            >
              {busy && <Loader2 className="h-3.5 w-3.5 animate-spin" />}
              <span>{busy ? t.createAssistant.creating : t.createAssistant.submit}</span>
            </button>
          </div>
        </form>
      </div>
    </div>
  );
}
