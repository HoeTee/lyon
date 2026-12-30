// @vitest-environment jsdom
import { act, createElement } from 'react';
import { createRoot, type Root } from 'react-dom/client';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { api, APIError } from '../../../api/client';
import type { SpeechCapabilities, SpeechModel, SpeechProvider } from '../../../api/types';
import { useAppStore } from '../../../state/store';
import { needsFreshCredential, VoiceSettings } from '../../../views/VoiceSettings';
import { realtimeRoute } from '../../../utils/realtimeVoice';
import { resolveSpeech } from '../../../utils/speechRoute';
import { speakVoice, unlockAudio } from '../../../utils/audioOutput';

vi.mock('../../../utils/audioOutput', () => ({ speakVoice: vi.fn(), unlockAudio: vi.fn() }));

const initial = useAppStore.getState();
const provider = { id: 'p', name: 'My provider', protocol: 'volcengine_doubao' } as SpeechProvider;
const model = { id: 'kokoro-zh', name: 'Kokoro', kind: 'tts', languages: ['zh'], status: 'in_use', active: true } as SpeechModel;
let root: Root;
const click = async (label: string, selector = 'button') => {
  const button = [...document.querySelectorAll<HTMLButtonElement>(selector)].find(b => b.getAttribute('aria-label') === label || b.textContent === label);
  expect(button, label).toBeTruthy();
  await act(async () => button!.click());
};

beforeEach(async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true);
  vi.stubGlobal('speechSynthesis', Object.assign(new EventTarget(), { getVoices: () => [{ voiceURI: 'native-id', name: 'Native', lang: 'en-US' }] }));
  useAppStore.setState({ locale: 'en-US', voiceEngine: 'cloud', speechProviderId: 'p', localTts: false, localStt: false, browserStt: false, browserTts: false });
  vi.spyOn(api, 'listSpeechProviders').mockResolvedValue({ providers: [provider] });
  vi.spyOn(api, 'listSpeechModels').mockResolvedValue({ models: [model], active_stt_id: '', active_tts_id: model.id, language: 'auto', local_endpoint_ready: true });
  vi.spyOn(api, 'listAudioVoices').mockResolvedValue({ voices: [{ id: 'server-id', name: 'Server' }], default_voice: '', num_speakers: 1 });
  vi.spyOn(api, 'getSpeechCapabilities').mockRejectedValue(new Error('Offline'));
  root = createRoot(document.body.appendChild(document.createElement('div')));
  await act(async () => root.render(createElement(VoiceSettings)));
});

