import { signOut } from '../state/logout';
import { SheetHeader } from './SheetHeader';
import { useDialogExit } from './useDialogExit';
import { useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore } from 'react';
import {
  X,
  Settings, BarChart3, Bot, Shield, KeyRound,
  Cpu,
  Mic,

  User,
  ChevronRight,
  Check,
  Trash2,
  Plus,
  Loader2,

  ShieldCheck,
} from 'lucide-react';
import { toast } from 'sonner';
import { VoiceSettings } from './VoiceSettings';
import { applyUiScale, resetUiScale, getUiScale, subscribeUiScale, stepUiScale, formatUiScalePercent } from '../utils/uiScale';
import { api } from '../api/client';
import type { LLMProvider, ProviderPreset, UserWebhook } from '../api/types';
import { accentPresets, useAppStore, type SettingsTab } from '../state/store';
import { formatMsg, getMessages } from '../i18n';


import { UsageSettings } from './settings/UsageSettings';
import { BotSettings } from './settings/BotSettings';
import { PermissionsSettings } from './settings/PermissionsSettings';
import { VaultSettings } from './settings/VaultSettings';
import { MicrophonePicker, PreferenceSwitch, usePreferences } from './settings/Preferences';
import { PointSettings } from './settings/PointSettings';

function SettingsRow({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <section className="settings-card">
      <h3 className="settings-line font-medium">{label}</h3>
      <div className="min-w-0 space-y-3 px-4 py-3">{children}</div>
    </section>
  );
}

