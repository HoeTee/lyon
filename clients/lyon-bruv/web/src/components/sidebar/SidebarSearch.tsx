import { useRef, useState } from 'react';
import { Search, X } from 'lucide-react';
import { getMessages } from '../../i18n';
import { useAppStore } from '../../state/store';

export function SidebarSearch({ query, onChange }: { query: string; onChange: (value: string) => void }) {
  const t = getMessages(useAppStore((s) => s.locale));
  const [open, setOpen] = useState(false);
  const input = useRef<HTMLInputElement>(null);
  const button = useRef<HTMLButtonElement>(null);
  function close() {
    onChange('');
    setOpen(false);
    button.current?.focus();
  }
  return (
    <div className={`sidebar-search sand-transition ml-auto flex h-9 min-w-0 items-center rounded-full bg-[var(--bg-elevated)] ${open ? 'w-full' : 'w-9 shrink-0'}`}
      onKeyDown={(e) => { if (e.key === 'Escape') close(); }}>
      <input ref={input} value={query} onChange={(e) => onChange(e.target.value)}
        placeholder={t.sidebar.searchHint} aria-label={t.sidebar.searchHint} tabIndex={open ? 0 : -1}
        aria-hidden={!open} className={`min-w-0 flex-1 text-sm outline-none ${open ? 'pl-3' : 'invisible'}`} />
      <button ref={button} type="button" className="sidebar-icon" title={open ? t.common.close : t.common.search}
        aria-expanded={open} onClick={() => {
          if (open) return close();
          setOpen(true);
          requestAnimationFrame(() => input.current?.focus());
        }}>
        {open ? <X size={17} /> : <Search size={17} />}
      </button>
    </div>
  );
}
