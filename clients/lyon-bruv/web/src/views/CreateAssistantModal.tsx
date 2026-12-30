import type { Bot } from '../api/types';
import { SheetHeader } from './SheetHeader';
import { BotTemplatesGallery, useTemplateModal } from './BotTemplatesGallery';
import { BotPicker } from '../components/common/BotPicker';
import type { BotStyle } from '../utils/botAppearance';
import { buildBotSlug } from '../utils/botSlug';
import React, { useState } from 'react';
import { X, Loader2 } from 'lucide-react';
import { toast } from 'sonner';
import { api } from '../api/client';
import { useAppStore } from '../state/store';
import { getMessages } from '../i18n';

type Props = { select: (bot: Bot) => void };

export function CreateAssistantModal(props: Props) {
  const open = useAppStore((s) => s.createAssistantOpen);
  return open ? <CreateForm {...props} /> : null;
}

function CreateForm({ select }: Props) {
  const setOpen = useAppStore((s) => s.setCreateAssistantOpen);
  const upsertBot = useAppStore((s) => s.upsertBot);
  const owner = useAppStore(s => s.sessionEpoch);
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);

  const [style, setStyle] = useState<BotStyle>({ shape: 'blob', hue_id: 'rose' });
  const [name, setName] = useState('');
  const [busy, setBusy] = useState(false);
  const enabled = useAppStore(s => s.capabilities?.features?.bot_templates !== false);
  const { templates, setTemplates, setInstalling, close } = useTemplateModal(setOpen);

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    const display_name = name.trim();
    if (!display_name || busy) return;
    setBusy(true);
    try {
      const bot = await api.createBot({
        slug: buildBotSlug(display_name),
        profile_json: { display_name, ...style },
      });
      if (useAppStore.getState().sessionEpoch !== owner) return;
      upsertBot(bot);
      select(bot);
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
      onClick={close}
    >
      <div
        role="dialog" aria-modal="true" aria-label={templates ? t.templates.title : t.createAssistant.title}
        className={`secondary-sheet flex max-h-[90dvh] w-full flex-col overflow-hidden rounded-[18px] ring-1 ring-white/10 ${templates ? 'h-[85dvh] max-w-[1040px] bg-white dark:bg-[#202020]' : 'max-w-[475px] bg-[#202020] text-white'}`}
        onClick={(e) => e.stopPropagation()}
      >
        {templates ? <BotTemplatesGallery select={select} back={() => setTemplates(false)} onBusyChange={setInstalling} close={close} /> : <>
        <SheetHeader title={t.createAssistant.title} back={() => setOpen(false)} />
        <header className="hidden h-[52px] shrink-0 items-center justify-between border-b border-white/10 px-4 sm:flex">
          <h2 className="text-[15px] font-semibold">{t.createAssistant.title}</h2>
          <button type="button" aria-label={t.common.close} onClick={close}
            className="grid size-[35px] place-items-center rounded-full text-white/60 hover:bg-white/10">
            <X className="size-4" />
          </button>
        </header>
        <form onSubmit={handleSubmit} className="flex min-h-0 flex-1 flex-col">
          <div className="create-picker sheet-body flex-1 space-y-4 overflow-y-auto px-3 py-5">
            <BotPicker autoFocus value={style} onChange={setStyle} name={name} onNameChange={setName} />
          </div>
          <footer className="sheet-footer flex shrink-0 justify-end gap-2 border-t border-white/10 p-3 text-sm">
            {enabled && <button type="button" disabled={busy} onClick={() => setTemplates(true)} className="mr-auto px-1 text-white/60 hover:text-white">{t.templates.start}</button>}
            <button type="button" className="rounded-full bg-white/5 px-4 py-2 hover:bg-white/10" onClick={close}>{t.common.cancel}</button>
            <button type="submit" disabled={busy || !name.trim()}
              className="flex items-center justify-center gap-2 rounded-full bg-white px-4 py-2 text-sm font-medium text-black hover:bg-white/90 disabled:opacity-40">
              {busy && <Loader2 className="size-4 animate-spin" />}
              {busy ? t.createAssistant.creating : t.createAssistant.submit}
            </button>
          </footer>
        </form>
        </>}
      </div>
    </div>
  );
}