export function SettingsModal() {
  const open = useAppStore((s) => s.settingsOpen);
  const setOpen = useAppStore((s) => s.setSettingsOpen);
  const requireCtrl = useAppStore((s) => s.requireCtrlEnter);
  const theme = useAppStore((s) => s.theme);
  const setTheme = useAppStore((s) => s.setTheme);
  const locale = useAppStore((s) => s.locale);
  const { accentMode, languagePref, spellCheck, saving, save } = usePreferences();
  const user = useAppStore((s) => s.user);
  const models = useAppStore((s) => s.models);
  const setModels = useAppStore((s) => s.setModels);

  const t = getMessages(locale);

  const zh = locale === 'zh-CN';
  const initialTab = useAppStore((s) => s.settingsInitialTab);
  const detail = useAppStore(s => s.settingsDetail);
  const [tab, setTab] = useState<SettingsTab>('general');
  const providerForm = useRef<HTMLDivElement>(null);
  const [sticky, setSticky] = useState(false);
  const [addSpeech, setAddSpeech] = useState(false);
  const webhooksRef = useRef<HTMLDivElement>(null);
  const jump = initialTab === 'webhooks' || initialTab === 'notifications';
  useLayoutEffect(() => {
    if (!open) return;
    setTab(jump ? 'general' : initialTab || 'general');
    setAddSpeech(false);
  }, [open, initialTab, jump]);
  useLayoutEffect(() => {
    setSticky(false);
    if (open && jump && tab === 'general') webhooksRef.current?.scrollIntoView({ block: 'start' });
  }, [open, jump, tab]);
  const [providers, setProviders] = useState<LLMProvider[]>([]);
  const [presets, setPresets] = useState<ProviderPreset[]>([]);
  const [webhooks, setWebhooks] = useState<UserWebhook[]>([]);
  const [showAddProvider, setShowAddProvider] = useState(false);
  useLayoutEffect(() => {
    if (showAddProvider && tab === 'models') providerForm.current?.scrollIntoView({ block: 'nearest' });
  }, [showAddProvider, tab, models.length]);

  // Provider form
  const [editingProvider, setEditingProvider] = useState<LLMProvider>();
  const probeVersion = useRef(0);
  const [provName, setProvName] = useState('');
  const [provPreset, setProvPreset] = useState('custom');
  const [provUrl, setProvUrl] = useState('');
  const keyInput = useRef<HTMLInputElement>(null);
  const openAI = presets.find((p) => p.id === 'openai');
  const [provModels, setProvModels] = useState('');
  const [probing, setProbing] = useState(false);
  const [savingProv, setSavingProv] = useState(false);

  // Webhook form
  const [editingHook, setEditingHook] = useState<UserWebhook>();
  const [whChannel, setWhChannel] = useState('');
  const [whUrl, setWhUrl] = useState('');
  const webhookSecret = useRef<HTMLInputElement>(null);
  const [savingWh, setSavingWh] = useState(false);

  const [loadFailed, setLoadFailed] = useState(false);
  const refreshModelsAndProviders = async () => {
    const [mList, pList, prList] = await Promise.all([
      api.listModels().catch(() => null),
      api.listProviders().catch(() => null),
      api.listProviderPresets().catch(() => null),
    ]);
    setLoadFailed(!mList || !pList || !prList);
    if (mList) setModels(mList);
    if (pList) setProviders(pList);
    if (prList) setPresets(prList);
  };

  useEffect(() => {
    if (!open) return;
    setLoadFailed(false);
    if (tab === 'models') {
      void refreshModelsAndProviders();
    } else if (tab === 'account') {
      let active = true;
      void api.getMe().then(me => { if (active) useAppStore.getState().setAuthState(me); }).catch(() => { if (active) setLoadFailed(true); });
      return () => { active = false; };
    } else if (tab === 'general') {
      let active = true;
      void api
        .listWebhooks()
        .then(list => { if (active) setWebhooks(list); })
        .catch(() => { if (active) setLoadFailed(true); });
      return () => { active = false; };
    }
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open, tab]);

  const visible = useDialogExit(open);
  if (!visible) return null;

  const handleSetDefaultModel = async (modelId: string) => {
    try {
      await api.setDefaultModel(modelId);
      const updated = await api.listModels();
      setModels(updated);
      toast.success(t.settings.defaultUpdated);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
    }
  };

  const handleApplyPreset = (preset: ProviderPreset) => {
    if (keyInput.current) keyInput.current.value = '';
    setProvPreset(preset.id);
    setProvName(preset.name);
    setProvUrl(preset.base_url);
    probeVersion.current++;
    setEditingProvider(undefined);
    setProvModels((preset.default_models ?? []).join(', '));
  };

  const handleProbe = async () => {
    if (!provUrl.trim()) return;
    const version = ++probeVersion.current;
    setProbing(true);
    try {
      const firstModel = provModels
        .split(',')
        .map((s) => s.trim())
        .find(Boolean);
      const res = await api.probeProvider({
        base_url: provUrl.trim(),
        api_key: keyInput.current?.value.trim() || undefined,
        test_model: firstModel,
      });
      if (version !== probeVersion.current) return;
      if (res.ok) {
        const discovered = res.discovered_models || [];
        if (discovered.length > 0 && !provModels.trim()) {
          setProvModels(discovered.slice(0, 6).join(', '));
        }
        toast.success(
          formatMsg(t.settings.probeOk, {
            ms: res.latency_ms ?? 0,
            count: discovered.length,
          }),
        );
      } else {
        toast.error(res.error || t.common.unknownError);
      }
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
    } finally {
      setProbing(false);
    }
  };

  const handleSaveProvider = async () => {
    if (!provName.trim() || !provUrl.trim()) return;
    setSavingProv(true);
    try {
      const modelIds = provModels
        .split(',')
        .map((s) => s.trim())
        .filter(Boolean);
      await api.upsertProvider({
        provider_id: editingProvider?.provider_id,
        set_default_model: editingProvider ? models.find(m => m.is_default && m.id.startsWith(`${editingProvider.slug}/`))?.id : undefined,
        name: provName.trim(),
        preset: provPreset,
        base_url: provUrl.trim(),
        api_key: keyInput.current?.value.trim() || undefined,
        model_ids: modelIds,
      });
      setEditingProvider(undefined);
      setProvName('');
      setProvUrl('');
      setProvPreset('custom');
      setProvModels('');
      setShowAddProvider(false);
      await refreshModelsAndProviders();
      toast.success(t.settings.providerSaved);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
    } finally {
      setSavingProv(false);
    }
  };

  const handleDeleteProvider = async (providerId: string) => {
    try {
      await api.deleteProvider(providerId);
      await refreshModelsAndProviders();
      toast.success(t.settings.providerDeleted);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
    }
  };

  function editHook(hook?: UserWebhook) {
    setEditingHook(hook);
    setWhChannel(hook?.channel ?? '');
    setWhUrl(hook?.url ?? '');
    if (webhookSecret.current) webhookSecret.current.value = '';
  }

  async function mutateHook(action: 'save' | 'toggle' | 'delete', hook = editingHook) {
    if (savingWh || (action === 'save' && (!whChannel.trim() || !whUrl.trim()))) return;
    setSavingWh(true);
    try {
      if (action === 'delete' && hook) await api.deleteWebhook(hook.webhook_id);
      else if (action === 'toggle' && hook) await api.upsertWebhook({ webhook_id: hook.webhook_id,
        channel: hook.channel, url: hook.url, enabled: !hook.enabled });
      else await api.upsertWebhook({ webhook_id: hook?.webhook_id, channel: whChannel.trim(), url: whUrl.trim(),
        secret: webhookSecret.current?.value.trim() || undefined, enabled: hook?.enabled ?? true });
      if (action === 'save' || hook?.webhook_id === editingHook?.webhook_id) editHook();
      setWebhooks(await api.listWebhooks());
      toast.success(t.settings.webhookSaved);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
    } finally { setSavingWh(false); }
  }

  const navItems: Array<{ id: SettingsTab; label: string; Icon: typeof Settings }> = [
    { id: 'general', label: t.settings.tabGeneral, Icon: Settings },
    { id: 'account', label: t.settings.tabAccount, Icon: User },
    { id: 'voice', label: t.settings.tabVoice, Icon: Mic },
    { id: 'models', label: t.settings.tabModels, Icon: Cpu },
    { id: 'usage', label: zh ? '用量' : 'Usage', Icon: BarChart3 },
    { id: 'bot', label: zh ? '助手' : 'Bot', Icon: Bot },
    { id: 'permissions', label: zh ? '权限' : 'Permissions', Icon: Shield },
    { id: 'vault', label: zh ? '凭据库' : 'Vault', Icon: KeyRound },
  ];
  const accentNames = { blue: zh ? '蓝色' : 'Blue', purple: zh ? '紫色' : 'Purple', green: zh ? '绿色' : 'Green', orange: zh ? '橙色' : 'Orange', pink: zh ? '粉色' : 'Pink' };
  const title = navItems.find(item => item.id === tab)!.label;

  return (
    <div
      inert={!open}
      className="grok-backdrop fixed inset-0 z-50 flex items-center justify-center bg-black/45 p-3 backdrop-blur-xs sm:p-5"
      onClick={() => setOpen(false)}
    >
      <div
        role="dialog" aria-modal="true" aria-label={t.settings.title}
        className="grok-dialog secondary-sheet relative flex h-[min(700px,86dvh)] w-full max-w-[920px] flex-col overflow-hidden rounded-[18px] bg-white shadow-2xl ring-1 ring-black/10 dark:bg-[#141414] dark:ring-white/10 sm:flex-row"
        onClick={e => e.stopPropagation()}
      >
        <SheetHeader title={detail ? navItems.find(item => item.id === tab)!.label : t.settings.title}
          label={detail ? t.settings.title : undefined} back={() => detail ? useAppStore.setState({ settingsDetail: false }) : setOpen(false)} />
        <nav className={`sheet-body w-full shrink-0 overflow-y-auto border-r border-black/[0.06] bg-black/[0.02] p-3 dark:border-white/[0.06] dark:bg-[#151515] sm:block sm:w-[24%] ${detail ? 'hidden' : 'flex-1 sm:flex-none'}`}>
          {navItems.map(({ id, label, Icon }) => (
            <button type="button" key={id} aria-pressed={tab === id} onClick={() => { setAddSpeech(false); setTab(id); useAppStore.setState({ settingsDetail: true, settingsInitialTab: id }); }}
              className="mb-1 flex min-h-12 w-full items-center gap-3 rounded-lg px-3 text-left text-[14px] hover:bg-black/5 dark:hover:bg-white/5 sm:min-h-9 sm:aria-pressed:bg-black/[0.06] dark:sm:aria-pressed:bg-white/[0.08]">
              <Icon size={16} />{label}<ChevronRight size={16} className="ml-auto opacity-50 sm:hidden" />
            </button>
          ))}
        </nav>
        <button type="button" aria-label={t.common.close} onClick={() => setOpen(false)}
          className="absolute z-20 top-2 right-3 hidden rounded-lg p-1.5 text-[var(--text-muted)] hover:bg-[var(--bg-hover)] sm:block"><X size={18} /></button>
        <div key={tab} onScroll={e => setSticky((e.currentTarget.querySelector('h2')?.getBoundingClientRect().bottom ?? Infinity) <= e.currentTarget.getBoundingClientRect().top)} className={`settings-pane sheet-body min-w-0 flex-1 overflow-y-auto px-4 py-5 [overflow-wrap:anywhere] sm:block sm:px-8 sm:py-6 ${detail ? '' : 'hidden'}`}>
          {sticky && <div className="absolute inset-x-0 top-0 left-[24%] z-[15] hidden bg-white py-3 text-center text-sm font-medium shadow-sm sm:block dark:bg-[#141414]">{title}</div>}
          <h2 className="mb-6 hidden px-4 text-[20px] font-semibold sm:block">{title}</h2>
          <div>
            {loadFailed && <p role="alert" className="mb-4 text-sm text-orange-500">{t.common.unknownError}</p>}
            {tab === 'usage' && <UsageSettings zh={zh} />}
            {tab === 'bot' && <BotSettings zh={zh} />}
            {tab === 'permissions' && <PermissionsSettings zh={zh} />}
            {tab === 'vault' && <VaultSettings zh={zh} add={target => {
              setShowAddProvider(target === 'models');
              setAddSpeech(target === 'voice');
              setTab(target);
            }} />}
            {tab === 'general' && (
              <div className="space-y-6">
                <section>
                  <h3 className="mb-2 px-4 text-[12.5px] text-[var(--text-muted)]">{locale === 'zh-CN' ? '外观' : 'Appearance'}</h3>
                  <div className="settings-card">
                    <label className="settings-line">{t.settings.themeLabel}
                      <select value={theme} onChange={e => setTheme(e.target.value as typeof theme)}>
                        <option value="system">{locale === 'zh-CN' ? '跟随系统' : 'Follow system'}</option>
                        <option value="dark">{t.sidebar.themeDark}</option>
                        <option value="light">{t.sidebar.themeLight}</option>
                      </select>
                    </label>
                    <label className="settings-line">{zh ? '强调色' : 'Accent'}
                      <select value={accentMode} disabled={saving} onChange={e => save({ accent: e.target.value })}>
                        <option value="bot_color">{zh ? '助手颜色' : 'Bot color'}</option>
                        {Object.entries(accentPresets).map(([name, hex]) => <option key={hex} value={hex}>{accentNames[name as keyof typeof accentNames]}</option>)}
                        {accentMode !== 'bot_color' && !Object.values(accentPresets).includes(accentMode) && <option value={accentMode}>{accentMode}</option>}
                      </select>
                    </label>
                    <label className="settings-line">{t.settings.languageLabel}
                      <select value={languagePref} disabled={saving} onChange={e => save({ language: e.target.value as typeof languagePref })}>
                        <option value="auto">{zh ? '跟随系统' : 'Follow system'}</option>
                        <option value="zh-CN">简体中文</option><option value="en-US">English</option>
                      </select>
                    </label>
                    <ScaleRow zh={zh} />
                  </div>
                </section>
                <section>
                  <h3 className="mb-2 px-4 text-[12.5px] text-[var(--text-muted)]">{zh ? '输入' : 'Input'}</h3>
                  <div className="settings-card">
                    <PreferenceSwitch label={zh ? '输入时检查拼写' : 'Check spelling while typing'} checked={spellCheck} disabled={saving} toggle={() => save({ spell_check: !spellCheck })} />
                    <PreferenceSwitch label={<>{zh ? '发送消息使用' : 'Send message with'} <kbd>Ctrl</kbd> <kbd>Enter</kbd></>} checked={requireCtrl} toggle={() => useAppStore.getState().setRequireCtrlEnter(!requireCtrl)} />
                    <MicrophonePicker zh={zh} />
                  </div>
                </section>
                <PointSettings zh={zh} />
              </div>
            )}

            {tab === 'models' && (
              <div className="space-y-5">
                {/* Models List */}
                <SettingsRow label={t.settings.modelsTitle}>
                  {models.length === 0 ? (
                    <p className="text-xs text-[var(--text-muted)]">{t.common.empty}</p>
                  ) : (
                    <div className="divide-y divide-[var(--border-hairline)] rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)]">
                      {models.map((m) => (
                        <div key={m.id} className="settings-line">
                          <div className="min-w-0">
                            <div className="truncate text-xs font-medium text-[var(--text-primary)]">
                              {m.display_name || m.id}
                            </div>
                            <div className="truncate text-[11px] text-[var(--text-muted)]">
                              {m.provider_name || m.provider}
                            </div>
                          </div>
                          {m.is_default ? (
                            <span className="inline-flex shrink-0 items-center gap-1 rounded-full bg-[var(--accent-blue-soft)] px-2 py-0.5 text-[10px] font-medium text-[var(--accent-blue)]">
                              <Check className="h-3 w-3" />
                              {t.settings.defaultBadge}
                            </span>
                          ) : (
                            <button
                              type="button"
                              onClick={() => handleSetDefaultModel(m.id)}
                              className="shrink-0 rounded-lg border border-[var(--border-hairline)] px-2 py-1 text-[11px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
                            >
                              {t.settings.setDefault}
                            </button>
                          )}
                        </div>
                      ))}
                    </div>
                  )}
                </SettingsRow>

                {/* Providers */}
                <SettingsRow label={t.settings.providersTitle}>
                  <p className="text-sm leading-relaxed text-[var(--text-secondary)]">
                    {locale === 'zh-CN'
                      ? '在服务端保存 OpenAI、火山引擎方舟（豆包）或自定义 OpenAI 兼容中转服务后，即可用于聊天。请在语音设置中单独配置语音服务。'
                      : 'Save OpenAI, Volcengine Ark (Doubao), or a custom OpenAI-compatible relay on the server for chat. Configure speech services separately in Speech.'}
                  </p>
                  <div className="flex items-center justify-between">
                    <div>
                      <p className="mt-0.5 flex items-center gap-1 text-[11px] text-[var(--text-muted)]">
                        <ShieldCheck className="h-3 w-3 shrink-0" />
                        <span>{t.settings.providersHint}</span>
                      </p>
                    </div>
                    <button
                      type="button"
                      onClick={() => setShowAddProvider((v) => !v)}
                      className="inline-flex shrink-0 items-center gap-1 rounded-lg border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-2.5 py-1.5 text-xs font-medium text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
                    >
                      <Plus className="h-3.5 w-3.5" />
                      <span>{t.settings.addProvider}</span>
                    </button>
                  </div>

                  {openAI && (
                    <button
                      type="button"
                      onClick={() => {
                        setShowAddProvider(true);
                        handleApplyPreset(openAI);
                      }}
                      className="inline-flex items-center gap-2 bg-[var(--bot-accent-soft)] text-left text-xs font-medium text-[var(--text-primary)] hover:brightness-110"
                    >
                      <Mic size={16} />
                      {t.inspector.preset}
                    </button>
                  )}
                  {showAddProvider && (
                    <div ref={providerForm} className="settings-card space-y-2.5 p-4">
                      {presets.length > 0 && (
                        <div className="flex flex-wrap gap-1.5">
                          {presets.map((pr) => (
                            <button
                              key={pr.id}
                              type="button"
                              aria-pressed={provPreset === pr.id}
                              onClick={() => handleApplyPreset(pr)}
                              className={`rounded-lg border px-2 py-1 text-[11px] transition ${
                                provPreset === pr.id
                                  ? 'border-transparent bg-[var(--accent)] text-[var(--accent-fg)]'
                                  : 'border-[var(--border-hairline)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                              }`}
                            >
                              {pr.name}
                            </button>
                          ))}
                        </div>
                      )}

                      <input
                        type="text"
                        value={provName}
                        onChange={(e) => setProvName(e.target.value)}
                        placeholder={t.settings.providerName}
                        className="w-full rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-canvas)] px-3 py-2 text-xs text-[var(--text-primary)] outline-none focus:border-[var(--border-strong)]"
                      />
                      <input
                        type="url"
                        value={provUrl}
                        onChange={(e) => { probeVersion.current++; setProvUrl(e.target.value); }}
                        placeholder={t.settings.providerUrl}
                        className="w-full rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-canvas)] px-3 py-2 text-xs text-[var(--text-primary)] outline-none focus:border-[var(--border-strong)]"
                      />
                      <input
                        type="password"
                        ref={keyInput}
                        autoComplete="off"
                        placeholder={t.settings.providerKey}
                        className="w-full rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-canvas)] px-3 py-2 text-xs text-[var(--text-primary)] outline-none focus:border-[var(--border-strong)]"
                      />
                      <input
                        type="text"
                        value={provModels}
                        onChange={(e) => setProvModels(e.target.value)}
                        placeholder={t.settings.providerModels}
                        className="w-full rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-canvas)] px-3 py-2 text-xs text-[var(--text-primary)] outline-none focus:border-[var(--border-strong)]"
                      />

                      <div className="flex flex-wrap items-center justify-end gap-2 pt-1">
                        <button
                          type="button"
                          disabled={probing || !provUrl.trim()}
                          onClick={handleProbe}
                          className="inline-flex items-center gap-1 rounded-xl border border-[var(--border-hairline)] px-3 py-1.5 text-xs text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] disabled:opacity-40"
                        >
                          {probing && <Loader2 className="h-3 w-3 animate-spin" />}
                          <span>{probing ? t.settings.probing : t.settings.probeButton}</span>
                        </button>
                        <button
                          type="button"
                          disabled={savingProv || !provName.trim() || !provUrl.trim()}
                          onClick={handleSaveProvider}
                          className="inline-flex items-center gap-1 rounded-xl bg-[var(--accent)] px-3.5 py-1.5 text-xs font-medium text-[var(--accent-fg)] enabled:hover:opacity-90 disabled:bg-neutral-600 disabled:text-white dark:disabled:bg-neutral-300 dark:disabled:text-neutral-900"
                        >
                          {savingProv && <Loader2 className="h-3 w-3 animate-spin" />}
                          <span>{t.settings.saveProvider}</span>
                        </button>
                      </div>
                    </div>
                  )}

                  {providers.length === 0 ? (
                    <p className="text-xs text-[var(--text-muted)]">{t.settings.noProviders}</p>
                  ) : (
                    <div className="space-y-2">
                      {providers.map((p) => (
                        <div
                          key={p.provider_id}
                          className="flex items-center justify-between gap-3 rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-3.5 py-2.5"
                        >
                          <div className="min-w-0">
                            <div className="truncate text-xs font-medium text-[var(--text-primary)]">
                              {p.name}
                            </div>
                            <div className="truncate font-mono text-[11px] text-[var(--text-muted)]">
                              {p.base_url} {p.key_hint ? `· ${p.key_hint}` : ''}
                            </div>
                          </div>
                          {p.scope === 'USER' && <button onClick={() => {
                            handleApplyPreset({ id: p.preset || 'custom', name: p.name, base_url: p.base_url,
                              default_models: models.filter(m => m.id.startsWith(`${p.slug}/`)).map(m => m.id.slice(p.slug.length + 1)) });
                            setEditingProvider(p);
                            setShowAddProvider(true);
                          }}>{zh ? '编辑' : 'Edit'}</button>}
                          <button
                            type="button"
                            onClick={() => handleDeleteProvider(p.provider_id)}
                            className="rounded-lg p-1.5 text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-rose-400"
                          >
                            <Trash2 className="h-3.5 w-3.5" />
                          </button>
                        </div>
                      ))}
                    </div>
                  )}
                </SettingsRow>
              </div>
            )}

            {tab === 'voice' && <VoiceSettings addProvider={addSpeech} key={String(open)} />}

            {tab === 'general' && (
              <div ref={webhooksRef} className="mt-6 scroll-mt-14">
                <h3 className="settings-heading">{t.settings.tabWebhooks} (Webhooks)</h3>
                <div className="settings-card space-y-2.5 p-4">
                  <p className="mt-0.5 text-[11px] text-[var(--text-muted)]">{t.settings.webhooksHint}</p>

                  <input
                    type="text"
                    value={whChannel}
                    onChange={(e) => setWhChannel(e.target.value)}
                    placeholder={t.settings.webhookChannel}
                    className="w-full rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-canvas)] px-3 py-2 text-xs text-[var(--text-primary)] outline-none focus:border-[var(--border-strong)]"
                  />
                  <input
                    type="url"
                    value={whUrl}
                    onChange={(e) => setWhUrl(e.target.value)}
                    placeholder={t.settings.webhookUrl}
                    className="w-full rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-canvas)] px-3 py-2 text-xs text-[var(--text-primary)] outline-none focus:border-[var(--border-strong)]"
                  />
                  <input
                    type="password"
                    ref={webhookSecret}
                    autoComplete="off"
                    placeholder={t.settings.webhookSecret}
                    className="w-full rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-canvas)] px-3 py-2 text-xs text-[var(--text-primary)] outline-none focus:border-[var(--border-strong)]"
                  />
                  <button
                    type="button"
                    disabled={savingWh || !whChannel.trim() || !whUrl.trim()}
                    onClick={() => void mutateHook('save')}
                    className="inline-flex items-center gap-1.5 rounded-xl bg-[var(--accent)] px-3.5 py-1.5 text-xs font-medium text-[var(--accent-fg)] enabled:hover:opacity-90 disabled:bg-neutral-600 disabled:text-white dark:disabled:bg-neutral-300 dark:disabled:text-neutral-900"
                  >
                    {savingWh && <Loader2 className="h-3 w-3 animate-spin" />}
                    <span>{t.settings.webhookSave}</span>
                  </button>

                {editingHook && <button onClick={() => editHook()}>{t.common.cancel}</button>}
                {webhooks.length === 0 ? (
                  <p className="text-xs text-[var(--text-muted)]">{t.settings.noWebhooks}</p>
                ) : (
                  <div className="space-y-2">
                    {webhooks.map((w) => (
                      <div
                        key={w.webhook_id}
                        className="rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-3.5 py-2.5"
                      >
                        <div className="text-xs font-medium text-[var(--text-primary)]">{w.channel}</div>
                        <div className="truncate font-mono text-[11px] text-[var(--text-muted)]">{w.url}</div>
                        <fieldset disabled={savingWh} className="mt-2 flex gap-4 text-xs">
                          <button onClick={() => editHook(w)}>{zh ? '编辑' : 'Edit'}</button>
                          <button onClick={() => void mutateHook('toggle', w)}>{w.enabled ? (zh ? '停用' : 'Disable') : (zh ? '启用' : 'Enable')}</button>
                          <button onClick={() => void mutateHook('delete', w)}>{zh ? '删除' : 'Delete'}</button>
                        </fieldset>
                      </div>
                    ))}
                  </div>
                )}
                </div>
              </div>
            )}
            {tab === 'account' && user && <>
              <h3 className="settings-heading">{zh ? '个人资料' : 'Profile'}</h3>
              <div className="settings-card settings-line">
                <span className="grid size-9 shrink-0 place-items-center rounded-full bg-[var(--bot-accent)] font-semibold text-white">{(user.display_name || user.username).slice(0,1)}</span>
                <div className="min-w-0 flex-1">{user.display_name || user.username}<div className="text-xs text-[var(--text-muted)]">{user.email}</div></div>
                <button className="shrink-0" onClick={signOut}>{t.auth.logout}</button>
              </div>
              <h3 className="settings-heading">{zh ? '关联账号' : 'Connected accounts'}</h3>
              <div className="settings-card">
                {user.identities?.length ? user.identities.map((id,i) => <div className="settings-line" key={i}><span className="capitalize">{id.provider}</span><span className="text-[var(--text-muted)]">{id.email || id.username}</span></div>) : !loadFailed && <div className="settings-line">{t.common.empty}</div>}
              </div>
            </>}
          </div>
        </div>
      </div>
    </div>
  );
}

function ScaleRow({ zh }: { zh: boolean }) {
  const scale = useSyncExternalStore(subscribeUiScale, getUiScale);
  return <div className="settings-line flex-wrap">
    <span>{zh ? '界面缩放' : 'Interface scale'} <kbd>Ctrl</kbd> <kbd>+</kbd> <kbd>−</kbd> <kbd>0</kbd></span>
    <div className="flex gap-1 tabular-nums">
      <button disabled={scale <= 0.85} onClick={() => applyUiScale(stepUiScale(scale, -1))}>−</button>
      <button title={zh ? '重置' : 'Reset'} onClick={resetUiScale}>{formatUiScalePercent(scale)}</button>
      <button disabled={scale >= 1.3} onClick={() => applyUiScale(stepUiScale(scale, 1))}>+</button>
    </div>
  </div>;
}
