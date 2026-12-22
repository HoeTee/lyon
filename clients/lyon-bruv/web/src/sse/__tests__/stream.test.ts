import { describe, it, expect, vi } from 'vitest';
import { parseSSEBlock, startSSEStream } from '../stream';
import type { ThreadSnapshotResp } from '../../api/types';

function makeChunkedStream(chunks: string[]): ReadableStream<Uint8Array> {
  const encoder = new TextEncoder();
  return new ReadableStream({
    start(controller) {
      for (const c of chunks) {
        controller.enqueue(encoder.encode(c));
      }
      controller.close();
    },
  });
}

describe('SSE stream parser & protocol rules', () => {
  it('parses multi-line SSE frames and ignores keepalive comments', () => {
    const keepalive = parseSSEBlock(': keepalive');
    expect(keepalive).toBeNull();

    const parsed = parseSSEBlock('id: 42\nevent: durable\ndata: {"seq":42,"kind":"turn.started"}');
    expect(parsed).toEqual({
      id: '42',
      event: 'durable',
      data: '{"seq":42,"kind":"turn.started"}',
    });
  });

  it('tracks Last-Event-ID and delta_cursor and handles resync downward cursor override', async () => {
    const seenUrls: string[] = [];
    const seenLastEventIds: Array<string | undefined> = [];
    const seenEvents: string[] = [];

    let callCount = 0;
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      callCount++;
      const url = String(input);
      seenUrls.push(url);
      const hdrs = (init?.headers || {}) as Record<string, string>;
      seenLastEventIds.push(hdrs['Last-Event-ID']);

      if (callCount === 1) {
        return new Response(
          makeChunkedStream([
            'id: 50\nevent: durable\ndata: {"seq":50,"kind":"turn.started"}\n\n',
            'event: delta\ndata: {"delta_id":"1700-1","kind":"assistant.text.delta","text":"hi"}\n\n',
            'event: resync\ndata: {"reason":"CURSOR_EXPIRED","snapshot_url":"/v1/threads/th_1/snapshot"}\n\n',
          ]),
          { status: 200, headers: { 'Content-Type': 'text/event-stream' } },
        );
      }

      // Second connection after resync must stop via 404 after proving downward cursor override
      return new Response('not found', { status: 404 });
    });

    const snapshotResp: ThreadSnapshotResp = {
      thread_id: 'th_1',
      session_id: 's_1',
      applied_seq: 12, // Intentionally LOWER than cursor 50!
      last_seq: 12,
      status: 'IDLE',
      delta_cursor: '1690-0',
    };

    const onSnapshotApplied = vi.fn();
    let resolveDone!: () => void;
    const donePromise = new Promise<void>((r) => {
      resolveDone = r;
    });

    const stop = startSSEStream({
      buildUrl: ({ cursor, deltaCursor }) =>
        `/v1/threads/th_1/events?cursor=${cursor}&delta_cursor=${deltaCursor}`,
      fetchImpl: fetchMock as unknown as typeof fetch,
      onEvent: (m) => seenEvents.push(`${m.event}:${m.id}`),
      onResync: async () => snapshotResp,
      onSnapshotApplied,
      onTerminalError: () => resolveDone(),
      baseBackoffMs: 5,
    });

    await donePromise;
    stop();

    expect(seenEvents).toEqual(['durable:50', 'delta:']);
    expect(onSnapshotApplied).toHaveBeenCalledWith(snapshotResp);
    // Reconnect URL & Last-Event-ID MUST reflect applied_seq=12 (downward override!) and delta_cursor=1690-0
    expect(seenUrls[1]).toBe('/v1/threads/th_1/events?cursor=12&delta_cursor=1690-0');
    expect(seenLastEventIds[1]).toBe('12');
    expect(fetchMock).toHaveBeenCalledTimes(2);
  });

  it('stops immediately without retrying on terminal 401/403/404 responses', async () => {
    for (const status of [401, 403, 404]) {
      const fetchMock = vi.fn(async () => new Response('err', { status }));
      const terminalStatus = await new Promise<number>((resolve) => {
        startSSEStream({
          buildUrl: () => '/v1/events',
          fetchImpl: fetchMock as unknown as typeof fetch,
          onEvent: () => {},
          onTerminalError: (s) => resolve(s),
          baseBackoffMs: 5,
        });
      });
      expect(terminalStatus).toBe(status);
      expect(fetchMock).toHaveBeenCalledTimes(1);
    }
  });
});
