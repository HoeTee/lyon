import React, { useMemo, useState } from 'react';
import { marked } from 'marked';
import DOMPurify from 'dompurify';
import { Check, Copy } from 'lucide-react';
import { useAppStore } from '../../state/store';
import { getMessages } from '../../i18n';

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

  return <div className="bruv-md" dangerouslySetInnerHTML={{ __html: html }} />;
});

const CodeBlock = React.memo(function CodeBlock({ code, lang }: { code: string; lang?: string }) {
  const [copied, setCopied] = useState(false);
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);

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
    <div className="my-2.5 overflow-hidden rounded-xl border border-[var(--border-hairline)] bg-zinc-950 text-zinc-100">
      <div className="flex items-center justify-between border-b border-zinc-800 bg-zinc-900/90 px-3.5 py-1.5 text-xs text-zinc-400">
        <span className="font-mono lowercase">{lang || 'code'}</span>
        <button
          type="button"
          onClick={handleCopy}
          className="inline-flex items-center gap-1 rounded-md px-2 py-0.5 text-zinc-300 transition hover:bg-zinc-800 hover:text-white"
        >
          {copied ? <Check className="h-3.5 w-3.5 text-emerald-400" /> : <Copy className="h-3.5 w-3.5" />}
          <span>{copied ? t.chat.codeCopied : t.chat.copyCode}</span>
        </button>
      </div>
      <pre className="overflow-x-auto p-3.5 font-mono text-[13px] leading-relaxed">
        <code>{code}</code>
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
    <div className="space-y-1.5">
      {segments.map((seg, idx) =>
        seg.type === 'code' ? (
          <CodeBlock key={`c-${idx}-${seg.lang || ''}`} code={seg.content} lang={seg.lang} />
        ) : (
          <FrozenMarkdownBlock key={`m-${idx}`} text={seg.content} />
        ),
      )}
      {streaming && (
        <span className="ml-0.5 inline-block h-4 w-1.5 animate-pulse rounded-full bg-amber-500 align-middle" />
      )}
    </div>
  );
});
