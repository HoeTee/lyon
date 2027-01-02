import { createServer } from 'node:http';
import { existsSync, readFileSync } from 'node:fs';
import path from 'node:path';
import { WebSocketServer } from 'ws';

const local = path.resolve('../../clients/lyon-bruv/web/dist');
const configured = process.env.LYON_E2E_DIST;
// The QA workflow supplies a checkout-relative path with a leading slash.
const dist = configured === '/clients/lyon-bruv/web/dist' && !existsSync(configured)
  ? local : path.resolve(configured || local);
const index = readFileSync(path.join(dist, 'index.html'));
const mime = { '.js': 'text/javascript', '.css': 'text/css', '.svg': 'image/svg+xml',
  '.png': 'image/png', '.woff2': 'font/woff2', '.json': 'application/json' };

const created_at = new Date().toISOString();
const session = { session_id: 'session', user_id: 'qa', status: 'OPEN', last_feed_seq: 1, created_at };
const bot = { bot_id: 'bot', user_id: 'qa', session_id: 'session', thread_id: 'chat', main_thread_id: 'chat',
  slug: 'lyon', profile_json: { display_name: 'Lyon Assistant' }, is_primary: true, hidden: false, lifecycle_status: 'ACTIVE', created_at };
const messages = [{ seq: 1, message_id: 'sample', role: 'assistant', content: 'Lyon selection sample', created_at }];
const preferences = { language: 'en-US', timezone: 'UTC', accent: 'blue', spell_check: true,
  sidebar: { revision: 1, sections: [], pinned_bot_ids: [] } };
const provider = { id: 'qa', name: 'QA', protocol: 'realtime_ws', is_default: true, base_url: 'ws://127.0.0.1:4173' };
const leg = { ready: false, effective_engine: 'none' };
const routes = new Map(Object.entries({
  '/healthz': { status: 'ok' },
  '/v1/capabilities': { api_major: 1, contract_version: '1.0', features: { cookie_auth: true, voice_call_v2: true } },
  '/v1/auth/me': { user_id: 'qa', username: 'qa', role: 'user' },
  '/v1/me/preferences': preferences,
  '/v1/bots': { bots: [bot] }, '/v1/bots/bot': bot,
  '/v1/sessions': { sessions: [session] },
  '/v1/threads/chat/snapshot': { thread_id: 'chat', session_id: 'session', applied_seq: 1, last_seq: 1, status: 'IDLE', delta_cursor: '1', messages },
  '/v1/threads/chat/history': { thread_id: 'chat', items: messages, next_before_seq: 0 },
  '/v1/threads/chat/voice-calls': { calls: [] },
  '/v1/threads/chat/artifacts': { items: [], has_more: false }, '/v1/artifacts': { artifacts: [] },
  '/v1/workspaces': { workspaces: [] }, '/v1/models': { models: [] }, '/v1/inbox': { items: [] },
  '/v1/market/presets': { presets: [] }, '/v1/market/packages': { packages: [] },
  '/v1/speech/providers': { providers: [provider] },
  '/v1/speech/capabilities': { stt: leg, tts: { ...leg, voices: [], default_voice: '' },
    local_sidecar: { configured: false, reachable: false, models: {} },
    realtime: { ready: true, provider_id: provider.id, provider_name: provider.name, model: 'qa', voice: 'qa', ws_path: '/v1/audio/realtime' } },
}));

const server = createServer(async (req, res) => {
  const { pathname } = new URL(req.url, 'http://localhost');
  const json = data => res.writeHead(200, { 'Content-Type': 'application/json' }).end(JSON.stringify(data));
  if (pathname === '/v1/events' || pathname === '/v1/threads/chat/events') {
    res.writeHead(200, { 'Content-Type': 'text/event-stream', 'Cache-Control': 'no-cache' });
    res.write(': connected\n\n');
    return;
  }
  if (/^\/v1\/sessions\/[^/]+\/messages$/.test(pathname)) return json({ messages });
  if ((req.method === 'PUT' && pathname === '/v1/me/preferences') ||
      (req.method === 'POST' && pathname === '/v1/threads/chat/voice-calls')) {
    let body = '';
    for await (const chunk of req) body += chunk;
    const patch = JSON.parse(body);
    if (req.method === 'POST') return json(patch);
    const { expected_sidebar_revision, sidebar, request_id, ...settings } = patch;
    return json({ ...preferences, ...settings, sidebar: sidebar
      ? { ...sidebar, revision: (expected_sidebar_revision ?? preferences.sidebar.revision) + 1 }
      : preferences.sidebar });
  }
  if (routes.has(pathname)) return json(routes.get(pathname));
  if (!pathname.startsWith('/v1/') && !pathname.startsWith('/assets/') && !path.extname(pathname)) {
    return res.writeHead(200, { 'Content-Type': 'text/html' }).end(index);
  }
  const file = path.resolve(dist, '.' + pathname);
  const type = mime[path.extname(file)];
  if (type && file.startsWith(dist + path.sep) && existsSync(file)) {
    return res.writeHead(200, { 'Content-Type': type, 'Cache-Control': 'public, max-age=3600' }).end(readFileSync(file));
  }
  console.warn('Unhandled request:', req.method, pathname);
  res.writeHead(404).end();
});

new WebSocketServer({ server, path: '/v1/audio/realtime' }).on('connection', socket => {
  socket.send(JSON.stringify({ type: 'session.created' }));
  socket.on('message', data => {
    if (JSON.parse(data).type === 'session.update') socket.send(JSON.stringify({ type: 'session.updated' }));
  });
});
server.listen(4173, '127.0.0.1');
