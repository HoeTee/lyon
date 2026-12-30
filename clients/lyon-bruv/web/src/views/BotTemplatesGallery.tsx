import { Disclosure } from '../components/common/Disclosure';
import { useEffect, useLayoutEffect, useRef, useState, type CSSProperties } from 'react';
import { ArrowLeft, Plug, Search, X } from 'lucide-react';
import { toast } from 'sonner';
import { api } from '../api/client';
import type { Bot, BotTemplateDetail, BotTemplateSummary } from '../api/types';
import { AssistantAvatar } from '../components/common/Avatar';
import { formatMsg, getMessages } from '../i18n';
import { useAppStore } from '../state/store';
import { botAppearance } from '../utils/botAppearance';
import { useBotCreation } from './botCreation';

function useCopy() {
  return getMessages(useAppStore(s => s.locale));
}

function Portrait({ item, size }: { item: BotTemplateSummary; size: 'role' | 'preview' | 'hero' }) {
  const bot = { bot_id: item.id, slug: item.slug, is_primary: false,
    profile_json: { shape: item.avatar_shape, hue_id: item.avatar_color } };
  const appearance = botAppearance(bot);
  const avatarFill = /^#[\da-f]{6}$/i.test(item.avatar_color ?? '') ? item.avatar_color! : appearance.avatarFill;
  const tint = item.accent_tint || `color-mix(in srgb, ${avatarFill} 22%, white)`;
  return <span className={`template-stage stage-${size}`} style={{ '--tint': tint, '--ink': avatarFill, '--delay': `${appearance.blinkDelay}ms` } as CSSProperties}>
    <AssistantAvatar bot={bot} size={size} />
  </span>;
}

function Context({ item, preview = false }: { item: BotTemplateDetail; preview?: boolean }) {
  const t = useCopy().templates;
  const memories = item.seed_memories ?? [];
  return <>
    {preview && <strong>{t.instructions}</strong>}
    <p className="whitespace-pre-wrap">{item.instructions}</p>
    <Disclosure defaultOpen={preview} className="mt-4" label={<>{t.memories} · {memories.length}</>}>
      <ul className="list-disc space-y-1 pl-5">{memories.map((note, i) => <li key={i}>{note}</li>)}</ul>
    </Disclosure>
    <small>{t.privacy}</small>
  </>;
}

function Preview({ item, cancel, select, onBusyChange }: Pick<Props, 'select' | 'onBusyChange'> & { item: BotTemplateDetail; cancel: () => void }) {
  const messages = useCopy();
  const t = messages.templates;
  const [name, setName] = useState(item.display_name);
  const [enabled, setEnabled] = useState(false);
  const [failed, setFailed] = useState(false);
  const display_name = name.trim();
  const key = JSON.stringify([item.id, display_name, enabled]);
  const { busy, run } = useBotCreation(key, select);
  useLayoutEffect(() => {
    onBusyChange?.(busy);
    return () => onBusyChange?.(false);
  }, [busy, onBusyChange]);
  function submit() {
    if (busy || !display_name) return;
    setFailed(false);
    return run(request_id => api.installBotTemplate(item.id, { request_id, display_name, enable_routines: enabled }),
      messages.createAssistant.created, () => setFailed(true));
  }
  return <div className="absolute inset-0 z-20 grid grid-rows-1 place-items-center bg-black/40 p-3" onClick={() => !busy && cancel()}>
    <form role="dialog" aria-modal="true" aria-label={t.confirm} className="template-preview" onClick={e => e.stopPropagation()}
      onSubmit={e => { e.preventDefault(); void submit(); }}>
      <div className="space-y-4 overflow-y-auto p-6">
        <h2>{t.confirm}</h2>
        <div className="flex items-center gap-4">
          <Portrait item={item} size="preview" />
          <label className="min-w-0 flex-1 text-xs">{t.name}
            <input autoFocus required disabled={busy} value={name} onChange={e => setName(e.target.value)} />
          </label>
        </div>
        <p>{item.description}</p>
        {item.guardrails_note && <small>{item.guardrails_note}</small>}
        <Disclosure label={t.review}><Context item={item} preview /></Disclosure>
        {!!item.routines?.length && <label className="block">
          <span className="flex items-center justify-between font-medium">{t.enable} · {item.routines.length}
            <input type="checkbox" role="switch" checked={enabled} disabled={busy} onChange={e => setEnabled(e.target.checked)} />
          </span>
          <small>{item.routines.map(r => r.name).join(' · ')}</small>
          <small>{t.paused}</small>
        </label>}
        {failed && <p role="alert">{messages.common.unknownError}</p>}
      </div>
      <footer className="flex justify-end gap-2 px-6 py-4">
        <button type="button" className="tpl-pill" data-template-back disabled={busy} onClick={cancel}>{messages.common.cancel}</button>
        <button className="tpl-pill primary" disabled={busy || !name.trim()}>{busy ? messages.createAssistant.creating : t.confirm}</button>
      </footer>
    </form>
  </div>;
}

