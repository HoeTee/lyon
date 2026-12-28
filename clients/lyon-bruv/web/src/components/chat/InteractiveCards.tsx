import { useThumbnail } from '../common/useThumbnail';
import { ArtifactDownload, useArtifactPreview } from '../common/ArtifactAccess';
import { createContext, useContext, useState } from 'react';
import {
  Laptop,
  ShieldCheck,
  HelpCircle,
  Sparkles,
  FileText,
  Download,
  Eye,
  EyeOff,
  Users,
  CheckCircle2,
  Loader2,
  XCircle,
  AlertCircle,
} from 'lucide-react';
import { toast } from 'sonner';
import { api } from '../../api/client';
import type { InboxItem } from '../../api/types';
import { hydrateInbox, refreshBots, refreshInbox, resolveTakeover, useAppStore, type ChatArtifactRef, type SwarmWorkerView } from '../../state/store';
import { formatMsg, getMessages } from '../../i18n';

const SAFE_INLINE_MIMES = new Set([
  'image/png',
  'image/jpeg',
  'image/webp',
  'image/gif',
  'application/pdf',
  'text/plain',
  'text/markdown',
  'text/csv',
  'application/json',
]);

function inferMime(filename: string, explicit?: string): string {
  if (explicit) return explicit.toLowerCase().split(';')[0]!.trim();
  const lower = filename.toLowerCase();
  if (lower.endsWith('.png')) return 'image/png';
  if (lower.endsWith('.jpg') || lower.endsWith('.jpeg')) return 'image/jpeg';
  if (lower.endsWith('.webp')) return 'image/webp';
  if (lower.endsWith('.gif')) return 'image/gif';
  if (lower.endsWith('.pdf')) return 'application/pdf';
  if (lower.endsWith('.html') || lower.endsWith('.htm')) return 'text/html';
  if (lower.endsWith('.md')) return 'text/markdown';
  if (lower.endsWith('.json')) return 'application/json';
  if (lower.endsWith('.csv')) return 'text/csv';
  if (lower.endsWith('.txt')) return 'text/plain';
  return 'application/octet-stream';
}

/**
 * Card 1: ApprovalCard — Human-only explicit click. NEVER auto-resolved.
 */
export function ApprovalCard({ item }: { item: InboxItem }) {
  const [note, setNote] = useState('');
  const [busy, setBusy] = useState(false);
  const removeInboxItem = useAppStore((s) => s.removeInboxItem);
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);

  const payload = item.payload_json || {};
  const command = (payload.args as Record<string, unknown> | undefined)?.command ?? payload.command;
  const detail =
    (typeof payload.summary === 'string' && payload.summary) ||
    (typeof payload.description === 'string' && payload.description) ||
    '';

  const act = async (decision: 'ALLOW_ONCE' | 'DENY') => {
    setBusy(true);
    try {
      await api.resolveInboxItem(item.item_id, {
        decision,
        comment: note.trim() || undefined,
      });
      removeInboxItem(item.item_id);
      toast.success(t.cards.resolved);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="rounded-2xl border border-[var(--needs-you-border)] bg-[var(--needs-you-bg)] dark:bg-[#1c1c1c] p-4 shadow-xs">
      <div className="flex items-start gap-3">
        <div className="mt-0.5 flex h-8 w-8 shrink-0 items-center justify-center rounded-xl bg-orange-500/15 text-orange-600 dark:text-orange-400">
          <ShieldCheck className="h-4 w-4" />
        </div>
        <div className="min-w-0 flex-1 space-y-2">
          <div>
            <p className="text-sm font-semibold text-[var(--text-primary)]">
              {item.title || t.cards.approvalTitle}
            </p>
            <p className="text-xs text-[var(--text-secondary)]">{t.cards.approvalHint}</p>
          </div>
          {typeof command === 'string' && command && (
            <pre className="overflow-x-auto rounded-lg border border-white/10 bg-[#111] p-3 font-mono text-xs leading-5 text-neutral-100"><code>{command}</code></pre>
          )}
          {detail && (
            <div className="rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-3 py-2 text-xs text-[var(--text-primary)] whitespace-pre-wrap break-words">
              {detail}
            </div>
          )}
          <input
            type="text"
            value={note}
            onChange={(e) => setNote(e.target.value)}
            placeholder={t.cards.notePlaceholder}
            className="w-full rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-3 py-1.5 text-xs text-[var(--text-primary)] outline-none focus:border-amber-500"
          />
          <div className="flex flex-wrap items-center gap-2 pt-1">
            <button
              type="button"
              disabled={busy}
              onClick={() => act('ALLOW_ONCE')}
              className="rounded-xl bg-[var(--accent)] px-3.5 py-1.5 text-xs font-medium text-[var(--accent-fg)] transition hover:opacity-90 disabled:opacity-50"
            >
              {t.cards.approveOnce}
            </button>
            <button
              type="button"
              disabled={busy}
              onClick={() => act('DENY')}
              className="rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-3.5 py-1.5 text-xs font-medium text-[var(--text-secondary)] transition hover:bg-[var(--bg-hover)] disabled:opacity-50"
            >
              {t.cards.deny}
            </button>
          </div>
        </div>
      </div>
    </div>
  );
}

