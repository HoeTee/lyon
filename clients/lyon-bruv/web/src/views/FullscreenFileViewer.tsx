import { ArtifactDownload, useArtifactPreview } from '../components/common/ArtifactAccess';
import { useEffect, useMemo, useState } from 'react';
import { ArrowUp, X, Copy, Check, Download } from 'lucide-react';
import { toast } from 'sonner';
import { submitChatTurn, useAppStore, type ChatArtifactRef } from '../state/store';
import { getMessages } from '../i18n';
import { highlightCode } from '../utils/highlight';
import { ChunkedMarkdown } from '../components/chat/ChunkedMarkdown';

function extFromPath(path: string): string {
  const parts = (path || '').toLowerCase().split('.');
  return parts.length > 1 ? parts[parts.length - 1] || '' : '';
}

function PreviewComposer({ threadId, file }: { threadId: string; file: ChatArtifactRef }) {
  const [text, setText] = useState('');
  const [sending, setSending] = useState(false);
  const locale = useAppStore(s => s.locale);
  const label = locale === 'zh-CN' ? `询问关于“${file.filename}”的问题` : `Message about "${file.filename}"`;
  return <form className="mx-auto mb-4 flex w-[92%] max-w-2xl items-center gap-2 rounded-full border border-current/10 px-4 py-2" onSubmit={async e => {
    e.preventDefault();
    if (!text.trim() || sending) return;
    const { fullscreenPreviewVersion } = useAppStore.getState();
    setSending(true);
    try {
      await submitChatTurn(threadId, { text: text.trim(), attachmentArtifactIds: [file.artifactId] }, [file]);
      const state = useAppStore.getState();
      if (state.fullscreenPreviewVersion === fullscreenPreviewVersion) state.setFullscreenFile(null);
    } catch { toast.error(getMessages(locale).common.unknownError); }
    finally { setSending(false); }
  }}>
    <input className="min-w-0 flex-1 bg-transparent outline-none" aria-label={label} placeholder={label} disabled={sending} value={text} onChange={e => setText(e.target.value)} />
    <button aria-label={getMessages(locale).chat.send} disabled={!text.trim() || sending} className="rounded-full bg-[var(--bot-accent)] p-2 text-white disabled:opacity-40"><ArrowUp size={18} /></button>
  </form>;
}

export function FullscreenFileViewer() {
  const file = useAppStore((s) => s.fullscreenFile);
  const setFullscreenFile = useAppStore((s) => s.setFullscreenFile);
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);
  const [copiedPath, setCopiedPath] = useState(false);

  const preview = useArtifactPreview(file?.previewUrl);
  const ext = file ? extFromPath(file.path) : '';
  const isHtml = ext === 'html' || ext === 'htm';
  const isMd = ext === 'md' || ext === 'markdown';

  const highlighted = useMemo(() => {
    if (!file || isHtml || isMd) return '';
    return highlightCode(file.content, ext);
  }, [file, ext, isHtml, isMd]);

  useEffect(() => {
    if (!file) return;
    const escape = (e: KeyboardEvent) => { if (e.key === 'Escape') setFullscreenFile(null); };
    window.addEventListener('keydown', escape);
    return () => window.removeEventListener('keydown', escape);
  }, [file, setFullscreenFile]);

  if (!file) return null;

  const copyPath = async () => {
    try {
      await navigator.clipboard.writeText(file.path);
      setCopiedPath(true);
      setTimeout(() => setCopiedPath(false), 1600);
    } catch {
      // Ignore
    }
  };

  return (
    <div className="fixed inset-0 z-50 flex bg-black/45 p-2 sm:p-5" onClick={() => setFullscreenFile(null)}>
      <div
        className="flex min-w-0 flex-1 flex-col overflow-hidden rounded-[20px] bg-white ring-1 ring-black/10 dark:bg-[#1C1C1C] dark:ring-white/[0.08]"
        onClick={(e) => e.stopPropagation()}
      >
        <div className="flex h-13 shrink-0 items-center justify-between gap-3 border-b border-[var(--border-hairline)] bg-[var(--bg-surface)] px-4">
          <div className="min-w-0 flex-1">
            <div className="truncate font-mono text-xs font-medium text-[var(--text-primary)]">
              {file.path}
            </div>
          </div>
          <div className="flex items-center gap-1.5">
            <button
              type="button"
              onClick={copyPath}
              className="sand-transition inline-flex items-center gap-1 rounded-lg border border-[var(--border-hairline)] px-2.5 py-1 text-xs text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
            >
              {copiedPath ? (
                <Check className="h-3.5 w-3.5 text-emerald-400" />
              ) : (
                <Copy className="h-3.5 w-3.5" />
              )}
              <span>{copiedPath ? t.drawer.files.pathCopied : t.drawer.files.copyPath}</span>
            </button>
            {file.downloadUrl && (
              <ArtifactDownload filename={file.path}
                href={file.downloadUrl}
                target="_blank"
                rel="noopener noreferrer"
                className="sand-transition inline-flex items-center gap-1 rounded-lg border border-[var(--border-hairline)] px-2.5 py-1 text-xs text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
              >
                <Download className="h-3.5 w-3.5" />
                <span>{t.cards.artifactDownload}</span>
              </ArtifactDownload>
            )}
            <button
              type="button"
              aria-label={t.common.close}
              onClick={() => setFullscreenFile(null)}
              className="rounded-lg p-1.5 text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
            >
              <X className="h-4 w-4" />
            </button>
          </div>
        </div>

        <div className="flex-1 overflow-auto p-4 sm:p-6">
          <div className="mx-auto max-w-5xl">
            {file.previewUrl ? (
              ext === 'pdf' ? (
                <iframe title={file.path} src={preview} sandbox="" className="h-[78vh] w-full" />
              ) : (
                <img onContextMenu={e => e.preventDefault()} src={preview} alt={file.path} className="mx-auto max-h-[78vh] object-contain" />
              )
            ) : isHtml ? (
              <iframe
                title={file.path}
                sandbox="allow-scripts"
                referrerPolicy="no-referrer"
                srcDoc={file.content}
                className="h-[78vh] w-full rounded-xl border border-[var(--border-hairline)] bg-white"
              />
            ) : isMd ? (
              <div className="rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-pane)] p-6">
                <ChunkedMarkdown content={file.content} />
              </div>
            ) : (
              <pre className="overflow-x-auto rounded-xl border border-[var(--border-hairline)] bg-[var(--code-bg)] p-4 font-mono text-[13px] leading-relaxed text-[var(--code-text)]">
                <code dangerouslySetInnerHTML={{ __html: highlighted }} />
              </pre>
            )}
          </div>
        </div>
        {file.attachment && <PreviewComposer key={file.attachment.file.artifactId} {...file.attachment} />}
      </div>
    </div>
  );
}
