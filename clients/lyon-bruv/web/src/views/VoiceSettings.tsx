import { useEffect, useState } from 'react';
import { Check, Trash2, X } from 'lucide-react';
import { toast } from 'sonner';
import { api, APIError } from '../api/client';
import type { SpeechModel, SpeechCatalog, SpeechProvider } from '../api/types';
import { useSpeechRoute, useVoiceChoices, VoiceSpeedPicker } from '../components/chat/VoiceSpeedPicker';
import { isBrowserSttSupported, isBrowserTtsSupported } from '../utils/browserSpeech';
import { useAppStore } from '../state/store';
import { getMessages } from '../i18n';
import { realtimeRoute, type Route } from '../utils/realtimeVoice';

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
  const [cloud, setCloud] = useState(addProvider || (!!speechProviderId && !localStt && !localTts));
  const [catalog, setCatalog] = useState<SpeechCatalog>();
  const [providers, setProviders] = useState<SpeechProvider[]>();
  const [editedUrl, setEditedUrl] = useState<string>();
  const [setup, setSetup] = useState<string | undefined>(addProvider ? services.find(s => s.protocol === 'openai_compatible')?.name : undefined);
  const [busy, setBusy] = useState(false);
  const [failure, setFailure] = useState(false);
  const [refresh, setRefresh] = useState(0);
  const language = languagePref || 'auto';
  const browser = voiceEngine === 'browser';
  const automatic = voiceEngine === 'auto' && !legacy && !speechProviderId && !localStt && !localTts && !browserStt && !browserTts;
  const recognition = useSpeechRoute('stt', refresh);
  const choices = useVoiceChoices(refresh);
  const [callRoute, setCallRoute] = useState<Route | 'loading' | 'unavailable'>();
  useEffect(() => {
    const run = new AbortController();
    setCallRoute('loading');
    void realtimeRoute(run.signal).then(route => {
      if (!run.signal.aborted) setCallRoute(route);
    }, () => { if (!run.signal.aborted) setCallRoute('unavailable'); });
    return () => run.abort();
  }, [refresh, voiceEngine, legacy, speechProviderId, localStt, localTts, browserStt, browserTts]);
  function destination(route: typeof recognition, kind: 'tts' | 'stt') {
    if (route === undefined) return t.common.loading;
    if (!route) return zh ? '不可用' : 'Unavailable';
    if (route.browser) {
      const supported = kind === 'stt' ? isBrowserSttSupported() : isBrowserTtsSupported();
      return supported ? (zh ? '浏览器' : 'Browser') : (zh ? '浏览器不支持' : 'Browser unavailable');
    }
    const id = route.params.speechProviderId || route.params.providerId;
    const name = route.params.mode === 'local' ? (zh ? '本地' : 'Local') :
      providers?.find(p => p.id === id)?.name || id || (zh ? '云端' : 'Cloud');
    return [name, route.model].filter(Boolean).join(' · ');
  }

  useEffect(() => {
    if (busy) return;
    let live = true;
    let timer: ReturnType<typeof setTimeout>;
    let providerFailure = false;
    async function load(poll = false) {
      const [models, list] = await Promise.allSettled([api.listSpeechModels(), (cloud || speechProviderId) && !poll ? api.listSpeechProviders() : undefined]);
      if (!live) return;
      if (!poll) providerFailure = list.status === 'rejected';
      setFailure(models.status === 'rejected' || providerFailure);
      if (list.status === 'fulfilled' && list.value) {
        setProviders(list.value.providers);
        if (speechProviderId && !list.value.providers.some(p => p.id === speechProviderId)) {
          configure({ speechProviderId: '', voiceProviderId: '', voiceEngine: browser ? 'browser' : 'auto' });
        }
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
  }, [busy, cloud, refresh, speechProviderId]);

  async function run(action: () => Promise<unknown>) {
    setBusy(true);
    try { await action(); }
    catch { toast.error(t.common.unknownError); }
    finally { setBusy(false); setRefresh(n => n + 1); }
  }

  function selectProvider(provider: SpeechProvider) {
    configure({ voiceEngine: 'cloud', speechProviderId: provider.id, voiceProviderId: '',
      realtimeProviderId: provider.protocol === 'realtime_ws' ? provider.id : '',
      localStt: false, localTts: false, browserStt: false, browserTts: false });
  }

  function modelAction(model: SpeechModel) {
    const { id, kind, status } = model;
    const localKey = kind === 'stt' ? 'localStt' : 'localTts';
    const route = kind === 'stt' ? recognition : choices.route;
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
      {using ? <span className="inline-flex items-center gap-1"><Check size={14} />{zh ? '使用中' : 'In use'}</span> :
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
  return <div className="speech-settings space-y-4 text-sm [overflow-wrap:anywhere]">
    <div className="flex flex-wrap items-center justify-between gap-2">
      <h3 className="font-semibold">{zh ? '语音模型' : 'Speech model'}</h3>
      <div className="flex rounded-xl border border-current/10 p-0.5">
        {[zh ? '本地模型' : 'On this server', zh ? '云端服务' : 'Cloud'].map((label, i) =>
          <button key={label} onClick={() => { if (!i) setEditedUrl(undefined); setCloud(i === 1); }} aria-pressed={cloud === (i === 1)}
            className="aria-pressed:bg-[var(--bg-active)]">{label}</button>)}
      </div>
    </div>
    <div className="flex flex-wrap items-center justify-between gap-2 text-xs">
      <div aria-live="polite" className="min-w-0 space-y-1">
        <p>{zh ? '通话引擎' : 'Call engine'} · {callRoute === 'loading' ? t.common.loading
          : callRoute === 'unavailable' ? (zh ? '不可用' : 'Unavailable')
          : callRoute ? ['Realtime', callRoute.provider_name || callRoute.provider_id, callRoute.model, callRoute.voice].filter(Boolean).join(' · ')
          : (zh ? '当前会话机器人' : 'Thread bot')}</p>
        <p>{zh ? '语音识别' : 'Recognition'} · {destination(recognition, 'stt')}</p>
        {recognition?.browser && <p>{zh ? '浏览器使用系统管理的麦克风和界面默认语言。' : 'Browser recognition uses the system microphone and defaults to the app language.'}</p>}
        <p>{zh ? '语音合成' : 'Synthesis'} · {destination(choices.route, 'tts')}</p>
      </div>
      <button disabled={busy} aria-pressed={automatic} onClick={() => configure({ voiceEngine: 'auto', voiceProviderId: '', speechProviderId: '', localStt: false, localTts: false, browserStt: false, browserTts: false })}>
        {zh ? '自动路由' : 'Auto routing'}
      </button>
    </div>
    {failure && <p role="alert">{t.common.unknownError} <button onClick={() => setRefresh(n => n + 1)}>{zh ? '重试' : 'Retry'}</button></p>}
    {!cloud && catalog && <div className="space-y-2 text-xs">
      <div className="flex items-center gap-2">
        <span className={`rounded-full px-3 py-1 ${catalog.local_endpoint_ready ? 'bg-emerald-500/15 text-emerald-600 dark:text-emerald-300' : 'bg-amber-500/15 text-amber-700 dark:text-amber-300'}`}>
          {catalog.local_endpoint_ready ? (zh ? '本地引擎在线' : 'Local engine online') : (zh ? '本地引擎未连接' : 'Local engine disconnected')}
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
      <div className={`speech-row text-xs text-[var(--text-secondary)] ${cloud ? 'cloud' : ''}`}>
        <span>{zh ? '模型' : 'Model'}</span><span className="metric">{quality}</span>
        {!cloud && <span className="metric">{zh ? '大小' : 'Size'}</span>}<span className="text-right">{action}</span>
      </div>
      {!cloud && !catalog && !failure && <p className="p-4">{t.common.loading}</p>}
      {!cloud && catalog && (['stt', 'tts'] as const).map(kind => {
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
      {cloud && [...services, ...(providers ?? [])].map(service => {
        const { protocol, name } = service;
        const provider = 'id' in service ? service : undefined;
        const key = provider?.id ?? name;
        const url = 'url' in service ? service.url : service.base_url;
        const realtime = protocol === 'realtime_ws';
        const doubao = protocol === 'volcengine_doubao';
        const secret = doubao ? 'access_token' : 'api_key';
        const changed = provider && setup === key && needsFreshCredential(provider, protocol, editedUrl ?? url);
        const selected = provider && !browser && speechProviderId === provider.id && !localStt && !localTts && !browserStt && !browserTts;
        return <section key={key}>{provider ? <div className="settings-line flex-wrap" key={provider.id}>
          <div className="min-w-0 flex-1 basis-36">{provider.name} {provider.is_default && <small>· {zh ? '默认' : 'Default'}</small>}
            <p className="text-xs text-[var(--text-secondary)]"><span className="rounded bg-[var(--bg-hover)] px-1">{provider.protocol}</span> {provider.secret_hint}</p>
            <p className="text-xs text-[var(--text-muted)]">{[provider.realtime_model || provider.stt_model, provider.tts_model, provider.base_url].filter(Boolean).join(' · ')}</p>
          </div>
          <button disabled={selected} onClick={() => selectProvider(provider)}>{selected ? (zh ? '✓ 使用中' : '✓ In use') : useLabel}</button>
          {canEdit && <button aria-expanded={setup === key} onClick={() => { setEditedUrl(undefined); setSetup(setup === key ? undefined : key); }}>{zh ? '编辑' : 'Edit'}</button>}
          <button aria-label={t.common.delete} onClick={() => run(async () => {
            await api.deleteSpeechProvider(provider.id);
            if (speechProviderId === provider.id) configure({ speechProviderId: '', voiceProviderId: '', voiceEngine: browser ? 'browser' : 'auto' });
          })}><Trash2 size={14} /></button>
        </div> :
          <div className="speech-row cloud">
            <span>{name}</span><span className="metric text-xs text-[var(--text-muted)]">{zh ? '未测量' : 'Not measured'}</span>
            <button className="justify-self-end" aria-expanded={setup === name} onClick={() => setSetup(setup === name ? undefined : name)}>
              {protocol === 'openai_compatible' ? (zh ? '添加密钥' : 'Add API key') : (zh ? '设置' : 'Set up')}
            </button>
          </div>}
          {setup === key && <form autoComplete="off" className="grid min-w-0 gap-3 bg-black/5 p-4 text-xs sm:grid-cols-2" onSubmit={event => {
            event.preventDefault();
            const form = event.currentTarget;
            const data = new FormData(form);
            const field = (key: string) => String(data.get(key) || '').trim();
            const password = form.querySelector<HTMLInputElement>('input[type=password]')!;
            password.value = '';
            if (provider && !field(secret) && needsFreshCredential(provider, protocol, field('base_url'))) {
              setEditedUrl(field('base_url'));
              toast.error(t.settings.speechOriginCredentialRequired);
              password.focus();
              return;
            }
            void run(async () => {
              const fields = { name: field('name'), base_url: field('base_url'),
                ...(field(secret) && { [secret]: field(secret) }), is_default: data.has('is_default'), voice: field('voice'),
                ...(realtime ? { realtime_model: field('realtime_model') } : doubao ? { app_id: field('app_id'), asr_resource_id: field('asr_resource_id') || undefined,
                  tts_resource_id: field('tts_resource_id') || undefined } : { stt_model: field('stt_model'), tts_model: field('tts_model') }) };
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
            {provider && <button type="button" onClick={() => setSetup(undefined)}>{t.common.cancel}</button>}
            <button type="submit" className="bg-[var(--bg-active)]">{t.common.save}</button>
          </form>}
        </section>;
      })}
    </fieldset>
    <section className="settings-card">
      <div className="settings-line">
        {zh ? '浏览器内置免 API' : 'Browser speech (no API key)'}
        <button role="switch" aria-label={zh ? '浏览器语音' : 'Browser speech'} aria-checked={browser}
          className="flex h-6 w-10 shrink-0 items-center rounded-full bg-neutral-500 p-1 aria-checked:justify-end aria-checked:bg-blue-500"
          onClick={() => configure({ voiceEngine: browser ? (speechProviderId || legacy ? 'cloud' : 'auto') : 'browser' })}>
          <span className="size-4 rounded-full bg-white" />
        </button>
      </div>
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
      <VoiceSpeedPicker choices={choices} showTest />
    </section>
  </div>;
}
