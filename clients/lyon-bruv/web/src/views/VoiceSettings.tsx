import { Disclosure } from '../components/common/Disclosure';
import { useEffect, useState } from 'react';
import { AudioLines, Check, Loader2, Mic, Trash2, X } from 'lucide-react';
import { toast } from 'sonner';
import { api, APIError } from '../api/client';
import type { SpeechModel, SpeechCatalog, SpeechProvider, SpeechProviderTestResult } from '../api/types';
import { SpeechLanguagePicker, useSpeechRoute, useVoiceChoices, VoiceSpeedPicker } from '../components/chat/VoiceSpeedPicker';
import { isBrowserSttSupported, isBrowserTtsSupported } from '../utils/browserSpeech';
import { useAppStore } from '../state/store';
import { getMessages } from '../i18n';
import { MicrophonePicker } from './settings/Preferences';

const services = [
  { protocol: 'realtime_ws', name: '自定义 Realtime 实时语音 / Custom Realtime WS', url: '', model: '', voice: '' },
  { protocol: 'realtime_ws', name: '阿里云 MaaS Qwen3.8-Omni-Flash-Realtime', url: 'wss://llm-dz86nh60blqtpysi.cn-beijing.maas.aliyuncs.com/api-ws/v1/realtime', model: 'qwen3.8-omni-flash-realtime', voice: '' },
  { protocol: 'realtime_ws', name: '阿里云百炼 Qwen-Omni-Realtime', url: 'wss://dashscope.aliyuncs.com/api-ws/v1/realtime', model: 'qwen-omni-turbo-realtime', voice: 'Cherry' },
  { protocol: 'realtime_ws', name: '智谱 GLM-Realtime', url: 'wss://open.bigmodel.cn/api/paas/v4/realtime', model: 'glm-realtime', voice: 'tongtong' },
  { protocol: 'realtime_ws', name: 'OpenAI Realtime', url: 'wss://api.openai.com/v1/realtime', model: 'gpt-realtime', voice: 'alloy' },
  { protocol: 'openai_compatible', name: 'OpenAI / GPT Transcribe & TTS', url: 'https://api.openai.com/v1' },
  { protocol: 'cliproxy_relay', name: 'OpenAI-compatible / CLIProxyAPI', url: '' },
  { protocol: 'volcengine_doubao', name: '火山豆包语音 · Volcengine Seed-ASR / TTS', url: 'https://openspeech.bytedance.com' },
] as const;

export function needsFreshCredential(provider: SpeechProvider, protocol: string, next: string) {
  if (provider.protocol !== protocol) return true;
  if ((provider.base_url ?? '') === next) return false;
  try {
    const before = new URL(provider.base_url);
    const after = new URL(next);
    return before.origin === 'null' || before.protocol !== after.protocol || before.origin !== after.origin;
  } catch {
    return true;
  }
}

const primary = 'bg-[var(--accent)] text-[var(--accent-fg)] disabled:bg-neutral-600 disabled:text-white dark:disabled:bg-neutral-300 dark:disabled:text-neutral-900';
const inUse = 'inline-flex items-center gap-1 rounded-full bg-emerald-100 px-2 py-1 text-xs font-medium text-emerald-900 dark:bg-emerald-900 dark:text-emerald-100';

