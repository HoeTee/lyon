import { useState, type ReactNode } from 'react';
import { ChevronRight } from 'lucide-react';

export function Disclosure({ label, children, defaultOpen = false, className, buttonClassName = '' }: {
  label: ReactNode;
  children: ReactNode;
  defaultOpen?: boolean;
  className?: string;
  buttonClassName?: string;
}) {
  const [open, setOpen] = useState(defaultOpen);
  return <div data-disclosure className={className}>
    <button type="button" aria-expanded={open} onClick={() => setOpen(value => !value)}
      className={`flex items-center gap-1 text-left ${buttonClassName}`}>
      <ChevronRight size={14} strokeWidth={1.5} className={`shrink-0 motion-safe:transition-transform ${open ? 'rotate-90' : ''}`} />
      {label}
    </button>
    <div className={open ? 'contents' : 'hidden'} hidden={!open}>{children}</div>
  </div>;
}
