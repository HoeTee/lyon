// @vitest-environment jsdom
import { act, createElement } from 'react';
import { createRoot, type Root } from 'react-dom/client';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { api } from '../../../api/client';
import { useThumbnail } from '../useThumbnail';

let root: Root;
let hidden: boolean;

function Preview() {
  return useThumbnail('workspace', 'bot');
}

async function setHidden(value: boolean) {
  hidden = value;
  await act(async () => { document.dispatchEvent(new Event('visibilitychange')); });
}

beforeEach(() => {
  vi.useFakeTimers();
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true);
  hidden = false;
  vi.spyOn(document, 'hidden', 'get').mockImplementation(() => hidden);
  root = createRoot(document.createElement('div'));
});

afterEach(() => {
  act(() => root.unmount());
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
  vi.useRealTimers();
});

it('skips hidden mounts, pauses scheduled polls and refreshes immediately on return', async () => {
  const fetch = vi.spyOn(api, 'desktopThumbnail').mockResolvedValue(null);
  hidden = true;
  await act(async () => root.render(createElement(Preview)));
  expect(fetch).not.toHaveBeenCalled();
  await setHidden(false);
  expect(fetch).toHaveBeenCalledTimes(1);
  await setHidden(true);
  await vi.advanceTimersByTimeAsync(30000);
  expect(fetch).toHaveBeenCalledTimes(1);
  await setHidden(false);
  expect(fetch).toHaveBeenCalledTimes(2);
  await vi.advanceTimersByTimeAsync(10000);
  expect(fetch).toHaveBeenCalledTimes(3);
});

it('aborts on hide and ignores a late frame after resuming', async () => {
  let finish!: (frame: Blob) => void;
  const pending = new Promise<Blob>(resolve => { finish = resolve; });
  const fetch = vi.spyOn(api, 'desktopThumbnail').mockResolvedValue(null).mockReturnValueOnce(pending);
  const create = vi.fn(() => 'blob:stale');
  vi.stubGlobal('URL', class extends URL {
    static createObjectURL = create;
    static revokeObjectURL = vi.fn();
  });
  await act(async () => root.render(createElement(Preview)));
  const signal = fetch.mock.calls[0][2];
  await setHidden(true);
  expect(signal.aborted).toBe(true);
  await setHidden(false);
  expect(fetch.mock.calls[1][2].aborted).toBe(false);
  await act(async () => finish(new Blob()));
  expect(create).not.toHaveBeenCalled();
  await vi.advanceTimersByTimeAsync(10000);
  expect(fetch).toHaveBeenCalledTimes(3);
});