function Detail({ item, category, add }: { item: BotTemplateDetail; category: string; add: () => void }) {
  const messages = useCopy();
  const t = messages.templates;
  const { playbooks = [], routines = [], required_apps = [] } = item;
  async function copy() {
    try {
      await navigator.clipboard.writeText([item.display_name, item.author, item.description, item.guardrails_note].filter(Boolean).join('\n'));
      toast.success(t.copied);
    } catch { toast.error(messages.chat.copyFailed); }
  }
  return <article className="template-detail sheet-body overflow-y-auto">
    <div className="template-hero">
      <div>
        <h1>{item.display_name}</h1>
        <span className="mt-2 inline-block rounded-full bg-[var(--bg-subtle)] px-3 py-1 text-xs">{formatMsg(t.by, { author: item.author })}</span>
        <p className="mt-5">{item.description}</p>
        {item.guardrails_note && <small>{item.guardrails_note}</small>}
        <div className="mt-6 flex flex-wrap gap-2">
          <button className="tpl-pill primary" onClick={add}>{t.install}</button>
          <button className="tpl-pill" onClick={copy}>{t.copy}</button>
        </div>
      </div>
      <Portrait item={item} size="hero" />
    </div>
    <dl>{[[t.maker, item.author], [t.category, category], [t.books, playbooks.length], [t.jobs, routines.length], [t.apps, required_apps.length]].map(([label, value]) =>
      <div key={label}><dt>{label}</dt><dd>{value}</dd></div>)}</dl>
    <section><h3>{t.knows}</h3><div><Context item={item} /></div></section>
    {!!playbooks.length && <section><h3>{t.runs}</h3><div>{playbooks.map((book, i) =>
      <div key={i}><strong>{book.name}</strong><p>{book.instructions}</p></div>)}</div></section>}
    {!!routines.length && <section><h3>{t.automatic}</h3><div><small>{t.paused}</small>{routines.map((job, i) =>
      <div key={i}><strong>{job.name}</strong><small>{[job.cron, job.timezone].filter(Boolean).join(' · ')}</small><p>{job.prompt}</p></div>)}</div></section>}
    {!!required_apps.length && <section><h3>{t.uses}</h3><div className="flex flex-wrap gap-2">{required_apps.map(app =>
      <span className="tpl-pill" key={app}>{app}</span>)}</div></section>}
  </article>;
}

type Catalog = Awaited<ReturnType<typeof api.listBotTemplates>>;
function matchesCategory(item: BotTemplateSummary, category: string) {
  if (!category || category === 'all') return true;
  if (category === 'featured') return Boolean(item.featured);
  if (category === 'lyon_team') {
    return item.category === category || item.author_badge === 'official' || item.author.toLowerCase().includes('lyon');
  }
  return item.category === category;
}

export function useTemplateModal(setOpen: (open: boolean) => void) {
  const enabled = useAppStore(s => s.capabilities?.features?.bot_templates !== false);
  const [templates, setTemplates] = useState(false);
  const [installing, setInstalling] = useState(false);
  useEffect(() => { if (!enabled) setTemplates(false); }, [enabled]);
  function close() { if (!installing) setOpen(false); }
  return { templates: enabled && templates, setTemplates, setInstalling, close };
}

type Props = { onBusyChange?: (busy: boolean) => void; back: () => void; close: () => void; select?: (bot: Bot) => void };

