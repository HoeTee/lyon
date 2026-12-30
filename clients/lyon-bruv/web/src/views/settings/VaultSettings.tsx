import { usePopover } from '../../components/common/usePopover';
import { useEffect, useState } from 'react';
import { ChevronDown, Search } from 'lucide-react';
import { api } from '../../api/client';
import { vaultItems } from './settingsHelpers';

export function VaultSettings({ zh, add }: { zh: boolean; add: (tab: 'models' | 'voice') => void }) {
  const menu = usePopover();
  const [items, setItems] = useState<ReturnType<typeof vaultItems> | null>();
  const [category, setCategory] = useState('All');
  const [query, setQuery] = useState('');
  useEffect(() => {
    let active = true;
    void Promise.all([api.listProviders(), api.listSpeechProviders(), api.listMcpServers()])
      .then(([models, speech, mcp]) => {
        if (active) setItems(vaultItems(models, speech.providers ?? [], mcp));
      })
      .catch(() => {
        if (active) setItems(null);
      });
    return () => {
      active = false;
    };
  }, []);
  const categories = {
    All: zh ? '全部' : 'All',
    Models: zh ? '模型' : 'Models',
    Speech: zh ? '语音' : 'Speech',
    MCP: 'MCP',
  };
  const filtered = items?.filter(
    (item) =>
      (category === 'All' || category === item.category) &&
      `${item.name} ${categories[item.category]} ${item.hint}`.toLowerCase().includes(query.trim().toLowerCase()),
  );
  return (
    <>
      <div className="mb-4 flex flex-wrap items-center gap-2">
        <div className="flex flex-wrap">
          {Object.entries(categories).map(([key, label]) => (
            <button key={key} aria-pressed={key === category} onClick={() => setCategory(key)}>
              {label} {items && (key === 'All' ? items.length : items.filter((i) => i.category === key).length)}
            </button>
          ))}
        </div>
        <label className="relative min-w-32 flex-1">
          <Search size={14} className="absolute top-2.5 left-3" />
          <input
            type="search"
            className="w-full rounded-full! pl-8!"
            placeholder={zh ? '搜索凭据库' : 'Search Vault'}
            value={query}
            onChange={(e) => setQuery(e.target.value)}
          />
        </label>
        <div ref={menu.ref} className="relative">
          <button type="button" aria-expanded={menu.open} onClick={() => menu.setOpen(!menu.open)}
            className="flex cursor-pointer items-center gap-1 rounded-full bg-white px-3 py-2 text-xs text-black shadow-sm ring-1 ring-black/10">
            {zh ? '添加项目' : 'Add item'} <ChevronDown size={14} />
          </button>
          {menu.open && <div data-popover className="absolute right-0 z-10 mt-1 grid w-36 gap-1 rounded-xl bg-[var(--bg-surface)] p-2 shadow-xl">
            <button onClick={() => add('models')}>{categories.Models}</button>
            <button onClick={() => add('voice')}>{categories.Speech}</button>
          </div>}
        </div>
      </div>
      <div className="settings-card">
        {items === undefined ? (
          <p role="status" className="p-4">
            {zh ? '加载中…' : 'Loading…'}
          </p>
        ) : items === null ? (
          <p role="alert" className="p-4">
            {zh ? '无法加载凭据' : 'Could not load credentials.'}
          </p>
        ) : filtered?.length ? (
          filtered.map((item) => (
            <div key={item.id} className="settings-line">
              <span>
                {item.name}
                <small className="block text-[var(--text-muted)]">{categories[item.category]}</small>
              </span>
              <code>{item.hint}</code>
            </div>
          ))
        ) : (
          <p className="p-4 text-[var(--text-muted)]">
            {items.length
              ? zh
                ? '无匹配项目'
                : 'No matching items.'
              : zh
                ? '暂无凭据，可通过“添加项目”配置服务。'
                : 'Nothing saved yet. Choose Add item to set up a provider.'}
          </p>
        )}
      </div>
    </>
  );
}