/**
 * Card 2: QuestionCard — Assistant asks the user a clarifying question.
 */
export function QuestionCard({ item }: { item: InboxItem }) {
  const [answer, setAnswer] = useState('');
  const [busy, setBusy] = useState(false);
  const removeInboxItem = useAppStore((s) => s.removeInboxItem);
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);

  const payload = item.payload_json || {};
  const questionText =
    (typeof payload.question === 'string' && payload.question) || item.title || t.cards.questionTitle;
  const options = Array.isArray(payload.options)
    ? payload.options.filter((o): o is string => typeof o === 'string')
    : [];

  const submitAnswer = async (text: string) => {
    if (busy || !text.trim()) return;
    setBusy(true);
    try {
      await api.resolveInboxItem(item.item_id, {
        decision: 'ANSWER',
        answer: text.trim(),
      });
      removeInboxItem(item.item_id);
      toast.success(t.cards.resolved);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="rounded-2xl border border-sky-200 bg-sky-50/70 p-4 shadow-xs dark:border-sky-500/30 dark:bg-[#1c1c1c]">
      <div className="flex items-start gap-3">
        <div className="mt-0.5 flex h-8 w-8 shrink-0 items-center justify-center rounded-xl bg-sky-500/15 text-sky-600 dark:text-sky-400">
          <HelpCircle className="h-4 w-4" />
        </div>
        <div className="min-w-0 flex-1 space-y-2.5">
          <p className="text-sm font-medium text-[var(--text-primary)]">{questionText}</p>
          {options.length > 0 && (
            <div className="flex flex-wrap gap-2">
              {options.map((opt) => (
                <button
                  key={opt}
                  type="button"
                  disabled={busy}
                  onClick={() => submitAnswer(opt)}
                  className="rounded-xl border border-sky-300/70 bg-[var(--bg-surface)] px-3 py-1.5 text-xs font-medium text-[var(--text-primary)] transition hover:bg-sky-100/70 dark:border-sky-500/40 dark:hover:bg-sky-500/20"
                >
                  {opt}
                </button>
              ))}
            </div>
          )}
          <div className="flex items-center gap-2">
            <input
              type="text"
              value={answer}
              onChange={(e) => setAnswer(e.target.value)}
              onKeyDown={(e) => {
                if (e.key === 'Enter' && !e.shiftKey && !busy && !e.nativeEvent.isComposing && e.keyCode !== 229) {
                  e.preventDefault();
                  void submitAnswer(answer);
                }
              }}
              placeholder={t.cards.questionPlaceholder}
              className="min-w-0 flex-1 rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-3 py-1.5 text-xs text-[var(--text-primary)] outline-none focus:border-sky-500"
            />
            <button
              type="button"
              disabled={busy || !answer.trim()}
              onClick={() => submitAnswer(answer)}
              className="rounded-xl bg-[var(--accent)] px-3.5 py-1.5 text-xs font-medium text-[var(--accent-fg)] transition hover:opacity-90 disabled:opacity-40"
            >
              {t.cards.questionSubmit}
            </button>
          </div>
        </div>
      </div>
    </div>
  );
}

/**
 * Card 3: ProposalCard — Handles Bot/Routine/Skill creation proposals, external source trust, and escalations.
 * Strictly obeys Rule 4: human click required, never sends UNKNOWN_RECONCILE to generic /resolve.
 */
