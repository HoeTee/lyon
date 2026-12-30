import { afterEach, expect, it, vi } from 'vitest';
import { LyonClient } from '../client';
import { uuidv7 } from '../uuidv7';

afterEach(() => vi.unstubAllGlobals());

it('encodes gallery filters and IDs and posts only the requested fields', async () => {
  const copy = { bot: { id: 'new', display_name: 'Scout', main_thread_id: 'fresh', avatar_shape: 'hexagon',
    avatar_color: '#F07B32', accent_tint: '#F07B3226' }, thread_id: 'fresh' };
  const install = { ...copy, missing_apps: ['github'], installed_skills: [], created_routines: 1 };
  const fetch = vi.fn(async (url: string, init: RequestInit) => init.method === 'POST'
    ? Response.json(url.endsWith('/install') ? install : copy, { status: 201 }) : Response.json({}));
  vi.stubGlobal('fetch', fetch);
  const api = new LyonClient();
  await api.listBotTemplates();
  await api.listBotTemplates({ category: 'research', q: 'a & b', featured: false });
  await api.getBotTemplate('t/1');
  const body = { request_id: uuidv7(), display_name: 'Scout', enable_routines: false };
  expect(await api.installBotTemplate('t/1', body)).toEqual(install);
  expect(await api.duplicateBot('b/1')).toEqual(copy);
  expect(fetch.mock.calls.map(([path, init]) => `${init.method} ${path}`)).toEqual([
    'GET /v1/bot-templates', 'GET /v1/bot-templates?category=research&q=a+%26+b&featured=false',
    'GET /v1/bot-templates/t%2F1', 'POST /v1/bot-templates/t%2F1/install', 'POST /v1/bots/b%2F1/duplicate',
  ]);
  expect(JSON.parse(String(fetch.mock.calls[3][1].body))).toEqual(body);
  expect(JSON.parse(String(fetch.mock.calls[4][1].body))).toEqual({ request_id: expect.stringMatching(/^[\da-f-]{14}7/) });
});
