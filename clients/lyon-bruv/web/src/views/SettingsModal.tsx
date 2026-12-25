import { useDialogExit } from './useDialogExit';
import { useEffect, useRef, useState } from 'react';
import {
  X,
  Palette,
  Cpu,
  Mic,
  Volume2,
  Square,
  BellRing,
  User,
  Sun,
  Moon,
  Check,
  Trash2,
  Plus,
  Loader2,
  LogOut,
  ShieldCheck,
} from 'lucide-react';
import { toast } from 'sonner';
import { speakVoice } from '../components/chat/VoiceSession';
import { api } from '../api/client';
import type { LLMProvider, ProviderPreset, UserWebhook } from '../api/types';
import { useAppStore } from '../state/store';
import { formatMsg, getMessages } from '../i18n';

type SettingsTab = 'general' | 'models' | 'voice' | 'webhooks' | 'account';

function SettingsRow({ label, children }: { label: string; children: React.ReactNode }) {
  return (
    <section className="min-w-0 space-y-3 rounded-2xl bg-[var(--bg-subtle)] p-4 dark:bg-[#1F1F1F]">
      <h3 className="border-b border-[var(--border-hairline)] pb-3 text-sm font-medium">{label}</h3>
      {children}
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

  const initialTab = useAppStore((s) => s.settingsInitialTab);
  const [tab, setTab] = useState<SettingsTab>('general');
  useEffect(() => {
    if (open && initialTab) setTab(initialTab);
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

  const refreshModelsAndProviders = async () => {
    const [mList, pList, prList] = await Promise.all([
      api.listModels().catch(() => []),
      api.listProviders().catch(() => []),
      api.listProviderPresets().catch(() => []),
    ]);
    setModels(mList);
    setProviders(pList);
    setPresets(prList);
  };

  useEffect(() => {
    if (!open) return;
    if (tab === 'models' || tab === 'voice') {
      void refreshModelsAndProviders();
    } else if (tab === 'webhooks') {
      void api
        .listWebhooks()
        .then(setWebhooks)
        .catch(() => {});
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
    { id: 'models', label: t.settings.tabModels, Icon: Cpu },
    { id: 'voice', label: t.settings.tabVoice, Icon: Mic },
    { id: 'webhooks', label: t.settings.tabWebhooks, Icon: BellRing },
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
        className="grok-dialog flex h-[min(720px,88dvh)] w-full max-w-[960px] flex-col overflow-hidden rounded-[20px] bg-white shadow-2xl ring-1 ring-black/10 dark:bg-[#181818] dark:ring-white/10 sm:flex-row"
        onClick={(e) => e.stopPropagation()}
      >
        {/* Left Navigation (horizontal strip on mobile) */}
        <div className="flex shrink-0 flex-row items-center justify-between gap-1 overflow-x-auto border-b border-[var(--border-hairline)] bg-[var(--bg-surface)] p-2 sm:w-52 md:w-60 sm:flex-col sm:items-stretch sm:justify-start sm:border-r sm:border-b-0 sm:p-3">
          <div className="hidden px-2 pb-4 pt-2 text-lg font-semibold text-[var(--text-primary)] sm:block">
            {t.settings.title}
          </div>
          <div className="flex min-w-0 flex-row gap-1 overflow-x-auto sm:flex-col">
            {navItems.map(({ id, label, Icon }) => (
              <button
                key={id}
                type="button"
                aria-pressed={tab === id}
                onClick={() => setTab(id)}
                className={`sand-transition flex items-center gap-2 whitespace-nowrap rounded-xl px-3 py-2.5 text-sm font-medium ${
                  tab === id
                    ? 'bg-[var(--bg-active)] text-[var(--text-primary)]'
                    : 'text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]'
                }`}
              >
                <Icon className="h-3.5 w-3.5 shrink-0" />
                <span>{label}</span>
              </button>
            ))}
          </div>
          <button
            type="button"
            onClick={() => setOpen(false)}
            aria-label={t.common.close}
            className="shrink-0 rounded-lg p-1.5 text-[var(--text-muted)] hover:bg-[var(--bg-hover)] sm:hidden"
          >
            <X className="h-4 w-4" />
          </button>
        </div>

        {/* Content Pane */}
        <div className="flex min-h-0 min-w-0 flex-1 flex-col">
          <div className="hidden items-center justify-between px-6 pt-6 sm:flex">
            <h2 className="text-lg font-semibold text-[var(--text-primary)]">
              {navItems.find((n) => n.id === tab)?.label}
            </h2>
            <button
              type="button"
              onClick={() => setOpen(false)}
              aria-label={t.common.close}
              className="rounded-lg p-1 text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
            >
              <X className="h-4 w-4" />
            </button>
          </div>

          <div key={tab} className="flex-1 overflow-y-auto p-3 sm:p-6">
            {tab === 'general' && (
              <div className="space-y-5">
                <SettingsRow label={t.settings.themeLabel}>
                  <div className="grid grid-cols-2 gap-2">
                    <button
                      type="button"
                      onClick={() => setTheme('dark')}
                      className={`sand-transition flex items-center justify-center gap-2 rounded-full border py-2.5 text-sm font-medium ${
                        theme === 'dark'
                          ? 'border-transparent bg-[var(--accent)] text-[var(--accent-fg)]'
                          : 'border-[var(--border-hairline)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                      }`}
                    >
                      <Moon className="h-3.5 w-3.5" />
                      <span>{t.sidebar.themeDark}</span>
                    </button>
                    <button
                      type="button"
                      onClick={() => setTheme('light')}
                      className={`sand-transition flex items-center justify-center gap-2 rounded-full border py-2.5 text-sm font-medium ${
                        theme === 'light'
                          ? 'border-transparent bg-[var(--accent)] text-[var(--accent-fg)]'
                          : 'border-[var(--border-hairline)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                      }`}
                    >
                      <Sun className="h-3.5 w-3.5" />
                      <span>{t.sidebar.themeLight}</span>
                    </button>
                  </div>
                </SettingsRow>

                <SettingsRow label={t.settings.languageLabel}>
                  <div className="grid grid-cols-2 gap-2">
                    <button
                      type="button"
                      onClick={() => setLocale('zh-CN')}
                      className={`sand-transition rounded-full border py-2.5 text-sm font-medium ${
                        locale === 'zh-CN'
                          ? 'border-transparent bg-[var(--accent)] text-[var(--accent-fg)]'
                          : 'border-[var(--border-hairline)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                      }`}
                    >
                      简体中文
                    </button>
                    <button
                      type="button"
                      onClick={() => setLocale('en-US')}
                      className={`sand-transition rounded-full border py-2.5 text-sm font-medium ${
                        locale === 'en-US'
                          ? 'border-transparent bg-[var(--accent)] text-[var(--accent-fg)]'
                          : 'border-[var(--border-hairline)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                      }`}
                    >
                      English
                    </button>
                  </div>
                </SettingsRow>
                <SettingsRow label={locale === 'zh-CN' ? '键盘快捷键' : 'Keyboard shortcuts'}>
                  <div className="flex items-center gap-2 text-sm">
                    <span className="mr-auto">{locale === 'zh-CN' ? '按组合键发送' : 'Require shortcut to send'}</span>
                    {['Ctrl', 'Enter'].map((key) => (
                      <kbd key={key} className="rounded-md border border-b-2 border-[var(--border-strong)] bg-[var(--bg-canvas)] px-2 py-1 font-sans text-xs">{key}</kbd>
                    ))}
                    <button type="button" role="switch" aria-checked={requireCtrl}
                      aria-label={locale === 'zh-CN' ? '使用 Ctrl + Enter 发送' : 'Require Ctrl + Enter to send'}
                      onClick={() => useAppStore.getState().setRequireCtrlEnter(!requireCtrl)}
                      className="group flex h-6 w-10 shrink-0 rounded-full bg-neutral-500 p-1 transition-colors aria-checked:bg-emerald-600">
                      <span className="size-4 rounded-full bg-white shadow-sm transition-transform group-aria-checked:translate-x-4" />
                    </button>
                  </div>
                </SettingsRow>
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
                        <div key={m.id} className="flex items-center justify-between gap-2 px-3.5 py-2.5">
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
                      ? '在服务端保存 OpenAI、火山引擎方舟（豆包）或自定义 OpenAI 兼容中转服务后，即可用于聊天。支持音频接口的服务也可在语音设置中选择。'
                      : 'Save OpenAI, Volcengine Ark (Doubao), or a custom OpenAI-compatible relay on the server for chat. If it supports audio endpoints, select it in Voice for cloud speech.'}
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
                      className="flex w-full items-center gap-2 rounded-xl bg-[var(--bot-accent-soft)] px-3 py-3 text-left text-xs font-medium text-[var(--text-primary)] hover:brightness-110"
                    >
                      <Mic size={16} />
                      {t.inspector.preset}
                    </button>
                  )}
                  {showAddProvider && (
                    <div className="space-y-2.5 rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] p-3.5">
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

            {tab === 'voice' && <VoiceSettings key={String(open)} providers={providers} />}

            {tab === 'webhooks' && (
              <div className="space-y-4">
                <SettingsRow label={t.settings.webhooksTitle}>
                  <p className="mt-0.5 text-[11px] text-[var(--text-muted)]">{t.settings.webhooksHint}</p>
                </SettingsRow>

                <div className="space-y-2.5 rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] p-3.5">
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

const voiceInput = 'min-w-0 w-full rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-canvas)] px-3 py-2 text-sm outline-none focus:border-[var(--border-strong)]';

function VoiceSettings({ providers }: { providers: LLMProvider[] }) {
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);
  const voiceEngine = useAppStore((s) => s.voiceEngine);
  const voiceSttModel = useAppStore((s) => s.voiceSttModel);
  const voiceTtsModel = useAppStore((s) => s.voiceTtsModel);
  const voiceTtsVoice = useAppStore((s) => s.voiceTtsVoice);
  const voiceProviderId = useAppStore((s) => s.voiceProviderId);
  const setVoiceConfig = useAppStore((s) => s.setVoiceConfig);
  const preview = useRef<AbortController | null>(null);
  const [playing, setPlaying] = useState(false);

  useEffect(() => {
    setPlaying(false);
    return () => {
      preview.current?.abort();
      preview.current = null;
    };
  }, [voiceEngine, voiceProviderId, voiceSttModel, voiceTtsModel, voiceTtsVoice, locale]);

  async function testVoice() {
    if (preview.current) {
      preview.current.abort();
      preview.current = null;
      setPlaying(false);
      return;
    }
    const controller = new AbortController();
    preview.current = controller;
    setPlaying(true);
    try {
      await speakVoice(locale === 'zh-CN' ? '你好，这是一段语音试听。' : 'Hello, this is a voice preview.', controller.signal);
    } catch {
      if (!controller.signal.aborted) toast.error(locale === 'zh-CN' ? '试听失败，请检查语音设置。' : 'Playback failed. Check your voice settings.');
    } finally {
      if (preview.current === controller) {
        preview.current = null;
        setPlaying(false);
      }
    }
  }

  const engines = [
    ['auto', locale === 'zh-CN' ? '自动优先云端' : 'Auto (cloud first)'],
    ['browser', locale === 'zh-CN' ? '浏览器内置免 API' : 'Browser (no API key)'],
    ['cloud', locale === 'zh-CN' ? '指定云端服务' : 'Cloud provider'],
  ] as const;
  const fields = [
    ['voiceSttModel', t.settings.voiceSttLabel, voiceSttModel, ['gpt-4o-mini-transcribe', 'gpt-4o-transcribe', 'whisper-1']],
    ['voiceTtsModel', t.settings.voiceTtsLabel, voiceTtsModel, ['gpt-4o-mini-tts', 'tts-1', 'tts-1-hd']],
    ['voiceTtsVoice', t.settings.voiceTimbreLabel, voiceTtsVoice, ['alloy', 'ash', 'coral', 'nova', 'sage', 'shimmer']],
  ] as const;
  const customProvider = voiceProviderId && !providers.some((p) => p.provider_id === voiceProviderId);
  const providerLabel = locale === 'zh-CN' ? '自定义服务商 ID' : 'Custom provider ID';
  return (
    <div className="space-y-4">
      <SettingsRow label={locale === 'zh-CN' ? '语音引擎' : 'Voice engine'}>
        <div className="grid gap-1 rounded-2xl bg-[var(--bg-canvas)] p-1 md:grid-cols-3 md:rounded-full">
          {engines.map(([id, label]) => (
            <button key={id} type="button" aria-pressed={voiceEngine === id} onClick={() => setVoiceConfig({ voiceEngine: id })}
              className="rounded-full px-2 py-2 text-xs font-medium transition-colors hover:bg-[var(--bg-hover)] aria-pressed:bg-[var(--accent)] aria-pressed:text-[var(--accent-fg)]">
              {label}
            </button>
          ))}
        </div>
        <div className="flex flex-wrap items-center justify-between gap-3">
          <p className="flex-1 basis-48 text-xs leading-relaxed text-[var(--text-secondary)]">
            {voiceEngine === 'browser'
              ? (locale === 'zh-CN' ? '使用浏览器内置的语音识别和朗读功能，无需 API 密钥。' : 'Use built-in browser speech recognition and playback without an API key.')
              : voiceEngine === 'auto'
                ? (locale === 'zh-CN' ? '优先使用已配置的云端语音服务，不可用时切换到浏览器。' : 'Use configured cloud speech first, then fall back to the browser.')
                : (locale === 'zh-CN' ? '在「模型与服务商」中添加支持音频的服务商，或填写服务端的服务商 ID。' : 'Add an audio provider under Models & Providers or enter its server-side ID.')}
          </p>
          <button type="button" onClick={testVoice} className="inline-flex items-center gap-2 rounded-full bg-[var(--accent)] px-4 py-2 text-sm font-medium text-[var(--accent-fg)] hover:opacity-90">
            {playing ? <Square size={14} /> : <Volume2 size={16} />}
            {playing ? (locale === 'zh-CN' ? '停止试听' : 'Stop preview') : (locale === 'zh-CN' ? '试听测试' : 'Test Voice')}
          </button>
        </div>
      </SettingsRow>
      {voiceEngine !== 'browser' && (
        <>
          <SettingsRow label={t.settings.voiceProviderLabel}>
            <div className="grid gap-2 md:grid-cols-2">
              <select aria-label={t.settings.voiceProviderLabel} value={voiceProviderId} className={voiceInput}
                onChange={(e) => setVoiceConfig({ voiceProviderId: e.target.value })}>
                <option value="">{locale === 'zh-CN' ? '自动匹配' : 'Auto-select'}</option>
                {customProvider && <option value={voiceProviderId}>{providerLabel}</option>}
                {providers.map((p) => <option key={p.provider_id} value={p.provider_id}>{p.name} ({p.base_url})</option>)}
              </select>
              <input aria-label={providerLabel} placeholder={providerLabel} className={voiceInput} value={voiceProviderId}
                autoComplete="off" spellCheck={false} onChange={(e) => setVoiceConfig({ voiceProviderId: e.target.value })} />
            </div>
          </SettingsRow>
          {fields.map(([key, label, value, presets]) => (
            <SettingsRow key={key} label={label}>
              <input aria-label={label} value={value} className={voiceInput} autoComplete="off" spellCheck={false}
                placeholder={locale === 'zh-CN' ? '输入自定义名称或选择下方预设' : 'Enter a custom name or choose a preset'}
                onChange={(e) => setVoiceConfig({ [key]: e.target.value })} />
              <div className="flex flex-wrap gap-1.5">
                {presets.map((preset) => (
                  <button type="button" key={preset} aria-pressed={value === preset} onClick={() => setVoiceConfig({ [key]: preset })}
                    className="rounded-full border border-[var(--border-hairline)] px-2.5 py-1 text-xs text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] aria-pressed:border-[var(--border-strong)] aria-pressed:bg-[var(--bg-hover)] aria-pressed:text-[var(--text-primary)]">
                    {preset}
                  </button>
                ))}
              </div>
            </SettingsRow>
          ))}
        </>
      )}
    </div>
  );
}
