import { useState } from 'react';
import { toast } from 'sonner';
import { api } from '../../api/client';
import type { Bot } from '../../api/types';
import { botActivity, useAppStore, type ThreadProjection } from '../../state/store';
import { getMessages, type Locale } from '../../i18n';
import { isCloudWorkspaceTool } from '../../utils/cloudIntent';
import { ToolProgressPill } from './ToolProgressPill';

export function resolveProgress(thread: ThreadProjection, locale: Locale) {
  const t = getMessages(locale).chat;
  const step = thread.activeTools.find((tool) => tool.status === 'running');
  const name = step?.toolName.toLowerCase() ?? '';
  // Explicit Plane-2 routing wins over the legacy name heuristic, including LOCAL exec.
  const cloud = step
    ? step.executionKind ? step.executionKind === 'CLOUD' : isCloudWorkspaceTool(name)
    : Boolean(thread.cloudWaking || thread.livePhase === 'preparing');
  const badge = cloud ? t.progress.cloud : undefined;
  if (thread.activeTurnStatus === 'WAITING') return { label: t.waitingYou, badge, working: false };
  if (thread.activeTurnStatus === 'PAUSED') return { label: t.taskPaused, badge, working: false };
  if (!step) {
    const label = thread.cloudWaking ? t.progress.waking : cloud ? t.progress.preparing : t.workingNow;
    return { label, badge, working: false };
  }
  const labels = cloud ? t.progress.remote : t.progress.local;
  let label: string = t.progress.working;
  if (/^(fs_|apply_patch)|file_(read|write|edit)/.test(name)) label = labels.files;
  else if (/exec|shell|bash|^git_/.test(name)) label = labels.command;
  else if (/search|fetch|browser|playwright/.test(name)) label = t.progress.search;
  return { label, badge, working: true };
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
  const phase = !active ? status.toLowerCase() : operation?.working ? 'tool' : operation?.badge ? 'cloud' : action || 'thinking';
  let indicator: 'dots' | 'avatar' | 'static' = active ? 'dots' : 'static';
  let label: string = chat.workingNow;
  switch (phase) {
    case 'tool': case 'cloud': indicator = 'avatar'; label = operation?.label ?? chat.progress.working; break;
    case 'writing_file': indicator = 'avatar'; label = zh ? '正在保存文件…' : 'Saving the file'; break;
    case 'searching': indicator = 'avatar'; label = chat.progress.search; break;
    case 'dispatching_peers': indicator = 'avatar'; label = zh ? '正在分派任务…' : 'Delegating tasks'; break;
    case 'waiting_peers': label = zh ? '正在等待其他助手…' : 'Waiting for other bots'; break;
    case 'synthesis': case 'synthesizing': label = zh ? '正在汇总结果…' : 'Putting it together'; break;
    case 'waiting': label = chat.waitingYou; break;
    case 'paused': label = chat.taskPaused; break;
    case 'failed': label = sidebar.statusError; break;
    default: if (!active) label = sidebar.statusIdle;
  }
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
  return { phase, indicator, label, preview, activityAt: Math.max(updated, messageAt), badge: active ? operation?.badge : undefined };
}

export function FloatingTaskBar({ bot, thread }: { bot: Bot; thread: ThreadProjection }) {
  const locale = useAppStore((s) => s.locale);
  const [stopping, setStopping] = useState(false);
  const t = getMessages(locale);
  const { activeTurnId, activeTurnRevision, threadId } = thread;
  async function stop() {
    if (!activeTurnId) return;
    const state = useAppStore.getState();
    setStopping(true);
    try {
      const receipt = await api.controlTurn(threadId, activeTurnId, { kind: 'CANCEL', expectedRevision: activeTurnRevision || undefined });
      if (state.sessionEpoch === useAppStore.getState().sessionEpoch) state.reconcileControl(threadId, activeTurnId, receipt);
    } catch (error) {
      toast.error(error instanceof Error ? error.message : t.common.unknownError);
    } finally {
      setStopping(false);
    }
  }
  const view = botView(bot, thread, locale);
  const phrase = bot.progress_json?.turn_id === thread.activeTurnId && bot.progress_json?.summary?.trim();
  if (view.indicator === 'dots' && (phrase || view.phase !== 'thinking')) {
    view.indicator = 'avatar';
    if (phrase) view.label = phrase;
  }
  return (
    <div className="flex items-center gap-3 pt-2">
      <ToolProgressPill live={{ bot, ...view }} />
      {activeTurnId && thread.activeTurnStatus === 'RUNNING' && <button type="button" disabled={stopping}
        className="shrink-0 rounded-full px-2 py-1 text-xs text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
        onClick={stop}>{t.chat.stop}</button>}
    </div>
  );
}
