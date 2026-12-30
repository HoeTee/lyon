// @vitest-environment jsdom
import { act, createElement, type ComponentProps } from 'react';
import { createRoot, type Root } from 'react-dom/client';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { Composer } from '../Composer';
import { isDictating } from '../../../utils/localDictation';

const mocks = vi.hoisted(() => ({
  captureVoice: vi.fn(), submit: vi.fn(), controlTurn: vi.fn(), uploadFile: vi.fn(),
  unlockAudio: vi.fn(), stopOutput: vi.fn(), error: vi.fn(),
  state: { threads: { thread: { activeTurnStatus: 'RUNNING' } }, appendOptimisticUserMessage: vi.fn(), locale: 'en-US', requireCtrlEnter: false, selectedModelOverride: 'model', reasoningEffort: 'high' },
}));
vi.mock('../VoiceSession', () => ({ captureVoice: mocks.captureVoice, SpeechRecovery: () => null, voiceError: () => 'failed' }));
vi.mock('../MentionPopover', () => ({ MentionPopover: () => null }));
vi.mock('../../common/Avatar', () => ({ botDisplayName: () => 'Bot' }));
vi.mock('../../../utils/audioOutput', () => ({ stopOutput: mocks.stopOutput, unlockAudio: mocks.unlockAudio }));
vi.mock('../../../api/client', () => ({ api: mocks }));
vi.mock('sonner', () => ({ toast: { error: mocks.error } }));
vi.mock('../../../state/store', () => ({
  useAppStore: Object.assign((select: (s: typeof mocks.state) => unknown) => select(mocks.state), { getState: () => mocks.state }),
  submitChatTurn: mocks.submit,
}));

type Props = ComponentProps<typeof Composer>;
type Capture = Parameters<typeof import('../VoiceSession').captureVoice>[1];
let root: Root, host: HTMLDivElement, editor: HTMLTextAreaElement, props: Props;
let capture: Capture, signal: AbortSignal, resolve: (text: string) => void, reject: (reason: Error) => void;
const stop = vi.fn();
let pending = false;

function render(changes: Partial<Props> = {}) {
  props = { ...props, ...changes };
  act(() => root.render(createElement(Composer, props)));
  editor = host.querySelector('textarea')!;
}
function button(name: string) {
  return host.querySelector<HTMLButtonElement>(`button[aria-label="${name}"],button[title="${name}"]`);
}
function click(name: string) { act(() => button(name)!.click()); }
function edit(value: string) {
  act(() => {
    Object.getOwnPropertyDescriptor(HTMLTextAreaElement.prototype, 'value')!.set!.call(editor, value);
    editor.dispatchEvent(new Event('input', { bubbles: true }));
  });
}
function key(key: string, options: KeyboardEventInit = {}, type = 'keydown', target: HTMLElement = editor) {
  const event = new KeyboardEvent(type, { key, bubbles: true, cancelable: true, ...options });
  act(() => { target.dispatchEvent(event); });
  return event.defaultPrevented;
}
function preview(value: string) { act(() => capture.text!(value, false)); }
async function complete(value: string) { await act(async () => resolve(value)); }

beforeEach(() => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true);
  vi.resetAllMocks();
  pending = false;
  mocks.state.requireCtrlEnter = false;
  mocks.captureVoice.mockImplementation((s: AbortSignal, c: Capture) => {
    signal = s;
    capture = c;
    if (!pending) c.listening(stop);
    return new Promise<string>((yes, no) => { resolve = yes; reject = no; });
  });
  host = document.createElement('div');
  document.body.append(host);
  root = createRoot(host);
  render({ bot: {} as Props['bot'], threadId: 'thread', activeTurnId: null, activeTurnRevision: 0,
    activeTurnStatus: 'IDLE', voiceSessionOpen: false, onOpenVoiceSession: vi.fn(), onSent: vi.fn() });
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  expect(isDictating()).toBe(false);
});

