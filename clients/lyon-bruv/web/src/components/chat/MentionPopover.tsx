import { useLayoutEffect, useRef } from 'react';
import { useFloating, offset, shift, autoUpdate } from '@floating-ui/react-dom';
import { Puzzle } from 'lucide-react';
import type { Bot } from '../../api/types';
import { useAppStore } from '../../state/store';
import { getMessages } from '../../i18n';
import { botDisplayName } from '../common/Avatar';
import { Blob } from './mentions';

export interface MentionOption {
  id: string;
  kind: 'Bot' | 'Plugin' | 'Connect';
  insertText: string;
  label: string;
  bot?: Bot;
}

export function MentionPopover({ anchorEl, currentId, query, open, activeIndex, onSelect, onOptionsChange }: {
  anchorEl: HTMLElement | null;
  currentId: string;
  query: string;
  open: boolean;
  activeIndex: number;
  onSelect: (opt: MentionOption) => void;
  onOptionsChange: (opts: MentionOption[]) => void;
}) {
  const bots = useAppStore(s => s.bots);
  const packages = useAppStore(s => s.packages);
  const t = getMessages(useAppStore(s => s.locale));
  const active = useRef<HTMLButtonElement>(null);
  const { refs, floatingStyles } = useFloating({
    placement: 'top-start', strategy: 'fixed',
    middleware: [offset({ mainAxis: 3, crossAxis: -16 }), shift({ padding: 12 })],
    whileElementsMounted: autoUpdate,
  });
  useLayoutEffect(() => { refs.setReference(anchorEl); }, [anchorEl, refs]);
  useLayoutEffect(() => { active.current?.scrollIntoView?.({ block: 'nearest' }); }, [activeIndex, query]);
  const q = query.toLowerCase();
  const options: MentionOption[] = [];
  if (open) {
    for (const bot of bots) {
      if (bot.bot_id === currentId || bot.hidden || !bot.slug || bot.lifecycle_status !== 'ACTIVE') continue;
      const label = botDisplayName(bot);
      if (label.toLowerCase().includes(q) || bot.slug.toLowerCase().includes(q)) {
        options.push({ id: `bot:${bot.bot_id}`, kind: 'Bot', label, bot, insertText: `@${bot.slug} ` });
      }
    }
    for (const pkg of packages) {
      const label = pkg.display_name || pkg.package_id;
      if (label.toLowerCase().includes(q) || pkg.package_id.toLowerCase().includes(q)) {
        options.push({ id: `pkg:${pkg.package_id}`, kind: /^(connector|connect)$/i.test(pkg.kind) ? 'Connect' : 'Plugin', label, insertText: `@${pkg.package_id} ` });
      }
    }
  }
  useLayoutEffect(() => onOptionsChange(options));
  if (!open) return null;
  return <div ref={refs.setFloating} style={floatingStyles} role="listbox"
    className="z-50 max-h-[302px] w-[min(338px,calc(100vw-24px))] overflow-y-auto rounded-[15px] border border-[#343434] bg-[#202020] p-1.5 text-[13.5px] text-[#eee] shadow-xl">
    {!options.length && <p className="p-2 text-[#999]">{t.chat.mentionEmpty}</p>}
    {options.map((opt, index) => <button key={opt.id} type="button" role="option" aria-selected={activeIndex === index}
      ref={activeIndex === index ? active : undefined} onMouseDown={e => e.preventDefault()} onClick={() => onSelect(opt)}
      className="flex h-7 w-full items-center gap-1.5 rounded-lg px-2 text-left hover:bg-[#303030] aria-selected:bg-[#303030]">
      {opt.bot ? <Blob bot={opt.bot} /> : <Puzzle size={15} />}
      <span className="flex-1 truncate">{opt.label}</span><span className="text-[#999]">{opt.kind}</span>
    </button>)}
  </div>;
}