function ConnectionTest({ test }: { test: (form: HTMLFormElement | null) => Promise<SpeechProviderTestResult> | undefined }) {
  const zh = useAppStore(s => s.locale === 'zh-CN');
  const supported = useAppStore(s => !s.capabilities || !!s.capabilities.features.speech_provider_test);
  const [pending, setPending] = useState(false);
  const [result, setResult] = useState<SpeechProviderTestResult>();
  const retry = zh ? '请检查地址、密钥和模型后重试。' : 'Check the URL, credentials and model, then retry.';
  async function check(form: HTMLFormElement | null) {
    if (form && !form.reportValidity()) return;
    setResult(undefined);
    setPending(true);
    try { setResult(await test(form)); }
    catch (error) {
      setResult({ ok: false, latency_ms: 0, error: error instanceof APIError ? error.message : (zh ? '连接失败' : 'Connection failed') });
    } finally { setPending(false); }
  }
  return <div className="flex flex-wrap items-center gap-2 text-xs">
    <button type="button" className={`inline-flex items-center gap-1 ${primary}`} disabled={pending || !supported}
      aria-busy={pending} onClick={e => void check(e.currentTarget.form)}>
      {pending && <Loader2 className="size-4 animate-spin" />}{zh ? '测试连接' : 'Test connection'}
    </button>
    {!supported && <span>{zh ? '请升级服务器以测试连接' : 'Update the server to test connections'}</span>}
    {result && (result.ok ? <span role="status" className={inUse}><Check size={14} />OK · {result.latency_ms} ms</span> :
      <span role="alert" className="text-rose-800 dark:text-rose-200">{result.error || result.detail} {retry}</span>)}
  </div>;
}

