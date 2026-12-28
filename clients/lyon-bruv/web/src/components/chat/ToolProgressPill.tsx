import { useState } from 'react';
import {
  Check,
  ChevronDown,
  ChevronRight,
  Loader2,
  AlertTriangle,
  Globe,
  FileCode2,
  Terminal,
  Search,
  Users,
  Wrench,
} from 'lucide-react';
import type { Bot } from '../../api/types';
import { botAppearance } from '../../utils/botAppearance';
import { AssistantAvatar } from '../common/Avatar';
import type { ToolStepView } from '../../state/store';
import { useAppStore } from '../../state/store';
import { formatMsg, getMessages } from '../../i18n';

function friendlyToolMeta(
  rawName: string,
  names: ReturnType<typeof getMessages>['chat']['toolNames'],
): { label: string; Icon: typeof Wrench } {
  const lower = rawName.toLowerCase();
  if (lower.includes('search')) return { label: names.search, Icon: Search };
  if (lower.includes('fetch') || lower.includes('browser') || lower.includes('playwright')) {
    return { label: lower.includes('fetch') ? names.fetch : names.browser, Icon: Globe };
  }
  if (lower.includes('read') || lower.includes('tree') || lower.includes('grep')) {
    return { label: names.read, Icon: FileCode2 };
  }
  if (lower.includes('write') || lower.includes('patch') || lower.includes('edit')) {
    return { label: names.write, Icon: FileCode2 };
  }
  if (lower.includes('exec') || lower.includes('bash') || lower.includes('shell')) {
    return { label: names.shell, Icon: Terminal };
  }
  if (lower.includes('delegate') || lower.includes('swarm') || lower.includes('bot')) {
    return { label: names.delegate, Icon: Users };
  }
  return { label: names.generic, Icon: Wrench };
}

function formatDuration(ms?: number): string | null {
  if (!ms || ms <= 0) return null;
  if (ms < 1000) return `${ms}ms`;
  return `${(ms / 1000).toFixed(1)}s`;
}

type Indicator = 'dots' | 'avatar' | 'static';

export function BotIndicator({ bot, indicator, size = 'md' }: { bot: Bot; indicator: Indicator; size?: 'sm' | 'md' | 'lg' }) {
  if (indicator !== 'dots') return <AssistantAvatar bot={bot} size={size} working={indicator === 'avatar'} />;
  return <span aria-hidden="true" style={{ '--bot-accent': botAppearance(bot).accent } as React.CSSProperties}
    className={`flex shrink-0 items-center justify-center gap-[5px] ${size === 'lg' ? 'size-14' : size === 'md' ? 'size-[38px]' : 'size-8'}`}>
    <i className="grok-dot" /><i className="grok-dot" /><i className="grok-dot" />
  </span>;
}

export function ToolProgressPill({
  tools,
  live,
}: {
  tools: ToolStepView[];
  live?: { bot: Bot; label: string; indicator: Indicator; badge?: string };
}) {
  const [expanded, setExpanded] = useState(false);
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);

  if (!tools.length && !live) return null;

  const running = tools.find((item) => item.status === 'running');
  const hasFailure = tools.some((item) => item.status === 'failed');
  const totalMs = tools.reduce((acc, item) => acc + (item.durationMs || 0), 0);
  const totalLabel = !running ? formatDuration(totalMs) : null;

  const headline = live?.label ?? (running
    ? formatMsg(t.chat.toolRunning, { tool: friendlyToolMeta(running.toolName, t.chat.toolNames).label })
    : tools.length === 1 ? t.chat.toolStepSingle : formatMsg(t.chat.toolDone, { count: tools.length }));

  return (
    <div className="min-w-0">
      <button
        type="button"
        disabled={!tools.length}
        aria-expanded={expanded}
        onClick={() => setExpanded((v) => !v)}
        className="flex max-w-full items-center gap-2 text-sm text-[var(--text-muted)] enabled:hover:text-[var(--text-primary)]"
      >
        {live ? (
          <span aria-hidden="true" className="flex size-8 shrink-0 items-center justify-center gap-[5px] [&>svg]:size-7">
            <BotIndicator bot={live.bot} indicator={live.indicator} size="sm" />
          </span>
        ) : hasFailure ? (
          <AlertTriangle size={14} />
        ) : (
          <Check size={14} />
        )}
        {live?.indicator === 'dots' ? <span className="sr-only" role="status">{headline}</span> : <span aria-live={live ? 'polite' : undefined} className="min-w-0 truncate">
          <span key={headline} className={live && live.indicator !== 'static' ? 'grok-live-status' : undefined}>{headline}</span>
        </span>}
        {live?.badge && <span className="grok-cloud-badge">{live.badge}</span>}
        {!live && totalLabel && <span className="text-[11px]">{totalLabel}</span>}
        {expanded ? <ChevronDown size={14} /> : tools.length > 0 && <ChevronRight size={14} />}
      </button>

      {expanded && (
        <div className="divide-y divide-[var(--border-hairline)] border-t border-[var(--border-hairline)] rounded-xl bg-[var(--bg-surface)] px-3 py-1.5 text-xs">
          {tools.map((step) => {
            const { label, Icon } = friendlyToolMeta(step.toolName, t.chat.toolNames);
            const dur = formatDuration(step.durationMs);
            return (
              <div key={step.stepId} className="space-y-1 py-2">
                <div className="flex items-center justify-between gap-2">
                  <div className="flex min-w-0 items-center gap-2">
                    {step.status === 'running' ? (
                      <Loader2 className="h-3 w-3 shrink-0 animate-spin text-[var(--accent-blue)]" />
                    ) : step.status === 'failed' ? (
                      <AlertTriangle className="h-3 w-3 shrink-0 text-rose-400" />
                    ) : (
                      <Icon className="h-3 w-3 shrink-0 text-[var(--text-muted)]" />
                    )}
                    <span className="truncate font-medium text-[var(--text-primary)]">{label}</span>
                  </div>
                  {dur && (
                    <span className="shrink-0 font-mono text-[10px] text-[var(--text-muted)]">
                      {dur}
                    </span>
                  )}
                </div>
                {step.summary && (
                  <p className="whitespace-pre-wrap break-words pl-5 text-[11px] leading-relaxed text-[var(--text-secondary)]">
                    {step.summary}
                  </p>
                )}
                {step.args && Object.keys(step.args).length > 0 && (
                  <pre className="ml-5 max-h-32 overflow-auto rounded-lg bg-[var(--code-bg)] p-2 font-mono text-[11px] text-[var(--text-secondary)]">
                    {JSON.stringify(step.args, null, 2)}
                  </pre>
                )}
              </div>
            );
          })}
        </div>
      )}
    </div>
  );
}
