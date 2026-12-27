import { useState } from 'react';
import { BookOpen, ChevronDown, Pencil } from 'lucide-react';
import { toast } from 'sonner';
import { api } from '../api/client';
import type { Bot, BotBundleUpdate } from '../api/types';
import { botDisplayName } from '../components/common/Avatar';
import { getMessages } from '../i18n';
import { attach, type Knowledge } from '../state/botKnowledge';
import { useAppStore } from '../state/store';

const pill = 'shrink-0 rounded-full bg-white/10 px-3 py-1 text-xs hover:bg-white/15 disabled:opacity-60';

export function KnowledgeCard({ bot, knowledge }: { bot: Bot; knowledge: Knowledge }) {
  const locale = useAppStore(s => s.locale);
  const zh = locale === 'zh-CN';
  const t = getMessages(locale);
  const [menu, setMenu] = useState(false);
  const [creator, setCreator] = useState(false);
  const [valid, setValid] = useState(false);
  const [creating, setCreating] = useState(false);
  const [pending, setPending] = useState<string>();
  const [expanded, setExpanded] = useState<Record<string, boolean>>({});
  const [all, setAll] = useState<Record<string, boolean>>({});
  const { data, update, refresh } = knowledge;
  if (!data) return null;
  const { mounted, bundles, resources, own } = data;
  const busy = knowledge.busy || knowledge.failed || creating;
  const add = zh ? '添加' : 'Add';
  const mine = zh ? '我的技能' : 'Your skills';
  const layers = [
    ['personal', mine, data.personal],
    ['builtin', zh ? '内置' : 'Built-in', data.builtin],
    ['plugins', zh ? '插件' : 'Plugins', data.plugins],
  ] as const;

  async function write(id: string, patch: BotBundleUpdate) {
    try {
      await update(id, patch);
      if (id === pending) setPending(undefined);
    } catch { toast.error(t.common.unknownError); }
  }
  async function create(form: FormData) {
    const name = String(form.get('name')).trim();
    const description = '';
    const body_md = String(form.get('body')).trim();
    if (!name || !body_md || busy || pending) return;
    setCreating(true);
    try {
      const skill = await api.createSkill({ name, description, body_md });
      if (!skill.skill_id) throw new Error();
      setCreator(false);
      const id = `skill:${skill.skill_id}`;
      setPending(id);
      setExpanded(prev => ({ ...prev, personal: true }));
      try {
        await update(id, attach);
        setPending(undefined);
      } catch {
        toast.error(zh ? '已保存到账号库，挂载失败。请重试挂载。' : 'Saved to your library. Mount failed — retry mounting below.');
      }
      await refresh();
    } catch { toast.error(t.common.unknownError); }
    finally { setCreating(false); }
  }
  function row(id: string, current = false) {
    const resource = resources.get(id);
    const parent = resource?.parent;
    const child = mounted.get(id);
    const direct = child ? !child.inherited : parent && mounted.has(parent) && bundles.get(id)?.enabled === false;
    const binding = parent && !direct ? parent : id;
    const bundle = bundles.get(binding);
    const label = resource?.name || bundle?.display_name || id;
    return <div key={id} className="py-1.5">
      <div className="flex items-center gap-2">
        <BookOpen className="shrink-0 text-white/55" size={16} />
        <div className="min-w-0 flex-1"><p className="truncate text-white" title={label}>{label}</p>
          <p className="truncate text-xs text-white/55">{resource?.description || bundle?.description}</p>
          {!resource && <span className="text-xs">{zh ? '来源待确认' : 'Source unknown'}</span>}
          {parent && <small>{resources.get(parent)?.name}</small>}
        </div>
        {current ? <button disabled={busy} className={pill} onClick={() => write(binding, { enabled: false })}>
          {binding === parent ? (zh ? '移除技能包' : 'Remove package') : (zh ? '从助手移除' : 'Remove from Bot')}</button>
          : own.has(id) ? <button disabled className={pill}>✓ {zh ? '已挂载' : 'Mounted'}</button>
          : <button className={pill} disabled={busy || !bundle} onClick={() => write(binding, attach)}>{!bundle ? (zh ? '暂不可用' : 'Unavailable') : binding === parent ? (zh ? '添加技能包' : 'Add package') : add}</button>}
      </div>
    </div>;
  }
  return <>
    <div className="relative mb-2 flex items-center justify-between px-3 text-[13px]">
      <span className="text-white/65">{zh ? '技能' : 'Skills'}</span>
      <button className="flex items-center gap-1 rounded-full px-2 py-1 hover:bg-white/5" aria-expanded={menu} onClick={() => setMenu(!menu)}>{add}<ChevronDown size={14} /></button>
      {menu && <>
        <div className="fixed inset-0 z-10" onClick={() => setMenu(false)} />
        <div data-sidebar-menu className="absolute top-full right-0 z-20 w-56 rounded-xl border border-white/10 bg-[#202020] p-1 shadow-xl [&>button]:flex [&>button]:w-full [&>button]:items-center [&>button]:gap-2 [&>button]:rounded-lg [&>button]:p-2 [&>button]:hover:bg-white/10"
          onKeyDown={e => { if (e.key === 'Escape') setMenu(false); }}>
          <button autoFocus disabled={busy || !!pending} onClick={() => { setMenu(false); setValid(false); setCreator(true); }}><Pencil size={14} />{zh ? '新建技能' : 'New skill'}</button>
          <button onClick={() => { setMenu(false); setExpanded({ ...expanded, personal: true }); }}><BookOpen size={14} />{zh ? '从我的技能添加' : 'Add from your skills'}</button>
        </div>
      </>}
    </div>
    {creator && <dialog data-popover aria-label={zh ? '新建技能' : 'New skill'} ref={node => { if (node && !node.open) node.showModal(); }}
      className="m-auto w-[min(420px,94vw)] rounded-2xl bg-[#202020] p-5 text-white backdrop:bg-black/60"
      onCancel={e => { e.preventDefault(); if (!busy) setCreator(false); }}>
      <form className="grid gap-4 [&_label]:grid [&_label]:gap-2 [&_input]:rounded-lg [&_input]:bg-white/5 [&_input]:p-2"
        onInput={e => {
          const fields = new FormData(e.currentTarget);
          setValid(['name', 'body'].every(key => String(fields.get(key) ?? '').trim()));
        }}
        onSubmit={e => { e.preventDefault(); void create(new FormData(e.currentTarget)); }}>
        <h2 className="text-lg font-medium">{zh ? '新建技能' : 'New skill'}</h2>
        <label>{zh ? '名称' : 'Name'}<input autoFocus required name="name" placeholder={zh ? '每周设计摘要' : 'Weekly design digest'} /></label>
        <label>{zh ? '指令' : 'Instructions'}<textarea required name="body" rows={7} className="rounded-lg bg-white/5 p-2" placeholder={zh ? '列出助手应遵循的步骤' : 'List the steps this Bot should follow'} /></label>
        <div className="flex justify-end gap-3"><button type="button" disabled={busy} onClick={() => setCreator(false)}>{t.common.cancel}</button>
          <button className={pill} disabled={busy || !valid}>{zh ? '保存技能' : 'Save skill'}</button></div>
      </form>
    </dialog>}
    {pending && !creating && <button disabled={busy} className="mb-2 text-orange-300" onClick={() => write(pending, attach)}>
      {zh ? '技能已保存 · 重试挂载' : 'Skill saved · Retry mount'}</button>}
    <div hidden={knowledge.failed} className="divide-y divide-white/5 rounded-[14px] border border-white/5 bg-[#1F1F1F] px-3 text-[13px] text-white/65">
      <div className="py-3"><h3 className="mb-2 truncate">{botDisplayName(bot)}</h3>
        {!own.size && <p>{zh ? '暂无技能' : 'No skills yet'}</p>}
        {[...own].map(id => row(id, true))}
      </div>
      {layers.map(([key, label, items]) => <section key={key}>
        <button className="flex w-full items-center gap-2 py-2.5 hover:text-white" aria-expanded={!!expanded[key]} onClick={() => setExpanded({ ...expanded, [key]: !expanded[key] })}>
          {label} {items.length}<span className="ml-auto">{expanded[key] ? (zh ? '隐藏' : 'Hide') : (zh ? '显示' : 'Show')}</span>
        </button>
        {expanded[key] && <div className="pb-2">
          {items.slice(0, all[key] ? undefined : 8).map(item => row(item.id))}
          {items.length > 8 && <button className="w-full py-2" onClick={() => setAll({ ...all, [key]: !all[key] })}>{all[key] ? (zh ? '收起' : 'Show less') : (zh ? '显示全部' : 'Show all')}</button>}
          {!items.length && <p>{t.common.empty}</p>}
        </div>}
      </section>)}
    </div>
  </>;
}
