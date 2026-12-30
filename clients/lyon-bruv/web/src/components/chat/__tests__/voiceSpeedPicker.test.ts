import { createElement } from 'react';
import { renderToStaticMarkup } from 'react-dom/server';
import { afterEach, expect, it, vi } from 'vitest';
import { api } from '../../../api/client';
import { useAppStore } from '../../../state/store';
import { resolveSpeech } from '../../../utils/speechRoute';
import { observeVoices, selectVoice, VoiceSpeedPicker } from '../VoiceSpeedPicker';

const initial = useAppStore.getState();
afterEach(() => {
  useAppStore.setState(initial);
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

it('uses installed numeric speaker IDs and preserves the other provider selection in a mixed route', async () => {
  useAppStore.setState({ voiceEngine: 'cloud', speechProviderId: 'cloud-a', localTts: false, localStt: false });
  const cloud = await resolveSpeech('tts');
  selectVoice(cloud, { id: 'speaker-a', name: 'A' });
  useAppStore.setState({ localTts: true });
  const local = await resolveSpeech('tts');
  const voice = { id: '3', name: 'Installed', language: 'zh', speaker_id: 3 };
  const list = vi.spyOn(api, 'listAudioVoices').mockResolvedValue({ voices: [voice], default_voice: '3', num_speakers: 4 });
  const signal = new AbortController().signal;
  const update = vi.fn();
  await observeVoices(local, signal, update);
  expect(list).toHaveBeenCalledWith({ mode: 'local' }, signal);
  expect(update.mock.calls[0][0].voices).toEqual([voice]);
  expect(useAppStore.getState().voiceSelections[local.scope]).toBeUndefined();
  selectVoice(local, voice);
  expect((await resolveSpeech('tts')).voice).toBe('3');
  expect((await resolveSpeech('stt')).params.speechProviderId).toBe('cloud-a');
  useAppStore.setState({ localTts: false });
  expect((await resolveSpeech('tts')).voice).toBe('speaker-a');
});

it('accepts delayed browser voices by URI, including duplicate names, until dismissal', async () => {
  const synth = Object.assign(new EventTarget(), { getVoices: vi.fn<() => object[]>(() => []) });
  vi.stubGlobal('window', { speechSynthesis: synth });
  useAppStore.setState({ voiceEngine: 'browser', localTts: true });
  const route = await resolveSpeech('tts');
  const controller = new AbortController();
  const update = vi.fn();
  await observeVoices(route, controller.signal, update);
  expect(update.mock.calls[0][0].voices).toEqual([]);
  const voice = { voiceURI: 'en-a', name: 'A', lang: 'en-US' };
  synth.getVoices.mockReturnValue([voice, voice, { ...voice, voiceURI: 'en-b', default: true }]);
  synth.dispatchEvent(new Event('voiceschanged'));
  const catalog = update.mock.calls[1][0];
  expect(catalog.default_voice).toBe('en-b');
  expect(catalog.voices).toHaveLength(2);
  selectVoice(route, catalog.voices[1]);
  expect(useAppStore.getState().browserVoice).toBe('en-b');
  expect(useAppStore.getState().voiceSelections).toEqual(initial.voiceSelections);
  controller.abort();
  synth.dispatchEvent(new Event('voiceschanged'));
  expect(update).toHaveBeenCalledTimes(2);
});

it('discards a late server list after a route change', async () => {
  useAppStore.setState({ voiceEngine: 'cloud', localTts: true });
  const route = await resolveSpeech('tts');
  vi.spyOn(api, 'listAudioVoices').mockResolvedValue({ voices: [], default_voice: '', num_speakers: 0 });
  const update = vi.fn();
  const controller = new AbortController();
  const pending = observeVoices(route, controller.signal, update);
  controller.abort();
  await pending;
  expect(update).not.toHaveBeenCalled();
});

it('renders the full speed range, language selector and separate preview/selection controls for real voices', async () => {
  useAppStore.setState({ voiceEngine: 'cloud', localTts: true });
  const route = await resolveSpeech('tts');
  const selected = { id: '3', name: 'Installed', description: 'Local speaker' };
  const html = renderToStaticMarkup(createElement(VoiceSpeedPicker, { choices: { route, callRoute: undefined, synthesis: route, selected, voices: [selected], loading: false, failed: false, retry: vi.fn() } }));
  expect(html).toContain('type="range" min="0.5" max="2" step="0.05"');
  expect(html).toContain('value="auto"');
  expect(html).toContain('aria-pressed="true"');
  expect(html).toContain('Local speaker');
  expect(html.match(/<button/g)).toHaveLength(2);
  expect(html).not.toContain('alloy');
});


it('isolates server speaker choices by bot without overwriting shared TTS', async () => {
  useAppStore.setState({ localTts: true, selectedBotId: null });
  const shared = await resolveSpeech('tts');
  selectVoice(shared, { id: '3', name: 'Shared' });
  useAppStore.setState({ selectedBotId: 'a' });
  selectVoice(await resolveSpeech('tts'), { id: '4', name: 'A' });
  expect((await resolveSpeech('tts')).voice).toBe('4');
  useAppStore.setState({ selectedBotId: 'b' });
  expect((await resolveSpeech('tts')).voice).toBeUndefined();
  expect(useAppStore.getState().voiceSelections[shared.scope]).toBe('3');
});
