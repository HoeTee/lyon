import { describe, it, expect, expectTypeOf, vi } from 'vitest';
import { LyonClient } from '../client';

const UUIDV7_RE = /^[0-9a-f]{8}-[0-9a-f]{4}-7[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/;

describe('LyonClient protocol guarantees', () => {
  it('presigns a selection with session-scoped point_context and PUTs the PNG alone', async () => {
    const fetch = vi.fn().mockResolvedValueOnce(Response.json({ upload_url: '/put', artifact_id: 'screen' })).mockResolvedValueOnce(new Response());
    vi.stubGlobal('fetch', fetch);
    try {
      const file = new File(['png'], 'point-and-chat-1.png', { type: 'image/png' });
      const context = { selection_mode: 'snap' as const, app_name: 'Editor', window_title: 'Untitled', control_type: 'Button', control_name: 'Save', accessible_text: 'Save file' };
      await expect(new LyonClient().uploadArtifact(file, 'session', context)).resolves.toBe('screen');
      expect(JSON.parse(fetch.mock.calls[0][1].body)).toMatchObject({ session_id: 'session', point_context: context });
      expect(fetch.mock.calls[1]).toEqual(['/put', expect.objectContaining({ method: 'PUT', body: file })]);
    } finally { vi.unstubAllGlobals(); }
  });
  it.each(['POST', 'PATCH'])('retries %s only for an unknown memory kind field', async method => {
    const fetch = vi.fn().mockResolvedValueOnce(Response.json({ message: 'json: unknown field "kind"' }, { status: 400 }))
      .mockResolvedValueOnce(Response.json({ memory_id: 'saved' }))
      .mockResolvedValueOnce(Response.json({ message: 'unknown field "key"' }, { status: 400 }));
    vi.stubGlobal('fetch', fetch);
    try {
      const client = new LyonClient();
      const fields = { kind: 'RULE' as const, key: 'Style', content: 'Brief' };
      const write = () => method === 'POST' ? client.createMemory({ ...fields, scope: 'BOT', botId: 'b' })
        : client.updateMemory('m', { ...fields, expectedRevision: 2 });
      await expect(write()).resolves.toEqual({ memory_id: 'saved' });
      const [first, retry] = fetch.mock.calls.map(([, init]) => JSON.parse(init.body));
      expect(first).toMatchObject(fields);
      const { kind: _kind, request_id, ...rest } = first;
      expect(retry).toEqual({ ...rest, request_id: expect.stringMatching(UUIDV7_RE) });
      expect(retry.request_id).not.toBe(request_id);
      await expect(write()).rejects.toMatchObject({ status: 400 });
      expect(fetch).toHaveBeenCalledTimes(3);
    } finally { vi.unstubAllGlobals(); }
  });

  it('passes signals through speech negotiation, WAV upload, voice discovery and synthesis', async () => {
    const client = new LyonClient();
    const { signal } = new AbortController();
    const fetch = vi.fn(async (url: string, _init: RequestInit) => url.endsWith('/audio/speech')
      ? new Response('audio') : Response.json({ features: { dedicated_speech: true } }));
    vi.stubGlobal('fetch', fetch);
    try {
      await client.getSpeechCapabilities(signal);
      await client.listAudioVoices({ mode: 'cloud', speechProviderId: 'a/b' }, signal);
      await client.transcribeAudio(new Blob(['audio'], { type: 'audio/wav' }), { mode: 'local', signal });
      await client.synthesizeSpeech({ text: 'sample', mode: 'local', signal });
      await client.getSpeechCapabilities(signal, 'a/b');
      expect(fetch.mock.calls.map(([url]) => new URL(url, 'https://localhost').href.split('/v1/')[1])).toEqual([
        'speech/capabilities', 'audio/voices?engine=cloud&speech_provider_id=a%2Fb', 'capabilities', 'audio/transcriptions', 'audio/speech',
        'speech/capabilities?provider_id=a%2Fb',
      ]);
      for (const [, init] of fetch.mock.calls) expect(init.signal).toBe(signal);
      expect((fetch.mock.calls[3][1].body as FormData).get('file')).toMatchObject({ name: 'voice.wav' });
      expect(JSON.parse(String(fetch.mock.calls[4][1].body))).toEqual({ input: 'sample', mode: 'local', response_format: 'mp3' });
    } finally { vi.unstubAllGlobals(); }
  });

  it('reads account preferences and usage, and saves partial preferences with a UUIDv7', async () => {
    const calls: Array<{ url: string; init?: RequestInit }> = [];
    const prefs = { timezone: 'auto', accent: 'bot_color', language: 'auto', spell_check: true };
    vi.stubGlobal('fetch', async (url: string, init?: RequestInit) => {
      calls.push({ url: String(url), init });
      return Response.json(String(url).includes('/usage?') ? { total_tokens: 31 } : prefs);
    });
    try {
      const client = new LyonClient({ baseUrl: 'http://localhost:8080' });
      expect(await client.getPreferences()).toEqual(prefs);
      await client.updatePreferences({ spell_check: false });
      expect((await client.getAccountUsage()).total_tokens).toBe(31);
      await client.getAccountUsage(14);
      await client.upsertBotMcpBinding('a/b', 'x y', {enabled: true, tool_permissions:{read:'ASK'}});
      expect(calls.map(c => `${c.init?.method} ${new URL(c.url).pathname}${new URL(c.url).search}`)).toEqual([
        'GET /v1/me/preferences', 'PUT /v1/me/preferences', 'GET /v1/me/usage?days=7', 'GET /v1/me/usage?days=14',
        'PUT /v1/bots/a%2Fb/mcp/x%20y',
      ]);
      expect(JSON.parse(String(calls[1].init?.body))).toEqual({spell_check:false, request_id:expect.stringMatching(UUIDV7_RE)});
      expect(JSON.parse(String(calls[4].init?.body))).toEqual({enabled:true,tool_permissions:{read:'ASK'}});
    } finally { vi.unstubAllGlobals(); }
  });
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

describe('speech and per-Bot bundle contracts', () => {
  function mockGateway() {
    const requests: { method: string; path: string; body?: unknown }[] = [];
    vi.stubGlobal('fetch', async (url: string, init: RequestInit) => {
      if (url.endsWith('/v1/capabilities')) return Response.json({ features: { dedicated_speech: true } });
      const body = typeof init.body === 'string' ? JSON.parse(init.body) : init.body;
      requests.push({ method: init.method!, path: new URL(url, 'https://localhost').pathname, body });
      if (init.method === 'DELETE') return new Response(null, { status: 204 });
      return Response.json({ bot_id: 'b/1', mounted: [], available: [] }, { status: url.endsWith('/download') ? 202 : 200 });
    });
    return requests;
  }

  it('encodes call addresses and supplies distinct UUIDv7 write receipts', async () => {
    const requests = mockGateway();
    const client = new LyonClient();
    try {
      type Save = Parameters<typeof client.saveVoiceCall>[1];
      expectTypeOf<Save['utterances']>().toEqualTypeOf<{
        id: string; role: 'user' | 'assistant'; text: string; interrupted?: boolean; played_ms?: number; offset_ms?: number;
      }[] | undefined>();
      expectTypeOf<Awaited<ReturnType<typeof client.saveVoiceCall>>['title_status']>().toEqualTypeOf<'pending' | 'ready' | 'failed' | undefined>();
      const body: Save = { call_id: 'c?', started_at: new Date().toISOString(), turn_ids: ['a'],
        utterances: [{ id: 'u', role: 'assistant', text: 'Hello', interrupted: true, played_ms: 200, offset_ms: 50 }] };
      await client.listVoiceCalls('t/1');
      await client.saveVoiceCall('t/1', body);
      await client.updateVoiceCall('t/1', 'c?', { feedback: 'down' });
      const path = '/v1/threads/t%2F1/voice-calls';
      expect(requests).toEqual([
        { method: 'GET', path },
        { method: 'POST', path, body: { ...body, request_id: expect.stringMatching(UUIDV7_RE) } },
        { method: 'PATCH', path: `${path}/c%3F`, body: { feedback: 'down', request_id: expect.stringMatching(UUIDV7_RE) } },
      ]);
      expect(new Set(requests.slice(1).map(r => (r.body as { request_id: string }).request_id)).size).toBe(2);
    } finally { vi.unstubAllGlobals(); }
  });

  it('uses the dedicated catalog and provider routes including 202 and 204', async () => {
    const requests = mockGateway();
    const client = new LyonClient();
    try {
      await client.listSpeechModels();
      await client.downloadSpeechModel('a/b');
      await client.activateSpeechModel('a/b', 'ja');
      await client.deleteSpeechModel('a/b');
      await client.listSpeechProviders();
      const config = { name: 'Speech', protocol: 'openai_compatible' as const, base_url: 'https://example.org' };
      await client.testSpeechProviderConfig(config);
      await client.testSpeechProvider('a/b', { voice: 'Luna' });
      await client.createSpeechProvider(config);
      await client.deleteSpeechProvider('p?');
      expect(requests).toEqual([
        { method: 'GET', path: '/v1/speech/models' },
        { method: 'POST', path: '/v1/speech/models/a%2Fb/download' },
        { method: 'PUT', path: '/v1/speech/models/a%2Fb/activate', body: { language: 'ja' } },
        { method: 'DELETE', path: '/v1/speech/models/a%2Fb' },
        { method: 'GET', path: '/v1/speech/providers' },
        { method: 'POST', path: '/v1/speech/providers/test', body: config },
        { method: 'POST', path: '/v1/speech/providers/a%2Fb/test', body: { voice: 'Luna' } },
        { method: 'POST', path: '/v1/speech/providers', body: config },
        { method: 'DELETE', path: '/v1/speech/providers/p%3F' },
      ]);
    } finally { vi.unstubAllGlobals(); }
  });

  it('routes multipart recognition and JSON playback without overriding configured models', async () => {
    const requests = mockGateway();
    const client = new LyonClient();
    try {
      await client.transcribeAudio(new Blob(['audio']), { speechProviderId: 'speech', mode: 'cloud' });
      await client.synthesizeSpeech({ text: 'hello', mode: 'local' });
      const form = requests[0].body as FormData;
      expect(form.get('speech_provider_id')).toBe('speech');
      expect(form.get('mode')).toBe('cloud');
      expect(form.has('provider_id')).toBe(false);
      expect(requests[1].body).toEqual({ input: 'hello', mode: 'local', response_format: 'mp3' });
    } finally { vi.unstubAllGlobals(); }
  });

  it('scopes reads, mounts, tool changes and removals to the encoded Bot and bundle', async () => {
    const requests = mockGateway();
    const client = new LyonClient();
    try {
      await client.getBotBundles('b/1');
      const mount = { enabled: true, mode: 'ATTACHED' as const };
      const patch = { ...mount, disabled_tools: ['read'] };
      const result = await client.setBotBundle('b/1', 'pkg:x/y', mount);
      expect(result).toEqual({ bot_id: 'b/1', mounted: [], available: [] });
      await client.setBotBundle('b/1', 'pkg:x/y', patch);
      await client.setBotBundle('b/1', 'pkg:x/y', { enabled: false });
      const path = '/v1/bots/b%2F1/bundles/pkg%3Ax%2Fy';
      expect(requests).toEqual([
        { method: 'GET', path: '/v1/bots/b%2F1/bundles' },
        { method: 'PUT', path, body: mount },
        { method: 'PUT', path, body: patch },
        { method: 'PUT', path, body: { enabled: false } },
      ]);
    } finally { vi.unstubAllGlobals(); }
  });
});


it('lists a filtered artifact page with an encoded thread id and cursor', async () => {
  const page = { thread_id: 'a/b', has_more: true, next_before_seq: 15, items: [
    { artifact_id: 'one', filename: 'demo #1.mp4', kind: 'media', seq: 15, origin: 'tool', created_at: '2026-12-26T02:00:00Z' },
  ] };
  const fetchMock = vi.fn(async (_url: string, _init: RequestInit) => Response.json(page));
  vi.stubGlobal('fetch', fetchMock);
  try {
    const client = new LyonClient({ baseUrl: 'https://example.com' });
    expect(await client.listThreadArtifacts('a/b', { kind: 'media', q: 'demo #1', limit: 1, beforeSeq: 24 })).toEqual(page);
    const [url, init] = fetchMock.mock.calls[0]!;
    expect(init.method).toBe('GET');
    expect(new URL(url).pathname).toBe('/v1/threads/a%2Fb/artifacts');
    expect(Object.fromEntries(new URL(url).searchParams)).toEqual({ kind: 'media', q: 'demo #1', limit: '1', before_seq: '24' });
  } finally { vi.unstubAllGlobals(); }
});

it('preserves structured gateway errors for transcription and synthesis', async () => {
  const body = { code: 'LOCAL_SIDECAR_UNREACHABLE', message: 'Local engine offline' };
  vi.stubGlobal('fetch', async () => Response.json(body, { status: 502 }));
  try {
    const client = new LyonClient({ baseUrl: 'https://example.com' });
    await expect(client.transcribeAudio(new Blob(['speech']))).rejects.toMatchObject(body);
    await expect(client.synthesizeSpeech({ text: 'hello' })).rejects.toMatchObject(body);
  } finally { vi.unstubAllGlobals(); }
});
