import { SheetHeader } from './SheetHeader';
import { useDialogExit } from './useDialogExit';
import { useEffect, useLayoutEffect, useRef, useState, useSyncExternalStore } from 'react';
import {
  X,
  Palette,
  Cpu,
  Mic,
  BellRing,
  User,
  ChevronRight,
  Check,
  Trash2,
  Plus,
  Loader2,
  LogOut,
  ShieldCheck,
} from 'lucide-react';
import { toast } from 'sonner';
import { VoiceSettings } from './VoiceSettings';
import { applyUiScale, resetUiScale, getUiScale, subscribeUiScale, stepUiScale, formatUiScalePercent } from '../utils/uiScale';
import { api } from '../api/client';
import type { LLMProvider, ProviderPreset, UserWebhook } from '../api/types';
import { useAppStore } from '../state/store';
import { formatMsg, getMessages } from '../i18n';

type SettingsTab = 'general' | 'models' | 'voice' | 'webhooks' | 'account' | 'usage' | 'vault';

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
  const setLocale = useAppStore((s) => s.setLocale);
  const user = useAppStore((s) => s.user);
  const models = useAppStore((s) => s.models);
  const setModels = useAppStore((s) => s.setModels);
  const resetSessionState = useAppStore((s) => s.resetSessionState);
  const t = getMessages(locale);

  const usage = useAppStore(s => {
    const bot = s.bots.find(b => b.bot_id === s.selectedBotId);
    return bot && s.threads[bot.main_thread_id || bot.thread_id]?.usage;
  });
  const zh = locale === 'zh-CN';
  const initialTab = useAppStore((s) => s.settingsInitialTab);
  const detail = useAppStore(s => s.settingsDetail);
  const [tab, setTab] = useState<SettingsTab>('general');
  useLayoutEffect(() => {
    if (!open) return;
    setTab(initialTab || 'general');
  }, [open, initialTab]);
  const [providers, setProviders] = useState<LLMProvider[]>([]);
  const [presets, setPresets] = useState<ProviderPreset[]>([]);
  const [webhooks, setWebhooks] = useState<UserWebhook[]>([]);
  const [showAddProvider, setShowAddProvider] = useState(false);

  // Provider form
  const [provName, setProvName] = useState('');
  const [provPreset, setProvPreset] = useState('custom');
  const [provUrl, setProvUrl] = useState('');
  const keyInput = useRef<HTMLInputElement>(null);
  const openAI = presets.find((p) => p.id === 'openai');
  const [provModels, setProvModels] = useState('');
  const [probing, setProbing] = useState(false);
  const [savingProv, setSavingProv] = useState(false);

  // Webhook form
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
    if (tab === 'models' || tab === 'vault') {
      void refreshModelsAndProviders();
    } else if (tab === 'webhooks') {
      void api
        .listWebhooks()
        .then(setWebhooks)
        .catch(() => setLoadFailed(true));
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
    if (preset.default_models?.length) {
      setProvModels(preset.default_models.join(', '));
    }
  };

  const handleProbe = async () => {
    if (!provUrl.trim()) return;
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
        name: provName.trim(),
        preset: provPreset,
        base_url: provUrl.trim(),
        api_key: keyInput.current?.value.trim() || undefined,
        model_ids: modelIds,
      });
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

  const handleSaveWebhook = async () => {
    if (!whChannel.trim() || !whUrl.trim()) return;
    setSavingWh(true);
    try {
      const saved = await api.upsertWebhook({
        channel: whChannel.trim(),
        url: whUrl.trim(),
        secret: webhookSecret.current?.value.trim() || undefined,
        enabled: true,
      });
      setWebhooks((prev) => {
        const idx = prev.findIndex((w) => w.webhook_id === saved.webhook_id);
        return idx >= 0 ? prev.map((w, i) => (i === idx ? saved : w)) : [saved, ...prev];
      });
      setWhChannel('');
      setWhUrl('');
      if (webhookSecret.current) webhookSecret.current.value = '';
      toast.success(t.settings.webhookSaved);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
    } finally {
      setSavingWh(false);
    }
  };

  const handleLogout = async () => {
    try {
      await api.logout();
    } catch {
      // Clear local state regardless
    }
    setOpen(false);
    resetSessionState();
    toast.success(t.auth.logoutDone);
  };

  const navItems: Array<{ id: SettingsTab; label: string; Icon: typeof Palette }> = [
    { id: 'general', label: t.settings.tabGeneral, Icon: Palette },
    { id: 'voice', label: t.settings.tabVoice, Icon: Mic },
    { id: 'models', label: t.settings.tabModels, Icon: Cpu },
    { id: 'webhooks', label: t.settings.tabWebhooks, Icon: BellRing },
    { id: 'usage', label: zh ? '用量' : 'Usage', Icon: Cpu },
    { id: 'vault', label: zh ? '凭据库' : 'Vault', Icon: User },
    { id: 'account', label: t.settings.tabAccount, Icon: User },
  ];

  return (
    <div
      inert={!open}
      className="grok-backdrop fixed inset-0 z-50 flex items-center justify-center bg-black/45 p-3 backdrop-blur-xs sm:p-5"
      onClick={() => setOpen(false)}
    >
      <div
        role="dialog" aria-modal="true" aria-label={t.settings.title}
        className="grok-dialog secondary-sheet relative flex h-[min(700px,86dvh)] w-full max-w-[920px] flex-col overflow-hidden rounded-[18px] bg-white shadow-2xl ring-1 ring-black/10 dark:bg-[#191919] dark:ring-white/10 sm:flex-row"
        onClick={e => e.stopPropagation()}
      >
        <SheetHeader title={detail ? navItems.find(item => item.id === tab)!.label : t.settings.title}
          label={detail ? t.settings.title : undefined} back={() => detail ? useAppStore.setState({ settingsDetail: false }) : setOpen(false)} />
        <nav className={`sheet-body w-full shrink-0 overflow-y-auto border-r border-black/[0.06] bg-black/[0.02] p-3 dark:border-white/[0.06] dark:bg-[#151515] sm:block sm:w-[220px] ${detail ? 'hidden' : 'flex-1 sm:flex-none'}`}>
          {navItems.map(({ id, label, Icon }) => (
            <button type="button" key={id} aria-pressed={tab === id} onClick={() => { setTab(id); useAppStore.setState({ settingsDetail: true }); }}
              className="mb-1 flex min-h-12 w-full items-center gap-3 rounded-lg px-3 text-left text-[14px] hover:bg-black/5 dark:hover:bg-white/5 sm:min-h-9 sm:aria-pressed:bg-black/[0.06] dark:sm:aria-pressed:bg-white/[0.08]">
              <Icon size={16} />{label}<ChevronRight size={16} className="ml-auto opacity-50 sm:hidden" />
            </button>
          ))}
        </nav>
        <button type="button" aria-label={t.common.close} onClick={() => setOpen(false)}
          className="absolute top-4 right-4 hidden rounded-lg p-1.5 text-[var(--text-muted)] hover:bg-[var(--bg-hover)] sm:block"><X size={18} /></button>
        <div key={tab} className={`settings-pane sheet-body min-w-0 flex-1 overflow-y-auto px-4 py-5 [overflow-wrap:anywhere] sm:block sm:px-8 sm:py-6 ${detail ? '' : 'hidden'}`}>
          <h2 className="mb-6 hidden text-[20px] font-semibold sm:block">{navItems.find(item => item.id === tab)?.label}</h2>
          <div>
            {loadFailed && <p role="alert" className="mb-4 text-sm text-orange-500">{t.common.unknownError}</p>}
            {tab === 'usage' && <SettingsRow label={zh ? '当前对话 · 最近一次用量' : 'Current conversation · Latest usage'}>
              <div className="settings-line">{zh ? '输入' : 'Input tokens'}<span>{usage?.prompt_tokens ?? '—'}</span></div>
              <div className="settings-line">{zh ? '输出' : 'Output tokens'}<span>{usage?.completion_tokens ?? '—'}</span></div>
              <div className="settings-line">{zh ? '总计' : 'Total tokens'}<span>{usage?.total_tokens ?? '—'}</span></div>
            </SettingsRow>}
            {tab === 'vault' && <SettingsRow label={t.settings.providersTitle}>
              {providers.map(p => <div className="settings-line" key={p.provider_id}>{p.name}<span>{p.key_hint ? '••••' : '—'}</span></div>)}
              <button className="settings-line" onClick={() => setTab('models')}>{t.settings.tabModels} →</button>
            </SettingsRow>}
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
                    <ScaleRow zh={locale === 'zh-CN'} />
                    <label className="settings-line">{t.settings.languageLabel}
                      <select value={locale} onChange={e => setLocale(e.target.value as typeof locale)}>
                        <option value="zh-CN">简体中文</option><option value="en-US">English</option>
                      </select>
                    </label>
                  </div>
                </section>
                <section>
                  <h3 className="mb-2 px-4 text-[12.5px] text-[var(--text-muted)]">{locale === 'zh-CN' ? '快捷键' : 'Keyboard shortcuts'}</h3>
                  <div className="settings-card">
                    <div className="settings-line">
                      <span>{locale === 'zh-CN' ? '发送消息使用' : 'Send message with'} <kbd>Ctrl</kbd> <kbd>Enter</kbd></span>
                      <button type="button" role="switch" aria-checked={requireCtrl}
                        aria-label={locale === 'zh-CN' ? '使用 Ctrl + Enter 发送' : 'Require Ctrl + Enter to send'}
                        onClick={() => useAppStore.getState().setRequireCtrlEnter(!requireCtrl)}
                        className="group grid shrink-0 place-items-center">
                        <span className="flex h-6 w-10 rounded-full bg-black/20 p-0.5 transition-colors group-aria-checked:bg-[#2563EB] dark:bg-white/15 dark:group-aria-checked:bg-[#2563EB]">
                          <span className="size-5 rounded-full bg-white shadow-sm transition-transform group-aria-checked:translate-x-4" />
                        </span>
                      </button>
                    </div>
                    <div className="settings-line">{locale === 'zh-CN' ? '页面缩放' : 'Zoom'}
                      <span><kbd>Ctrl</kbd> <kbd>+</kbd> / <kbd>−</kbd> / <kbd>0</kbd></span>
                    </div>
                  </div>
                </section>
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
                    <div className="settings-card space-y-2.5 p-4">
                      {presets.length > 0 && (
                        <div className="flex flex-wrap gap-1.5">
                          {presets.map((pr) => (
                            <button
                              key={pr.id}
                              type="button"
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
                        onChange={(e) => setProvUrl(e.target.value)}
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
                          className="inline-flex items-center gap-1 rounded-xl bg-[var(--accent)] px-3.5 py-1.5 text-xs font-medium text-[var(--accent-fg)] hover:opacity-90 disabled:opacity-40"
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

            {tab === 'voice' && <VoiceSettings key={String(open)} />}

            {tab === 'webhooks' && (
              <div className="space-y-4">
                <SettingsRow label={t.settings.webhooksTitle}>
                  <p className="mt-0.5 text-[11px] text-[var(--text-muted)]">{t.settings.webhooksHint}</p>
                </SettingsRow>

                <div className="settings-card space-y-2.5 p-4">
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
                    onClick={handleSaveWebhook}
                    className="inline-flex items-center gap-1.5 rounded-xl bg-[var(--accent)] px-3.5 py-1.5 text-xs font-medium text-[var(--accent-fg)] hover:opacity-90 disabled:opacity-40"
                  >
                    {savingWh && <Loader2 className="h-3 w-3 animate-spin" />}
                    <span>{t.settings.webhookSave}</span>
                  </button>
                </div>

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
                      </div>
                    ))}
                  </div>
                )}
              </div>
            )}

            {tab === 'account' && (
              <div className="space-y-4">
                <SettingsRow label={t.settings.accountTitle}>
                  <div className="mt-1 text-sm font-semibold text-[var(--text-primary)]">
                    {user?.display_name || user?.username}
                  </div>
                  {user?.email && (
                    <div className="mt-0.5 text-xs text-[var(--text-secondary)]">{user.email}</div>
                  )}
                  {user?.identities && user.identities.length > 0 && (
                    <div className="mt-3 border-t border-[var(--border-hairline)] pt-3">
                      <div className="text-[11px] text-[var(--text-muted)]">{t.settings.linkedAccounts}</div>
                      <div className="mt-1.5 flex flex-wrap gap-1.5">
                        {user.identities.map((id, i) => (
                          <span
                            key={`${id.provider}-${i}`}
                            className="rounded-lg border border-[var(--border-hairline)] bg-[var(--bg-canvas)] px-2.5 py-1 text-[11px] capitalize text-[var(--text-primary)]"
                          >
                            {id.provider} {id.email ? `· ${id.email}` : ''}
                          </span>
                        ))}
                      </div>
                    </div>
                  )}
                </SettingsRow>

                <button
                  type="button"
                  onClick={handleLogout}
                  className="sand-transition inline-flex items-center gap-2 rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-4 py-2 text-xs font-medium text-rose-400 hover:bg-[var(--bg-hover)]"
                >
                  <LogOut className="h-3.5 w-3.5" />
                  <span>{t.auth.logout}</span>
                </button>
              </div>
            )}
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