export function ProposalCard({ item }: { item: InboxItem }) {
  const [busy, setBusy] = useState(false);
  const removeInboxItem = useAppStore((s) => s.removeInboxItem);
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);

  const payload = item.payload_json || {};
  const isTrust = item.kind === 'MCP_TRUST';
  const isEscalation = item.kind === 'BOT_ESCALATION';
  const isAdminOnly = !isTrust && !isEscalation && !['BOT_CREATE_PROPOSAL', 'ROUTINE_CREATE_PROPOSAL', 'SKILL_CREATE_PROPOSAL'].includes(item.kind);

  const heading =
    item.kind === 'BOT_CREATE_PROPOSAL'
      ? t.cards.proposalBotTitle
      : item.kind === 'ROUTINE_CREATE_PROPOSAL'
        ? t.cards.proposalRoutineTitle
        : item.kind === 'SKILL_CREATE_PROPOSAL'
          ? t.cards.proposalSkillTitle
          : isTrust
            ? t.cards.trustTitle
            : t.cards.escalateTitle;

  const summary =
    item.title ||
    (typeof payload.summary === 'string' && payload.summary) ||
    (typeof payload.prompt === 'string' && payload.prompt) ||
    (isTrust ? t.cards.trustDesc : '');

  const resolve = async (approve: boolean) => {
    if (isAdminOnly) return;
    setBusy(true);
    try {
      if (isTrust) {
        await api.resolveInboxItem(item.item_id, {
          decision: approve ? 'TRUST' : 'DENY',
          config_sha256: typeof payload.config_sha256 === 'string' ? payload.config_sha256 : undefined,
        });
      } else {
        await api.resolveInboxItem(item.item_id, {
          decision: approve ? 'APPROVE' : 'REJECT',
        });
      }
      removeInboxItem(item.item_id);
      toast.success(t.cards.resolved);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="rounded-2xl border border-violet-200 bg-violet-50/70 p-4 shadow-xs dark:border-violet-500/30 dark:bg-[#1c1c1c]">
      <div className="flex items-start gap-3">
        <div className="mt-0.5 flex h-8 w-8 shrink-0 items-center justify-center rounded-xl bg-violet-500/15 text-violet-600 dark:text-violet-400">
          {isAdminOnly ? <AlertCircle className="h-4 w-4" /> : <Sparkles className="h-4 w-4" />}
        </div>
        <div className="min-w-0 flex-1 space-y-2">
          <p className="text-sm font-semibold text-[var(--text-primary)]">{heading}</p>
          {summary && <p className="text-xs text-[var(--text-secondary)] whitespace-pre-wrap">{summary}</p>}
          {!isAdminOnly && (
            <div className="flex flex-wrap gap-2 pt-1">
              <button
                type="button"
                disabled={busy}
                onClick={() => resolve(true)}
                className="rounded-xl bg-[var(--accent)] px-3.5 py-1.5 text-xs font-medium text-[var(--accent-fg)] transition hover:opacity-90 disabled:opacity-50"
              >
                {isTrust ? t.cards.trustConfirm : isEscalation ? t.cards.escalateAck : t.cards.proposalApprove}
              </button>
              {!isEscalation && (
                <button
                  type="button"
                  disabled={busy}
                  onClick={() => resolve(false)}
                  className="rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-3.5 py-1.5 text-xs font-medium text-[var(--text-secondary)] transition hover:bg-[var(--bg-hover)] disabled:opacity-50"
                >
                  {isTrust ? t.cards.deny : t.cards.proposalReject}
                </button>
              )}
            </div>
          )}
        </div>
      </div>
    </div>
  );
}

