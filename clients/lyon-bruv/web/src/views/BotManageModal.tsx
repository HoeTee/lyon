import { SheetHeader } from './SheetHeader';
import { useDialogExit } from './useDialogExit';
import { useEffect, useState } from 'react';
import { X, Loader2, Trash2, Check } from 'lucide-react';
import { toast } from 'sonner';
import type { BotBundles, BotBundleUpdate } from '../api/types';
import { api } from '../api/client';
import { useAppStore } from '../state/store';
import { getMessages } from '../i18n';
import { BotPicker } from '../components/common/BotPicker';
import { BOT_HUES, botAppearance, type BotStyle } from '../utils/botAppearance';
import { AssistantAvatar, botDisplayName } from '../components/common/Avatar';

export function BotManageModal() {
  const manageBotId = useAppStore((s) => s.manageBotId);
  const setManageBotId = useAppStore((s) => s.setManageBotId);
  const bots = useAppStore((s) => s.bots);
  const setBots = useAppStore((s) => s.setBots);
  const upsertBot = useAppStore((s) => s.upsertBot);
  const models = useAppStore((s) => s.models);
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);

  const visibleId = useDialogExit(manageBotId);
  const bot = bots.find((b) => b.bot_id === visibleId) || null;

  const tabs = [
    ['appearance', locale === 'zh-CN' ? '基础与外观' : 'Appearance'],
    ['model', locale === 'zh-CN' ? '指令与模型' : 'Instructions & model'],
    ['skills', locale === 'zh-CN' ? '扩展能力' : 'Capabilities'],
  ] as const;
  const [tab, setTab] = useState<typeof tabs[number][0]>('appearance');
  useEffect(() => { if (manageBotId) setTab('appearance'); }, [manageBotId]);
  const [name, setName] = useState('');
  const [style, setStyle] = useState<BotStyle>({ shape: 'circle', hue_id: 'rose' });
  const [instructions, setInstructions] = useState('');
  const [model, setModel] = useState('');
  const [effort, setEffort] = useState<'low' | 'medium' | 'high'>('medium');
  const [saving, setSaving] = useState(false);
  const [deleting, setDeleting] = useState(false);

  useEffect(() => {
    if (!bot || !manageBotId) return;
    const { shape, hueId } = botAppearance(bot);
    setName(botDisplayName(bot));
    setStyle({ shape, hue_id: hueId });
    setInstructions(
      (typeof bot.profile_json?.instructions === 'string' && bot.profile_json.instructions) ||
        (typeof bot.profile_json?.system_prompt === 'string' && bot.profile_json.system_prompt) ||
        '',
    );
    setModel(typeof bot.profile_json?.model === 'string' ? bot.profile_json.model : '');
    const rawEffort = bot.profile_json?.reasoning_effort;
    setEffort(rawEffort === 'low' || rawEffort === 'high' ? rawEffort : 'medium');
  }, [visibleId, manageBotId, bot?.bot_id]);

  if (!bot) return null;

  const handleSave = async () => {
    setSaving(true);
    try {
      const updated = await api.patchBot(bot.bot_id, {
        profile_json: { ...bot.profile_json, display_name: name.trim(), ...style },
        instructions,
        model: model || undefined,
        reasoning_effort: effort,
      });
      upsertBot(updated);
      toast.success(t.botManage.saved);
      setManageBotId(null);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
    } finally {
      setSaving(false);
    }
  };

  const handleDelete = async () => {
    if (bot.is_primary) return;
    if (!window.confirm(t.botManage.deleteConfirm)) return;
    setDeleting(true);
    try {
      await api.deleteBot(bot.bot_id);
      setBots(useAppStore.getState().bots.filter((b) => b.bot_id !== bot.bot_id));
      setManageBotId(null);
      toast.success(t.botManage.deleted);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
    } finally {
      setDeleting(false);
    }
  };

  return (
    <div
      inert={!manageBotId}
      className="grok-backdrop fixed inset-0 z-50 flex items-center justify-center bg-black/45 p-4 backdrop-blur-xs"
      onClick={() => setManageBotId(null)}
    >
      <div
        role="dialog" aria-modal="true" aria-label={t.inspector.identity}
        className="grok-dialog secondary-sheet flex h-[min(740px,88dvh)] w-full max-w-lg flex-col overflow-hidden rounded-[20px] bg-white shadow-2xl ring-1 ring-black/10 dark:bg-[#181818] dark:ring-white/10"
        onClick={(e) => e.stopPropagation()}
      >
        <SheetHeader title={name.trim() || t.inspector.identity} back={() => setManageBotId(null)} />
        <div className="relative hidden h-24 shrink-0 sm:block"
          style={{ background: `linear-gradient(115deg, ${BOT_HUES[style.hue_id][1]}75, ${BOT_HUES[style.hue_id][0]}20)` }}>
          <div className="absolute -bottom-8 left-5 rounded-full bg-white p-1 dark:bg-[#181818]">
            <AssistantAvatar bot={{ ...bot, profile_json: style }} size="xl" switchKey={`${style.shape}-${style.hue_id}`} />
          </div>
          <button type="button" aria-label={t.common.close} onClick={() => setManageBotId(null)}
            className="absolute top-3 right-3 rounded-full bg-[var(--bg-subtle)] p-2 transition-colors hover:bg-[var(--bg-hover)]">
            <X size={16} />
          </button>
        </div>
        <h2 className="hidden truncate sm:block px-5 pt-2 pl-[104px] text-base font-semibold">{name.trim() || t.inspector.identity}</h2>
        <div className="mx-4 mt-4 flex shrink-0 gap-1 rounded-2xl bg-[var(--bg-subtle)] p-1">
          {tabs.map(([id, label]) => (
            <button key={id} type="button" aria-pressed={tab === id} onClick={() => setTab(id)}
              className="flex-1 rounded-xl px-1 py-2 text-xs font-medium text-[var(--text-secondary)] transition-colors hover:bg-[var(--bg-hover)] aria-pressed:bg-[var(--bg-pane)] aria-pressed:text-[var(--text-primary)]">
              {label}
            </button>
          ))}
        </div>
        <div key={tab} className="sheet-body flex-1 space-y-5 overflow-y-auto p-5">
          {tab === 'appearance' && (
            <div className="space-y-5 sm:[&>div:first-child>svg]:hidden">
              <BotPicker value={style} onChange={setStyle} name={name} onNameChange={setName} />
              {!bot.is_primary && (
                <section className="flex items-center justify-between rounded-xl border border-rose-500/25 p-3">
                  <h3 className="text-xs font-medium text-rose-500">{t.inspector.danger}</h3>
                  <button
                    type="button"
                    disabled={deleting}
                    onClick={handleDelete}
                    className="inline-flex items-center gap-1.5 rounded-xl px-3 py-1.5 text-xs text-rose-400 hover:bg-[var(--bg-hover)] disabled:opacity-40"
                  >
                    {deleting ? (
                      <Loader2 className="h-3.5 w-3.5 animate-spin" />
                    ) : (
                      <Trash2 className="h-3.5 w-3.5" />
                    )}
                    <span>{t.botManage.deleteBot}</span>
                  </button>
                </section>
              )}
            </div>
          )}
          {tab === 'model' && (
            <>
              {/* Instructions */}
              <div className="space-y-1.5">
                <label className="block text-xs font-medium text-[var(--text-secondary)]">
                  {t.botManage.instructionsLabel}
                </label>
                <textarea
                  rows={5}
                  value={instructions}
                  onChange={(e) => setInstructions(e.target.value)}
                  placeholder={t.drawer.overview.rolePlaceholder}
                  className="w-full rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] p-3 text-xs leading-relaxed text-[var(--text-primary)] outline-none focus:border-[var(--border-strong)]"
                />
              </div>

              <section className="space-y-3 border-t border-[var(--border-hairline)] pt-4">
                <h3 className="text-sm font-semibold">
                  {t.botManage.modelLabel} · {t.botManage.effortLabel}
                </h3>
                {models.length > 0 && (
                  <div className="space-y-1.5">
                    <label className="block text-xs font-medium text-[var(--text-secondary)]">
                      {t.botManage.modelLabel}
                    </label>
                    <div className="grid max-h-36 gap-1 overflow-y-auto rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] p-1.5">
                      <button
                        type="button"
                        onClick={() => setModel('')}
                        className="flex items-center justify-between rounded-lg px-2.5 py-1.5 text-left text-xs text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
                      >
                        <span>{t.chat.defaultModel}</span>
                        {!model && <Check className="h-3.5 w-3.5 text-[var(--accent-blue)]" />}
                      </button>
                      {models.map((m) => (
                        <button
                          key={m.id}
                          type="button"
                          onClick={() => setModel(m.id)}
                          className="flex items-center justify-between rounded-lg px-2.5 py-1.5 text-left text-xs text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
                        >
                          <span className="truncate">{m.display_name || m.id}</span>
                          {model === m.id && <Check className="h-3.5 w-3.5 text-[var(--accent-blue)]" />}
                        </button>
                      ))}
                    </div>
                  </div>
                )}

                {/* Effort */}
                <div className="space-y-1.5">
                  <label className="block text-xs font-medium text-[var(--text-secondary)]">
                    {t.botManage.effortLabel}
                  </label>
                  <div className="grid grid-cols-3 gap-1.5">
                    {(
                      [
                        ['low', t.chat.effortLow],
                        ['medium', t.chat.effortMedium],
                        ['high', t.chat.effortHigh],
                      ] as const
                    ).map(([lvl, label]) => (
                      <button
                        key={lvl}
                        type="button"
                        onClick={() => setEffort(lvl)}
                        className={`rounded-xl border py-2 text-xs font-medium transition ${
                          effort === lvl
                            ? 'border-[var(--border-strong)] bg-[var(--bg-active)] text-[var(--text-primary)]'
                            : 'border-[var(--border-hairline)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                        }`}
                      >
                        {label}
                      </button>
                    ))}
                  </div>
                </div>
              </section>
            </>
          )}
          {tab === 'skills' && <BundlePanel key={bot.bot_id} botId={bot.bot_id} />}
        </div>

        <div className="sheet-footer flex shrink-0 items-center justify-end gap-2 border-t border-[var(--border-hairline)] px-5 py-3.5">
          <div className="flex items-center gap-2">
            <button
              type="button"
              onClick={() => setManageBotId(null)}
              className="rounded-xl border border-[var(--border-hairline)] px-3.5 py-1.5 text-xs text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]"
            >
              {tab === 'skills' ? t.common.close : t.common.cancel}
            </button>
            <button
              type="button"
              hidden={tab === 'skills'}
              disabled={saving || !name.trim()}
              onClick={handleSave}
              className="inline-flex items-center gap-1.5 rounded-xl bg-[var(--accent)] px-4 py-1.5 text-xs font-medium text-[var(--accent-fg)] hover:opacity-90 disabled:opacity-40"
            >
              {saving && <Loader2 className="h-3.5 w-3.5 animate-spin" />}
              <span>{saving ? t.common.saving : t.common.save}</span>
            </button>
          </div>
        </div>
      </div>
    </div>
  );
}

