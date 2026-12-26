import type { LyonClient } from '../api/client';
import type { Plane1Event } from '../api/types';
import { startSSEStream } from './stream';

const CHANNEL_NAME = 'lyon-bruv-feed';
const LOCK_NAME = 'lyon-bruv-plane1-leader';

type BroadcastEnvelope = { scope: string } & (
  | { type: 'plane1_event'; event: Plane1Event }
  | { type: 'plane1_terminal'; status: number });

export interface Plane1LeaderOptions {
  client: LyonClient;
  userId: string;
  onEvent: (event: Plane1Event) => void;
  onTerminalError?: (status: number) => void;
}

/**
 * Maintains a SINGLE Plane-1 `GET /v1/events?from=tail` SSE connection across all open
 * browser tabs via Web Locks (`navigator.locks`) + `BroadcastChannel('lyon-bruv-feed')`.
 * Gracefully falls back to a direct per-tab stream when Web Locks are unavailable.
 */
export function startPlane1Leader(opts: Plane1LeaderOptions): () => void {
  let disposed = false;
  let stopStream: (() => void) | null = null;
  let releaseLock: (() => void) | null = null;

  const scope = JSON.stringify([new URL(opts.client.buildUrl('/'), location.href).origin, opts.userId]);
  const valid = (event: Plane1Event) => event && typeof event.kind === 'string' &&
    (!event.user_id || event.user_id === opts.userId) && Number.isSafeInteger(event.feed_seq) && event.payload && typeof event.payload === 'object' &&
    !Array.isArray(event.payload) && (!event.payload.user_id || event.payload.user_id === opts.userId);
  let channel: BroadcastChannel | undefined;
  if (opts.userId && Boolean(navigator.locks?.request) && typeof BroadcastChannel !== 'undefined') {
    try { channel = new BroadcastChannel(`${CHANNEL_NAME}:${scope}`); } catch { /* direct stream */ }
  }

  if (channel) {
    channel.onmessage = (ev: MessageEvent<BroadcastEnvelope>) => {
      if (disposed || ev.data?.scope !== scope) return;
      if (ev.data.type === 'plane1_event' && valid(ev.data.event)) {
        opts.onEvent(ev.data.event);
      } else if (ev.data.type === 'plane1_terminal' && [401, 403].includes(ev.data.status)) {
        opts.onTerminalError?.(ev.data.status);
      }
    };
  }

  const startDirectStream = () => {
    if (disposed || stopStream) return;
    stopStream = startSSEStream({
      buildUrl: ({ cursor }) => {
        if (cursor > 0) {
          return opts.client.buildUrl(`/v1/events?cursor=${cursor}`);
        }
        return opts.client.buildUrl('/v1/events?from=tail');
      },
      headers: () => opts.client.buildAuthHeaders(),
      onEvent: (msg) => {
        if (msg.event !== 'user_feed' && msg.event !== 'session_feed' && msg.event !== 'message') {
          return;
        }
        try {
          const parsed = JSON.parse(msg.data) as Plane1Event;
          if (disposed || !valid(parsed)) return;
          opts.onEvent(parsed);
          channel?.postMessage({ scope, type: 'plane1_event', event: parsed } satisfies BroadcastEnvelope);
        } catch {
          // Ignore unknown or malformed event frames gracefully
        }
      },
      onTerminalError: (status) => {
        if (disposed) return;
        opts.onTerminalError?.(status);
        channel?.postMessage({ scope, type: 'plane1_terminal', status } satisfies BroadcastEnvelope);
      },
    });
  };

  const hasWebLocks = typeof navigator !== 'undefined' && Boolean(navigator.locks?.request);
  if (hasWebLocks && channel) {
    void navigator.locks
      .request(`${LOCK_NAME}:${scope}`, { mode: 'exclusive' }, () => {
        if (disposed) return;
        startDirectStream();
        return new Promise<void>((resolve) => {
          releaseLock = resolve;
        });
      })
      .catch(() => {
        if (!disposed) startDirectStream();
      });
  } else {
    startDirectStream();
  }

  return () => {
    disposed = true;
    stopStream?.();
    stopStream = null;
    releaseLock?.();
    releaseLock = null;
    channel?.close();
  };
}
