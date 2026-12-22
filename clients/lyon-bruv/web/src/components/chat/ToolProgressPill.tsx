import { useState } from 'react';
import { CheckCircle2, ChevronDown, ChevronRight, Loader2, AlertTriangle } from 'lucide-react';
import type { ToolStepView } from '../../state/store';
import { useAppStore } from '../../state/store';
import { formatMsg, getMessages } from '../../i18n';

function friendlyToolLabel(rawName: string, names: ReturnType<typeof getMessages>['chat']['toolNames']): string {
  const lower = rawName.toLowerCase();
  if (lower.includes('search')) return names.search;
  if (lower.includes('fetch')) return names.fetch;
  if (lower.includes('browser') || lower.includes('playwright')) return names.browser;
  if (lower.includes('read') || lower.includes('tree') || lower.includes('grep')) return names.read;
  if (lower.includes('write') || lower.includes('patch') || lower.includes('edit')) return names.write;
  if (lower.includes('exec') || lower.includes('bash') || lower.includes('shell')) return names.shell;
  if (lower.includes('delegate') || lower.includes('swarm') || lower.includes('bot')) return names.delegate;
  return names.generic;
}

export function ToolProgressPill({ tools }: { tools: ToolStepView[] }) {
  const [expanded, setExpanded] = useState(false);
  const simpleMode = useAppStore((s) => s.simpleMode);
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);

  if (!tools.length) return null;

  const running = tools.find((item) => item.status === 'running');
  const hasFailure = tools.some((item) => item.status === 'failed');

  const headline = running
    ? formatMsg(t.chat.toolRunning, { tool: friendlyToolLabel(running.toolName, t.chat.toolNames) })
    : tools.length === 1
      ? t.chat.toolStepSingle
      : formatMsg(t.chat.toolDone, { count: tools.length });

  return (
    <div className="my-1.5">
      <button
        type="button"
        onClick={() => setExpanded((v) => !v)}
        className="inline-flex items-center gap-2 rounded-full border border-[var(--border-hairline)] bg-[var(--bg-subtle)] px-3 py-1 text-xs text-[var(--text-secondary)] transition hover:bg-[var(--bg-hover)]"
      >
        {running ? (
          <Loader2 className="h-3.5 w-3.5 animate-spin text-amber-500" />
        ) : hasFailure ? (
          <AlertTriangle className="h-3.5 w-3.5 text-amber-500" />
        ) : (
          <CheckCircle2 className="h-3.5 w-3.5 text-emerald-500" />
        )}
        <span>{headline}</span>
        {expanded ? <ChevronDown className="h-3 w-3 opacity-70" /> : <ChevronRight className="h-3 w-3 opacity-70" />}
      </button>

      {expanded && (
        <div className="mt-2 space-y-1.5 rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] p-3 text-xs">
          {tools.map((step) => (
            <div key={step.stepId} className="space-y-1 border-b border-[var(--border-hairline)] pb-1.5 last:border-b-0 last:pb-0">
              <div className="flex items-center justify-between gap-2">
                <div className="flex items-center gap-1.5 font-medium text-[var(--text-primary)]">
                  {step.status === 'running' ? (
                    <Loader2 className="h-3 w-3 animate-spin text-amber-500" />
                  ) : step.status === 'failed' ? (
                    <AlertTriangle className="h-3 w-3 text-rose-500" />
                  ) : (
                    <CheckCircle2 className="h-3 w-3 text-emerald-500" />
                  )}
                  <span>{friendlyToolLabel(step.toolName, t.chat.toolNames)}</span>
                  {!simpleMode && (
                    <span className="font-mono text-[11px] text-[var(--text-muted)]">({step.toolName})</span>
                  )}
                </div>
              </div>
              {step.summary && <p className="pl-4 text-[var(--text-secondary)]">{step.summary}</p>}
              {!simpleMode && step.args && Object.keys(step.args).length > 0 && (
                <pre className="ml-4 overflow-x-auto rounded-lg bg-[var(--bg-subtle)] p-2 font-mono text-[11px] text-[var(--text-secondary)]">
                  {JSON.stringify(step.args, null, 2)}
                </pre>
              )}
            </div>
          ))}
        </div>
      )}
    </div>
  );
}
