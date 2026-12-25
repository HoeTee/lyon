import { BotPicker } from '../components/common/BotPicker';
import type { BotStyle } from '../utils/botAppearance';
import { buildBotSlug } from '../utils/botSlug';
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

  const [style, setStyle] = useState<BotStyle>({ shape: 'circle', hue_id: 'rose' });
  const [name, setName] = useState('');
  const [instructions, setInstructions] = useState('');
  const [busy, setBusy] = useState(false);

  if (!open) return null;

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    const display_name = name.trim();
    if (!display_name || busy) return;
    setBusy(true);
    try {
      const bot = await api.createBot({
        slug: buildBotSlug(display_name),
        profile_json: { display_name, ...style },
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
        role="dialog" aria-modal="true" aria-label={t.createAssistant.title}
        className="relative max-h-[90dvh] w-full max-w-sm overflow-y-auto rounded-[20px] bg-[#1C1C1C] p-5 text-white ring-1 ring-white/10"
        onClick={(e) => e.stopPropagation()}
      >
        <button type="button" aria-label={t.common.close} onClick={() => setOpen(false)}
          className="absolute top-4 right-4 rounded-full p-2 text-white/60 hover:bg-white/10">
          <X className="size-4" />
        </button>
        <form onSubmit={handleSubmit} className="space-y-5">
          <BotPicker autoFocus value={style} onChange={setStyle} name={name} onNameChange={setName} />
          <details className="border-t border-white/10 pt-3 text-sm text-white/70">
            <summary className="cursor-pointer">{t.createAssistant.instructionsLabel}</summary>
            <textarea
              aria-label={t.createAssistant.instructionsLabel}
              rows={3}
              value={instructions}
              onChange={(e) => setInstructions(e.target.value)}
              placeholder={t.createAssistant.instructionsPlaceholder}
              className="mt-2 w-full rounded-xl bg-black/20 p-3 text-base text-white"
            />
          </details>
          <button type="submit" disabled={busy || !name.trim()}
            className="flex w-full items-center justify-center gap-2 rounded-full bg-white py-2.5 text-sm font-medium text-black hover:bg-white/90 disabled:opacity-40">
            {busy && <Loader2 className="size-4 animate-spin" />}
            {busy ? t.createAssistant.creating : t.createAssistant.submit}
          </button>
        </form>
      </div>
    </div>
  );
}
