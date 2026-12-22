import type { ThreadSnapshotResp } from '../api/types';

export interface SSEMessage {
  id: string;
  event: string;
  data: string;
}

export interface SSEStreamOptions {
  buildUrl: (state: { cursor: number; deltaCursor: string }) => string;
  headers?: () => Record<string, string>;
  initialCursor?: number;
  initialDeltaCursor?: string;
  fetchImpl?: typeof fetch;
  onEvent: (msg: SSEMessage) => void;
  onResync?: () => Promise<ThreadSnapshotResp>;
  onSnapshotApplied?: (snap: ThreadSnapshotResp) => void;
  onTerminalError?: (status: number) => void;
  onStateChange?: (state: 'connecting' | 'open' | 'reconnecting' | 'stopped') => void;
  baseBackoffMs?: number;
  maxBackoffMs?: number;
}

const TERMINAL_STATUSES = new Set([401, 403, 404]);

export function parseSSEBlock(block: string): SSEMessage | null {
  let id = '';
  let event = 'message';
  const dataLines: string[] = [];
  for (const rawLine of block.split(/\r?\n/)) {
    if (!rawLine || rawLine.startsWith(':')) continue;
    const colon = rawLine.indexOf(':');
    const field = colon === -1 ? rawLine : rawLine.slice(0, colon);
    let value = colon === -1 ? '' : rawLine.slice(colon + 1);
    if (value.startsWith(' ')) value = value.slice(1);
    if (field === 'id') id = value;
    else if (field === 'event') event = value;
    else if (field === 'data') dataLines.push(value);
  }
  if (!dataLines.length && event === 'message' && !id) return null;
  return { id, event, data: dataLines.join('\n') };
}

export function startSSEStream(opts: SSEStreamOptions): () => void {
  const fetchFn = opts.fetchImpl || globalThis.fetch.bind(globalThis);
  const controller = new AbortController();
  const baseMs = opts.baseBackoffMs ?? 500;
  const maxMs = opts.maxBackoffMs ?? 30_000;

  let cursor = opts.initialCursor ?? 0;
  let deltaCursor = opts.initialDeltaCursor ?? '';
  let attempt = 0;
  let stopped = false;

  const sleep = (ms: number) =>
    new Promise<void>((resolve) => {
      const timer = setTimeout(resolve, ms);
      controller.signal.addEventListener('abort', () => {
        clearTimeout(timer);
        resolve();
      }, { once: true });
    });

  const run = async () => {
    while (!stopped && !controller.signal.aborted) {
      opts.onStateChange?.(attempt === 0 ? 'connecting' : 'reconnecting');
      const headers: Record<string, string> = {
        Accept: 'text/event-stream',
        ...(opts.headers ? opts.headers() : {}),
      };
      if (cursor > 0) headers['Last-Event-ID'] = String(cursor);

      let needsImmediateReconnect = false;
      try {
        const url = opts.buildUrl({ cursor, deltaCursor });
        const res = await fetchFn(url, {
          method: 'GET',
          headers,
          credentials: 'include',
          signal: controller.signal,
        });
        if (TERMINAL_STATUSES.has(res.status)) {
          stopped = true;
          opts.onStateChange?.('stopped');
          opts.onTerminalError?.(res.status);
          return;
        }
        if (!res.ok || !res.body) throw new Error(`SSE HTTP ${res.status}`);

        attempt = 0;
        opts.onStateChange?.('open');
        const reader = res.body.getReader();
        const decoder = new TextDecoder();
        let buffer = '';

        while (!stopped && !controller.signal.aborted) {
          const { done, value } = await reader.read();
          if (done) break;
          buffer += decoder.decode(value, { stream: true });
          const parts = buffer.split(/\r?\n\r?\n/);
          buffer = parts.pop() || '';
          for (const part of parts) {
            const msg = parseSSEBlock(part);
            if (!msg) continue;
            if (msg.event === 'resync' && opts.onResync) {
              const snap = await opts.onResync();
              // Mandatory Rule 5: unconditionally replace cursor & delta_cursor (even downward!)
              cursor = typeof snap.applied_seq === 'number' ? snap.applied_seq : snap.last_seq ?? 0;
              deltaCursor = snap.delta_cursor || '0-0';
              opts.onSnapshotApplied?.(snap);
              needsImmediateReconnect = true;
              await reader.cancel().catch(() => {});
              break;
            }
            if (msg.id && /^\d+$/.test(msg.id)) cursor = Number(msg.id);
            if (msg.event === 'delta') {
              try {
                const parsed = JSON.parse(msg.data) as { delta_id?: string };
                if (parsed.delta_id) deltaCursor = parsed.delta_id;
              } catch { /* ignore malformed delta */ }
            }
            opts.onEvent(msg);
          }
          if (needsImmediateReconnect) break;
        }
      } catch {
        if (stopped || controller.signal.aborted) break;
      }

      if (stopped || controller.signal.aborted) break;
      if (needsImmediateReconnect) {
        attempt = 0;
        continue;
      }
      const jitter = Math.random() * 0.3 + 0.85;
      const delay = Math.min(maxMs, Math.round(baseMs * Math.pow(2, Math.min(attempt, 8)) * jitter));
      attempt++;
      await sleep(delay);
    }
    opts.onStateChange?.('stopped');
  };

  void run();
  return () => {
    stopped = true;
    controller.abort();
  };
}