function ReconcileCard({ item }: { item: InboxItem }) {
  const locale = useAppStore(s => s.locale);
  const zh = locale === 'zh-CN';
  const [busy, setBusy] = useState(false);
  const payload = item.payload_json ?? {};
  const step = typeof payload.step_id === 'string' ? payload.step_id : '';
  const thread = item.thread_id || String(payload.thread_id ?? '');
  if (!step || !thread) return <button onClick={() => void hydrateInbox(item)}>{getMessages(locale).common.retry}</button>;
  async function confirm(outcome: 'COMPLETED' | 'FAILED') {
    const owner = useAppStore.getState().sessionEpoch;
    setBusy(true);
    try {
      await api.reconcileStep(thread, step, outcome);
      const state = useAppStore.getState();
      if (owner !== state.sessionEpoch) return;
      state.removeInboxItem(item.item_id);
      await Promise.all([refreshInbox(), refreshBots()]);
    } catch {
      toast.error(getMessages(locale).common.unknownError);
    } finally { setBusy(false); }
  }
  return <section className="space-y-3 rounded-xl border border-orange-500/40 p-4 text-sm break-words">
    <h3 className="font-semibold">{zh ? '确认工具执行结果' : 'Confirm tool outcome'}</h3>
    <p>{zh ? '请先核实工具是否已执行，再解除阻塞。' : 'Check whether the tool ran before unblocking this thread.'}</p>
    <div className="text-xs">
      <p>{zh ? '步骤' : 'Step'}: {step}</p>
      <p>{zh ? '工具' : 'Tool'}: {String(payload.tool_name || payload.tool || item.title)}</p>
      {!!payload.workspace_id && <p>{zh ? '工作区' : 'Workspace'}: {String(payload.workspace_id)}</p>}
      {typeof payload.probes === 'number' && <p>{zh ? '探测次数' : 'Checks'}: {payload.probes}</p>}
    </div>
    <fieldset disabled={busy} className="flex flex-wrap gap-4 underline">
      <button onClick={() => confirm('COMPLETED')}>{zh ? '确认已完成' : 'Confirm completed'}</button>
      <button onClick={() => confirm('FAILED')}>{zh ? '标记失败并解除阻塞' : 'Mark failed & unblock'}</button>
    </fieldset>
  </section>;
}

export const OpenComputer = createContext<((item: InboxItem) => void) | null>(null);

function DesktopTakeoverCard({ item }: { item: InboxItem }) {
  const open = useContext(OpenComputer);
  const t = getMessages(useAppStore(s => s.locale));
  const labels = t.chat.takeover;
  const enabled = useAppStore(s => s.capabilities?.features.cloud_desktop);
  const [busy, setBusy] = useState(false);
  const [submitted, setSubmitted] = useState<string>();
  const decision = submitted || item.decision;
  const active = item.status === 'OPEN' && !submitted;
  const { workspace_id, bot_id, reason } = item.payload_json ?? {};
  const bot = typeof bot_id === 'string' ? bot_id : item.bot_id;
  const preview = useThumbnail(active && bot && typeof workspace_id === 'string' ? workspace_id : undefined, bot ?? '');
  const detail = (typeof reason === 'string' && reason.trim() || item.title || '').replace(/^\s*Take control(?:\s*[:：]|$)\s*/i, '');
  const skipped = ['REJECT', 'SUPERSEDED', 'CANCELLED'].includes(decision || item.status);
  const status = decision === 'CONFIRM' ? labels.done : skipped ? labels.skipped : labels.closed;
  async function resolve(decision: 'REJECT' | 'CONFIRM') {
    setBusy(true);
    try {
      if (await resolveTakeover(item.item_id, decision)) setSubmitted(decision);
    } catch (error) {
      toast.error(error instanceof Error ? error.message : t.common.unknownError);
    } finally {
      setBusy(false);
    }
  }
  const pill = 'rounded-full px-4 py-2 font-medium disabled:opacity-50 enabled:hover:brightness-125';
  return <section className="my-2 space-y-3 rounded-2xl border border-current/10 p-4 text-sm">
    <div className="flex items-center gap-2 text-[var(--text-secondary)]"><Laptop size={17} />{labels.computer}</div>
    <h3 className="text-base font-bold">{active ? labels.action : status}</h3>
    {detail && <p className="break-words">{detail}</p>}
    <div className="aspect-video overflow-hidden rounded-xl bg-[#141414]" role="img" aria-label={labels.preview}>
      {preview && <img src={preview} alt="" className="size-full object-contain" />}
    </div>
    <fieldset disabled={busy || !active} className="flex flex-wrap justify-end gap-2">
      <button className={`${pill} bg-[#292929] text-white`} onClick={() => resolve('REJECT')}>{labels.skip}</button>
      <button className={`${pill} bg-[#292929] text-white`} onClick={() => resolve('CONFIRM')}>{labels.confirm}</button>
      <button className={`${pill} bg-white text-black`} disabled={!enabled || !open} onClick={() => open?.(item)}>{labels.open}</button>
    </fieldset>
  </section>;
}

