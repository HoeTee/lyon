import type { Bot } from '../../api/types';
import { botActivity, useAppStore, type ThreadProjection } from '../../state/store';
import { formatMsg, getMessages, type Locale, type Messages } from '../../i18n';
import { ToolProgressPill } from './ToolProgressPill';

type Progress = Messages['chat']['progress'];
const aliases: Record<string, keyof Progress['operations']> = {
  exec: 'run_command', bash: 'run_command', shell: 'run_command', fs_read: 'file_read', read_file: 'file_read',
  exec_pty: 'run_command', shell_run: 'run_command', codemode_exec: 'run_command', fs_tree: 'file_read', fs_search: 'file_read', fs_patch: 'file_write',
  fs_write: 'file_write', write_file: 'file_write', apply_patch: 'file_write', file_edit: 'file_write', writing_file: 'file_write',
  search: 'web_search', searching: 'web_search', fetch: 'web_fetch', x_search: 'social_search',
  search_history: 'history_search', read_history: 'history_read', read_image: 'image_read',
  bot_read_history: 'history_read', bot_search_history: 'history_search', bot_dispatch: 'dispatch_peers',
  remember: 'memory_save', recall_memory: 'memory_recall', dispatching_peers: 'dispatch_peers',
  synthesis: 'synthesize', synthesizing: 'synthesize',
};

function phrase(t: Progress, name = '', subject?: string) {
  const key = Object.hasOwn(aliases, name) ? aliases[name] : name;
  if (subject && Object.hasOwn(t.withSubject, key)) {
    return formatMsg(t.withSubject[key as keyof Progress['withSubject']], { subject });
  }
  return Object.hasOwn(t.operations, key) ? t.operations[key as keyof Progress['operations']] : undefined;
}

export function resolveProgress(thread: ThreadProjection, locale: Locale) {
  const t = getMessages(locale).chat;
  const step = thread.activeTools.find((tool) => tool.status === 'running');
  const name = step?.toolName.toLowerCase().replace(/^brain\./, '') ?? '';
  if (thread.activeTurnStatus === 'WAITING') return { label: t.waitingYou, phase: 'waiting' };
  if (thread.activeTurnStatus === 'PAUSED') return { label: t.taskPaused, phase: 'paused' };
  if (step) return { label: phrase(t.progress, name) ?? t.progress.working, phase: 'tool' };
  if (thread.cloudWaking || thread.livePhase === 'preparing') {
    return { label: thread.cloudWaking ? t.progress.waking : t.progress.preparing, phase: 'cloud' };
  }
  return { label: t.workingNow, phase: 'thinking' };
}

function plainPreview(text = '') {
  return text.slice(0, 1024).replace(/!?\[([^\]]*)\]\([^)]*\)/g, '$1').replace(/^\s*(?:#{1,6}|>|[-*+])\s+/gm, '')
    .replace(/(\*\*|__|~~|`+|\*)(.+?)\1/g, '$2').replace(/\s+/g, ' ').trim();
}

export function botView(bot: Bot, thread: ThreadProjection | undefined, locale: Locale) {
  const { chat, sidebar } = getMessages(locale);
  const zh = locale === 'zh-CN';
  const { status, action, thread: current } = botActivity(bot, thread);
  const active = status === 'RUNNING' || status === 'QUEUED';
  const progress = bot.progress_json;
  const operation = current && resolveProgress(current, locale);
  const detail = thread?.activeTurnId && progress?.turn_id === thread.activeTurnId ? progress.progress_detail : undefined;
  const specific = detail && phrase(chat.progress, detail.operation, detail.subject);
  const fallback = detail?.operation !== 'thinking' && phrase(chat.progress, action);
  const live = specific ? { phase: detail.operation, label: specific }
    : operation?.phase === 'tool' || operation?.phase === 'cloud' ? operation
    : fallback ? { phase: action, label: fallback } : undefined;
  const phase = active ? live?.phase ?? 'thinking' : status.toLowerCase();
  const indicator: 'static' | 'avatar' | 'dots' = !active ? 'static' : live ? 'avatar' : 'dots';
  const label = active ? live?.label ?? chat.workingNow : status === 'WAITING' ? chat.waitingYou
    : status === 'PAUSED' ? chat.taskPaused : status === 'FAILED' ? sidebar.statusError : sidebar.statusIdle;
  const messages = thread?.messages;
  let body = '', messageAt = 0;
  for (let i = (messages?.length ?? 0) - 1; messages && i >= 0; i--) {
    const m = messages[i];
    if (m.peer || m.toolOutput || m.role === 'system' || m.failed) continue;
    body = plainPreview(m.content);
    if (body) { messageAt = Date.parse(m.createdAt || '') || 0; break; }
  }
  const summary = plainPreview(progress?.summary);
  const updated = Date.parse(progress?.updated_at || '') || 0;
  const preview = bot.lifecycle_status === 'QUARANTINED_UNKNOWN'
    ? `${zh ? '已隔离' : 'Quarantined'} · ${bot.unresolved_count ?? '—'}`
    : status === 'FAILED' ? sidebar.statusError
    : summary && (!body || updated > messageAt) ? summary : body || label;
  return { phase, indicator, label, preview, activityAt: Math.max(updated, messageAt) };
}

export function FloatingTaskBar({ bot, thread }: { bot: Bot; thread: ThreadProjection }) {
  const locale = useAppStore((s) => s.locale);
  const view = botView(bot, thread, locale);
  return (
    <div className="flex items-center gap-3 pt-2">
      <ToolProgressPill live={{ bot, ...view }} />
    </div>
  );
}
