import { useState } from 'react';
import { Eye, MessageSquare, Minimize2 } from 'lucide-react';
import { toast } from 'sonner';
import type { Bot } from '../../api/types';
import { inSession, submitChatTurn, useAppStore } from '../../state/store';
import { getMessages } from '../../i18n';
import { AssistantAvatar, botDisplayName } from '../common/Avatar';
import { FilesTab } from './DetailsDrawer';

interface Props {
  bot: Bot;
  workspaceId?: string;
  onClose: () => void;
}

export default function ComputerWatchModal({ bot, workspaceId, onClose }: Props) {
  const locale = useAppStore(s => s.locale);
  const zh = locale === 'zh-CN';
  const t = getMessages(locale);
  const threadId = bot.main_thread_id || bot.thread_id;
  const thread = useAppStore(s => s.threads[threadId]);
  const workspace = useAppStore(s => s.workspaces.find(w => w.execution_kind === 'CLOUD' && w.status !== 'DELETED' &&
    inSession(w, s.session) && (!workspaceId || w.workspace_id === workspaceId)));
  const busy = !!thread && !['IDLE', 'FAILED'].includes(thread.activeTurnStatus);
  const awake = workspace && ['RUNNING', 'AWAKE'].includes(workspace.status);
  const status = awake ? t.inspector.awake : workspace?.status === 'SLEEPING' ? t.common.sleeping
    : workspace?.status === 'OFFLINE' ? t.common.offline : t.inspector.waking;
  const [control, setControl] = useState(false);
  const [text, setText] = useState('');
  const [sending, setSending] = useState(false);
  const recent = thread?.messages.flatMap(message => message.tools ?? []) ?? [];
  const tools = [...recent, ...(thread?.activeTools ?? [])].filter(tool => tool.executionKind !== 'LOCAL').slice(-30).reverse();
  const title = zh ? `${botDisplayName(bot)} 的电脑` : `${botDisplayName(bot)}’s Computer`;

  async function send() {
    if (!control || !text.trim() || busy || sending || !awake) return;
    setSending(true);
    try {
      await submitChatTurn(threadId, { text: text.trim(), targetWorkspaceId: workspace.workspace_id });
      setText('');
      toast.success(zh ? '指令已发送' : 'Instruction sent');
    } catch {
      toast.error(t.common.unknownError);
    } finally {
      setSending(false);
    }
  }

  return <div role="dialog" aria-modal="true" aria-label={title} style={{ bottom: 'var(--keyboard-offset, 0px)', paddingBottom: 'max(1rem, env(safe-area-inset-bottom))' }} className="dark fixed inset-0 z-[45] flex flex-col gap-4 bg-[#0e0e0e] p-4 text-sm text-white sm:px-8">
    <header className="flex items-center gap-3">
      <AssistantAvatar bot={bot} size="sm" working={status === t.inspector.waking} />
      <div className="min-w-0 flex-1">
        <h2 className="truncate font-medium">{title}</h2>
        <p className="truncate text-xs text-white/60">{status} · {workspace?.workspace_id} {workspace?.local_root_hint}</p>
      </div>
      <button autoFocus title={`${t.common.close} (Esc)`} onClick={onClose} className="flex items-center gap-2 rounded-full bg-white/10 px-3 py-2"><Minimize2 size={16} />Esc</button>
    </header>
    <div className="grid min-h-0 flex-1 content-start gap-5 overflow-auto rounded-2xl border border-white/10 bg-[#181818] p-4 md:grid-cols-[minmax(0,1fr)_minmax(16rem,32%)] md:p-6">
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
    </div>
    {control && <form className="mx-auto flex shrink-0 w-full max-w-2xl gap-2 rounded-full bg-[#222] p-2" onSubmit={e => { e.preventDefault(); void send(); }}>
      <input autoFocus className="min-w-0 flex-1 bg-transparent px-3" placeholder={zh ? '向助手发送电脑操作指令' : 'Send a computer instruction to the Bot'}
        disabled={busy || sending || !awake} value={text} onChange={e => setText(e.target.value)} />
      <button disabled={busy || sending || !awake || !text.trim()} className="rounded-full bg-white px-4 py-2 text-black disabled:opacity-40">{zh ? '发送' : 'Send'}</button>
    </form>}
    <div className="mx-auto flex items-center gap-3 rounded-full border border-white/10 bg-white/10 p-1.5 pl-4 shadow-xl backdrop-blur-xl">
      {control ? <MessageSquare size={16} className="text-emerald-300" /> : <Eye size={16} />}
      {control ? (zh ? '发送指令' : 'Send instruction') : (zh ? '查看命令与文件' : 'Watching commands & files')}
      <button className="rounded-full bg-white px-3 py-1.5 text-black" onClick={() => setControl(!control)}>
        {control ? (zh ? '取消' : 'Cancel') : (zh ? '发送指令' : 'Send instruction')}
      </button>
    </div>
  </div>;
}
