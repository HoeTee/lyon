/**
 * Batches high-frequency SSE token deltas into a single 16ms requestAnimationFrame flush
 * so React renders smoothly at 60fps even during 10,000-word streaming responses.
 */
export interface DeltaFlushPayload {
  text: string;
  thinking: string;
}

export class RafDeltaBatcher {
  private pending = new Map<string, DeltaFlushPayload>();
  private rafId: number | null = null;
  private onFlush: (threadId: string, payload: DeltaFlushPayload) => void;

  constructor(onFlush: (threadId: string, payload: DeltaFlushPayload) => void) {
    this.onFlush = onFlush;
  }

  push(threadId: string, kind: 'text' | 'thinking', chunk: string): void {
    if (!chunk) return;
    let entry = this.pending.get(threadId);
    if (!entry) {
      entry = { text: '', thinking: '' };
      this.pending.set(threadId, entry);
    }
    if (kind === 'text') entry.text += chunk;
    else entry.thinking += chunk;
    this.schedule();
  }

  private schedule(): void {
    if (this.rafId !== null) return;
    if (typeof requestAnimationFrame === 'function') {
      this.rafId = requestAnimationFrame(() => this.flushNow());
    } else {
      this.rafId = setTimeout(() => this.flushNow(), 16) as unknown as number;
    }
  }

  flushNow(): void {
    if (this.rafId !== null) {
      if (typeof cancelAnimationFrame === 'function') {
        cancelAnimationFrame(this.rafId);
      } else {
        clearTimeout(this.rafId);
      }
      this.rafId = null;
    }
    if (this.pending.size === 0) return;
    const entries = Array.from(this.pending.entries());
    this.pending.clear();
    for (const [threadId, payload] of entries) {
      this.onFlush(threadId, payload);
    }
  }

  clear(threadId?: string): void {
    if (threadId) {
      this.pending.delete(threadId);
    } else {
      this.pending.clear();
    }
  }
}
