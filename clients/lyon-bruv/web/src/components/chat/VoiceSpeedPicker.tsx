import { useEffect, useMemo, useRef, useState } from 'react';
import { Check, Play, Square } from 'lucide-react';
import { api } from '../../api/client';
import type { AudioVoice } from '../../api/types';
import { useAppStore } from '../../state/store';
import { deadline, resolveSpeech, speechLocale } from '../../utils/speechRoute';
import { callVoiceScope, realtimeRoute, type Route as CallRoute } from '../../utils/realtimeVoice';
import { speakVoice, unlockAudio } from '../../utils/audioOutput';

type Route = Awaited<ReturnType<typeof resolveSpeech>>;
type Catalog = { voices: AudioVoice[]; default_voice: string };

export async function observeVoices(route: Route, signal: AbortSignal, update: (catalog: Catalog) => void) {
  signal.throwIfAborted();
  if (!route.browser) {
    const catalog = await api.listAudioVoices(route.params, signal);
    if (!signal.aborted) update(catalog);
    return;
  }
  const synth = window.speechSynthesis;
  if (!synth) throw new Error('Speech synthesis unavailable');
  const read = () => {
    const voices = new Map<string, AudioVoice>();
    let default_voice = '';
    for (const voice of synth.getVoices()) {
      if (!voice.voiceURI) continue;
      if (voice.default) default_voice = voice.voiceURI;
      voices.set(voice.voiceURI, { id: voice.voiceURI, name: voice.name, language: voice.lang });
    }
    update({ voices: [...voices.values()], default_voice });
  };
  synth.addEventListener('voiceschanged', read);
  signal.addEventListener('abort', () => synth.removeEventListener('voiceschanged', read), { once: true });
  read();
}

export function useSpeechRoute(kind: 'tts' | 'stt', revision = 0) {
  const user = useAppStore(s => s.user?.user_id);
  const bot = useAppStore(s => s.selectedBotId);
  const engine = useAppStore(s => s.voiceEngine);
  const localStt = useAppStore(s => s.localStt);
  const localTts = useAppStore(s => s.localTts);
  const browser = useAppStore(s => kind === 'tts' ? s.browserTts : s.browserStt);
  const provider = useAppStore(s => s.speechProviderId);
  const legacy = useAppStore(s => s.voiceProviderId);
  const model = useAppStore(s => kind === 'tts' ? s.voiceTtsModel : s.voiceSttModel);
  const [route, setRoute] = useState<Route | null>();
  useEffect(() => {
    const controller = new AbortController();
    setRoute(undefined);
    void resolveSpeech(kind, controller.signal).then(
      result => { if (!controller.signal.aborted) setRoute(result); },
      () => { if (!controller.signal.aborted) setRoute(null); },
    );
    return () => controller.abort();
  }, [kind, user, bot, engine, localStt, localTts, browser, provider, legacy, model, revision]);
  return route;
}

// /audio/voices lists synthesis speakers, not Realtime session voices.
function callCatalog(call: CallRoute): Catalog {
  const names = call.openAI || /^gpt-realtime/i.test(call.model)
    ? ['alloy', 'ash', 'ballad', 'coral', 'echo', 'sage', 'shimmer', 'verse', 'marin', 'cedar']
    : /^qwen/i.test(call.model) ? ['Cherry', 'Serena', 'Ethan', 'Chelsie']
    : /^glm/i.test(call.model) ? ['tongtong'] : [];
  const configured = call.voice?.trim();
  if (configured && !names.includes(configured)) names.push(configured);
  return { voices: names.map(id => ({ id, name: id[0].toUpperCase() + id.slice(1) })), default_voice: configured || '' };
}