export function InboxItemCard({ item }: { item: InboxItem }) {
  const t = getMessages(useAppStore(s => s.locale));
  if (item.kind === 'DESKTOP_TAKEOVER' && (!item.hydration || item.status !== 'OPEN')) return <DesktopTakeoverCard item={item} />;
  if (item.hydration === 'pending') return <p role="status">{t.common.loading}</p>;
  if (item.hydration || !item.payload_json || (item.kind === 'MCP_TRUST' && !item.payload_json.config_sha256)) {
    return <button onClick={() => void hydrateInbox(item)}>{t.common.retry}</button>;
  }
  if (item.kind === 'APPROVAL') return <ApprovalCard item={item} />;
  if (item.kind === 'QUESTION') return <QuestionCard item={item} />;
  if (item.kind === 'UNKNOWN_RECONCILE') return <ReconcileCard item={item} />;
  return <ProposalCard item={item} />;
}

/**
 * Card 4: ArtifactCard — Safe inline preview (?inline=1) and strict sandboxed HTML iframe
 * (`sandbox="allow-scripts"` with NO `allow-same-origin`!).
 */
export function ArtifactCard({ artifact }: { artifact: ChatArtifactRef }) {
  const [previewOpen, setPreviewOpen] = useState(false);
  const [htmlDoc, setHtmlDoc] = useState<string | null>(null);
  const [loadingHtml, setLoadingHtml] = useState(false);
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);

  const mime = inferMime(artifact.filename, artifact.mimeType);
  const isImage = mime.startsWith('image/') && mime !== 'image/svg+xml';
  const isHtml = mime === 'text/html';
  const isSafeInline = SAFE_INLINE_MIMES.has(mime);
  const canPreview = (isSafeInline || isHtml) && (artifact.sizeBytes ?? 0) <= 20 * 1024 * 1024;
  const preview = useArtifactPreview(previewOpen && isSafeInline ? api.artifactInlineUrl(artifact.artifactId) : undefined);

  const togglePreview = async () => {
    if (previewOpen) {
      setPreviewOpen(false);
      return;
    }
    setPreviewOpen(true);
    if (isHtml && htmlDoc === null) {
      setLoadingHtml(true);
      try {
        const text = await api.fetchArtifactText(artifact.artifactId);
        setHtmlDoc(text);
      } catch (err) {
        toast.error(err instanceof Error ? err.message : t.common.unknownError);
        setPreviewOpen(false);
      } finally {
        setLoadingHtml(false);
      }
    }
  };

  return (
    <div className="my-2 overflow-hidden rounded-2xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] dark:bg-[#1c1c1c] shadow-xs">
      <div className="flex flex-wrap items-center justify-between gap-3 px-3.5 py-2.5">
        <div className="flex min-w-0 max-w-full items-center gap-2.5">
          <div className="flex h-8 w-8 shrink-0 items-center justify-center rounded-xl bg-[var(--bg-subtle)] text-[var(--text-secondary)]">
            <FileText className="h-4 w-4" />
          </div>
          <div className="min-w-0">
            <p className="truncate text-xs font-medium text-[var(--text-primary)]">{artifact.filename}</p>
            {artifact.sizeBytes ? (
              <p className="text-[11px] text-[var(--text-muted)]">
                {(artifact.sizeBytes / 1024).toFixed(1)} KB
              </p>
            ) : null}
          </div>
        </div>
        <div className="flex shrink-0 items-center gap-1.5">
          {canPreview && (
            <button
              type="button"
              onClick={togglePreview}
              className="inline-flex items-center gap-1 rounded-lg border border-[var(--border-hairline)] px-2.5 py-1 text-xs text-[var(--text-secondary)] transition hover:bg-[var(--bg-hover)]"
            >
              {previewOpen ? <EyeOff className="h-3.5 w-3.5" /> : <Eye className="h-3.5 w-3.5" />}
              {previewOpen ? t.cards.artifactClosePreview : t.cards.artifactPreview}
            </button>
          )}
          <ArtifactDownload filename={artifact.filename}
            href={api.artifactDownloadUrl(artifact.artifactId)}
            target="_blank"
            rel="noopener noreferrer"
            className="inline-flex items-center gap-1 rounded-lg bg-[var(--bg-subtle)] px-2.5 py-1 text-xs font-medium text-[var(--text-primary)] transition hover:bg-[var(--bg-hover)]"
          >
            <Download className="h-3.5 w-3.5" />
            {t.cards.artifactDownload}
          </ArtifactDownload>
        </div>
      </div>

      {previewOpen && (
        <div className="border-t border-[var(--border-hairline)] bg-[var(--bg-canvas)] p-3">
          {preview && isImage && (
            <img
              src={preview}
              alt={artifact.filename}
              className="max-h-80 rounded-xl object-contain"
              loading="lazy"
            />
          )}
          {preview && !isImage && isSafeInline && (
            <iframe
              src={preview}
              title={artifact.filename}
              sandbox=""
              referrerPolicy="no-referrer"
              className="h-72 w-full rounded-xl border border-[var(--border-hairline)] bg-white"
            />
          )}
          {isHtml && (
            <div className="space-y-1.5">
              <p className="text-[11px] text-[var(--text-muted)]">{t.cards.artifactHtmlSandboxNote}</p>
              {loadingHtml ? (
                <div className="flex h-40 items-center justify-center text-xs text-[var(--text-muted)]">
                  <Loader2 className="mr-2 h-4 w-4 animate-spin" />
                  {t.common.loading}
                </div>
              ) : (
                <iframe
                  title={artifact.filename}
                  sandbox="allow-scripts"
                  referrerPolicy="no-referrer"
                  srcDoc={htmlDoc || ''}
                  className="h-80 w-full rounded-xl border border-[var(--border-hairline)] bg-white"
                />
              )}
            </div>
          )}
        </div>
      )}
    </div>
  );
}

