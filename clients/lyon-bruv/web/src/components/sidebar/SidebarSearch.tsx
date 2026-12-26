import { useEffect, useLayoutEffect, useRef, useState } from 'react';
import { Search, Settings } from 'lucide-react';
import type { Bot } from '../../api/types';
import { getMessages } from '../../i18n';
import { useAppStore } from '../../state/store';
import { AssistantAvatar, botDisplayName } from '../common/Avatar';

export function SidebarSearch({ select }: { select: (bot: Bot) => void }) {
  const open = useAppStore(s => s.searchOpen);
  useEffect(() => {
    function shortcut(e: KeyboardEvent) {
      if (!(e.ctrlKey || e.metaKey) || e.key.toLowerCase() !== 'k' || e.isComposing) return;
      e.preventDefault();
      if (!document.querySelector('[aria-modal="true"], [data-sidebar-menu]')) useAppStore.setState({ searchOpen: true });
    }
    window.addEventListener('keydown', shortcut);
    return () => window.removeEventListener('keydown', shortcut);
  }, []);
  return open ? <Results select={select} /> : null;
}

function Results({ select }: { select: (bot: Bot) => void }) {
  const dialog = useRef<HTMLDialogElement>(null);
  const [query, setQuery] = useState('');
  const [index, setIndex] = useState(0);
  const locale = useAppStore(s => s.locale);
  const bots = useAppStore(s => s.bots);
  const threads = useAppStore(s => s.threads);
  const pins = useAppStore(s => s.pinnedBotIds);
  const active = useAppStore(s => s.manageBotId ?? s.selectedBotId);
  const t = getMessages(locale);
  const zh = locale === 'zh-CN';
  const state = useAppStore.getState();
  const q = query.trim().toLowerCase();
  const close = () => useAppStore.setState({ searchOpen: false });
  const matches = bots.filter(bot => {
    const last = threads[bot.main_thread_id || bot.thread_id]?.messages.at(-1);
    return !bot.hidden && [botDisplayName(bot), last?.content, bot.progress_json?.summary,
      bot.progress_json?.current_action].join(' ').toLowerCase().includes(q);
  }).sort((a,b) => Number(pins.includes(b.bot_id)) - Number(pins.includes(a.bot_id)));
  const shortcuts = [
    { label: t.settings.tabGeneral, run: () => state.setSettingsOpen(true, 'general') },
    { label: t.settings.tabAccount, run: () => state.setSettingsOpen(true, 'account') },
    { label: t.settings.tabVoice, run: () => state.setSettingsOpen(true, 'voice') },
    { label: t.settings.tabModels, run: () => state.setSettingsOpen(true, 'models') },
    { label: zh ? '用量' : 'Usage', run: () => state.setSettingsOpen(true, 'usage') },
    { label: zh ? '助手' : 'Bot', run: () => state.setSettingsOpen(true, 'bot') },
    { label: t.sidebar.needsYou, run: () => state.setNeedsYouOpen(true) },
    ...(active ? [{ label: zh ? '助手详情' : 'Bot Detail', run: () => state.setManageBotId(active) }] : []),
    { label: zh ? '权限' : 'Permissions', run: () => state.setSettingsOpen(true, 'permissions') },
    { label: zh ? '凭据库' : 'Vault', run: () => state.setSettingsOpen(true, 'vault') },
  ].filter(item => `${t.sidebar.settings} ${item.label}`.toLowerCase().includes(q));
  const rows = [...matches.map(bot => ({ label: botDisplayName(bot), run: () => select(bot) })), ...shortcuts];
  const current = Math.min(index, rows.length - 1);
  function choose(i: number) {
    if (!rows[i]) return;
    close();
    state.setMobileSidebarOpen(false);
    rows[i].run();
  }
  useLayoutEffect(() => {
    const el = dialog.current!;
    el.showModal();
    return () => el.close();
  }, []);
  useLayoutEffect(() => {
    dialog.current?.querySelector('[aria-selected="true"]')?.scrollIntoView({ block: 'nearest' });
  }, [current, query]);
  return <dialog ref={dialog} aria-label={t.common.search} onCancel={close} onClick={e => { if (e.target === e.currentTarget) close(); }}
    className="m-auto w-[94vw] max-w-[540px] overflow-hidden rounded-2xl border border-white/10 bg-[#1E1E1E] text-white shadow-2xl backdrop:bg-black/65">
    <div className="flex items-center gap-3 p-5 text-white/50"><Search size={21} />
      <input className="min-w-0 flex-1 text-lg text-white outline-none" value={query} role="combobox" aria-expanded aria-controls="search-results"
        aria-activedescendant={current >= 0 ? `result-${current}` : undefined}
        placeholder={zh ? '搜索助手、对话、设置...' : 'Search Bots, chats, settings...'}
        onChange={e => { setQuery(e.target.value); setIndex(0); }} onKeyDown={e => {
          if (e.nativeEvent.isComposing || !rows.length) return;
          if (e.key === 'Enter') choose(current);
          if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
            e.preventDefault();
            setIndex((current + (e.key === 'ArrowDown' ? 1 : -1) + rows.length) % rows.length);
          }
        }} />
    </div>
    <div role="listbox" id="search-results" className="max-h-[58dvh] overflow-y-auto px-2 pb-2">
      {!rows.length && <p className="p-4 text-sm text-white/60">{t.sidebar.noMatches}</p>}
      {rows.map(({ label }, i) => <div key={matches[i]?.bot_id ?? `setting-${label}`}>
        {(i === 0 || i === matches.length) && <h3 className="px-3 py-2 text-xs text-white/55">{matches[i] ? (zh ? '助手' : 'Bots') : t.sidebar.settings}</h3>}
        <button role="option" id={`result-${i}`} aria-selected={i === current} tabIndex={-1} onPointerMove={() => setIndex(i)} onClick={() => choose(i)}
          className="flex h-12 w-full items-center gap-3 rounded-xl px-3 text-sm aria-selected:bg-white/10 [&>svg]:size-8">
          {matches[i] ? <AssistantAvatar bot={matches[i]} /> : <span className="grid size-8 place-items-center"><Settings size={18} /></span>}
          <span className="truncate">{label}</span>
        </button>
      </div>)}
    </div>
  </dialog>;
}
