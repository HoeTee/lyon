import { afterEach, describe, expect, it, vi } from 'vitest';
import { joinWindow, localDictation } from '../localDictation';

afterEach(() => {
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

async function open(transcribe = vi.fn<(audio: Blob) => Promise<string>>().mockResolvedValue('hello'), mode = 'worklet') {
  const controller = new AbortController();
  const track = { stop: vi.fn() };
  const stream = { getTracks: () => [track] } as unknown as MediaStream;
  const close = vi.fn(async () => {});
  const script = { connect: vi.fn(), disconnect: vi.fn(), onaudioprocess: null as null | ((event: AudioProcessingEvent) => void) };
  const addModule = vi.fn(async () => { if (mode === 'blocked') throw new Error('CSP'); });
  const port = { postMessage: vi.fn(), close: vi.fn(), onmessage: vi.fn<(event: { data: Float32Array | null }) => void>() };
  vi.stubGlobal('AudioContext', class {
    constructor(opts: AudioContextOptions) { expect(opts.sampleRate).toBe(16000); }
    audioWorklet = mode === 'missing' ? undefined : { addModule };
    createScriptProcessor = () => script;
    resume = async () => {};
    createMediaStreamSource = () => ({ connect: vi.fn() });
    close = close;
  });
  vi.stubGlobal('AudioWorkletNode', class { port = port; connect = vi.fn(); });
  const capture = { listening: vi.fn<(stop: () => void) => void>(), recorded: vi.fn(), text: vi.fn(), meter: vi.fn() };
  const result = localDictation(stream, controller.signal, capture, transcribe);
  await Promise.resolve();
  await Promise.resolve();
  const stop = capture.listening.mock.calls[0][0];
  const feed = (n: number, volume = 0.15, length = 320) => {
    for (let i = 0; i < n; i++) port.onmessage({ data: new Float32Array(length).fill(volume) });
  };
  const flush = () => port.onmessage({ data: null });
  return { feed, flush, stop, result, port, controller, track, capture, transcribe, close, script, addModule };
}

describe('rolling local dictation', () => {
  it.each(['missing', 'blocked'])('falls back when AudioWorklet is %s, including the last partial frame', async mode => {
    const r = await open(undefined, mode);
    expect(r.addModule).toHaveBeenCalledTimes(mode === 'blocked' ? 1 : 0);
    expect(r.script.connect).toHaveBeenCalledOnce();
    const inputBuffer = { getChannelData: () => new Float32Array(1024).fill(0.2) };
    for (let i = 0; i < 12; i++) r.script.onaudioprocess!({ inputBuffer } as unknown as AudioProcessingEvent);
    await Promise.resolve();
    expect(r.capture.text).toHaveBeenCalledWith('hello', false);
    r.stop();
    expect(r.track.stop).toHaveBeenCalledOnce();
    await expect(r.result).resolves.toBe('hello');
    expect(r.transcribe.mock.calls.at(-1)![0].size).toBe(44 + 2 * 1024 * 12);
    expect(r.script.onaudioprocess).toBeNull();
    expect(r.script.disconnect).toHaveBeenCalledOnce();
    expect(r.port.postMessage).not.toHaveBeenCalled();
  });

  it('streams replaceable standalone PCM WAVs and drains short tail after immediate mic release', async () => {
    const r = await open(vi.fn().mockResolvedValueOnce('hel').mockResolvedValueOnce('hello!'));
    r.feed(35);
    await Promise.resolve();
    expect(r.capture.text).toHaveBeenCalledWith('hel', false);
    expect(r.capture.meter).toHaveBeenCalledWith(1);
    r.stop();
    r.stop();
    expect(r.track.stop).toHaveBeenCalledOnce();
    expect(r.capture.recorded).toHaveBeenCalledOnce();
    expect(r.port.postMessage).toHaveBeenCalledWith('flush');
    r.feed(1, 0.3, 72);
    r.flush();
    await expect(r.result).resolves.toBe('hello!');
    expect(r.close).toHaveBeenCalledOnce();
    expect(r.capture.text).toHaveBeenLastCalledWith('hello!', true);
    for (const [i, [audio]] of r.transcribe.mock.calls.entries()) {
      expect(audio.type).toBe('audio/wav');
      const bytes = new DataView(await audio.arrayBuffer());
      expect(bytes.byteLength).toBe(44 + 2 * (35 * 320 + i * 72));
      expect(bytes.getUint32(0)).toBe(0x52494646);
      expect(bytes.getUint32(8)).toBe(0x57415645);
      expect(bytes.getUint16(22, true)).toBe(1);
      expect(bytes.getUint32(24, true)).toBe(16000);
      expect(bytes.getUint16(34, true)).toBe(16);
      expect(bytes.getUint32(40, true)).toBe(bytes.byteLength - 44);
    }
  });

  it('serializes inference, skips obsolete previews and preserves queued finals in order', async () => {
    let respond!: (text: string) => void;
    const r = await open(vi.fn().mockImplementationOnce(() => new Promise(resolve => { respond = resolve; }))
      .mockResolvedValueOnce('hello').mockResolvedValueOnce('hello'));
    r.feed(140);
    r.feed(25, 0);
    r.feed(45);
    r.stop();
    r.flush();
    expect(r.transcribe).toHaveBeenCalledOnce();
    respond('obsolete');
    await expect(r.result).resolves.toBe('hello hello');
    expect(r.transcribe).toHaveBeenCalledTimes(3);
    expect(r.capture.text.mock.calls).toEqual([['hello', true], ['hello hello', true]]);
  });

  it('does not re-upload an already finalized phrase after silence', async () => {
    const r = await open();
    r.feed(8);
    r.feed(100, 0);
    await Promise.resolve();
    expect(r.capture.text).toHaveBeenCalledWith('hello', true);
    expect(r.track.stop).not.toHaveBeenCalled();
    r.stop();
    r.flush();
    await expect(r.result).resolves.toBe('hello');
    expect(r.transcribe).toHaveBeenCalledOnce();
  });

  it('reuses the complete decode at the exact stop offset', async () => {
    const r = await open();
    r.feed(35);
    await Promise.resolve();
    r.stop();
    r.flush();
    await expect(r.result).resolves.toBe('hello');
    expect(r.transcribe).toHaveBeenCalledOnce();
    expect(r.capture.text.mock.calls).toEqual([['hello', false], ['hello', true]]);
  });

  it('limits initial silence and releases the microphone without uploading silence', async () => {
    const r = await open();
    r.feed(1500, 0);
    await expect(r.result).rejects.toMatchObject({ name: 'NoSpeechError' });
    expect(r.transcribe).not.toHaveBeenCalled();
    expect(r.track.stop).toHaveBeenCalledOnce();
  });

  it('bounds a stalled queue without submitting a partial sentence', async () => {
    const r = await open(vi.fn(() => new Promise<string>(() => {})));
    for (let i = 0; i < 11; i++) {
      r.feed(10);
      r.feed(26, 0);
    }
    await expect(r.result).rejects.toMatchObject({ name: 'QuotaExceededError' });
    expect(r.transcribe).toHaveBeenCalledOnce();
    expect(r.track.stop).toHaveBeenCalledOnce();
  });

  it('bounds uninterrupted windows and limits de-duplication to their seam', async () => {
    const r = await open(vi.fn().mockResolvedValueOnce('preview').mockResolvedValueOnce('hello world')
      .mockResolvedValueOnce('World again'));
    r.feed(420);
    r.stop();
    r.flush();
    await expect(r.result).resolves.toBe('hello world again');
    expect(r.transcribe.mock.calls.map(([blob]) => blob.size)).toEqual([35, 400, 55].map(n => n * 640 + 44));
    expect(joinWindow('你好世界。', '世界，再见', true)).toBe('你好世界。再见');
    expect(joinWindow('hello', 'hello hello', false)).toBe('hello hello hello');
  });

  it('drops late results after abort', async () => {
    const r = await open();
    r.feed(35);
    r.controller.abort();
    await expect(r.result).rejects.toMatchObject({ name: 'AbortError' });
    expect(r.capture.text).not.toHaveBeenCalled();
    expect(r.track.stop).toHaveBeenCalledOnce();
    expect(r.close).toHaveBeenCalledOnce();
  });

  it('rejects empty finals rather than sending the preview', async () => {
    const r = await open(vi.fn().mockResolvedValueOnce('maybe').mockResolvedValueOnce(''));
    r.feed(36);
    await Promise.resolve();
    r.stop();
    r.flush();
    await expect(r.result).rejects.toMatchObject({ name: 'NoSpeechError' });
    expect(r.capture.text.mock.calls).toEqual([['maybe', false]]);
  });

  it('times out a missing worklet acknowledgement', async () => {
    vi.useFakeTimers();
    const r = await open();
    r.stop();
    vi.advanceTimersByTime(1600);
    await expect(r.result).rejects.toMatchObject({ name: 'TimeoutError' });
    expect(r.close).toHaveBeenCalledOnce();
  });
});
