import React, { useMemo, useState } from 'react';
import { marked } from 'marked';
import DOMPurify from 'dompurify';
import { Check, Copy } from 'lucide-react';
import { useAppStore } from '../../state/store';
import { getMessages } from '../../i18n';
import { highlightCode } from '../../utils/highlight';

marked.setOptions({
  gfm: true,
  breaks: true,
});

interface ContentSegment {
  type: 'markdown' | 'code';
  content: string;
  lang?: string;
}

/**
 * Splits markdown into frozen top-level chunks while keeping fenced code blocks intact,
 * so streaming updates only re-parse the trailing incomplete chunk.
 */
export function splitFrozenChunks(source: string): ContentSegment[] {
  const lines = source.split('\n');
  const segments: ContentSegment[] = [];
  let mdBuf: string[] = [];
  let inFence = false;
  let fenceLang = '';
  let codeBuf: string[] = [];

  const flushMd = () => {
    const joined = mdBuf.join('\n').trim();
    if (joined) {
      for (const para of joined.split(/\n{2,}/)) {
        if (para.trim()) segments.push({ type: 'markdown', content: para });
      }
    }
    mdBuf = [];
  };

  for (const line of lines) {
    const fenceMatch = line.match(/^```([\w.+-]*)\s*$/);
    if (fenceMatch) {
      if (!inFence) {
        flushMd();
        inFence = true;
        fenceLang = fenceMatch[1] || '';
        codeBuf = [];
      } else {
        segments.push({ type: 'code', lang: fenceLang, content: codeBuf.join('\n') });
        inFence = false;
        fenceLang = '';
        codeBuf = [];
      }
      continue;
    }
    if (inFence) {
      codeBuf.push(line);
    } else {
      mdBuf.push(line);
    }
  }

  if (inFence) {
    segments.push({ type: 'code', lang: fenceLang, content: codeBuf.join('\n') });
  } else {
    flushMd();
  }

  return segments;
}

const FrozenMarkdownBlock = React.memo(function FrozenMarkdownBlock({ text }: { text: string }) {
  const html = useMemo(() => {
    const raw = marked.parse(text, { async: false }) as string;
    return DOMPurify.sanitize(raw, {
      USE_PROFILES: { html: true },
      FORBID_TAGS: ['script', 'iframe', 'object', 'embed', 'style', 'form'],
      FORBID_ATTR: ['onerror', 'onload', 'onclick', 'onmouseover'],
    });
  }, [text]);

  return (
    <div
      className="bruv-md overflow-x-auto text-[15px]! leading-[22px]! [&>:first-child]:mt-0! [&>:last-child]:mb-0! [&_td]:p-[7px]! [&_th]:p-[7px]!"
      dangerouslySetInnerHTML={{ __html: html }}
    />
  );
});

const CodeBlock = React.memo(function CodeBlock({ code, lang }: { code: string; lang?: string }) {
  const [copied, setCopied] = useState(false);
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);

  const highlighted = useMemo(() => highlightCode(code, lang), [code, lang]);

  const handleCopy = async () => {
    try {
      await navigator.clipboard.writeText(code);
      setCopied(true);
      setTimeout(() => setCopied(false), 1800);
    } catch {
      // Clipboard unavailable
    }
  };

  return (
    <div className="overflow-hidden rounded-xl border border-[var(--border-hairline)] bg-[var(--code-bg)] text-[var(--code-text)]">
      <div className="flex items-center justify-between border-b border-[var(--border-hairline)] bg-[var(--code-header)] p-[7px] text-[11px] text-[var(--text-muted)]">
        <span className="font-mono lowercase">{lang || 'text'}</span>
        <button
          type="button"
          onClick={handleCopy}
          className="sand-transition inline-flex items-center gap-1 rounded-md px-1.5 py-0.5 text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
        >
          {copied ? <Check className="h-3 w-3 text-emerald-400" /> : <Copy className="h-3 w-3" />}
          <span>{copied ? t.chat.codeCopied : t.chat.copyCode}</span>
        </button>
      </div>
      <pre className="overflow-x-auto p-[7px] font-mono text-[12.5px] leading-relaxed">
        <code dangerouslySetInnerHTML={{ __html: highlighted }} />
      </pre>
    </div>
  );
});

export const ChunkedMarkdown = React.memo(function ChunkedMarkdown({
  content,
  streaming = false,
}: {
  content: string;
  streaming?: boolean;
}) {
  const segments = useMemo(() => splitFrozenChunks(content), [content]);

  return (
    <div className="relative space-y-1.5">
      {segments.map((seg, idx) =>
        seg.type === 'code' ? (
          <CodeBlock key={`c-${idx}-${seg.lang || ''}`} code={seg.content} lang={seg.lang} />
        ) : (
          <FrozenMarkdownBlock key={`m-${idx}`} text={seg.content} />
        ),
      )}
      {streaming && (
        <span className="absolute -right-2 bottom-1 h-3.5 w-1 animate-pulse rounded-full bg-[var(--bot-accent)]" />
      )}
    </div>
  );
});