afterEach(async () => {
  await act(async () => root.unmount());
  document.body.replaceChildren();
  useAppStore.setState(initial);
  localStorage.clear();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

it('switches browser legs independently and clears the right overrides on local, provider and Auto selections', async () => {
  vi.spyOn(api, 'activateSpeechModel').mockResolvedValue(model);
  await click('Browser recognition');
  expect((await resolveSpeech('stt')).browser).toBe(true);
  expect(document.querySelector('[title="Server"]')).toBeTruthy();
  await click('Browser synthesis');
  expect(document.querySelector('[title="Native"]')).toBeTruthy();
  await click('Server speech models (advanced)');
  await click('Use', '[data-disclosure] button');
  expect(useAppStore.getState()).toMatchObject({ localTts: true, browserStt: true, browserTts: false });
  await click('Custom speech API');
  expect(useAppStore.getState()).toMatchObject({ localTts: false, browserStt: false, browserTts: false });
  await click('Browser synthesis');
  await click('Server Speech');
  expect(useAppStore.getState()).toMatchObject({ browserStt: false, browserTts: false, speechProviderId: '', voiceProviderId: '', voiceEngine: 'auto' });
  await click('Browser speech (no API key)');
  expect((await resolveSpeech('stt')).browser).toBe(true);
});

it('shows the resolved call destination and hides a non-default realtime provider on Auto', async () => {
  const realtime = { ...provider, protocol: 'realtime_ws' as const, realtime_model: 'gpt-realtime', is_default: false };
  vi.mocked(api.listSpeechProviders).mockResolvedValue({ providers: [realtime] });
  vi.mocked(api.getSpeechCapabilities).mockResolvedValue({ realtime: { ready: true, provider_id: 'p',
    provider_name: 'My provider', model: 'qwen-omni-turbo-realtime', voice: 'Cherry' } } as SpeechCapabilities);
  await click('Server Speech');
  await click('Refresh');
  expect(document.body.textContent).toContain('Call engine · Thread bot');
  await click('Use');
  expect(document.body.textContent).toContain('Call engine · Realtime · My provider · qwen-omni-turbo-realtime · Cherry');
  await click('Browser synthesis');
  await act(async () => document.querySelector<HTMLButtonElement>('[title="Serena"]')!.click());
  expect(document.body.textContent).toContain('qwen-omni-turbo-realtime · Serena');
  expect(useAppStore.getState().browserVoice).toBe(initial.browserVoice);
});

it('uses a loadable pre-extracted sidecar bank without activating an absent archive', async () => {
  const activate = vi.spyOn(api, 'activateSpeechModel');
  await click('Browser synthesis');
  await click('Refresh');
  expect(document.querySelector('[data-disclosure]')?.textContent).not.toContain('In use');
  vi.mocked(api.listSpeechModels).mockResolvedValue({ models: [{ ...model, active: false, status: 'not_downloaded', local_endpoint_ready: true }],
    active_stt_id: '', active_tts_id: '', language: 'auto', local_endpoint_ready: true,
    tts: { ready: true, effective_engine: 'local', active_model_id: model.id, active_provider_id: 'local', provider_name: '', reason: '' } });
  await click('Refresh');
  await click('Server speech models (advanced)');
  await click('Use', '[data-disclosure] button');
  expect(activate).not.toHaveBeenCalled();
  expect((await resolveSpeech('tts')).params.mode).toBe('local');
  expect(document.querySelector('[data-disclosure]')?.textContent).toContain('In use');
});

it('offers Use for another loadable sidecar model and keeps browser routing on gateway rejection', async () => {
  const whisper = { ...model, id: 'whisper-tiny', kind: 'stt', active: false, status: 'not_downloaded' } as SpeechModel;
  const activate = vi.spyOn(api, 'activateSpeechModel').mockRejectedValue(new APIError(409, { code: 'CONFLICT' }));
  await click('Browser recognition');
  vi.mocked(api.listSpeechModels).mockResolvedValue({ models: [whisper], active_stt_id: '', active_tts_id: '',
    language: 'auto', local_endpoint_ready: true, local_sidecar: { configured: true, reachable: true, provider_device: 'cpu',
      models: { [whisper.id]: { installed: true, loadable: true, loaded_generation: '', execution_provider: 'cpu' } } } });
  await click('Refresh');
  await click('Server speech models (advanced)');
  await click('Use', '[data-disclosure] button');
  expect(activate).toHaveBeenCalledWith(whisper.id, 'auto');
  expect((await resolveSpeech('stt')).browser).toBe(true);
  expect(document.querySelector('[data-disclosure]')?.textContent).not.toContain('In use');
});

it('unlocks and previews a scoped candidate without committing it, then aborts on change', async () => {
  vi.mocked(speakVoice).mockImplementationOnce(() => new Promise(() => {}));
  const { scope } = await resolveSpeech('tts');
  await click('Preview Server');
  expect(unlockAudio).toHaveBeenCalledBefore(vi.mocked(speakVoice));
  const [, signal, options] = vi.mocked(speakVoice).mock.calls[0];
  expect(options).toMatchObject({ candidate: 'server-id', scope });
  expect(useAppStore.getState().voiceSelections[scope]).toBeUndefined();
  await click('Browser synthesis');
  expect(signal.aborted).toBe(true);
});

it.each([
  ['Qwen-Omni-Realtime', 'wss://dashscope.aliyuncs.com/api-ws/v1/realtime', 'qwen-omni-turbo-realtime', 'Cherry'],
  ['GLM-Realtime', 'wss://open.bigmodel.cn/api/paas/v4/realtime', 'glm-realtime', 'tongtong'],
  ['OpenAI Realtime', 'wss://api.openai.com/v1/realtime', 'gpt-realtime', 'alloy'],
])('creates, selects and removes %s without legacy speech fields', async (label, base_url, realtime_model, voice) => {
  const realtime = { ...provider, protocol: 'realtime_ws' as const, id: 'rt', name: label };
  const create = vi.spyOn(api, 'createSpeechProvider').mockResolvedValue(realtime);
  vi.mocked(api.listSpeechProviders).mockResolvedValue({ providers: [realtime, provider] });
  const remove = vi.spyOn(api, 'deleteSpeechProvider').mockResolvedValue(undefined);
  const setup = [...document.querySelectorAll('section')].find(section => section.textContent?.includes(label));
  await act(async () => setup!.querySelector('button')!.click());
  const form = document.querySelector('form')!;
  const key = form.querySelector<HTMLInputElement>('[type=password]')!;
  key.value = crypto.randomUUID();
  await act(async () => form.requestSubmit());
  expect(key.value).toBe('');
  expect(create.mock.calls[0][0]).toEqual({ protocol: 'realtime_ws', name: expect.stringContaining(label), base_url,
    realtime_model, voice, is_default: false, api_key: expect.any(String) });
  expect(useAppStore.getState()).toMatchObject({ realtimeProviderId: 'rt', speechProviderId: 'p' });
  vi.mocked(api.getSpeechCapabilities).mockRejectedValue(new APIError(503, {}));
  expect((await resolveSpeech('stt')).params.speechProviderId).toBe('p');
  expect((await resolveSpeech('tts')).params.speechProviderId).toBe('p');
  await click('Delete');
  expect(remove).toHaveBeenCalledWith('rt');
  expect(useAppStore.getState()).toMatchObject({ realtimeProviderId: '', speechProviderId: 'p' });
});

it('sends separate optional Doubao resource IDs without a cluster or shared resource', async () => {
  const create = vi.spyOn(api, 'createSpeechProvider').mockResolvedValue(provider);
  const setup = [...document.querySelectorAll('button')].find(b => b.closest('section')?.textContent?.includes('Volcengine') && b.textContent === 'Set up');
  await act(async () => setup!.click());
  const form = document.querySelector('form')!;
  const asr = form.querySelector<HTMLInputElement>('[name="asr_resource_id"]')!;
  const tts = form.querySelector<HTMLInputElement>('[name="tts_resource_id"]')!;
  expect(asr.required || tts.required).toBe(false);
  asr.value = ' input ';
  tts.value = 'output';
  await act(async () => { form.dispatchEvent(new Event('submit', { bubbles: true, cancelable: true })); });
  const payload = create.mock.calls[0][0];
  expect(payload).toMatchObject({ asr_resource_id: 'input', tts_resource_id: 'output' });
  expect(payload).not.toHaveProperty('resource_id');
  expect(payload).not.toHaveProperty('cluster');
});

it('requires a replacement access token when moving Doubao from its default endpoint', async () => {
  const patch = vi.spyOn(api, 'patchSpeechProvider').mockResolvedValue(provider);
  await click('Edit');
  const form = document.querySelector('form')!;
  form.querySelector<HTMLInputElement>('[name=base_url]')!.value = 'https://other.example';
  await act(async () => form.requestSubmit());
  expect(patch).not.toHaveBeenCalled();
  const replacement = crypto.randomUUID();
  form.querySelector<HTMLInputElement>('[name=access_token]')!.value = replacement;
  await act(async () => form.requestSubmit());
  expect(patch).toHaveBeenCalledWith('p', expect.objectContaining({ access_token: replacement }));
});

async function editRealtime() {
  const saved = { ...provider, protocol: 'realtime_ws' as const, realtime_model: 'original', base_url: 'wss://example.org/ws', voice: 'Luna' };
  vi.mocked(api.listSpeechProviders).mockResolvedValue({ providers: [saved] });
  const patch = vi.spyOn(api, 'patchSpeechProvider').mockResolvedValue(saved);
  await click('Refresh');
  await click('Edit');
  const form = document.querySelector('form')!;
  return { saved, patch, form, url: form.querySelector<HTMLInputElement>('[name=base_url]')! };
}

it('requires a fresh secret for a different provider protocol even at the same origin', () => {
  const base_url = 'https://example.org/api';
  expect(needsFreshCredential({ ...provider, base_url }, 'openai_compatible', base_url)).toBe(true);
});

it('prompts inline while the destination differs and restores blank-key preservation when reverted', async () => {
  const { form, url } = await editRealtime();
  const key = form.querySelector<HTMLInputElement>('[name=api_key]')!;
  const change = (value: string) => act(() => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(url, value);
    url.dispatchEvent(new Event('input', { bubbles: true }));
  });
  change('wss://new.example/ws');
  expect(key.required).toBe(true);
  expect(form.querySelector('[role=status]')?.textContent).toContain('Enter a new API key');
  expect(form.checkValidity()).toBe(false);
  change('wss://example.org/other');
  expect(key.required).toBe(false);
  expect(form.querySelector('[role=status]')).toBeNull();
  expect(key.placeholder).toContain('Leave blank');
});

it('keeps the saved credential for same-origin realtime edits', async () => {
  const { saved, patch, form, url } = await editRealtime();
  url.value = 'wss://EXAMPLE.org:443/updated?mode=voice';
  form.querySelector<HTMLInputElement>('[name=realtime_model]')!.value = 'updated';
  form.querySelector<HTMLInputElement>('[name=is_default]')!.checked = true;
  await act(async () => form.requestSubmit());
  expect(patch).toHaveBeenCalledWith('p', { name: saved.name, base_url: url.value, realtime_model: 'updated', voice: 'Luna', is_default: true });
});

it.each(['wss://other.example/ws', 'wss://example.org:8443/ws', 'ws://example.org/ws'])(
  'requires a fresh credential before patching a realtime origin to %s', async base_url => {
    const { patch, form, url } = await editRealtime();
    const key = form.querySelector<HTMLInputElement>('[name=api_key]')!;
    url.value = base_url;
    for (const blank of ['', '   ']) {
      key.value = blank;
      await act(async () => form.requestSubmit());
      expect(patch).not.toHaveBeenCalled();
      expect(document.activeElement).toBe(key);
    }
    const replacement = crypto.randomUUID();
    key.value = replacement;
    await act(async () => form.requestSubmit());
    expect(patch).toHaveBeenCalledWith('p', expect.objectContaining({ base_url, api_key: replacement }));
    expect(key.value).toBe('');
  });

it('offers empty custom WS and prefilled MaaS forms, both without credentials', async () => {
  for (const [label, url, model] of [
    ['Custom Realtime WS', '', ''],
    ['阿里云 MaaS', 'wss://llm-dz86nh60blqtpysi.cn-beijing.maas.aliyuncs.com/api-ws/v1/realtime', 'qwen3.8-omni-flash-realtime'],
  ]) {
    const row = [...document.querySelectorAll('.speech-row')].find(el => el.textContent?.includes(label))!;
    await act(async () => row.querySelector('button')!.click());
    const data = new FormData(document.querySelector('form')!);
    expect(data.get('api_key')).toBe('');
    expect(data.get('base_url')).toBe(url);
    expect(data.get('realtime_model')).toBe(model);
  }
});


it('keeps call and dictation providers independent across selections, toggles and unavailable calls', async () => {
  const rt = { ...provider, id: 'rt', protocol: 'realtime_ws' as const };
  vi.mocked(api.listSpeechProviders).mockResolvedValue({ providers: [rt, provider] });
  vi.mocked(api.getSpeechCapabilities).mockResolvedValue({ realtime: { ready: true, provider_id: 'rt', model: 'glm-realtime' } } as SpeechCapabilities);
  await click('Refresh');
  await click('Use');
  const signal = new AbortController().signal;
  expect((await resolveSpeech('stt')).params.speechProviderId).toBe('p');
  for (const label of ['Browser recognition', 'Browser synthesis', 'Server Speech', 'Browser speech (no API key)', 'Custom speech API']) {
    await click(label);
    expect(useAppStore.getState().realtimeProviderId).toBe('rt');
    expect((await realtimeRoute(signal))?.provider_id).toBe('rt');
  }
  vi.mocked(api.getSpeechCapabilities).mockRejectedValue(new Error('offline'));
  await click('Refresh');
  expect(document.body.textContent).toContain('Unavailable. Test the connection');
  await expect(realtimeRoute(signal)).rejects.toThrow('unavailable');
  await click('Lyon Server Default');
  expect((await resolveSpeech('stt')).params.speechProviderId).toBe('p');
});

it('renders contrasting selected and test states, shows saved latency and tests edits without saving', async () => {
  const { form, patch } = await editRealtime();
  expect(document.querySelector('[data-disclosure] > button')?.getAttribute('aria-expanded')).toBe('false');
  const saved = vi.spyOn(api, 'testSpeechProvider');
  let finish!: () => void;
  saved.mockImplementationOnce(() => new Promise(resolve => { finish = () => resolve({ ok: true, latency_ms: 142 }); }));
  const button = document.querySelector<HTMLButtonElement>('button[aria-busy]')!;
  for (const el of [button, document.querySelector('button[aria-pressed=true]')!]) {
    expect(el.className).toContain('bg-[var(--accent)] text-[var(--accent-fg)]');
  }
  await act(async () => button.click());
  expect(button.disabled).toBe(true);
  expect(button.querySelector('.animate-spin')).toBeTruthy();
  expect(saved).toHaveBeenCalledWith('p');
  await act(async () => finish());
  expect(document.querySelector('[role=status]')?.textContent).toContain('142 ms');
  saved.mockResolvedValueOnce({ ok: false, latency_ms: 42, error: 'Invalid model' });
  form.querySelector<HTMLInputElement>('[name=realtime_model]')!.value = 'draft';
  await act(async () => form.querySelector<HTMLButtonElement>('button[aria-busy]')!.click());
  expect(saved).toHaveBeenLastCalledWith('p', expect.objectContaining({ realtime_model: 'draft' }));
  expect(form.querySelector('[role=alert]')?.textContent).toContain('Invalid model');
  expect(patch).not.toHaveBeenCalled();
});

it('probes an unsaved draft without persisting or selecting it', async () => {
  const test = vi.spyOn(api, 'testSpeechProviderConfig').mockResolvedValue({ ok: true, latency_ms: 87 });
  const create = vi.spyOn(api, 'createSpeechProvider');
  await click('Add API key');
  const form = document.querySelector('form')!;
  form.querySelector<HTMLInputElement>('[type=password]')!.value = crypto.randomUUID();
  await act(async () => form.querySelector<HTMLButtonElement>('button[aria-busy]')!.click());
  expect(test).toHaveBeenCalledWith(expect.objectContaining({ protocol: 'openai_compatible', api_key: expect.any(String) }));
  expect(form.textContent).toContain('87 ms');
  expect(create).not.toHaveBeenCalled();
  expect(useAppStore.getState().speechProviderId).toBe('p');
});


it('shares the microphone and language preferences and leaves server call legs independent', async () => {
  vi.mocked(api.getSpeechCapabilities).mockResolvedValue({
    stt: { ready: true, effective_engine: 'local', active_model_id: 'sensevoice-small' },
    tts: { ready: true, effective_engine: 'local', active_model_id: 'kokoro-zh' },
  } as SpeechCapabilities);
  await act(async () => useAppStore.getState().setPreferredMicrophoneId('usb'));
  const mic = document.querySelector<HTMLSelectElement>('label.settings-line select')!;
  expect(mic.value).toBe('usb');
  const languages = document.querySelectorAll<HTMLSelectElement>('select:has(option[value=auto])');
  await act(async () => {
    mic.value = '';
    mic.dispatchEvent(new Event('change', { bubbles: true }));
    languages[1].value = 'ja';
    languages[1].dispatchEvent(new Event('change', { bubbles: true }));
  });
  expect(useAppStore.getState().preferredMicrophoneId).toBe('');
  expect(languages[0].value).toBe('ja');
  await click('Browser recognition');
  await click('Browser synthesis');
  for (const kind of ['stt', 'tts'] as const) {
    expect((await resolveSpeech(kind)).browser).toBe(true);
    expect((await resolveSpeech(kind, undefined, true)).params.mode).toBe('local');
  }
});


it('keeps bot and provider call selections separate from browser and shared synthesis', async () => {
  const rt = { ...provider, id: 'rt', protocol: 'realtime_ws' as const, is_default: true };
  const { scope } = await resolveSpeech('tts');
  await act(async () => useAppStore.setState({ selectedBotId: 'a', browserTts: true, browserVoice: 'native-id', voiceSelections: { [scope]: 'server-id' } }));
  vi.mocked(api.listSpeechProviders).mockResolvedValue({ providers: [rt, provider] });
  const capabilities = (id: string) => ({ realtime: { ready: true, provider_id: id, model: 'gpt-realtime', voice: 'alloy' } } as SpeechCapabilities);
  vi.mocked(api.getSpeechCapabilities).mockResolvedValue(capabilities('rt'));
  await click('Refresh');
  const ash = () => document.querySelector<HTMLButtonElement>('[title="Ash"]')!;
  expect(document.body.textContent).toContain('Synthesis · Browser');
  expect(document.querySelector('[title="Native"]')).toBeNull();
  await act(async () => ash().click());
  expect(ash().getAttribute('aria-pressed')).toBe('true');
  expect(useAppStore.getState()).toMatchObject({ browserVoice: 'native-id', voiceSelections: { [scope]: 'server-id' } });
  await act(async () => useAppStore.setState({ selectedBotId: 'b' }));
  expect(ash().getAttribute('aria-pressed')).toBe('false');
  await act(async () => useAppStore.setState({ selectedBotId: 'a' }));
  expect(ash().getAttribute('aria-pressed')).toBe('true');
  vi.mocked(api.listSpeechProviders).mockResolvedValue({ providers: [{ ...rt, id: 'other' }, provider] });
  vi.mocked(api.getSpeechCapabilities).mockResolvedValue(capabilities('other'));
  await click('Refresh');
  expect(ash().getAttribute('aria-pressed')).toBe('false');
});

it('invalidates tested credentials on reset and failed save', async () => {
  const { form, patch } = await editRealtime();
  patch.mockRejectedValue(new Error('offline'));
  vi.spyOn(api, 'testSpeechProvider').mockResolvedValue({ ok: true, latency_ms: 87 });
  const key = form.querySelector<HTMLInputElement>('[type=password]')!;
  for (const reset of [true, false]) {
    key.value = crypto.randomUUID();
    await act(async () => form.querySelector<HTMLButtonElement>('button[aria-busy]')!.click());
    expect(form.textContent).toContain('87 ms');
    await act(async () => reset ? form.reset() : form.requestSubmit());
    expect(key.value).toBe('');
    expect(form.textContent).not.toContain('87 ms');
  }
  expect(patch).toHaveBeenCalledOnce();
});

it('clears missing provider IDs only after a successful refresh', async () => {
  await act(async () => useAppStore.setState({ realtimeProviderId: 'gone' }));
  vi.mocked(api.listSpeechProviders).mockRejectedValue(new Error('offline'));
  await click('Refresh');
  expect(useAppStore.getState()).toMatchObject({ speechProviderId: 'p', realtimeProviderId: 'gone' });
  vi.mocked(api.listSpeechProviders).mockResolvedValue({ providers: [] });
  await click('Refresh');
  expect(useAppStore.getState()).toMatchObject({ speechProviderId: '', realtimeProviderId: '', voiceEngine: 'auto' });
});
