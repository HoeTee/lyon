import { api, APIError } from '../api/client';
import type { AudioRoute } from '../api/types';
import { useAppStore } from '../state/store';

export function deadline(signal: AbortSignal | undefined, ms = 65000) {
  const timeout = AbortSignal.timeout(ms);
  return signal ? AbortSignal.any([signal, timeout]) : timeout;
}

export function speechLocale(locale: string, language: string) {
  return ({ zh: 'zh-CN', en: 'en-US', ja: 'ja-JP', ko: 'ko-KR' } as Record<string, string>)[language] || locale;
}

export async function resolveSpeech(kind: 'stt' | 'tts', signal?: AbortSignal, serverDefault = false): Promise<{
  browser: boolean; scope: string; params: AudioRoute; model: string; voice?: string; override?: string;
}> {
  signal?.throwIfAborted();
  const state = useAppStore.getState();
  const { browserVoice, selectedBotId, voiceSelections } = state;
  const browserScope = selectedBotId ? JSON.stringify([state.user?.user_id, 'browser', selectedBotId]) : 'browser';
  const { voiceEngine, voiceProviderId, speechProviderId, localStt, localTts, browserStt, browserTts } = serverDefault
    ? { voiceEngine: 'auto' as const } : state;
  const native = { browser: true, scope: browserScope, params: {}, model: '', voice: selectedBotId ? voiceSelections[browserScope] : browserVoice };
  if (voiceEngine === 'browser' || (kind === 'stt' ? browserStt : browserTts)) return native;
  let params: AudioRoute;
  let model = '';
  let legacy = false;
  if (kind === 'stt' ? localStt : localTts) {
    params = { mode: 'local' };
    model = kind === 'tts' ? 'kokoro-zh' : '';
  } else if (speechProviderId) {
    params = { mode: 'cloud', speechProviderId };
  } else if (voiceProviderId) {
    legacy = true;
    params = { providerId: voiceProviderId };
    model = kind === 'stt' ? state.voiceSttModel : state.voiceTtsModel;
    if (model === 'gpt-4o-mini-tts' || model === 'gpt-4o-mini-transcribe') model = '';
  } else if (voiceEngine === 'cloud' && !localStt && !localTts) {
    params = { mode: 'cloud' };
  } else {
    const leg = await api.getSpeechCapabilities(deadline(signal, 15000)).then(caps => caps[kind], error => {
      if (error instanceof APIError && [404, 503].includes(error.status)) return undefined;
      throw error;
    });
    signal?.throwIfAborted();
    if (!leg?.ready || leg.effective_engine === 'none') return native;
    model = leg.active_model_id;
    params = leg.effective_engine === 'local' ? { mode: 'local' }
      : leg.effective_engine === 'dedicated' ? { mode: 'cloud', speechProviderId: leg.active_provider_id }
      : { mode: 'llm', providerId: leg.active_provider_id };
  }
  const scope = JSON.stringify([state.user?.user_id, params.mode, params.speechProviderId || params.providerId, model, ...(selectedBotId ? [selectedBotId] : [])]);
  const voice = voiceSelections[scope] ?? (!selectedBotId && legacy && state.voiceTtsVoice !== 'alloy' ? state.voiceTtsVoice : undefined);
  return { browser: false, scope, params, model, voice, override: legacy ? model : undefined };
}