export function useVoiceChoices(revision = 0) {
  const [retry, setRetry] = useState(0);
  const synthesis = useSpeechRoute('tts', revision + retry);
  const provider = useAppStore(s => s.realtimeProviderId);
  const user = useAppStore(s => s.user?.user_id);
  const [callRoute, setCallRoute] = useState<CallRoute | 'loading' | 'unavailable' | undefined>('loading');
  useEffect(() => {
    const run = new AbortController();
    setCallRoute('loading');
    void realtimeRoute(run.signal).then(route => {
      if (!run.signal.aborted) setCallRoute(route);
    }, () => { if (!run.signal.aborted) setCallRoute('unavailable'); });
    return () => run.abort();
  }, [revision, retry, provider, user]);
  const call = typeof callRoute === 'object' ? callRoute : undefined;
  const scope = useAppStore(s => call && callVoiceScope(s, call));
  const route = useMemo<Route | null | undefined>(() => {
    if (call && scope) return { browser: false, scope, model: call.model, params: {}, voice: call.voice };
    if (callRoute === 'loading') return undefined;
    return callRoute === 'unavailable' ? null : synthesis;
  }, [call, scope, callRoute, synthesis]);
  const [speakers, setSpeakers] = useState<Catalog | null>();
  useEffect(() => {
    setSpeakers(undefined);
    if (!route || call) return;
    const controller = new AbortController();
    void observeVoices(route, route.browser ? controller.signal : deadline(controller.signal, 15000), setSpeakers).catch(() => {
      if (!controller.signal.aborted) setSpeakers(null);
    });
    return () => controller.abort();
  }, [route, call]);
  const catalog = call ? callCatalog(call) : speakers;
  const saved = useAppStore(s => route?.scope === 'browser' ? s.browserVoice : route && s.voiceSelections[route.scope]);
  const voices = route ? catalog?.voices ?? [] : [];
  const locale = useAppStore(s => speechLocale(s.locale, s.speechLanguage)).toLowerCase();
  const language = useAppStore(s => s.speechLanguage);
  const defaultId = route?.model === 'kokoro-zh' && voices.some(v => v.id === '3')
    ? (language === 'en' ? '0' : '3') : catalog?.default_voice;
  const id = saved || route?.voice;
  const selected = voices.find(v => v.id === id) ?? (route?.browser ?
    voices.find(v => v.name === id) ?? voices.find(v => v.language?.toLowerCase().replace('_', '-') === locale) ??
    voices.find(v => v.language?.toLowerCase().startsWith(locale.slice(0, 2))) : undefined) ??
    voices.find(v => v.id === defaultId);
  return { route, callRoute, synthesis, selected, voices, failed: route === null || catalog === null,
    loading: route === undefined || (!!route && catalog === undefined), retry: () => setRetry(n => n + 1) };
}

export function selectVoice(route: Route, voice: AudioVoice) {
  const state = useAppStore.getState();
  if (route.scope === 'browser') return state.setVoiceConfig({ browserVoice: voice.id });
  state.setVoiceConfig({ voiceSelections: { ...state.voiceSelections, [route.scope]: voice.id } });
}

const samples: Record<string, string> = {
  zh: '你好，这是一段语音试听。', en: 'Hello, this is a voice preview.',
  ja: 'こんにちは。音声のサンプルです。', ko: '안녕하세요. 음성 미리 듣기입니다.',
};

type PickerProps = { choices: ReturnType<typeof useVoiceChoices>; showTest?: boolean };

export function VoiceSpeedPicker(props: Partial<PickerProps>) {
  return props.choices ? <VoicePickerBody choices={props.choices} showTest={props.showTest} /> : <StandalonePicker showTest={props.showTest} />;
}

function StandalonePicker({ showTest }: Pick<PickerProps, 'showTest'>) {
  const choices = useVoiceChoices();
  return <VoicePickerBody choices={choices} showTest={showTest} />;
}

