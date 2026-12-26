import { ArrowLeft } from 'lucide-react';
import { getMessages } from '../i18n';
import { useAppStore } from '../state/store';

export function SheetHeader({ title, back, label, disabled }: {
  title: string; back: () => void; label?: string; disabled?: boolean;
}) {
  const t = getMessages(useAppStore(s => s.locale));
  return (
    <header className="sticky top-0 z-10 grid h-[52px] shrink-0 grid-cols-[1fr_auto_1fr] items-center border-b border-current/10 bg-inherit px-2 sm:hidden">
      <button type="button" aria-label={label || t.common.close} onClick={back} disabled={disabled}
        className="flex h-11 min-w-11 items-center gap-1 justify-self-start px-2 text-sm">
        <ArrowLeft size={18} />{label}
      </button>
      <h2 className="max-w-[58vw] truncate text-base font-semibold">{title}</h2>
    </header>
  );
}
