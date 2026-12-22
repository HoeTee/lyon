import type { LyonClient } from '../api/client';
import type { Plane1Event } from '../api/types';
import { startSSEStream } from './stream';

const CHANNEL_NAME = 'lyon-bruv-feed';
const LOCK_NAME = 'lyon-bruv-plane1-leader';

type BroadcastEnvelope =
  | { type: 'plane1_event'; event: Plane1Event }
  | { type: 'plane1_terminal'; status: number };

export interface Plane1LeaderOptions {
  client: LyonClient;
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

  const channel =
    typeof BroadcastChannel !== 'undefined' ? new BroadcastChannel(CHANNEL_NAME) : null;

  if (channel) {
    channel.onmessage = (ev: MessageEvent<BroadcastEnvelope>) => {
      if (disposed || !ev.data) return;
      if (ev.data.type === 'plane1_event') {
        opts.onEvent(ev.data.event);
      } else if (ev.data.type === 'plane1_terminal') {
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
          if (!parsed || typeof parsed.kind !== 'string') return;
          opts.onEvent(parsed);
          channel?.postMessage({ type: 'plane1_event', event: parsed } satisfies BroadcastEnvelope);
        } catch {
          // Ignore unknown or malformed event frames gracefully
        }
      },
      onTerminalError: (status) => {
        opts.onTerminalError?.(status);
        channel?.postMessage({ type: 'plane1_terminal', status } satisfies BroadcastEnvelope);
      },
    });
  };

  const hasWebLocks = typeof navigator !== 'undefined' && Boolean(navigator.locks?.request);
  if (hasWebLocks) {
    void navigator.locks
      .request(LOCK_NAME, { mode: 'exclusive' }, () => {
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
