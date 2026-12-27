// @vitest-environment jsdom
import { act, createElement } from 'react';
import { createRoot, type Root } from 'react-dom/client';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { api, APIError } from '../../../api/client';
import type { SpeechCapabilities, SpeechModel, SpeechProvider } from '../../../api/types';
import { useAppStore } from '../../../state/store';
import { needsFreshCredential, VoiceSettings } from '../../../views/VoiceSettings';
import { resolveSpeech } from '../../../utils/speechRoute';
import { speakVoice, unlockAudio } from '../../../utils/audioOutput';

vi.mock('../../../utils/audioOutput', () => ({ speakVoice: vi.fn(), unlockAudio: vi.fn() }));

const initial = useAppStore.getState();
const provider = { id: 'p', name: 'My provider', protocol: 'volcengine_doubao' } as SpeechProvider;
const model = { id: 'kokoro-zh', name: 'Kokoro', kind: 'tts', languages: ['zh'], status: 'in_use', active: true } as SpeechModel;
let root: Root;
const click = async (label: string) => {
  const button = [...document.querySelectorAll('button')].find(b => b.getAttribute('aria-label') === label || b.textContent === label);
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
  await click('On this server');
  await click('Use');
  expect(useAppStore.getState()).toMatchObject({ localTts: true, browserStt: true, browserTts: false });
  await click('Cloud');
  await click('Use');
  expect(useAppStore.getState()).toMatchObject({ localTts: false, browserStt: false, browserTts: false });
  await click('Browser synthesis');
  await click('Auto routing');
  expect(useAppStore.getState()).toMatchObject({ browserStt: false, browserTts: false, speechProviderId: '', voiceProviderId: '', voiceEngine: 'auto' });
  await click('Browser speech');
  expect(document.querySelectorAll('[role="switch"]')).toHaveLength(1);
});

it('shows the resolved call destination and hides a non-default realtime provider on Auto', async () => {
  const realtime = { ...provider, protocol: 'realtime_ws' as const, realtime_model: 'gpt-realtime', is_default: false };
  vi.mocked(api.listSpeechProviders).mockResolvedValue({ providers: [realtime] });
  vi.mocked(api.getSpeechCapabilities).mockResolvedValue({ realtime: { ready: true, provider_id: 'p',
    provider_name: 'My provider', model: 'qwen-omni-turbo-realtime', voice: 'Cherry' } } as SpeechCapabilities);
  await click('Auto routing');
  expect(document.body.textContent).toContain('Call engine · Thread bot');
  await click('Use');
  expect(document.body.textContent).toContain('Call engine · Realtime · My provider · qwen-omni-turbo-realtime · Cherry');
});

it('uses a loadable pre-extracted sidecar bank without activating an absent archive', async () => {
  const activate = vi.spyOn(api, 'activateSpeechModel');
  await click('Browser synthesis');
  await click('On this server');
  expect(document.body.textContent).not.toContain('In use');
  vi.mocked(api.listSpeechModels).mockResolvedValue({ models: [{ ...model, active: false, status: 'not_downloaded', local_endpoint_ready: true }],
    active_stt_id: '', active_tts_id: '', language: 'auto', local_endpoint_ready: true,
    tts: { ready: true, effective_engine: 'local', active_model_id: model.id, active_provider_id: 'local', provider_name: '', reason: '' } });
  await click('Refresh');
  await click('Use');
  expect(activate).not.toHaveBeenCalled();
  expect((await resolveSpeech('tts')).params.mode).toBe('local');
  expect(document.body.textContent).toContain('In use');
});

it('offers Use for another loadable sidecar model and keeps browser routing on gateway rejection', async () => {
  const whisper = { ...model, id: 'whisper-tiny', kind: 'stt', active: false, status: 'not_downloaded' } as SpeechModel;
  const activate = vi.spyOn(api, 'activateSpeechModel').mockRejectedValue(new APIError(409, { code: 'CONFLICT' }));
  await click('Browser recognition');
  vi.mocked(api.listSpeechModels).mockResolvedValue({ models: [whisper], active_stt_id: '', active_tts_id: '',
    language: 'auto', local_endpoint_ready: true, local_sidecar: { configured: true, reachable: true, provider_device: 'cpu',
      models: { [whisper.id]: { installed: true, loadable: true, loaded_generation: '', execution_provider: 'cpu' } } } });
  await click('On this server');
  await click('Use');
  expect(activate).toHaveBeenCalledWith(whisper.id, 'auto');
  expect((await resolveSpeech('stt')).browser).toBe(true);
  expect(document.body.textContent).not.toContain('In use');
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
  vi.mocked(api.listSpeechProviders).mockResolvedValue({ providers: [realtime] });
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
  expect(useAppStore.getState().speechProviderId).toBe('rt');
  vi.mocked(api.getSpeechCapabilities).mockRejectedValue(new APIError(503, {}));
  expect((await resolveSpeech('stt')).browser).toBe(true);
  expect((await resolveSpeech('tts')).browser).toBe(true);
  await click('Delete');
  expect(remove).toHaveBeenCalledWith('rt');
  expect(useAppStore.getState().speechProviderId).toBe('');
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
  await click('On this server');
  await click('Cloud');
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
