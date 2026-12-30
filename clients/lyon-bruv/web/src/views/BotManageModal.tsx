import { useEffect, useLayoutEffect, useRef, useState } from 'react';
import { ArrowLeft, LockKeyhole, Plug, X } from 'lucide-react';
import { toast } from 'sonner';
import type { Bot, BotProfile } from '../api/types';
import { api } from '../api/client';
import { removeBot, useAppStore } from '../state/store';
import type { Knowledge } from '../state/botKnowledge';
import { getMessages } from '../i18n';
import { BotPicker } from '../components/common/BotPicker';
import { botAppearance, type BotStyle } from '../utils/botAppearance';
import { AssistantAvatar, botDisplayName } from '../components/common/Avatar';
import { KnowledgeCard } from './KnowledgeCard';
import { DuplicateBot } from './botCreation';

const card = 'rounded-[14px] border border-white/5 bg-[#1F1F1F] px-4 py-3';
const saveButton = 'rounded-full bg-white px-4 py-1.5 text-xs font-medium text-black disabled:opacity-50';

export function BotManageModal({ bot, knowledge }: { bot: Bot; knowledge: Knowledge }) {
  const models = useAppStore(s => s.models);
  const locale = useAppStore(s => s.locale);
  const rename = useAppStore(s => s.renameBot);
  const marketplace = useAppStore(s => s.marketplaceOpen);
  const zh = locale === 'zh-CN';
  const t = getMessages(locale);
  const store = useAppStore.getState();
  const profile = bot.profile_json;
  const { shape, hueId } = botAppearance(bot);
  const [draft, setDraft] = useState<BotProfile>({});
  const base = useRef<BotProfile>({});
  function change(values: BotProfile) {
    const next = { ...draft };
    for (const [key, value] of Object.entries(values)) {
      if (!(key in next)) base.current[key] = profile?.[key];
      if (value === profile?.[key]) delete next[key];
      else next[key] = value;
    }
    setDraft(next);
  }
  const style = { shape: draft.shape ?? shape, hue_id: draft.hue_id ?? hueId } as BotStyle;
  const name = draft.display_name ?? botDisplayName(bot);
  const setName = (display_name: string) => change({ display_name });
  const description = draft.description ?? profile?.description ?? '';
  const instructions = draft.instructions ?? profile?.instructions ?? profile?.system_prompt ?? '';
  const model = draft.model ?? profile?.model ?? '';
  const effort = draft.reasoning_effort ?? profile?.reasoning_effort ?? 'medium';
  const [skills, setSkills] = useState(false);
  const [saving, setSaving] = useState(false);
  const returningFromMarket = useRef(false);
  const title = useRef<HTMLInputElement>(null);
  const canvas = useRef<HTMLElement>(null);
  const preview = { ...bot, profile_json: style };
  const close = () => store.setManageBotId(null);
  const { data, failed, busy, refresh } = knowledge;
  const connectors = [...data?.mounted.values() ?? []].filter(item => (item.kind === 'mcp' && !item.inherited) ||
    (item.kind === 'package' && (item.tools_count || item.tool_names?.length || data?.resources.get(item.id)?.preset?.kind === 'TOOL_PACK')));

  useLayoutEffect(() => {
    const previous = document.activeElement;
    canvas.current?.focus();
    return () => { if (previous instanceof HTMLElement) requestAnimationFrame(() => previous.focus({ preventScroll: true })); };
  }, []);
  useEffect(() => {
    if (marketplace) returningFromMarket.current = true;
    else if (returningFromMarket.current && !busy) {
      returningFromMarket.current = false;
      canvas.current?.focus({ preventScroll: true });
      void refresh();
    }
  }, [marketplace, busy]);
  useEffect(() => {
    if (!rename) return;
    title.current?.focus();
    title.current?.select();
    useAppStore.setState({ renameBot: false });
  }, [rename]);

  async function save(fields: BotProfile, config = false) {
    setSaving(true);
    try {
      const changes = config ? { instructions, model, reasoning_effort: effort } : fields;
      const dirty = Object.fromEntries(Object.entries(changes).filter(([key]) => key in draft));
      if (!Object.keys(dirty).length) return;
      const { bot: current, etag } = await api.botRevision(bot.bot_id);
      if (useAppStore.getState().sessionEpoch !== store.sessionEpoch) return;
      if (Object.keys(dirty).some(key => current.profile_json?.[key] !== base.current[key])) {
        store.upsertBot(current);
        toast.error(zh ? '字段已被修改，请重新打开并核对。' : 'Field changed elsewhere. Reopen to review.');
        return;
      }
      const updated = await api.patchBot(bot.bot_id, config ? dirty : { profile_json: dirty }, etag);
      if (useAppStore.getState().sessionEpoch !== store.sessionEpoch) return;
      store.upsertBot(updated);
      setDraft(prev => Object.fromEntries(Object.entries(prev).filter(([k,v]) => !(k in dirty) || draft[k] !== v)));
      toast.success(t.botManage.saved);
    } catch { toast.error(t.common.unknownError); }
    finally { setSaving(false); }
  }
  async function remove() {
    if (bot.is_primary || !window.confirm(t.botManage.deleteConfirm)) return;
    setSaving(true);
    try {
      if (await removeBot(bot)) toast.success(t.botManage.deleted);
    } catch (error) { toast.error(error instanceof Error ? error.message : t.common.unknownError); }
    finally { setSaving(false); }
  }
  const nameChanged = name.trim() !== botDisplayName(bot);
  const descriptionChanged = description.trim() !== (profile?.description || '');
  return <section ref={canvas} tabIndex={-1} inert={marketplace} aria-label={t.sidebar.manageBot}
    className="fixed inset-0 z-40 overflow-y-auto bg-[#121212] text-sm text-white outline-none md:left-[var(--sidebar-width)]"
    style={{ '--bot-accent': botAppearance(preview).accent } as React.CSSProperties}>
    <header className="sticky top-0 z-10 flex items-center gap-3 bg-[#121212] px-3 pt-safe md:hidden">
      <button aria-label={t.common.close} onClick={close}><ArrowLeft size={20} /></button><strong className="truncate">{botDisplayName(bot)}</strong>
    </header>
    <div className="relative h-[112px]" style={{ background: 'radial-gradient(ellipse at 65% 15%, #ffffff70, transparent 65%), linear-gradient(100deg, #0001, #fff3 70%, #0001), color-mix(in srgb, var(--bot-accent) 62%, white)' }}>
      <button className="absolute top-3 right-4 hidden rounded-full bg-black/80 p-2 hover:bg-black md:block" aria-label={t.common.close} onClick={close}><X size={18} /></button>
    </div>
    <div className="relative mx-auto -mt-[34px] max-w-[840px] px-4 pb-24 sm:px-6">
      <form className="px-2 [&>svg]:size-[68px] [&>svg]:drop-shadow-[0_1px_2px_black]" onSubmit={e => {
        e.preventDefault();
        if (name.trim() && !saving && !busy) void save({ ...(nameChanged && { display_name: name.trim() }), ...(descriptionChanged && { description: description.trim() }) });
      }}>
        <AssistantAvatar bot={preview} size="xl" />
        <input ref={title} required aria-label={t.createAssistant.nameLabel} value={name} onChange={e => setName(e.target.value)}
          className="block w-full rounded text-[26px] font-semibold outline-none focus:bg-white/5" />
        <input value={description} onChange={e => change({ description: e.target.value })} placeholder={zh ? '添加一句话简介' : 'Add a one-line description'}
          className="block w-full rounded py-1 text-white/75 outline-none placeholder:text-white/60 focus:bg-white/5" />
        <div className="flex items-center gap-1.5 text-white/60"><LockKeyhole size={14} />{zh ? '仅自己可见' : 'Private to you'}
          {(nameChanged || descriptionChanged) && <button disabled={saving || busy || !name.trim()} className={`${saveButton} ml-auto`}>{t.common.save}</button>}
        </div>
      </form>
      <div className="mt-4 mb-6 flex flex-wrap gap-1">
        {[t.settings.tabGeneral, zh ? '知识' : 'Knowledge'].map((label,i) => <button key={label} aria-pressed={skills === !!i}
          onClick={() => setSkills(!!i)} className="rounded-full px-2.5 py-1 text-[13px] text-white/60 hover:bg-white/5 aria-pressed:bg-white/5 aria-pressed:text-white">{label}</button>)}
        <DuplicateBot bot={bot} />
      </div>
      {failed && <button role="alert" className="mb-3 text-orange-300" onClick={refresh}>{t.common.unknownError} · {t.common.retry}</button>}
      {!data && !failed && <p role="status">{t.common.loading}</p>}
      <div hidden={skills} className="space-y-3">
        <div className="flex justify-between px-3 text-[13px]"><span className="text-white/65">{zh ? '助手的连接器' : "Bot's connectors"}</span>
          <button disabled={busy || saving} onClick={() => store.setMarketplaceOpen(true, bot.bot_id)}>{t.marketplace.title}</button>
        </div>
        {data && !failed && <div className={`${card} space-y-2 text-[13px]`}>
          {connectors.map(item => <div className="flex items-center gap-2" key={item.id}><Plug size={15} />{item.display_name}</div>)}
          {!connectors.length && <p className="flex items-center gap-2 text-white/75"><Plug className="shrink-0" size={15} />{zh ? '从账号库安装插件，挂载后此助手即可使用。' : 'Install plugins from your library to use them with this Bot.'}</p>}
        </div>}
        <details className="space-y-3">
          <summary className="cursor-pointer px-3 py-2 text-xs text-white/55">{zh ? '高级设置 · 模型与外观' : 'Advanced settings · Model & Appearance'}</summary>
          {connectors.map(item => <details key={item.id} className={card}>
            <summary className="cursor-pointer">{item.display_name}</summary>
            {item.tool_names?.map(name => <label key={name} className="flex justify-between gap-2 py-1 text-xs [overflow-wrap:anywhere]">{name}
              <input type="checkbox" disabled={busy} checked={!item.disabled_tools?.includes(name)} onChange={e => {
                const disabled = item.disabled_tools ?? [];
                void knowledge.update(item.id, { enabled: true, mode: item.mode,
                  disabled_tools: e.target.checked ? disabled.filter(tool => tool !== name) : [...disabled, name],
                }).catch(() => toast.error(t.common.unknownError));
              }} />
            </label>)}
            <button className="mt-3 text-xs" disabled={busy} onClick={() => void knowledge.update(item.id, { enabled: false }).catch(() => toast.error(t.common.unknownError))}>
              {zh ? '从助手移除' : 'Remove from Bot'}
            </button>
          </details>)}
          <details className={card}><summary className="cursor-pointer">{zh ? '外观' : 'Appearance'}</summary>
            <div className="mt-4 text-center [&_input]:hidden"><BotPicker value={style} onChange={next => change(Object.fromEntries(Object.entries(next).filter(([k,v]) => v !== style[k as keyof BotStyle])))} name={name} onNameChange={setName} />
              <button className={`${saveButton} mt-4`} disabled={saving || busy} onClick={() => save(style)}>{t.common.save}</button></div>
          </details>
          <details className={card}><summary className="cursor-pointer">{zh ? '模型与指令' : 'Model & Instructions'}</summary>
            <div className="mt-4 grid gap-3 [&_select]:rounded-lg [&_select]:bg-[#303030] [&_select]:p-2">
              <label className="flex items-center justify-between">{t.botManage.modelLabel}
                <select className="max-w-[65%]" value={model} onChange={e => change({ model: e.target.value })}>
                  <option value="">{t.chat.defaultModel}</option>
                  {models.map(m => <option key={m.id} value={m.id}>{m.display_name || m.id}</option>)}
                </select></label>
              <label className="flex items-center justify-between">{t.botManage.effortLabel}
                <select value={effort} onChange={e => change({ reasoning_effort: e.target.value })}>
                  <option value="low">{t.chat.effortLow}</option><option value="medium">{t.chat.effortMedium}</option><option value="high">{t.chat.effortHigh}</option>
                </select></label>
              <label>{t.botManage.instructionsLabel}<textarea rows={6} className="mt-2 w-full rounded-xl bg-black/20 p-3" value={instructions} onChange={e => change({ instructions: e.target.value })} /></label>
              <button className={`${saveButton} justify-self-end`} disabled={saving} onClick={() => save({}, true)}>{t.common.save}</button>
            </div>
          </details>
          {!bot.is_primary && <details className={`${card} text-red-400`}><summary className="cursor-pointer">{t.inspector.danger}</summary>
            <button disabled={saving} className="mt-3 rounded-full border border-red-400/30 px-3 py-1" onClick={remove}>{t.botManage.deleteBot}</button>
          </details>}
        </details>
      </div>
      <div hidden={!skills}>{data && <KnowledgeCard bot={bot} knowledge={knowledge} />}</div>
    </div>
  </section>;
}
