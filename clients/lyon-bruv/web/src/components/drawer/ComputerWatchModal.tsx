import { useEffect, useRef, useState } from 'react';
import RFB from '@novnc/novnc';
import { Eye, FileTerminal, Minimize2, MousePointer2 } from 'lucide-react';
import { toast } from 'sonner';
import { api, APIError } from '../../api/client';
import { uuidv7 } from '../../api/uuidv7';
import type { Bot, InboxItem } from '../../api/types';
import { inSession, useAppStore } from '../../state/store';
import { getMessages } from '../../i18n';
import { AssistantAvatar, botDisplayName } from '../common/Avatar';
import { FilesTab } from './DetailsDrawer';

interface Props {
  bot: Bot;
  workspaceId?: string;
  takeover?: InboxItem;
  onClose: () => void;
}

export default function ComputerWatchModal({ bot, workspaceId, takeover, onClose }: Props) {
  const locale = useAppStore(s => s.locale);
  const zh = locale === 'zh-CN';
  const t = getMessages(locale);
  const thread = useAppStore(s => s.threads[bot.main_thread_id || bot.thread_id]);
  const enabled = useAppStore(s => !!s.capabilities?.features.cloud_desktop);
  const [wid, setWid] = useState(workspaceId);
  const workspace = useAppStore(s => s.workspaces.find(w => w.workspace_id === wid));
  const [panel, setPanel] = useState(!enabled);
  const [status, setStatus] = useState<'connecting' | 'connected' | 'offline'>('connecting');
  const [control, setControl] = useState(false);
  const [busy, setBusy] = useState(false);
  const [attempt, retry] = useState(0);
  const screen = useRef<HTMLDivElement>(null);
  const session = useRef<{ change: (take: boolean) => Promise<void> }>(undefined);
  const recent = thread?.messages.flatMap(message => message.tools ?? []) ?? [];
  const tools = [...recent, ...(thread?.activeTools ?? [])].filter(tool => tool.executionKind !== 'LOCAL').slice(-30).reverse();
  const title = zh ? `${botDisplayName(bot)} 的电脑` : `${botDisplayName(bot)}’s Computer`;
  const bid = bot.bot_id;

  useEffect(() => {
    const stage = screen.current!;
    // noVNC handles right-button down/up on its canvas; only cancel the browser menu.
    const preventMenu = (e: Event) => e.preventDefault();
    stage.addEventListener('contextmenu', preventMenu, { capture: true, passive: false });
    return () => stage.removeEventListener('contextmenu', preventMenu, true);
  }, []);

  useEffect(() => {
    if (!enabled) return;
    const id = uuidv7();
    let disposed = false;
    let rfb: RFB | undefined;
    let heartbeat: number | undefined;
    let held = false;
    let changing = false;
    let target = workspaceId;
    setStatus('connecting');
    setControl(false);
    setBusy(false);
    const send = (action: 'take' | 'release' | 'heartbeat') => api.desktopControl(target!, bid, id, action);
    const uncertain = (error: unknown) => !(error instanceof APIError) || error.status >= 500 || error.status === 408;
    function release(force = false) {
      window.clearTimeout(heartbeat);
      heartbeat = undefined;
      if (rfb) rfb.viewOnly = true;
      if (!disposed) setControl(false);
      if (!held && !force) return;
      held = false;
      return send('release');
    }
    function offline() {
      if (disposed) return;
      session.current = undefined;
      void release()?.catch(() => {});
      setStatus('offline');
    }
    function reconnect() {
      if (disposed || !session.current) return;
      disconnect();
      retry(n => n + 1);
    }
    async function renew() {
      const timer = heartbeat;
      let ambiguous = false;
      try {
        const next = await send('heartbeat');
        if (timer !== heartbeat) return;
        if (next.active && next.holder_session_id === id) {
          heartbeat = window.setTimeout(renew, 5000);
          return;
        }
      } catch (error) {
        ambiguous = uncertain(error);
      }
      if (timer !== heartbeat) return;
      toast.error(zh ? '已失去控制权' : 'Control lost');
      await change(false, ambiguous).catch(() => {});
    }
    async function change(take: boolean, rotate = false) {
      if (changing) throw new Error('Control change pending');
      changing = true;
      setBusy(true);
      try {
        if (!take) {
          await release(true);
          return;
        }
        const lease = await send('take').catch(async error => {
          if (uncertain(error)) {
            rotate = true;
            await send('release').catch(() => {});
          }
          throw error;
        });
        if (!lease.active || lease.holder_session_id !== id) throw new Error('Control unavailable');
        if (disposed || !session.current || !rfb) {
          await send('release');
          return;
        }
        held = true;
        rfb.viewOnly = false;
        setControl(true);
        rfb.focus();
        heartbeat = window.setTimeout(renew, 5000);
      } catch (error) {
        // A lost response can leave a release in flight at the gateway.
        if (!take) rotate = true;
        throw error;
      } finally {
        if (rotate) reconnect();
        changing = false;
        if (!disposed && session.current) setBusy(false);
      }
    }
    async function connect() {
      // Defer side effects past Strict Mode's initial setup/cleanup pair.
      await Promise.resolve();
      if (disposed) return;
      const state = useAppStore.getState();
      const cloud = state.workspaces.find(w => w.execution_kind === 'CLOUD' && w.status !== 'DELETED' &&
        (target ? w.workspace_id === target : inSession(w, state.session)));
      target ??= cloud?.workspace_id;
      if (!target || cloud?.status === 'SLEEPING' || cloud?.status === 'OFFLINE') {
        const awake = await api.wakeCloudComputer(state.session?.session_id);
        if (disposed) return;
        if (target && target !== awake.workspace_id) throw new Error('Workspace changed');
        target = awake.workspace_id;
        state.setWorkspaces([...useAppStore.getState().workspaces.filter(w => w.workspace_id !== target), awake]);
      }
      setWid(target);
      // The gateway also waits for the daemon during a cold WebSocket upgrade.
      const { url, wsProtocols } = api.desktopConnection(target, bid, id);
      rfb = new RFB(screen.current!, url, { wsProtocols, shared: true });
      rfb.scaleViewport = true;
      rfb.viewOnly = true;
      rfb.addEventListener('connect', () => {
        if (disposed) return;
        session.current = { change };
        setStatus('connected');
      });
      rfb.addEventListener('disconnect', offline);
    }
    void connect().catch(offline);
    function disconnect() {
      if (disposed) return;
      disposed = true;
      session.current = undefined;
      void release()?.catch(() => {});
      rfb?.disconnect();
    }
    function restore(event: PageTransitionEvent) {
      if (event.persisted) retry(n => n + 1);
    }
    window.addEventListener('pagehide', disconnect);
    window.addEventListener('pageshow', restore);
    return () => {
      window.removeEventListener('pagehide', disconnect);
      window.removeEventListener('pageshow', restore);
      disconnect();
    };
  }, [attempt, enabled, workspaceId, bid, zh]);

  async function toggle(done = false) {
    const active = session.current;
    if (!active || busy) return;
    try {
      await active.change(!done && !control);
      if (done && takeover && session.current === active) {
        setBusy(true);
        try {
          await api.resolveInboxItem(takeover.item_id, { decision: 'CONFIRM' });
        } finally {
          if (session.current === active) setBusy(false);
        }
        if (session.current !== active) return;
        useAppStore.getState().removeInboxItem(takeover.item_id);
        onClose();
      }
    } catch {
      toast.error(zh ? '无法更改控制权，请重试' : 'Could not change control. Please retry.');
    }
  }

  return <div role="dialog" aria-modal="true" aria-label={title} className="dark fixed inset-0 z-[45] flex flex-col bg-[#101010] text-sm text-white">
    <header className="flex items-center gap-3 px-4 py-3">
      <AssistantAvatar bot={bot} size="sm" />
      <h2 className="min-w-0 flex-1 truncate font-medium">{title}</h2>
      {enabled && <button aria-expanded={panel} onClick={() => setPanel(!panel)} className="flex items-center gap-2 rounded-full bg-white/10 px-3 py-2">
        <FileTerminal size={16} />{zh ? '文件与命令' : 'Files & Commands'}
      </button>}
      <button autoFocus title={`${t.common.close} (Esc)`} onClick={onClose} className="flex items-center gap-2 rounded-full bg-white/10 px-3 py-2"><Minimize2 size={16} />Esc</button>
    </header>
    <div className="relative min-h-0 flex-1 overflow-hidden" onContextMenu={e => { e.preventDefault(); e.stopPropagation(); }}>
      <div ref={screen} className="absolute inset-0 touch-none overflow-hidden" />
      {enabled && status !== 'connected' && <div role="status" className="absolute inset-0 grid place-content-center justify-items-center gap-3">
        <AssistantAvatar bot={bot} size="lg" working={status === 'connecting'} />
        {status === 'connecting' ? (zh ? '正在连接…' : 'Connecting') : <button onClick={() => retry(n => n + 1)}>{t.common.offline} · {t.common.retry}</button>}
      </div>}
      {status === 'connected' && <>
        {(takeover || control) && <div className="absolute inset-x-0 top-2 mx-auto flex w-fit max-w-full items-center gap-3 rounded-2xl bg-black/75 px-4 py-2 backdrop-blur">
          {takeover ? (zh ? '助手已暂停，请完成登录或验证后交还。' : 'Bot paused. Complete login or verification, then hand back.') : (zh ? '助手已暂停，你正在控制电脑' : 'Bot paused while you control the desktop')}
          {takeover && <button disabled={busy} className="shrink-0 rounded-full bg-white px-3 py-2 text-black" onClick={() => void toggle(true)}>{zh ? '完成并交还' : 'Done & hand back'}</button>}
        </div>}
        <div className="absolute inset-x-0 bottom-[max(1rem,env(safe-area-inset-bottom))] mx-auto flex w-fit items-center gap-2 rounded-full border border-white/15 bg-black/60 p-1.5 pl-4 shadow-xl backdrop-blur-xl">
          {control ? <MousePointer2 size={16} /> : <Eye size={16} />}
          {control ? (zh ? '控制中' : 'Controlling') : (zh ? '观看中' : 'Watching')}
          <button disabled={busy} className="rounded-full bg-white px-4 py-2 text-black disabled:opacity-50" onClick={() => void toggle()}>
            {control ? (zh ? '交还控制权' : 'Release control') : (zh ? '接管' : 'Take control')}
          </button>
        </div>
      </>}
      {panel && <aside className="absolute inset-y-0 right-0 w-full max-w-md space-y-6 overflow-y-auto bg-[#181818]/95 p-5 shadow-xl backdrop-blur motion-safe:starting:translate-x-full motion-safe:transition-transform">
        <section className="min-w-0">
          <h3 className="mb-3 text-white/60">{zh ? '最近的命令与工具' : 'Recent commands and tools'}</h3>
          {!tools.length && <p className="text-white/50">{t.common.empty}</p>}
          {tools.map(tool => {
            const command = tool.args?.command ?? tool.args?.cmd ?? tool.args?.path;
            return <div key={tool.stepId} className="border-b border-white/5 py-3 font-mono [overflow-wrap:anywhere]">
              <span className={`mr-2 inline-block size-2 rounded-full ${tool.status === 'running' ? 'animate-pulse bg-cyan-400' : tool.status === 'failed' ? 'bg-rose-400' : 'bg-emerald-400'}`} />
              {tool.toolName}
              {typeof command === 'string' && <pre className="mt-1 whitespace-pre-wrap text-white/85">{command}</pre>}
              <p className="mt-1 text-xs text-white/55">{tool.summary}</p>
            </div>;
          })}
        </section>
        <section className="min-w-0">
          <h3 className="mb-3 text-white/60">{t.drawer.tabs.files}</h3>
          {workspace ? <FilesTab key={workspace.workspace_id} previewId={workspace.workspace_id} /> : t.inspector.waking}
        </section>
      </aside>}
    </div>
  </div>;
}
