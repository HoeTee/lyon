import { mentions, NavigatePeer, tokenStyle } from './mentions';
import { botDisplayName } from '../common/Avatar';
import type { Bot } from '../../api/types';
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
  const lines = source.split(/\r?\n/);
  const segments: ContentSegment[] = [];
  let mdBuf: string[] = [];
  let fence = '';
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
    const marker = line.match(/^ {0,3}(`{3,}|~{3,})(.*)$/);
    if (marker && !fence && !(marker[1][0] === '`' && marker[2].includes('`'))) {
      flushMd();
      fence = marker[1];
      fenceLang = marker[2].trim().split(/\s+/)[0];
      codeBuf = [];
      continue;
    }
    if (marker && fence && marker[1].startsWith(fence) && !marker[2].trim()) {
      segments.push({ type: 'code', lang: fenceLang, content: codeBuf.join('\n') });
      fence = '';
      continue;
    }
    if (fence) {
      codeBuf.push(line);
    } else {
      mdBuf.push(line);
    }
  }

  if (fence) {
    segments.push({ type: 'code', lang: fenceLang, content: codeBuf.join('\n') });
  } else {
    flushMd();
  }

  return segments;
}

// Decorate text nodes only, preserving sanitized markup, links and existing code spans.
function decorateText(root: DocumentFragment, streaming: boolean, bots: Bot[]) {
  const walker = document.createTreeWalker(root, NodeFilter.SHOW_TEXT);
  const nodes: Text[] = [];
  while (walker.nextNode()) {
    const node = walker.currentNode as Text;
    if (node.data.trim() && !node.parentElement?.closest('pre, code, a, button')) nodes.push(node);
  }
  const paths = /(?:\/workspace\/[\w./-]+[\w-]|\b[\w-]+\.(?:csv|json|txt|md|py|tsx?|jsx?|pdf|xlsx|log)\b)/gi;
  for (const node of nodes) {
    let from = 0;
    for (const { start, end, bot } of mentions(node.data, bots)) {
      const button = document.createElement('button');
      button.type = 'button';
      button.className = 'inline-flex cursor-pointer items-center gap-1 align-middle';
      button.dataset.lyonPeer = bot.bot_id;
      button.style.color = tokenStyle(bot).color;
      button.title = botDisplayName(bot);
      const blob = document.createElement('span');
      blob.className = 'mention-blob';
      button.append(blob, button.title);
      node.before(node.data.slice(from, start), button);
      from = end;
    }
    if (from) node.data = node.data.slice(from);
    const text = node.data;
    let offset = 0;
    for (const match of text.matchAll(paths)) {
      const code = document.createElement('code');
      code.textContent = match[0];
      node.before(text.slice(offset, match.index), code);
      offset = match.index! + match[0].length;
    }
    if (offset) node.data = text.slice(offset);
  }
  const tail = nodes.at(-1);
  if (streaming && tail?.data.trim()) {
    const span = document.createElement('span');
    span.className = 'grok-stream-tail';
    const chars = Array.from(tail.data);
    span.textContent = chars.splice(-8).join('');
    tail.data = chars.join('');
    tail.after(span);
  }
}

const FrozenMarkdownBlock = React.memo(function FrozenMarkdownBlock({ raw, streaming }: { raw: string; streaming: boolean }) {
  const bots = useAppStore(s => s.bots);
  const select = React.useContext(NavigatePeer);
  const html = useMemo(() => {
    const fragment = DOMPurify.sanitize(raw, {
      RETURN_DOM_FRAGMENT: true,
      USE_PROFILES: { html: true },
      FORBID_TAGS: ['script', 'iframe', 'object', 'embed', 'style', 'form'],
      FORBID_ATTR: ['data-lyon-peer', 'onerror', 'onload', 'onclick', 'onmouseover'],
    });
    if (!fragment) return '';
    fragment.querySelectorAll('[data-lyon-peer]').forEach(el => el.removeAttribute('data-lyon-peer'));
    decorateText(fragment, streaming, bots);
    const container = document.createElement('div');
    container.append(fragment);
    return container.innerHTML;
  }, [raw, streaming, bots]);

  return (
    <div
      className="bruv-md overflow-x-auto [&>:first-child]:mt-0! [&>:last-child]:mb-0!"
      onClick={e => {
        const id = (e.target as Element).closest<HTMLElement>('button[data-lyon-peer]')?.dataset.lyonPeer;
        const bot = bots.find(b => b.bot_id === id && !b.hidden);
        if (bot) select(bot);
      }}
      dangerouslySetInnerHTML={{ __html: html }}
    />
  );
});

function CopyButton({ text, table = false }: { text: string; table?: boolean }) {
  const [copied, setCopied] = useState(false);
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);

  const label = table ? (locale === 'zh-CN' ? '复制表格' : 'Copy table') : t.chat.copyCode;
  const title = copied ? t.common.copied : label;

  const handleCopy = async () => {
    try {
      await navigator.clipboard.writeText(text);
      setCopied(true);
      setTimeout(() => setCopied(false), 1800);
    } catch {
      // Clipboard unavailable
    }
  };

  return (
    <button
      type="button"
      onClick={handleCopy}
      title={title}
      aria-label={title}
      className="sand-transition inline-flex items-center justify-center gap-1 rounded-md px-1.5 py-0.5 text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
    >
      {copied ? <Check size={table ? 15 : 12} className="text-emerald-400" /> : <Copy size={table ? 15 : 12} />}
      {!table && <span>{copied ? t.chat.codeCopied : label}</span>}
    </button>
  );
}

const CodeBlock = React.memo(function CodeBlock({ code, lang }: { code: string; lang?: string }) {
  const highlighted = useMemo(() => highlightCode(code, lang), [code, lang]);
  return (
    <div className="overflow-hidden rounded-xl border border-[var(--border-hairline)] bg-[var(--code-bg)] text-[var(--code-text)]">
      <div className="flex items-center justify-between border-b border-[var(--border-hairline)] bg-[var(--code-header)] p-[7px] text-[0.6875rem] text-[var(--text-muted)]">
        <span className="font-mono lowercase">{lang || 'text'}</span>
        <CopyButton text={code} />
      </div>
      <pre className="overflow-x-auto p-[7px] font-mono text-[0.875rem] leading-[1.3125rem]">
        <code dangerouslySetInnerHTML={{ __html: highlighted }} />
      </pre>
    </div>
  );
});

// Only inspect the unfinished tail. Once Marked recognizes the table, even
// a single pipe on the next line belongs to its body and can render normally.
function pendingHeader(text: string) {
  const last = text.lastIndexOf('\n') + 1;
  const tail = text.slice(last);
  const start = last && /^[|:\t -]*$/.test(tail) ? text.lastIndexOf('\n', last - 2) + 1 : last;
  const header = text.slice(start, start === last ? undefined : last - 1);
  return /(^|[^\\])\|/.test(header) ? start : -1;
}

// Draft chunks are memoized separately. The final answer is lexed as one
// document so reference definitions, lists and indented code stay intact.
const MarkdownBlocks = React.memo(function MarkdownBlocks({ text, streaming }: { text: string; streaming: boolean }) {
  let tokens = marked.lexer(text);
  if (streaming && tokens.at(-1)?.type !== 'table') {
    const pending = pendingHeader(text);
    if (pending >= 0) tokens = marked.lexer(text.slice(0, pending));
  }
  const blocks: React.ReactNode[] = [];
  let start = 0;
  function flush(end: number) {
    if (start < end) blocks.push(
      <FrozenMarkdownBlock key={start} raw={marked.parser(tokens.slice(start, end))} streaming={streaming && end === tokens.length} />,
    );
  }
  tokens.forEach((token, i) => {
    if (token.type !== 'code' && token.type !== 'table') return;
    flush(i);
    if (token.type === 'table') {
      blocks.push(
        <div key={i} className="bruv-table-card">
          <div className="bruv-table-toolbar"><CopyButton table text={token.raw.trimEnd()} /></div>
          <FrozenMarkdownBlock raw={marked.parser([token])} streaming={streaming && i === tokens.length - 1} />
        </div>,
      );
    } else if (token.type === 'code') {
      blocks.push(<CodeBlock key={i} code={token.text} lang={token.lang?.split(/\s+/)[0]} />);
    }
    start = i + 1;
  });
  flush(tokens.length);
  return <>{blocks}</>;
});

export const ChunkedMarkdown = React.memo(function ChunkedMarkdown({
  content,
  streaming = false,
}: {
  content: string;
  streaming?: boolean;
}) {
  const segments = useMemo<ContentSegment[]>(() => streaming ? splitFrozenChunks(content) : [{ type: 'markdown', content }], [content, streaming]);
  const openTail = streaming && !/\n[ \t]*\r?\n$/.test(content);

  return (
    <div className="relative space-y-1.5">
      {segments.map((seg, idx) =>
        seg.type === 'code' ? (
          <CodeBlock key={`c-${idx}-${seg.lang || ''}`} code={seg.content} lang={seg.lang} />
        ) : (
          <MarkdownBlocks key={`m-${idx}`} text={seg.content} streaming={openTail && idx === segments.length - 1} />
        ),
      )}
      {streaming && (
        <span className="absolute -right-2 bottom-1 h-3.5 w-1 motion-safe:animate-pulse rounded-full bg-[var(--bot-accent)]" />
      )}
    </div>
  );
});