export function VoiceSettings({ addProvider = false } = {}) {
  const locale = useAppStore(s => s.locale);
  const zh = locale === 'zh-CN';
  const t = getMessages(locale);
  const canEdit = useAppStore(s => !s.capabilities || !!s.capabilities.features.speech_provider_patch);
  const voiceEngine = useAppStore(s => s.voiceEngine);
  const legacy = useAppStore(s => s.voiceProviderId);
  const speechProviderId = useAppStore(s => s.speechProviderId);
  const localStt = useAppStore(s => s.localStt);
  const localTts = useAppStore(s => s.localTts);
  const browserStt = useAppStore(s => s.browserStt);
  const browserTts = useAppStore(s => s.browserTts);
  const languagePref = useAppStore(s => s.speechLanguage);
  const configure = useAppStore(s => s.setVoiceConfig);
  const realtimeProviderId = useAppStore(s => s.realtimeProviderId);
  const [draftVersion, setDraftVersion] = useState(0);
  const invalidateDraft = () => setDraftVersion(n => n + 1);
  const [catalog, setCatalog] = useState<SpeechCatalog>();
  const [providers, setProviders] = useState<SpeechProvider[]>();
  const [editedUrl, setEditedUrl] = useState<string>();
  const [setup, setSetup] = useState<string | undefined>(addProvider ? services.find(s => s.protocol === 'openai_compatible')?.name : undefined);
  const [busy, setBusy] = useState(false);
  const [failure, setFailure] = useState(false);
  const [refresh, setRefresh] = useState(0);
  const language = languagePref || 'auto';
  const browser = voiceEngine === 'browser';
  const dictation = browser || browserStt ? 'browser' : !localStt && (speechProviderId || legacy || voiceEngine === 'cloud') ? 'custom' : 'server';
  const recognition = useSpeechRoute('stt', refresh);
  const choices = useVoiceChoices(refresh);
  const { callRoute, synthesis } = choices;
  function destination(route: typeof recognition, kind: 'tts' | 'stt') {
    if (route === undefined) return t.common.loading;
    if (!route) return zh ? '不可用' : 'Unavailable';
    if (route.browser) {
      const supported = kind === 'stt' ? isBrowserSttSupported() : isBrowserTtsSupported();
      return supported ? (zh ? '浏览器' : 'Browser') : (zh ? '浏览器不支持' : 'Browser unavailable');
    }
    const id = route.params.speechProviderId || route.params.providerId;
    const name = route.params.mode === 'local' ? (zh ? '服务器' : 'Server') :
      providers?.find(p => p.id === id)?.name || id || (zh ? '语音 API' : 'Speech API');
    return [name, route.model].filter(Boolean).join(' · ');
  }

  useEffect(() => {
    if (busy) return;
    let live = true;
    let timer: ReturnType<typeof setTimeout>;
    let providerFailure = false;
    async function load(poll = false) {
      const [models, list] = await Promise.allSettled([api.listSpeechModels(), !poll ? api.listSpeechProviders() : undefined]);
      if (!live) return;
      if (!poll) providerFailure = list.status === 'rejected';
      setFailure(models.status === 'rejected' || providerFailure);
      if (list.status === 'fulfilled' && list.value) {
        const { providers } = list.value;
        setProviders(providers);
        const state = useAppStore.getState();
        const missingSpeech = state.speechProviderId && !providers.some(p => p.id === state.speechProviderId);
        const missingCall = state.realtimeProviderId && !providers.some(p => p.id === state.realtimeProviderId);
        if (missingSpeech || missingCall) configure({
          ...(missingSpeech && { speechProviderId: '', voiceEngine: state.voiceEngine === 'browser' ? 'browser' : 'auto' }),
          ...(missingCall && { realtimeProviderId: '' }),
        });
      }
      if (models.status === 'fulfilled') {
        setCatalog(models.value);
        if (models.value.models.some(m => m.status === 'downloading')) timer = setTimeout(() => load(true), 1200);
      } else if (poll || catalog?.models.some(m => m.status === 'downloading')) {
        timer = setTimeout(() => load(true), 1200);
      }
    }
    void load();
    return () => { live = false; clearTimeout(timer); };
  }, [busy, refresh]);

  async function run(action: () => Promise<unknown>) {
    setBusy(true);
    try { await action(); }
    catch { toast.error(t.common.unknownError); }
    finally { setBusy(false); setRefresh(n => n + 1); }
  }

  function selectProvider(provider: SpeechProvider) {
    if (provider.protocol === 'realtime_ws') return configure({ realtimeProviderId: provider.id });
    configure({ voiceEngine: 'cloud', speechProviderId: provider.id, voiceProviderId: '',
      localStt: false, localTts: false, browserStt: false, browserTts: false });
  }

  function serverSpeech() {
    configure({ voiceEngine: 'auto', speechProviderId: '', voiceProviderId: '', localStt: false,
      localTts: false, browserStt: false, browserTts: false });
  }

  function modelAction(model: SpeechModel) {
    const { id, kind, status } = model;
    const localKey = kind === 'stt' ? 'localStt' : 'localTts';
    const route = kind === 'stt' ? recognition : synthesis;
    const leg = catalog?.[kind];
    const health = catalog?.local_sidecar?.models?.[id];
    const loadable = health ? catalog?.local_sidecar?.reachable && health.installed && health.loadable : model.local_endpoint_ready;
    const cached = status === 'ready' || status === 'in_use';
    const configured = kind === 'stt' ? catalog?.active_stt_id : catalog?.active_tts_id;
    const preferred = kind === 'stt' ? 'sensevoice-small' : 'kokoro-zh';
    const active = leg ? leg.ready && leg.effective_engine === 'local' && leg.active_model_id === id
      : configured ? configured === id : loadable && (route?.model || preferred) === id;
    const using = route?.params.mode === 'local' && active;
    const selectLocal = () => configure({ voiceEngine: speechProviderId || legacy ? 'cloud' : 'auto', [localKey]: true,
      [kind === 'stt' ? 'browserStt' : 'browserTts']: false, speechLanguage: language });
    const remove = () => run(async () => {
      await api.deleteSpeechModel(id);
      if (model.active) configure({ [localKey]: false, [kind === 'stt' ? 'browserStt' : 'browserTts']: true });
    });
    if (status === 'downloading' && !loadable) return <>
      <div className="grid text-xs tabular-nums">{model.progress}%<progress className="h-2 w-14 accent-blue-500" value={model.progress} max={100} /></div>
      <button aria-label={t.common.cancel} onClick={remove}><X size={14} /></button>
    </>;
    const download = <button onClick={() => run(() => api.downloadSpeechModel(id))}>{zh ? '下载' : 'Download'}</button>;
    if (!cached && !loadable) return download;
    return <>
      {!cached && !active && status !== 'downloading' && download}
      {cached && <button aria-label={t.common.delete} onClick={remove}><Trash2 size={14} /></button>}
      {using ? <span className={inUse}><Check size={14} />{zh ? '使用中' : 'In use'}</span> :
        <button onClick={() => run(async () => {
          if (!active) {
            try { await api.activateSpeechModel(id, language); }
            catch (error) {
              if (cached || !(error instanceof APIError) || error.status !== 409) throw error;
              toast.error(zh ? '网关无法启用此模型，请先下载。' : 'The gateway could not activate this model. Download it first.');
              return;
            }
          }
          selectLocal();
        })}>{zh ? '使用' : 'Use'}</button>}
    </>;
  }

  const quality = zh ? '质量' : 'Quality';
  const action = zh ? '操作' : 'Action';
  const useLabel = zh ? '使用' : 'Use';
  function providerRows(calls: boolean) {
    return <fieldset disabled={busy} className="settings-card" aria-busy={busy}>
      {[...(providers ?? []), ...services].filter(s => (s.protocol === 'realtime_ws') === calls).map(service => {
        const { protocol, name } = service;
        const provider = 'id' in service ? service : undefined;
        const key = provider?.id ?? name;
        const url = 'url' in service ? service.url : service.base_url;
        const realtime = protocol === 'realtime_ws';
        const doubao = protocol === 'volcengine_doubao';
        const secret = doubao ? 'access_token' : 'api_key';
        const changed = provider && setup === key && needsFreshCredential(provider, protocol, editedUrl ?? url);
        const selected = provider && (realtime ? realtimeProviderId === provider.id : dictation === 'custom' && speechProviderId === provider.id);
        function fieldsFor(form: HTMLFormElement) {
          const data = new FormData(form);
          const field = (key: string) => String(data.get(key) || '').trim();
          if (provider && !field(secret) && needsFreshCredential(provider, protocol, field('base_url'))) {
            setEditedUrl(field('base_url'));
            toast.error(t.settings.speechOriginCredentialRequired);
            form.querySelector<HTMLInputElement>('input[type=password]')?.focus();
            return;
          }
          return { name: field('name'), base_url: field('base_url'),
            ...(field(secret) && { [secret]: field(secret) }), is_default: data.has('is_default'), voice: field('voice'),
            ...(realtime ? { realtime_model: field('realtime_model') } : doubao ? { app_id: field('app_id'), asr_resource_id: field('asr_resource_id') || undefined,
              tts_resource_id: field('tts_resource_id') || undefined } : { stt_model: field('stt_model'), tts_model: field('tts_model') }) };
        }
        return <section key={key}>{provider ? <div className="settings-line flex-wrap" key={provider.id}>
          <div className="min-w-0 flex-1 basis-36">{provider.name} {provider.is_default && <small>· {zh ? '默认' : 'Default'}</small>}
            <p className="text-xs text-[var(--text-secondary)]"><span className="rounded bg-[var(--bg-hover)] px-1">{provider.protocol}</span> {provider.secret_hint}</p>
            <p className="text-xs text-[var(--text-muted)]">{[provider.realtime_model || provider.stt_model, provider.tts_model, provider.base_url].filter(Boolean).join(' · ')}</p>
          </div>
          {selected ? <span className={inUse}>{zh ? '✓ 使用中' : '✓ In use'}</span> :
            <button onClick={() => selectProvider(provider)}>{useLabel}</button>}
          <ConnectionTest key={refresh} test={() => api.testSpeechProvider(provider.id)} />
          {canEdit && <button aria-expanded={setup === key} onClick={() => { setEditedUrl(undefined); setSetup(setup === key ? undefined : key); }}>{zh ? '编辑' : 'Edit'}</button>}
          <button aria-label={t.common.delete} onClick={() => run(async () => {
            await api.deleteSpeechProvider(provider.id);
            const state = useAppStore.getState();
            if (realtime && state.realtimeProviderId === provider.id) configure({ realtimeProviderId: '' });
            if (!realtime && state.speechProviderId === provider.id) configure({ speechProviderId: '', voiceEngine: state.voiceEngine === 'browser' ? 'browser' : 'auto' });
          })}><Trash2 size={14} /></button>
        </div> :
          <div className="speech-row cloud">
            <span>{name}</span><span className="metric text-xs text-[var(--text-muted)]">{realtime ? 'WS' : 'API'}</span>
            <button className="justify-self-end" aria-expanded={setup === name} onClick={() => setSetup(setup === name ? undefined : name)}>
              {protocol === 'openai_compatible' ? (zh ? '添加密钥' : 'Add API key') : (zh ? '设置' : 'Set up')}
            </button>
          </div>}
          {setup === key && <form autoComplete="off" onInput={invalidateDraft} onReset={invalidateDraft} className="grid min-w-0 gap-3 bg-black/5 p-4 text-xs sm:grid-cols-2" onSubmit={event => {
            event.preventDefault();
            const form = event.currentTarget;
            const fields = fieldsFor(form);
            form.querySelector<HTMLInputElement>('input[type=password]')!.value = '';
            invalidateDraft();
            if (!fields) return;
            void run(async () => {
              if (provider) await api.patchSpeechProvider(provider.id, fields);
              else selectProvider(await api.createSpeechProvider({ protocol, ...fields }));
              setSetup(undefined);
            });
          }}>
            <label>{zh ? '名称' : 'Name'}<input className="block w-full" name="name" defaultValue={name} required /></label>
            <label>Base URL<input className="block w-full" name="base_url" type="url" placeholder={realtime ? "wss://…/realtime" : "https://…/v1"} defaultValue={url} required={!doubao}
              onChange={provider ? e => setEditedUrl(e.currentTarget.value.trim()) : undefined} /></label>
            {doubao && <>
              <label>App ID<input className="block w-full" name="app_id" defaultValue={provider?.app_id} /></label>
              <label>ASR Resource ID ({zh ? '可选' : 'optional'})<input className="block w-full" name="asr_resource_id" defaultValue={provider?.asr_resource_id} /></label>
              <label>TTS Resource ID ({zh ? '可选' : 'optional'})<input className="block w-full" name="tts_resource_id" defaultValue={provider?.tts_resource_id} /></label>
            </>}
            <label>{doubao ? 'Access Token' : 'API key'}
              <input className="block w-full" type="password" name={secret} autoComplete="new-password" required={!provider || changed}
                placeholder={provider && !changed ? t.settings.speechKeepCredential : ''} />
              {changed && <span role="status">{t.settings.speechOriginCredentialRequired}</span>}
            </label>
            {realtime && <label>Realtime model<input className="block w-full" name="realtime_model" defaultValue={'model' in service ? service.model : provider?.realtime_model} required /></label>}
            {!doubao && !realtime && <>
              <label>STT<input className="block w-full" name="stt_model" defaultValue={provider?.stt_model} /></label>
              <label>TTS<input className="block w-full" name="tts_model" defaultValue={provider?.tts_model} /></label>
            </>}
            <label>{t.settings.voiceTimbreLabel}<input className="block w-full" name="voice" defaultValue={provider?.voice ?? (realtime ? service.voice : '')} /></label>
            <label className="flex items-center gap-2"><input name="is_default" type="checkbox" defaultChecked={provider?.is_default} />{zh ? '设为默认' : 'Make default'}</label>
            <ConnectionTest key={draftVersion} test={form => {
              const fields = fieldsFor(form!);
              if (!fields) return;
              return provider ? api.testSpeechProvider(provider.id, fields) : api.testSpeechProviderConfig({ protocol, ...fields });
            }} />
            {provider && <button type="button" onClick={() => setSetup(undefined)}>{t.common.cancel}</button>}
            <button type="submit" className={primary}>{t.common.save}</button>
          </form>}
        </section>;
      })}
    </fieldset>;
  }

  const server = zh ? 'Lyon 服务器默认' : 'Lyon Server Default';
  const callName = providers?.find(p => p.id === realtimeProviderId)?.name || realtimeProviderId || server;
  const apiProviders = providers?.filter(p => p.protocol !== 'realtime_ws');
  return <div className="speech-settings space-y-6 text-sm [overflow-wrap:anywhere]">
    {failure && <p role="alert">{t.common.unknownError} <button onClick={() => setRefresh(n => n + 1)}>{zh ? '重试' : 'Retry'}</button></p>}
    <div className="space-y-3">
      <h3 className="flex items-center gap-2 font-semibold"><AudioLines size={18} />{zh ? '实时语音通话' : 'Voice Call'}</h3>
      <button className={!realtimeProviderId ? primary : ''} aria-pressed={!realtimeProviderId}
        onClick={() => configure({ realtimeProviderId: '' })}>{server}</button>
      <p aria-live="polite" className="text-xs">{zh ? '通话引擎' : 'Call engine'} · {callRoute === 'loading' ? t.common.loading
        : callRoute === 'unavailable' ? `${callName} · ${zh ? '不可用，请测试连接或选择其他引擎' : 'Unavailable. Test the connection or select another engine.'}`
        : callRoute ? ['Realtime', callRoute.provider_name || callRoute.provider_id, callRoute.model, choices.selected?.id || callRoute.voice].filter(Boolean).join(' · ')
        : (zh ? '当前会话机器人 · 服务器默认语音' : 'Thread bot · Server default speech')}</p>
      {providerRows(true)}
      <div className="settings-card">
        <div className="settings-line flex-wrap">
          <span>{zh ? '声音与语速' : 'Voice and speed'}</span>
          {callRoute && typeof callRoute === 'object' && <small>{zh ? '试听使用语音合成服务，通话声音须由实时服务商支持。' : 'Previews use speech synthesis. Choose a voice supported by the call provider.'}</small>}
        </div>
        <VoiceSpeedPicker choices={choices} showTest />
      </div>
    </div>
    <div className="space-y-3">
      <h3 className="flex items-center gap-2 font-semibold"><Mic size={18} />{zh ? '语音听写输入' : 'Dictation'}</h3>
      <div className="flex flex-wrap gap-2">
        <button aria-pressed={dictation === 'server'} className={dictation === 'server' ? primary : ''} onClick={serverSpeech}>{zh ? 'Lyon 服务器语音' : 'Server Speech'}</button>
        <button aria-pressed={dictation === 'custom'} className={dictation === 'custom' ? primary : ''} onClick={() => {
          const provider = apiProviders?.find(p => p.id === speechProviderId) ?? apiProviders?.[0];
          if (provider) selectProvider(provider);
          else setSetup(services.find(s => s.protocol === 'openai_compatible')?.name);
        }}>{zh ? '自定义语音 API' : 'Custom speech API'}</button>
        <button aria-pressed={dictation === 'browser'} className={dictation === 'browser' ? primary : ''}
          onClick={() => configure({ browserStt: true })}>{zh ? '浏览器自带（免密钥）' : 'Browser speech (no API key)'}</button>
      </div>
      <div aria-live="polite" className="space-y-1 text-xs">
        <p>{zh ? '语音识别' : 'Recognition'} · {destination(recognition, 'stt')}</p>
        {recognition?.browser && <p>{zh ? '浏览器使用系统管理的麦克风和界面默认语言。' : 'Browser recognition uses the system microphone and defaults to the app language.'}</p>}
        <p>{zh ? '语音合成' : 'Synthesis'} · {destination(synthesis, 'tts')}</p>
      </div>
      {providerRows(false)}
      <div className="settings-card">
        <div className="px-4 pb-3"><SpeechLanguagePicker /></div>
        <MicrophonePicker zh={zh} />
        {!browser && (['browserStt', 'browserTts'] as const).map(key => {
          const enabled = key === 'browserStt' ? browserStt : browserTts;
          const label = key === 'browserStt' ? (zh ? '浏览器语音识别' : 'Browser recognition') : (zh ? '浏览器语音合成' : 'Browser synthesis');
          return <div className="settings-line" key={key}>
            {label}
            <button role="switch" aria-label={label} aria-checked={enabled} disabled={busy}
              className="flex h-6 w-10 shrink-0 items-center rounded-full bg-neutral-500 p-1 aria-checked:justify-end aria-checked:bg-blue-500"
              onClick={() => configure({ [key]: !enabled })}>
              <span className="size-4 rounded-full bg-white" />
            </button>
          </div>;
        })}
      </div>
    </div>
    <Disclosure className="space-y-3" buttonClassName="cursor-pointer font-semibold" label={zh ? '服务器托管模型管理（高级）' : 'Server speech models (advanced)'}>
      <p className="text-xs">{zh ? '模型下载到 Lyon 服务器，不占用此设备的存储空间。' : 'Model downloads use storage on the Lyon server, not this device.'}</p>
      {catalog && <div className="space-y-2 text-xs">
        <div className="flex items-center gap-2">
          <span className={`rounded-full px-3 py-1 ${catalog.local_endpoint_ready ? 'bg-emerald-500/15 text-emerald-600 dark:text-emerald-300' : 'bg-amber-500/15 text-amber-700 dark:text-amber-300'}`}>
            {catalog.local_endpoint_ready ? (zh ? '服务器引擎在线' : 'Server engine online') : (zh ? '服务器引擎未连接' : 'Server engine disconnected')}
          </span>
          <button onClick={() => setRefresh(n => n + 1)}>{zh ? '刷新' : 'Refresh'}</button>
        </div>
        {!catalog.local_endpoint_ready && <>
          <p>{catalog.local_endpoint_error === 'not_configured'
            ? (zh ? '请设置 LYON_LOCAL_SPEECH_URL 以启用本地语音服务。' : 'Configure LYON_LOCAL_SPEECH_URL to enable local inference.')
            : catalog.local_endpoint_error === 'unreachable' ? t.voiceSession.unreachable : catalog.local_endpoint_error}</p>
          {!browser && (localStt || localTts) && <button onClick={() => configure({ voiceEngine: 'browser' })}>{t.voiceSession.switchBrowser}</button>}
        </>}
      </div>}
      <fieldset disabled={busy} className="settings-card" aria-busy={busy}>
        <div className="speech-row text-xs text-[var(--text-secondary)]">
          <span>{zh ? '模型' : 'Model'}</span><span className="metric">{quality}</span>
          <span className="metric">{zh ? '大小' : 'Size'}</span><span className="text-right">{action}</span>
        </div>
        {!catalog && !failure && <p className="p-4">{t.common.loading}</p>}
        {catalog && (['stt', 'tts'] as const).map(kind => {
          const rows = catalog.models.filter(model => model.kind === kind);
          if (!rows.length) return null;
          return <section key={kind} className="divide-y divide-current/5">
            <h4 className="bg-black/5 px-4 py-2 text-xs font-medium text-[var(--text-secondary)]">{kind === 'stt' ? (zh ? '语音识别' : 'Recognition') : (zh ? '语音合成' : 'Synthesis')} · {kind.toUpperCase()}</h4>
            {rows.map(model => {
              const size = `${Math.round((model.progress === 100 && model.downloaded_bytes || model.size_bytes) / 1e6)} MB`;
              return <div className="speech-row" key={model.id}>
                <div><strong className="font-medium">{model.name}</strong>
                  <p className="mt-1 text-xs text-[var(--text-secondary)]">{model.description}</p>
                  <p className="mt-1 text-xs text-[var(--text-muted)]">{model.engine} · {model.languages.join(' / ')}</p>
                  {model.status === 'downloading' && <p>{(model.downloaded_bytes / 1e6).toFixed(1)} MB {zh ? '已下载' : 'transferred'}</p>}
                  {model.progress === 100 && !model.local_endpoint_ready && <p>{zh ? '推理主机尚未就绪' : 'Not ready on inference host'}</p>}
                  <p className="compact-metric text-xs">{model.quality} · {size}</p>
                  {model.error && <p className="text-xs text-rose-500">{model.error}</p>}
                </div>
                <span className="metric">{model.quality}</span><span className="metric">{size}</span>
                <div className="flex items-center justify-end gap-1 text-xs">{modelAction(model)}</div>
              </div>;
            })}
          </section>;
        })}
      </fieldset>
    </Disclosure>
  </div>;
}