export function BotTemplatesGallery({ back, close, select, onBusyChange }: Props) {
  const { templates: t, common, createAssistant } = useCopy();
  const [catalog, setCatalog] = useState<Catalog>();
  const [failed, setFailed] = useState(false);
  const [retry, setRetry] = useState(0);
  const [category, setCategory] = useState('all');
  const [query, setQuery] = useState('');
  const [detail, setDetail] = useState<BotTemplateDetail>();
  const [preview, setPreview] = useState<BotTemplateDetail>();
  const [loading, setLoading] = useState(false);
  const trigger = useRef<HTMLElement | null>(null);
  const backButton = useRef<HTMLButtonElement>(null);
  useEffect(() => {
    let active = true;
    setFailed(false);
    api.listBotTemplates().then(data => { if (active) setCatalog(data); }, () => { if (active) setFailed(true); });
    return () => { active = false; };
  }, [retry]);
  useEffect(() => {
    if (detail && !preview) backButton.current?.focus({ preventScroll: true });
  }, [detail, preview]);
  const categories = new Map<string, string>([['all', t.all], ['lyon_team', t.team]]);
  const available = catalog?.categories ?? [];
  for (const [key, text] of Object.entries(t.categories)) {
    const match = available.find(c => c.id.toLowerCase() === key || c.label.toLowerCase() === key);
    categories.set(match?.id ?? key, text);
  }
  for (const { id, label } of available) {
    if (!categories.has(id) && !/^(all|from lyon team)$/i.test(label)) categories.set(id, label);
  }
  const label = categories.get(category)!;
  const q = query.trim().toLowerCase();
  const items = (catalog?.templates ?? []).filter(item =>
    matchesCategory(item, category) &&
    [item.display_name, item.author, item.description, item.category, ...item.teams ?? []].join(' ').toLowerCase().includes(q));
  const featured = category === 'all' && !q ? items.filter(item => item.featured).slice(0, 4) : [];
  async function open(item: BotTemplateSummary, direct: boolean) {
    if (loading) return;
    trigger.current = document.activeElement as HTMLElement;
    setLoading(true);
    try {
      const result = await api.getBotTemplate(item.id);
      if (direct) setPreview(result);
      else setDetail(result);
    } catch { toast.error(common.unknownError); }
    finally { setLoading(false); }
  }
  function restore() {
    requestAnimationFrame(() => trigger.current?.focus({ preventScroll: true }));
  }
  function entry(item: BotTemplateSummary, showcase: boolean) {
    return <article className={showcase ? 'template-feature' : 'template-row'} key={item.id}>
      <Portrait item={item} size={showcase ? 'preview' : 'role'} />
      <div className="min-w-0">
        <button className="template-name" onClick={() => open(item, false)}>{item.display_name}</button>
        <small>{formatMsg(t.by, { author: item.author })}</small>
        {!showcase && <><p className="mt-2 line-clamp-2" title={item.description}>{item.description}</p>
          {!!item.required_apps?.length && <small className="mt-2"><Plug size={13} className="mr-1 inline" />{item.required_apps.join(' · ')}</small>}</>}
      </div>
      <button className="tpl-pill relative" onClick={() => open(item, true)}>{t.add}</button>
    </article>;
  }
  return <div className="templates relative flex min-h-0 flex-1 flex-col">
    <div inert={!!preview} className="flex min-h-0 flex-1 flex-col">
      <header className="flex items-center gap-2">
        {detail ? <button ref={backButton} data-template-back={!preview || undefined} className="tpl-pill" onClick={() => { setDetail(undefined); restore(); }}>
          <ArrowLeft size={15} />{t.back}</button> : <><h2>{t.title}</h2>
          <button data-template-back={!preview || undefined} className="tpl-pill ml-auto" onClick={back}><ArrowLeft size={15} />{select ? createAssistant.title : t.apps}</button></>}
        <button className={`rounded-full p-2 hover:bg-[var(--bg-hover)] ${detail ? 'ml-auto' : ''}`} aria-label={common.close} onClick={close}><X size={18} /></button>
      </header>
      <div hidden={!!detail} className="template-catalog sheet-body overflow-y-auto" aria-busy={loading}>
        <label className="template-search"><Search size={17} /><input type="search" value={query} aria-label={t.search}
          placeholder={category === 'all' ? t.search : formatMsg(t.searchIn, { category: label })} onChange={e => setQuery(e.target.value)} /></label>
        <nav className="my-4 flex gap-1 overflow-x-auto pb-1">{Array.from(categories, ([id, text]) =>
          <button className="tpl-pill" key={id} aria-pressed={category === id} onClick={() => setCategory(id)}>{text}</button>)}</nav>
        {failed ? <button role="alert" onClick={() => setRetry(n => n + 1)}>{common.unknownError} · {common.retry}</button>
          : !catalog || loading ? <p role="status" className={loading ? 'absolute top-5 left-1/2' : ''}>{common.loading}</p> : null}
        {!!featured.length && <section aria-label={t.featured} className="template-showcase">{featured.map(item => entry(item, true))}</section>}
        {!!items.length && <section><h3>{category === 'all' ? t.list : label}</h3>
          <div className="template-list">{items.map(item => entry(item, false))}</div></section>}
        {catalog && !items.length && <div className="space-y-4 py-20 text-center">
          <p>{q ? formatMsg(t.empty, { q: query.trim() }) : t.none}</p>
          <button className="tpl-pill" onClick={() => q ? setQuery('') : setCategory('all')}>{q ? t.clear : t.all}</button>
        </div>}
      </div>
      {detail && <Detail item={detail} category={categories.get(detail.category) ?? detail.category} add={() => setPreview(detail)} />}
    </div>
    {preview && <Preview onBusyChange={onBusyChange} item={preview} select={select} cancel={() => { setPreview(undefined); if (!detail) restore(); }} />}
  </div>;
}