describe('inline Composer dictation', () => {
  it('retains final browser results when Escape discards only the interim suffix', () => {
    click('Start voice input');
    act(() => capture.text!('hello world', false, 'hello'));
    expect(editor.value).toBe('hello world');
    key('Escape');
    expect(editor.value).toBe('hello');
    expect(mocks.submit).not.toHaveBeenCalled();
  });
  it('hides the waveform during calls without blocking typed drafts', () => {
    expect(button('Start voice input')!.textContent).toBe('Click or hold Ctrl+D to dictate');
    render({ voiceSessionOpen: true });
    expect(button('Start voice chat')).toBeNull();
    expect(button('Start voice input')).toBeNull();
    expect(key('d', { ctrlKey: true })).toBe(false);
    edit('typed');
    expect(button('Send')!.disabled).toBe(false);
  });

  it('keeps one visible editor and two action slots; square keeps the final draft at its caret', async () => {
    expect(button('Start voice chat')).toBeTruthy();
    edit('a old b');
    expect(button('Start voice chat')).toBeNull();
    editor.setSelectionRange(2, 5);
    click('Start voice input');
    expect(mocks.stopOutput).toHaveBeenCalledOnce();
    expect(mocks.unlockAudio).toHaveBeenCalledOnce();
    expect(isDictating()).toBe(true);
    expect(editor.hidden).toBe(false);
    expect(editor.value).toBe('a old b');
    expect(host.querySelectorAll('button')).toHaveLength(3);
    expect(button('Finish dictation')!.querySelectorAll('i')).toHaveLength(5);
    preview('hel');
    expect(editor.value).toBe('a hel b');
    preview('hello');
    expect(editor.value).toBe('a hello b');
    click('Finish dictation');
    expect(stop).toHaveBeenCalledOnce();
    expect(isDictating()).toBe(true);
    await complete('hello!');
    expect(editor.value).toBe('a hello! b');
    expect(editor.selectionStart).toBe(8);
    expect(document.activeElement).toBe(editor);
    expect(mocks.submit).not.toHaveBeenCalled();
    expect(button('Start voice input')).toBeTruthy();
    expect(button('Send')).toBeTruthy();
    expect(isDictating()).toBe(false);
  });

  it('latches send before synchronous stop and ignores repeats, trailing callbacks and keyup', async () => {
    key('d', { ctrlKey: true });
    expect(editor.placeholder).toBe('Listening…');
    stop.mockImplementation(() => { capture.recorded(); capture.text!('last', true); });
    click('Send');
    click('Send');
    key('d', {}, 'keyup');
    expect(stop).toHaveBeenCalledOnce();
    expect(mocks.submit).not.toHaveBeenCalled();
    await complete('last syllable');
    preview('stale');
    expect(mocks.submit).toHaveBeenCalledExactlyOnceWith('thread', {
      text: 'last syllable', attachmentArtifactIds: [], options: { model: 'model', reasoning_effort: 'high' },
    }, []);
    expect(editor.value).toBe('');
    expect(button('Start voice chat')).toBeTruthy();
    expect(props.onOpenVoiceSession).not.toHaveBeenCalled();
  });

  it('accepts configured Enter only and defers snapshots during IME composition', async () => {
    mocks.state.requireCtrlEnter = true;
    click('Start voice input');
    act(() => { editor.dispatchEvent(new CompositionEvent('compositionstart', { bubbles: true })); });
    preview('hello');
    expect(editor.value).toBe('');
    key('Enter', { ctrlKey: true, isComposing: true });
    edit('中文');
    act(() => { editor.dispatchEvent(new CompositionEvent('compositionend', { bubbles: true })); });
    expect(editor.value).toBe('中文 hello');
    key('Enter');
    key('Enter', { ctrlKey: true, shiftKey: true });
    expect(stop).not.toHaveBeenCalled();
    key('Enter', { ctrlKey: true });
    expect(stop).toHaveBeenCalledOnce();
    await complete('hello!');
    expect(mocks.submit.mock.calls[0][1].text).toBe('中文 hello!');
  });

  it('scopes Ctrl+D and settles held capture on key release', async () => {
    const input = document.createElement('input');
    host.append(input);
    expect(key('d', { ctrlKey: true }, 'keydown', input)).toBe(false);
    expect(key('d', { ctrlKey: true, altKey: true })).toBe(false);
    expect(key('d', { ctrlKey: true, isComposing: true })).toBe(false);
    expect(key('d', { ctrlKey: true })).toBe(true);
    expect(key('d', { ctrlKey: true, repeat: true })).toBe(true);
    expect(mocks.captureVoice).toHaveBeenCalledOnce();
    key('Control', {}, 'keyup');
    key('d', {}, 'keyup');
    expect(stop).toHaveBeenCalledOnce();
    await complete('kept');
    expect(editor.value).toBe('kept');
    expect(mocks.submit).not.toHaveBeenCalled();
  });

  it('aborts permission requests on early release and ignores late callbacks', async () => {
    pending = true;
    key('d', { ctrlKey: true });
    key('d', {}, 'keyup');
    expect(signal.aborted).toBe(true);
    capture.listening(stop);
    preview('stale');
    await complete('stale');
    expect(editor.value).toBe('');
    expect(button('Finish dictation')).toBeNull();
  });

  it('Escape rolls back only speech, retaining concurrent manual edits', async () => {
    edit('start old');
    editor.setSelectionRange(6, 9);
    click('Start voice input');
    preview('new');
    edit('prefix start new!');
    key('Escape');
    expect(signal.aborted).toBe(true);
    await complete('ignored');
    expect(editor.value).toBe('prefix start new!');
    click('Start voice input');
    preview('more');
    edit(`> ${editor.value}`);
    key('Escape');
    expect(editor.value).toBe('> prefix start new!');
  });

  it.each(['edit', 'turn', 'thread', 'takeover', 'empty', 'unconfirmed', 'deadline'])('invalidates pending send on %s', async reason => {
    vi.useFakeTimers();
    edit('draft');
    click('Start voice input');
    preview('text');
    click('Send');
    if (reason === 'edit') edit('draft text!');
    if (reason === 'turn') render({ activeTurnId: 'other', activeTurnStatus: 'RUNNING' });
    if (reason === 'thread') render({ threadId: 'other' });
    if (reason === 'takeover') render({ voiceSessionOpen: true });
    if (reason === 'deadline') act(() => { vi.advanceTimersByTime(31000); });
    if (reason === 'unconfirmed') await act(async () => reject(new Error('unconfirmed')));
    else await complete(reason === 'empty' ? '' : 'text');
    expect(mocks.submit).not.toHaveBeenCalled();
    expect(mocks.controlTurn).not.toHaveBeenCalled();
    expect(editor.value).toBe(reason === 'thread' ? '' : reason === 'edit' ? 'draft text!' : 'draft text');
    expect(isDictating()).toBe(false);
  });

  it('keeps attachments and merged text on failed submit', async () => {
    const file = new File(['foo'], 'a.txt', { type: 'text/plain' });
    const input = host.querySelector('input')!;
    Object.defineProperty(input, 'files', { value: [file] });
    mocks.uploadFile.mockResolvedValue('id');
    await act(async () => { input.dispatchEvent(new Event('change', { bubbles: true })); });
    expect(button('Start voice chat')).toBeNull();
    click('Start voice input');
    click('Send');
    mocks.submit.mockRejectedValueOnce(new Error('offline'));
    await complete('with file');
    expect(mocks.submit.mock.calls[0][1].attachmentArtifactIds).toEqual(['id']);
    expect(mocks.submit.mock.calls[0][2]).toEqual([{ artifactId: 'id', filename: 'a.txt', sizeBytes: 3, mimeType: 'text/plain' }]);
    expect(editor.value).toBe('with file');
    expect(host.textContent).toContain('a.txt');
    expect(mocks.error).toHaveBeenCalledWith('offline');
  });

  it('never cancels a running turn from dictation; sends one STEER at the expected revision', async () => {
    render({ activeTurnId: 'turn', activeTurnRevision: 5, activeTurnStatus: 'RUNNING' });
    expect(button('Stop')).toBeNull();
    expect(button('Start voice chat')).toBeTruthy();
    click('Start voice input');
    click('Finish dictation');
    await complete('first');
    expect(mocks.controlTurn).not.toHaveBeenCalled();
    click('Start voice input');
    expect(button('Send')!.querySelector('.lucide-arrow-up')).toBeTruthy();
    click('Send');
    await complete('second');
    expect(mocks.controlTurn).toHaveBeenCalledExactlyOnceWith('thread', 'turn', { kind: 'STEER', requestId: expect.any(String), expectedRevision: 5, text: 'first second' });
    expect(mocks.submit).not.toHaveBeenCalled();
  });

  it.each([false, true])('sends the exact merged snapshot with outside whitespace (steer=%s)', async steer => {
    if (steer) render({ activeTurnId: 'turn', activeTurnRevision: 5, activeTurnStatus: 'RUNNING' });
    edit('\n  old  \n');
    editor.setSelectionRange(3, 6);
    click('Start voice input');
    click('Send');
    await complete('new');
    const sent = steer ? mocks.controlTurn.mock.calls[0][2] : mocks.submit.mock.calls[0][1];
    expect(sent.text).toBe('\n  new  \n');
  });

  it('retains ordinary typed submission trimming', async () => {
    edit('\n  typed   \n');
    await act(async () => button('Send')!.click());
    expect(mocks.submit.mock.calls[0][1].text).toBe('typed');
  });
});
