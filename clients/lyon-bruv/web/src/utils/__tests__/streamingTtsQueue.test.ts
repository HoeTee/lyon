import { expect, it, vi } from 'vitest';
import { sentenceSplitter, streamingTtsQueue } from '../streamingTtsQueue';

it('emits one early long clause, cleans Markdown, skips split fences and flushes the tail once', () => {
  const spoken: string[] = [];
  const feed = sentenceSplitter(text => spoken.push(text));
  let draft = '**你好**，这是一个很长的开头，';
  feed(draft.slice(0, 7));
  expect(spoken).toEqual([]);
  feed(draft);
  expect(spoken).toEqual(['你好，这是一个很长的开头，']);
  feed(draft += '接下来还有很多很多内容，等一下！\n``');
  feed(draft += '`js\nnever();\nsecret!');
  expect(spoken).toHaveLength(2);
  feed(draft += '\n```\n[Link](https://example.org)；尾巴');
  feed(draft, true);
  expect(spoken.slice(1)).toEqual(['接下来还有很多很多内容，等一下！', 'Link；', '尾巴']);
  feed(draft + '\n~~~\nnot spoken!', true);
  expect(spoken).toHaveLength(4);
});

it('keeps decimal points and URL queries intact across tokens and trims durable replies without replay', () => {
  const spoken: string[] = [];
  const feed = sentenceSplitter(text => spoken.push(text));
  feed('  It costs 2.');
  feed('  It costs 2.50.');
  expect(spoken).toHaveLength(0);
  feed('  It costs 2.50. See https://example.org?q=red');
  expect(spoken).toEqual(['It costs 2.50.']);
  feed('It costs 2.50. See https://example.org?q=red now!', true);
  expect(spoken).toEqual(['It costs 2.50.', 'See now!']);
});

it('prefetches two at a time and plays FIFO despite reversed completion', async () => {
  const release: (() => void)[] = [];
  const played: string[] = [];
  const queue = streamingTtsQueue(new AbortController().signal, async text => {
    await new Promise<void>(resolve => release.push(resolve));
    return async () => { played.push(text); };
  });
  queue.update('一。二！三？');
  expect(release).toHaveLength(2);
  release[1]();
  await vi.waitFor(() => expect(release).toHaveLength(3));
  expect(played).toEqual([]);
  release[0]();
  await vi.waitFor(() => expect(played).toEqual(['一。', '二！']));
  release[2]();
  await queue.finish('一。二！三？');
  expect(played).toEqual(['一。', '二！', '三？']);
});

it('interrupts playback and both fetches, rejecting late audio after abort', async () => {
  const stopped = vi.fn();
  const stale = vi.fn();
  const queue = streamingTtsQueue(new AbortController().signal, async (text, signal) => {
    if (text === 'first!') return () => new Promise<void>(resolve => {
      signal.addEventListener('abort', () => { stopped(); resolve(); });
    });
    await new Promise<void>(resolve => signal.addEventListener('abort', () => { stopped(); resolve(); }));
    return stale;
  });
  queue.update('first!second!third!fourth!');
  await new Promise(resolve => setTimeout(resolve));
  queue.interrupt();
  expect(stopped).toHaveBeenCalledTimes(3);
  await expect(queue.done).rejects.toMatchObject({ name: 'AbortError' });
  expect(stale).not.toHaveBeenCalled();
});