function VoicePickerBody({ choices, showTest }: PickerProps) {
  const { route, selected, voices, failed, loading, retry, callRoute, synthesis } = choices;
  const previewRoute = callRoute ? synthesis : route;
  const zh = useAppStore(s => s.locale === 'zh-CN');
  const speed = useAppStore(s => s.voiceSpeed);
  const language = useAppStore(s => s.speechLanguage || 'auto');
  const configure = useAppStore(s => s.setVoiceConfig);
  const preview = useRef<AbortController | null>(null);
  const [playing, setPlaying] = useState<string>();
  const [error, setError] = useState(false);
  useEffect(() => {
    setPlaying(undefined);
    setError(false);
    return () => { preview.current?.abort(); preview.current = null; };
  }, [route, previewRoute, selected?.id, speed, language, zh]);

  async function togglePreview(id: string) {
    preview.current?.abort();
    preview.current = null;
    setError(false);
    if (playing === id) { setPlaying(undefined); return; }
    const controller = new AbortController();
    preview.current = controller;
    setPlaying(id);
    try {
      unlockAudio();
      const sample = samples[language] ?? samples[voices.find(v => v.id === id)?.language?.slice(0, 2) ?? ''] ?? samples[zh ? 'zh' : 'en'];
      await speakVoice(sample, controller.signal, { candidate: id || (callRoute ? selected?.id : undefined), scope: previewRoute?.scope });
    } catch (reason) {
      if (!controller.signal.aborted && !(reason instanceof DOMException && reason.name === 'AbortError')) setError(true);
    } finally {
      if (preview.current === controller) { preview.current = null; setPlaying(undefined); }
    }
  }

  const rate = `${Number.isInteger(speed) ? speed.toFixed(1) : speed}x`;
  const accent = 'var(--bot-accent, #0d9488)';
  return <div className="flex h-[400px] max-h-[65dvh] min-h-0 flex-col gap-3 px-3 py-3 text-left text-[13px] font-normal whitespace-normal">
    <label className="sticky top-0 flex shrink-0 items-center gap-3">
      {zh ? '语速' : 'Speed'}
      <input type="range" min="0.5" max="2" step="0.05" value={speed} aria-valuetext={rate}
        className="h-4 min-w-0 flex-1 cursor-pointer appearance-none rounded-full [&::-webkit-slider-thumb]:size-4 [&::-webkit-slider-thumb]:appearance-none [&::-webkit-slider-thumb]:rounded-full [&::-webkit-slider-thumb]:bg-white [&::-webkit-slider-thumb]:shadow [&::-moz-range-thumb]:bg-white"
        style={{ padding: 0, background: `linear-gradient(to right, ${accent} ${(speed - 0.5) / 1.5 * 100}%, transparent 0%), radial-gradient(circle, currentColor 0.6px, transparent 1px) 0 0 / 5px 5px, #8883` }}
        onChange={e => configure({ voiceSpeed: Number(e.target.value) })} />
      <span aria-hidden className="w-9 text-right tabular-nums">{rate}</span>
    </label>
    <div className="min-h-0 flex-1 overflow-y-auto overscroll-contain">
      {loading ? <p role="status">{zh ? '加载中…' : 'Loading…'}</p> : failed || !voices.length ?
        <p role="status">{zh ? '暂无可用声音。' : 'No voices available. '}<button type="button" className="underline" onClick={retry}>{zh ? '重试' : 'Retry'}</button></p> :
        <div className="grid grid-cols-2 gap-2">
          {voices.map(voice => {
            const active = selected?.id === voice.id;
            const stop = playing === voice.id;
            const detail = voice.description || [voice.language, voice.gender, voice.speaker_id != null && `#${voice.speaker_id}`].filter(Boolean).join(' · ') || route?.model || voice.id;
            return <div key={voice.id} className="relative rounded-xl bg-current/5 hover:bg-current/10"
              style={active ? { background: `color-mix(in srgb, ${accent} 20%, transparent)`, boxShadow: `inset 0 0 0 1px ${accent}` } : undefined}>
              <button type="button" aria-pressed={active} onClick={() => route && selectVoice(route, voice)} title={voice.name}
                className="block h-[79px] w-full rounded-xl text-left" style={{ padding: '10px', color: 'inherit', background: 'transparent' }}>
                <span className="flex items-center gap-1 pr-5 font-medium">{active && <Check size={12} className="shrink-0" />}<span className="truncate">{voice.name}</span></span>
                <span className="mt-1 line-clamp-2 text-xs opacity-65">{detail}</span>
              </button>
              <button type="button" aria-label={`${stop ? (zh ? '停止试听' : 'Stop preview') : (zh ? '试听' : 'Preview')} ${voice.name}`}
                className="absolute top-1 right-0 grid size-8 place-items-center rounded-full hover:bg-current/10" disabled={!previewRoute} onClick={() => void togglePreview(voice.id)}>
                {stop ? <Square size={12} fill="currentColor" /> : <Play size={12} fill="currentColor" />}
              </button>
            </div>;
          })}
        </div>}
    </div>
    {showTest && <button type="button" className="self-start" disabled={!route || !previewRoute} onClick={() => void togglePreview('')}>
      {playing === '' ? (zh ? '停止试听' : 'Stop preview') : (zh ? '试听测试' : 'Test voice')}
    </button>}
    {error && <p role="alert" className="text-xs">{zh ? '试听失败，请重试。' : 'Preview failed. Try again.'}</p>}
    <div className="sticky bottom-0 shrink-0"><SpeechLanguagePicker /></div>
  </div>;
}

export function SpeechLanguagePicker() {
  const zh = useAppStore(s => s.locale === 'zh-CN');
  const language = useAppStore(s => s.speechLanguage || 'auto');
  const configure = useAppStore(s => s.setVoiceConfig);
  return <label className="flex shrink-0 items-center justify-between gap-2 border-t border-current/10 pt-3">
      {zh ? '语言' : 'Language'}
      <select className="min-w-0 bg-transparent text-right [&>option]:text-[CanvasText]" value={language} onChange={e => configure({ speechLanguage: e.target.value })}>
        <option value="auto">{zh ? '自动检测' : 'Auto-detect'}</option><option value="zh">中文 (zh)</option>
        <option value="en">English (en)</option><option value="ja">日本語 (ja)</option><option value="ko">한국어 (ko)</option>
      </select>
    </label>;
}
