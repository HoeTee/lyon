import { useEffect, useState } from 'react';
import {
  X,
  Palette,
  Cpu,
  Mic,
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
import { api } from '../api/client';
import type { LLMProvider, ProviderPreset, UserWebhook } from '../api/types';
import { useAppStore } from '../state/store';
import { formatMsg, getMessages } from '../i18n';

type SettingsTab = 'general' | 'models' | 'voice' | 'webhooks' | 'account';

export function SettingsModal() {
  const open = useAppStore((s) => s.settingsOpen);
  const setOpen = useAppStore((s) => s.setSettingsOpen);
  const theme = useAppStore((s) => s.theme);
  const setTheme = useAppStore((s) => s.setTheme);
  const locale = useAppStore((s) => s.locale);
  const setLocale = useAppStore((s) => s.setLocale);
  const user = useAppStore((s) => s.user);
  const models = useAppStore((s) => s.models);
  const setModels = useAppStore((s) => s.setModels);
  const voiceSttModel = useAppStore((s) => s.voiceSttModel);
  const voiceTtsModel = useAppStore((s) => s.voiceTtsModel);
  const voiceTtsVoice = useAppStore((s) => s.voiceTtsVoice);
  const voiceProviderId = useAppStore((s) => s.voiceProviderId);
  const setVoiceConfig = useAppStore((s) => s.setVoiceConfig);
  const resetSessionState = useAppStore((s) => s.resetSessionState);
  const t = getMessages(locale);

  const [tab, setTab] = useState<SettingsTab>('general');
  const [providers, setProviders] = useState<LLMProvider[]>([]);
  const [presets, setPresets] = useState<ProviderPreset[]>([]);
  const [webhooks, setWebhooks] = useState<UserWebhook[]>([]);
  const [showAddProvider, setShowAddProvider] = useState(false);

  // Provider form
  const [provName, setProvName] = useState('');
  const [provPreset, setProvPreset] = useState('custom');
  const [provUrl, setProvUrl] = useState('');
  const [provKey, setProvKey] = useState('');
  const [provModels, setProvModels] = useState('');
  const [probing, setProbing] = useState(false);
  const [savingProv, setSavingProv] = useState(false);

  // Webhook form
  const [whChannel, setWhChannel] = useState('');
  const [whUrl, setWhUrl] = useState('');
  const [whSecret, setWhSecret] = useState('');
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

  if (!open) return null;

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
        api_key: provKey.trim() || undefined,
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
        api_key: provKey.trim() || undefined,
        model_ids: modelIds,
      });
      setProvName('');
      setProvUrl('');
      setProvKey('');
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
        secret: whSecret.trim() || undefined,
        enabled: true,
      });
      setWebhooks((prev) => {
        const idx = prev.findIndex((w) => w.webhook_id === saved.webhook_id);
        return idx >= 0 ? prev.map((w, i) => (i === idx ? saved : w)) : [saved, ...prev];
      });
      setWhChannel('');
      setWhUrl('');
      setWhSecret('');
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
      className="fixed inset-0 z-50 flex items-center justify-center bg-black/55 p-3 backdrop-blur-xs sm:p-5"
      onClick={() => setOpen(false)}
    >
      <div
        className="flex max-h-[86vh] w-full max-w-2xl flex-col overflow-hidden rounded-2xl border border-[var(--border-hairline)] bg-[var(--bg-pane)] sm:flex-row"
        style={{ boxShadow: 'var(--shadow-elevated)' }}
        onClick={(e) => e.stopPropagation()}
      >
        {/* Left Navigation (horizontal strip on mobile) */}
        <div className="flex shrink-0 flex-row items-center justify-between gap-1 overflow-x-auto border-b border-[var(--border-hairline)] bg-[var(--bg-surface)] p-2 sm:w-48 sm:flex-col sm:items-stretch sm:justify-start sm:border-r sm:border-b-0 sm:p-3">
          <div className="hidden px-2 pb-2 pt-1 text-xs font-semibold text-[var(--text-primary)] sm:block">
            {t.settings.title}
          </div>
          <div className="flex flex-row gap-1 sm:flex-col">
            {navItems.map(({ id, label, Icon }) => (
              <button
                key={id}
                type="button"
                onClick={() => setTab(id)}
                className={`sand-transition flex items-center gap-2 whitespace-nowrap rounded-xl px-2.5 py-2 text-xs font-medium ${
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
            className="rounded-lg p-1.5 text-[var(--text-muted)] hover:bg-[var(--bg-hover)] sm:hidden"
          >
            <X className="h-4 w-4" />
          </button>
        </div>

        {/* Content Pane */}
        <div className="flex min-h-0 flex-1 flex-col">
          <div className="hidden items-center justify-between border-b border-[var(--border-hairline)] px-5 py-3.5 sm:flex">
            <h2 className="text-sm font-semibold text-[var(--text-primary)]">
              {navItems.find((n) => n.id === tab)?.label}
            </h2>
            <button
              type="button"
              onClick={() => setOpen(false)}
              className="rounded-lg p-1 text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
            >
              <X className="h-4 w-4" />
            </button>
          </div>

          <div className="flex-1 space-y-5 overflow-y-auto p-5">
            {tab === 'general' && (
              <div className="space-y-5">
                <div className="space-y-2">
                  <label className="text-xs font-medium text-[var(--text-secondary)]">
                    {t.settings.themeLabel}
                  </label>
                  <div className="grid grid-cols-2 gap-2">
                    <button
                      type="button"
                      onClick={() => setTheme('dark')}
                      className={`sand-transition flex items-center justify-center gap-2 rounded-xl border py-2.5 text-xs font-medium ${
                        theme === 'dark'
                          ? 'border-[var(--border-strong)] bg-[var(--bg-active)] text-[var(--text-primary)]'
                          : 'border-[var(--border-hairline)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                      }`}
                    >
                      <Moon className="h-3.5 w-3.5" />
                      <span>{t.sidebar.themeDark}</span>
                    </button>
                    <button
                      type="button"
                      onClick={() => setTheme('light')}
                      className={`sand-transition flex items-center justify-center gap-2 rounded-xl border py-2.5 text-xs font-medium ${
                        theme === 'light'
                          ? 'border-[var(--border-strong)] bg-[var(--bg-active)] text-[var(--text-primary)]'
                          : 'border-[var(--border-hairline)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                      }`}
                    >
                      <Sun className="h-3.5 w-3.5" />
                      <span>{t.sidebar.themeLight}</span>
                    </button>
                  </div>
                </div>

                <div className="space-y-2">
                  <label className="text-xs font-medium text-[var(--text-secondary)]">
                    {t.settings.languageLabel}
                  </label>
                  <div className="grid grid-cols-2 gap-2">
                    <button
                      type="button"
                      onClick={() => setLocale('zh-CN')}
                      className={`sand-transition rounded-xl border py-2.5 text-xs font-medium ${
                        locale === 'zh-CN'
                          ? 'border-[var(--border-strong)] bg-[var(--bg-active)] text-[var(--text-primary)]'
                          : 'border-[var(--border-hairline)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                      }`}
                    >
                      简体中文
                    </button>
                    <button
                      type="button"
                      onClick={() => setLocale('en-US')}
                      className={`sand-transition rounded-xl border py-2.5 text-xs font-medium ${
                        locale === 'en-US'
                          ? 'border-[var(--border-strong)] bg-[var(--bg-active)] text-[var(--text-primary)]'
                          : 'border-[var(--border-hairline)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                      }`}
                    >
                      English
                    </button>
                  </div>
                </div>
              </div>
            )}

            {tab === 'models' && (
              <div className="space-y-5">
                {/* Models List */}
                <section className="space-y-2">
                  <h3 className="text-xs font-semibold text-[var(--text-primary)]">
                    {t.settings.modelsTitle}
                  </h3>
                  {models.length === 0 ? (
                    <p className="text-xs text-[var(--text-muted)]">{t.common.empty}</p>
                  ) : (
                    <div className="divide-y divide-[var(--border-hairline)] rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)]">
                      {models.map((m) => (
                        <div
                          key={m.id}
                          className="flex items-center justify-between gap-2 px-3.5 py-2.5"
                        >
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
                </section>

                {/* Providers */}
                <section className="space-y-2.5">
                  <div className="flex items-center justify-between">
                    <div>
                      <h3 className="text-xs font-semibold text-[var(--text-primary)]">
                        {t.settings.providersTitle}
                      </h3>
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
                                  ? 'border-[var(--border-strong)] bg-[var(--bg-active)] text-[var(--text-primary)]'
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
                        value={provKey}
                        onChange={(e) => setProvKey(e.target.value)}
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
                </section>
              </div>
            )}

            {tab === 'voice' && (
              <div className="space-y-4">
                <div>
                  <h3 className="text-xs font-semibold text-[var(--text-primary)]">
                    {t.settings.voiceTitle}
                  </h3>
                  <p className="mt-0.5 flex items-center gap-1 text-[11px] text-[var(--text-muted)]">
                    <ShieldCheck className="h-3 w-3 shrink-0" />
                    <span>{t.settings.voiceHint}</span>
                  </p>
                </div>

                <div className="space-y-3 rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] p-4">
                  <div className="space-y-1.5">
                    <label className="block text-xs font-medium text-[var(--text-secondary)]">
                      {t.settings.voiceSttLabel}
                    </label>
                    <div className="grid grid-cols-3 gap-1.5">
                      {(['gpt-4o-mini-transcribe', 'gpt-4o-transcribe', 'whisper-1'] as const).map(
                        (m) => (
                          <button
                            key={m}
                            type="button"
                            onClick={() => setVoiceConfig({ voiceSttModel: m })}
                            className={`rounded-lg border px-2 py-1.5 font-mono text-[11px] transition ${
                              voiceSttModel === m
                                ? 'border-[var(--border-strong)] bg-[var(--bg-active)] text-[var(--text-primary)]'
                                : 'border-[var(--border-hairline)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                            }`}
                          >
                            {m}
                          </button>
                        ),
                      )}
                    </div>
                  </div>

                  <div className="space-y-1.5">
                    <label className="block text-xs font-medium text-[var(--text-secondary)]">
                      {t.settings.voiceTtsLabel}
                    </label>
                    <div className="grid grid-cols-3 gap-1.5">
                      {(['gpt-4o-mini-tts', 'tts-1', 'tts-1-hd'] as const).map((m) => (
                        <button
                          key={m}
                          type="button"
                          onClick={() => setVoiceConfig({ voiceTtsModel: m })}
                          className={`rounded-lg border px-2 py-1.5 font-mono text-[11px] transition ${
                            voiceTtsModel === m
                              ? 'border-[var(--border-strong)] bg-[var(--bg-active)] text-[var(--text-primary)]'
                              : 'border-[var(--border-hairline)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                          }`}
                        >
                          {m}
                        </button>
                      ))}
                    </div>
                  </div>

                  <div className="space-y-1.5">
                    <label className="block text-xs font-medium text-[var(--text-secondary)]">
                      {t.settings.voiceTimbreLabel}
                    </label>
                    <div className="grid grid-cols-3 gap-1.5 sm:grid-cols-6">
                      {(['alloy', 'ash', 'coral', 'nova', 'sage', 'shimmer'] as const).map((v) => (
                        <button
                          key={v}
                          type="button"
                          onClick={() => setVoiceConfig({ voiceTtsVoice: v })}
                          className={`rounded-lg border py-1.5 text-[11px] capitalize transition ${
                            voiceTtsVoice === v
                              ? 'border-[var(--border-strong)] bg-[var(--bg-active)] text-[var(--text-primary)]'
                              : 'border-[var(--border-hairline)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                          }`}
                        >
                          {v}
                        </button>
                      ))}
                    </div>
                  </div>

                  {providers.length > 0 && (
                    <div className="space-y-1.5">
                      <label className="block text-xs font-medium text-[var(--text-secondary)]">
                        {t.settings.voiceProviderLabel}
                      </label>
                      <select
                        value={voiceProviderId}
                        onChange={(e) => setVoiceConfig({ voiceProviderId: e.target.value })}
                        className="w-full rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-canvas)] px-3 py-2 text-xs text-[var(--text-primary)] outline-none"
                      >
                        <option value="">{t.settings.voiceProviderAuto}</option>
                        {providers.map((p) => (
                          <option key={p.provider_id} value={p.provider_id}>
                            {p.name} ({p.base_url})
                          </option>
                        ))}
                      </select>
                    </div>
                  )}
                </div>
              </div>
            )}

            {tab === 'webhooks' && (
              <div className="space-y-4">
                <div>
                  <h3 className="text-xs font-semibold text-[var(--text-primary)]">
                    {t.settings.webhooksTitle}
                  </h3>
                  <p className="mt-0.5 text-[11px] text-[var(--text-muted)]">
                    {t.settings.webhooksHint}
                  </p>
                </div>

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
                    value={whSecret}
                    onChange={(e) => setWhSecret(e.target.value)}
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
                        <div className="truncate font-mono text-[11px] text-[var(--text-muted)]">
                          {w.url}
                        </div>
                      </div>
                    ))}
                  </div>
                )}
              </div>
            )}

            {tab === 'account' && (
              <div className="space-y-4">
                <div className="rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] p-4">
                  <div className="text-xs font-medium text-[var(--text-muted)]">
                    {t.settings.accountTitle}
                  </div>
                  <div className="mt-1 text-sm font-semibold text-[var(--text-primary)]">
                    {user?.display_name || user?.username}
                  </div>
                  {user?.email && (
                    <div className="mt-0.5 text-xs text-[var(--text-secondary)]">{user.email}</div>
                  )}
                  {user?.identities && user.identities.length > 0 && (
                    <div className="mt-3 border-t border-[var(--border-hairline)] pt-3">
                      <div className="text-[11px] text-[var(--text-muted)]">
                        {t.settings.linkedAccounts}
                      </div>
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
                </div>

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