/**
 * Card 5: SwarmProgressCard — Multi-assistant parallel collaboration progress card.
 */
export function SwarmProgressCard({ workers }: { workers: SwarmWorkerView[] }) {
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);

  if (!workers.length) return null;

  const doneCount = workers.filter((w) =>
    ['SUCCEEDED', 'FAILED', 'CANCELLED', 'TIMED_OUT'].includes(w.status.toUpperCase()),
  ).length;
  const allDone = doneCount === workers.length;

  return (
    <div className="my-2 rounded-2xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] dark:bg-[#1c1c1c] p-4 shadow-xs">
      <div className="mb-3 flex items-center justify-between gap-2">
        <div className="flex items-center gap-2">
          <div className="flex h-7 w-7 items-center justify-center rounded-lg bg-amber-500/15 text-amber-600 dark:text-amber-400">
            <Users className="h-4 w-4" />
          </div>
          <span className="text-xs font-semibold text-[var(--text-primary)]">
            {allDone ? t.cards.swarmDone : t.cards.swarmTitle}
          </span>
        </div>
        <span className="rounded-full bg-[var(--bg-subtle)] px-2.5 py-0.5 text-[11px] font-medium text-[var(--text-secondary)]">
          {formatMsg(t.cards.swarmProgress, { done: doneCount, total: workers.length })}
        </span>
      </div>

      <div className="grid gap-2 sm:grid-cols-2">
        {workers.map((w) => {
          const st = w.status.toUpperCase();
          const isRunning = st === 'RUNNING' || st === 'QUEUED';
          const isOk = st === 'SUCCEEDED';
          return (
            <div
              key={w.workerId}
              className="rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-canvas)] px-3 py-2"
            >
              <div className="flex items-center gap-2">
                {isRunning ? (
                  <Loader2 className="h-3.5 w-3.5 shrink-0 animate-spin text-amber-500" />
                ) : isOk ? (
                  <CheckCircle2 className="h-3.5 w-3.5 shrink-0 text-emerald-500" />
                ) : (
                  <XCircle className="h-3.5 w-3.5 shrink-0 text-rose-500" />
                )}
                <span className="truncate text-xs font-medium text-[var(--text-primary)]">
                  {w.roleDesc}
                </span>
              </div>
              {w.summaryText && (
                <p className="mt-1 line-clamp-2 text-[11px] text-[var(--text-secondary)]">
                  {w.summaryText}
                </p>
              )}
            </div>
          );
        })}
      </div>
    </div>
  );
}