function BundlePanel({ botId }: { botId: string }) {
  const locale = useAppStore(s => s.locale);
  const zh = locale === 'zh-CN';
  const t = getMessages(locale);
  const [data, setData] = useState<BotBundles>();
  const [busy, setBusy] = useState(false);
  const [failed, setFailed] = useState(false);
  useEffect(() => {
    let live = true;
    api.getBotBundles(botId).then(result => {
      if (!live) return;
      if (result.bot_id === botId) setData(result);
      else setFailed(true);
    }).catch(() => { if (live) setFailed(true); });
    return () => { live = false; };
  }, [botId]);

  async function update(id: string, patch: BotBundleUpdate) {
    setBusy(true);
    try {
      const result = await api.setBotBundle(botId, id, patch);
      if (result.bot_id !== botId) throw new Error();
      setData(result);
    } catch {
      toast.error(t.common.unknownError);
    } finally {
      setBusy(false);
    }
  }

  if (!data) return <p role="status">{failed ? t.common.unknownError : t.common.loading}</p>;
  return <div className="space-y-5 text-sm [overflow-wrap:anywhere]">
    <p className="text-[var(--text-secondary)]">{zh ? '每个 DSH Bundle 都是独立隔离的模块。这里的挂载和开关只影响当前助手。' : 'Each DSH Bundle runs in isolation. Changes here affect only this Bot.'}</p>
    {(['mounted', 'available'] as const).map(group => {
      const mounted = group === 'mounted';
      return <section key={group}>
        <h3 className="mb-2 font-medium">{mounted ? (zh ? '本助手已挂载' : 'Mounted on this Bot') : (zh ? '可从账号池添加' : 'Available in your account')}</h3>
        <div className="settings-card">
          {!data[group].length && <p className="p-4 text-xs text-[var(--text-muted)]">{mounted ? (zh ? '此助手尚未挂载任何 Bundle' : 'No bundles mounted on this Bot yet') : (zh ? '暂无可添加的扩展' : 'No more bundles available')}</p>}
          {data[group].map(bundle => {
            const disabled = bundle.disabled_tools ?? [];
            const remove = () => update(bundle.id, { enabled: false });
            return <div className="space-y-2 p-4" key={bundle.id}>
              <div className="flex flex-wrap items-center gap-2">
                <strong className="min-w-0 flex-1 font-medium">{bundle.display_name || bundle.id}</strong>
                {mounted && <button role="switch" aria-checked={bundle.enabled} aria-label={bundle.display_name} disabled={busy} onClick={remove}
                  className="flex h-6 w-10 items-center justify-end rounded-full bg-blue-500 p-1 disabled:opacity-50"><span className="size-4 rounded-full bg-white" /></button>}
                <button disabled={busy} className="rounded-lg border border-current/10 px-3 py-1 text-xs hover:bg-[var(--bg-hover)] disabled:opacity-50"
                  onClick={mounted ? remove : () => update(bundle.id, { enabled: true, mode: 'ATTACHED' })}>
                  {mounted ? (zh ? '卸载' : 'Unmount') : (zh ? '添加' : 'Add')}
                </button>
              </div>
              <div className="flex flex-wrap items-center gap-2 text-xs text-[var(--text-secondary)]">
                {bundle.isolated && <span className="rounded-full bg-emerald-500/10 px-2 py-0.5 text-emerald-600 dark:text-emerald-300">{zh ? '独立隔离' : 'Isolated'}</span>}
                <span className="rounded-full bg-[var(--bg-hover)] px-2 py-0.5">{{ package: 'Package', skill: 'Skill', mcp: 'MCP' }[bundle.kind]}</span>
                {bundle.tools_count} {zh ? '个工具' : 'tools'}
              </div>
              <p className="text-xs text-[var(--text-secondary)]">{bundle.description}</p>
              {mounted && !!bundle.tool_names?.length && <details className="text-xs">
                <summary className="cursor-pointer">{zh ? '管理工具' : 'Manage tools'}</summary>
                {bundle.tool_names.map(name => <label key={name} className="mt-2 flex items-center justify-between gap-2">{name}
                  <input type="checkbox" className="accent-blue-500" checked={!disabled.includes(name)} disabled={busy}
                    onChange={e => update(bundle.id, { enabled: true, mode: bundle.mode,
                      disabled_tools: e.target.checked ? disabled.filter(item => item !== name) : [...disabled, name] })} />
                </label>)}
              </details>}
            </div>;
          })}
        </div>
      </section>;
    })}
    <button className="text-blue-500" onClick={() => {
      const store = useAppStore.getState();
      store.setManageBotId(null);
      store.setMarketplaceOpen(true);
    }}>{zh ? '前往应用市场安装扩展 →' : 'Install bundles in Marketplace →'}</button>
  </div>;
}
