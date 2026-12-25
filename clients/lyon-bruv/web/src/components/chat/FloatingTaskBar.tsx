import type { Bot } from '../../api/types';
import { useAppStore, type ThreadProjection } from '../../state/store';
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

export function FloatingTaskBar({ bot, thread }: { bot: Bot; thread: ThreadProjection }) {
  const locale = useAppStore((s) => s.locale);
  return (
    <div className="pt-2">
      <ToolProgressPill tools={thread.activeTools} live={{ bot, ...resolveProgress(thread, locale) }} />
    </div>
  );
}
