import { useMemo, useState } from 'react';
import { X, Copy, Check, Download } from 'lucide-react';
import { useAppStore } from '../state/store';
import { getMessages } from '../i18n';
import { highlightCode } from '../utils/highlight';
import { ChunkedMarkdown } from '../components/chat/ChunkedMarkdown';

function extFromPath(path: string): string {
  const parts = path.toLowerCase().split('.');
  return parts.length > 1 ? parts[parts.length - 1] || '' : '';
}

export function FullscreenFileViewer() {
  const file = useAppStore((s) => s.fullscreenFile);
  const setFullscreenFile = useAppStore((s) => s.setFullscreenFile);
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);
  const [copiedPath, setCopiedPath] = useState(false);

  const ext = file ? extFromPath(file.path) : '';
  const isHtml = ext === 'html' || ext === 'htm';
  const isMd = ext === 'md' || ext === 'markdown';

  const highlighted = useMemo(() => {
    if (!file || isHtml || isMd) return '';
    return highlightCode(file.content, ext);
  }, [file, ext, isHtml, isMd]);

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
    <div
      className="fixed inset-0 z-50 flex flex-col bg-[var(--bg-canvas)] pt-safe pb-safe"
      onClick={() => setFullscreenFile(null)}
    >
      <div
        className="flex h-13 shrink-0 items-center justify-between gap-3 border-b border-[var(--border-hairline)] bg-[var(--bg-surface)] px-4"
        onClick={(e) => e.stopPropagation()}
      >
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
            {copiedPath ? <Check className="h-3.5 w-3.5 text-emerald-400" /> : <Copy className="h-3.5 w-3.5" />}
            <span>{copiedPath ? t.drawer.files.pathCopied : t.drawer.files.copyPath}</span>
          </button>
          {file.downloadUrl && (
            <a
              href={file.downloadUrl}
              target="_blank"
              rel="noopener noreferrer"
              className="sand-transition inline-flex items-center gap-1 rounded-lg border border-[var(--border-hairline)] px-2.5 py-1 text-xs text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
            >
              <Download className="h-3.5 w-3.5" />
              <span>{t.cards.artifactDownload}</span>
            </a>
          )}
          <button
            type="button"
            onClick={() => setFullscreenFile(null)}
            className="rounded-lg p-1.5 text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
          >
            <X className="h-4 w-4" />
          </button>
        </div>
      </div>

      <div
        className="flex-1 overflow-auto p-4 sm:p-6"
        onClick={(e) => e.stopPropagation()}
      >
        <div className="mx-auto max-w-5xl">
          {isHtml ? (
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
    </div>
  );
}
