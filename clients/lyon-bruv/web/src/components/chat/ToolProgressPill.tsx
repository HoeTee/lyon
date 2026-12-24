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

export function ToolProgressPill({ tools }: { tools: ToolStepView[] }) {
  const [expanded, setExpanded] = useState(false);
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);

  if (!tools.length) return null;

  const running = tools.find((item) => item.status === 'running');
  const hasFailure = tools.some((item) => item.status === 'failed');
  const totalMs = tools.reduce((acc, item) => acc + (item.durationMs || 0), 0);
  const totalLabel = !running ? formatDuration(totalMs) : null;

  const headline = running
    ? formatMsg(t.chat.toolRunning, {
        tool: friendlyToolMeta(running.toolName, t.chat.toolNames).label,
      })
    : tools.length === 1
      ? t.chat.toolStepSingle
      : formatMsg(t.chat.toolDone, { count: tools.length });

  return (
    <div className="my-2 overflow-hidden rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-subtle)]">
      <button
        type="button"
        onClick={() => setExpanded((v) => !v)}
        className="sand-transition flex w-full items-center justify-between gap-2 px-3 py-2 text-xs text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]"
      >
        <span className="inline-flex min-w-0 items-center gap-2">
          {running ? (
            <Loader2 className="h-3.5 w-3.5 shrink-0 animate-spin text-[var(--accent-blue)]" />
          ) : hasFailure ? (
            <AlertTriangle className="h-3.5 w-3.5 shrink-0 text-amber-400" />
          ) : (
            <Check className="h-3.5 w-3.5 shrink-0 text-emerald-400" />
          )}
          <span className="truncate font-medium text-[var(--text-primary)]">{headline}</span>
        </span>

        <span className="inline-flex shrink-0 items-center gap-1.5 text-[11px] text-[var(--text-muted)]">
          {totalLabel && <span className="font-mono">{totalLabel}</span>}
          {expanded ? <ChevronDown className="h-3.5 w-3.5" /> : <ChevronRight className="h-3.5 w-3.5" />}
        </span>
      </button>

      {expanded && (
        <div className="divide-y divide-[var(--border-hairline)] border-t border-[var(--border-hairline)] bg-[var(--bg-pane)] px-3 py-1.5 text-xs">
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
                  {dur && <span className="shrink-0 font-mono text-[10px] text-[var(--text-muted)]">{dur}</span>}
                </div>
                {step.summary && (
                  <p className="pl-5 text-[11px] leading-relaxed text-[var(--text-secondary)]">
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
