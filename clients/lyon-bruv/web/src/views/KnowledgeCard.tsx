import { useEffect, useState } from 'react';
import { BookOpen, ChevronDown, Pencil } from 'lucide-react';
import { toast } from 'sonner';
import { api } from '../api/client';
import type { Bot, BotBundleUpdate, UserMemory } from '../api/types';
import { botDisplayName } from '../components/common/Avatar';
import { getMessages } from '../i18n';
import { attach, classifyKnowledge, type Knowledge } from '../state/botKnowledge';
import { useAppStore } from '../state/store';

const pill = 'shrink-0 rounded-full bg-white/10 px-3 py-1 text-xs hover:bg-white/15 disabled:opacity-60';
const panel = 'divide-y divide-white/5 rounded-[14px] border border-white/5 bg-[#1F1F1F] px-3 text-[13px] text-white/65';
const heading = 'mb-2 flex min-h-7 items-center justify-between px-3 text-[13px] text-white/65';
function LoadState({ failed, retry }: { failed: boolean; retry: () => void }) {
  const locale = useAppStore(s => s.locale);
  const t = getMessages(locale).common;
  return failed ? <p role="alert" className="py-3 text-orange-300">
    {locale === 'zh-CN' ? '加载失败' : 'Could not load'} · <button onClick={retry}>{t.retry}</button>
  </p> : <p role="status" className="py-3 text-white/50">{t.loading}</p>;
}

const empty = classifyKnowledge({ skills: [], servers: [], presets: [], packages: [] }, '');

function Rules({ botId }: { botId: string }) {
  const locale = useAppStore(s => s.locale);
  const zh = locale === 'zh-CN';
  const t = getMessages(locale).common;
  const [rules, setRules] = useState<UserMemory[]>();
  const [failed, setFailed] = useState(false);
  const [attempt, setAttempt] = useState(0);
  const [draft, setDraft] = useState<Pick<UserMemory, 'key' | 'content'> & { memory_id?: string; revision?: number }>();
  const [saving, setSaving] = useState(false);
  useEffect(() => {
    let current = true;
    setFailed(false);
    api.listMemories({ scope: 'BOT', botId }).then(list => {
      if (current) setRules(list.filter(m => m.scope === 'BOT' && m.bot_id === botId && m.kind !== 'FACT'));
    }).catch(() => { if (current) setFailed(true); });
    return () => { current = false; };
  }, [botId, attempt]);

  async function write(removeId?: string) {
    if (saving || !rules) return;
    setSaving(true);
    try {
      if (removeId) {
        await api.deleteMemory(removeId);
        setRules(rules.filter(m => m.memory_id !== removeId));
      } else if (draft) {
        const fields = { key: draft.key.trim(), content: draft.content.trim(), kind: 'RULE' as const };
        if (!fields.key || !fields.content) return;
        const saved = draft.memory_id
          ? await api.updateMemory(draft.memory_id, { ...fields, expectedRevision: draft.revision })
          : await api.createMemory({ ...fields, scope: 'BOT', botId });
        setRules([saved, ...rules.filter(m => m.memory_id !== saved.memory_id)]);
        setDraft(undefined);
      }
    } catch { toast.error(t.unknownError); }
    finally { setSaving(false); }
  }
  return <section className="mt-5">
    <div className={heading}><h3>{zh ? '规则' : 'Rules'}</h3>
      <button className={pill} disabled={!rules || !!draft || saving} onClick={() => setDraft({ key: '', content: '' })}>{zh ? '添加规则' : 'Add Rule'}</button>
    </div>
    <div className={panel} aria-busy={!rules && !failed}>
      {draft && <form className="grid gap-2 py-3 [&_input]:rounded-lg [&_input]:bg-white/5 [&_input]:p-2" onSubmit={e => { e.preventDefault(); void write(); }}>
        <input autoFocus required disabled={saving} placeholder={zh ? '规则名称' : 'Rule name'} value={draft.key} onChange={e => setDraft({ ...draft, key: e.target.value })} />
        <textarea required disabled={saving} className="rounded-lg bg-white/5 p-2" placeholder={zh ? '规则内容' : 'Rule content'} value={draft.content} onChange={e => setDraft({ ...draft, content: e.target.value })} />
        <div className="flex justify-end gap-3"><button type="button" disabled={saving} onClick={() => setDraft(undefined)}>{t.cancel}</button>
          <button className={pill} disabled={saving || !draft.key.trim() || !draft.content.trim()}>{t.save}</button></div>
      </form>}
      {!rules ? <LoadState failed={failed} retry={() => setAttempt(n => n + 1)} />
        : !draft && !rules.length && <p className="py-3">{zh ? '暂无规则' : 'No rules yet'}</p>}
      {rules?.map(rule => rule.memory_id !== draft?.memory_id && <article key={rule.memory_id} className="flex items-center gap-3 py-3">
        <div className="min-w-0 flex-1 [overflow-wrap:anywhere]"><h4 className="text-white">{rule.key}</h4><p className="whitespace-pre-wrap">{rule.content}</p></div>
        <button disabled={saving || !!draft} onClick={() => setDraft(rule)}>{zh ? '编辑' : 'Edit'}</button>
        <button disabled={saving || !!draft} onClick={() => write(rule.memory_id)}>{zh ? '删除' : 'Delete'}</button>
      </article>)}
    </div>
  </section>;
}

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
  const { data = empty, update, refresh } = knowledge;
  const { mounted, bundles, resources, own } = data;
  const references = [...mounted.values()].filter(item => item.kind === 'reference' || item.kind === 'document');
  const busy = !knowledge.data || knowledge.busy || knowledge.failed || creating;
  const loadState = (!knowledge.data || knowledge.busy || knowledge.failed) &&
    <LoadState failed={knowledge.failed} retry={refresh} />;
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
    <section>
    <div className={`relative ${heading}`}>
      <h3>{zh ? '技能' : 'Skills'}</h3>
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
    <div className={panel}>
      {loadState || <>
      <div className="py-3"><h3 className="mb-2 truncate">{botDisplayName(bot)}</h3>
        {!own.size && <p>{zh ? '暂无技能' : 'No skills yet'}</p>}
        {[...own].map(id => row(id, true))}
      </div>
      {layers.map(([key, label, items]) => <div data-skill-group key={key}>
        <button className="flex w-full items-center gap-2 py-2.5 hover:text-white" aria-expanded={!!expanded[key]} onClick={() => setExpanded({ ...expanded, [key]: !expanded[key] })}>
          {label} {items.length}<span className="ml-auto">{expanded[key] ? (zh ? '隐藏' : 'Hide') : (zh ? '显示' : 'Show')}</span>
        </button>
        {expanded[key] && <div className="pb-2">
          {items.slice(0, all[key] ? undefined : 8).map(item => row(item.id))}
          {items.length > 8 && <button className="w-full py-2" onClick={() => setAll({ ...all, [key]: !all[key] })}>{all[key] ? (zh ? '收起' : 'Show less') : (zh ? '显示全部' : 'Show all')}</button>}
          {!items.length && <p>{t.common.empty}</p>}
        </div>}
      </div>)}
      </>}
    </div>
    </section>
    <section className="mt-5">
      <h3 className={heading}>{zh ? '参考资料' : 'References'}</h3>
      <div className={panel}>{loadState || (references.length ? references.map(item => <p key={item.id} className="truncate py-3">{item.display_name || item.id}</p>)
        : <p className="py-3">{zh ? '暂无参考资料' : 'No references yet'}</p>)}</div>
    </section>
    <Rules key={bot.bot_id} botId={bot.bot_id} />
  </>;
}
