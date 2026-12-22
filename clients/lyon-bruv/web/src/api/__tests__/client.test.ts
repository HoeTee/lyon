import { describe, it, expect, vi } from 'vitest';
import { LyonClient } from '../client';

const UUIDV7_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;

describe('LyonClient protocol guarantees', () => {
  it('negotiates cookie_auth and sends cookie_only: true on login with credentials include', async () => {
    const calls: Array<{ url: string; init?: RequestInit }> = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      calls.push({ url, init });
      if (url.endsWith('/v1/capabilities')) {
        return new Response(
          JSON.stringify({
            api_major: 1,
            contract_version: '1.1.0',
            features: { cookie_auth: true },
          }),
          { status: 200 },
        );
      }
      return new Response(
        JSON.stringify({
          user: { user_id: 'u_1', username: 'alice', role: 'user' },
        }),
        { status: 200 },
      );
    });

    vi.stubGlobal('fetch', fetchMock);
    try {
      const client = new LyonClient({ baseUrl: 'http://localhost:8080' });
      await client.getCapabilities();
      await client.login({ username: 'alice', password: 'secret' });

      expect(calls[1]?.init?.credentials).toBe('include');
      const body = JSON.parse(String(calls[1]?.init?.body)) as Record<string, unknown>;
      expect(body.cookie_only).toBe(true);
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it('always sends explicit execution_kind: CLOUD and UUIDv7 request_id on createSession', async () => {
    let capturedBody: Record<string, unknown> = {};
    const fetchMock = vi.fn(async (_input: RequestInfo | URL, init?: RequestInit) => {
      capturedBody = JSON.parse(String(init?.body || '{}')) as Record<string, unknown>;
      return new Response(
        JSON.stringify({
          session_id: 's_1',
          bot_id: 'bot_1',
          thread_id: 'th_1',
          session: { session_id: 's_1', user_id: 'u_1', status: 'OPEN', last_feed_seq: 0, created_at: '' },
          bot: { bot_id: 'bot_1' },
        }),
        { status: 201 },
      );
    });

    vi.stubGlobal('fetch', fetchMock);
    try {
      const client = new LyonClient();
      await client.createSession();
      expect(capturedBody.execution_kind).toBe('CLOUD');
      expect(String(capturedBody.request_id)).toMatch(UUIDV7_RE);
    } finally {
      vi.unstubAllGlobals();
    }
  });
});
