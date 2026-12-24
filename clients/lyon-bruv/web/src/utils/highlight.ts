function escapeHtml(raw: string): string {
  return raw
    .replace(/&/g, '&amp;')
    .replace(/</g, '&lt;')
    .replace(/>/g, '&gt;')
    .replace(/"/g, '&quot;');
}

const KEYWORDS = new Set([
  'async', 'await', 'break', 'case', 'catch', 'class', 'const', 'continue', 'default', 'defer',
  'def', 'elif', 'else', 'enum', 'export', 'extends', 'false', 'finally', 'fn', 'for', 'from',
  'func', 'function', 'go', 'if', 'impl', 'import', 'in', 'interface', 'let', 'map', 'match',
  'new', 'nil', 'none', 'null', 'package', 'private', 'pub', 'public', 'raise', 'range', 'return',
  'select', 'self', 'static', 'struct', 'super', 'switch', 'this', 'throw', 'true', 'try', 'type',
  'typeof', 'undefined', 'use', 'var', 'void', 'while', 'with', 'yield',
]);

const TOKEN_RE =
  /(\/\/[^\n]*|#[^\n]*|\/\*[\s\S]*?\*\/|`(?:\\.|[^`\\])*`|"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|\b\d+(?:\.\d+)?\b|\b[A-Za-z_][A-Za-z0-9_]*\b)/g;

export function isDiffLanguage(lang?: string, code?: string): boolean {
  const lower = (lang || '').toLowerCase();
  if (lower === 'diff' || lower === 'patch') return true;
  if (!code) return false;
  return /^(?:diff --git|---\s+\S+\n\+\+\+\s+\S+|@@ -\d+)/m.test(code);
}

/**
 * Lightweight deterministic syntax highlighter with zero external runtime dependencies.
 * All raw text is HTML-escaped before wrapping safe span tokens.
 */
export function highlightCode(code: string, lang?: string): string {
  const lower = (lang || '').toLowerCase();
  if (isDiffLanguage(lower, code)) {
    return code
      .split('\n')
      .map((line) => {
        const esc = escapeHtml(line);
        if (line.startsWith('+++') || line.startsWith('---') || line.startsWith('@@')) {
          return `<span class="tok-fn">${esc}</span>`;
        }
        if (line.startsWith('+')) {
          return `<span style="display:block;background:var(--diff-add-bg);color:var(--diff-add-text);margin:0 -0.875rem;padding:0 0.875rem">${esc}</span>`;
        }
        if (line.startsWith('-')) {
          return `<span style="display:block;background:var(--diff-del-bg);color:var(--diff-del-text);margin:0 -0.875rem;padding:0 0.875rem">${esc}</span>`;
        }
        return esc;
      })
      .join('\n');
  }

  let out = '';
  let lastIndex = 0;
  TOKEN_RE.lastIndex = 0;
  let match: RegExpExecArray | null;

  while ((match = TOKEN_RE.exec(code)) !== null) {
    if (match.index > lastIndex) {
      out += escapeHtml(code.slice(lastIndex, match.index));
    }
    const tok = match[0];
    const esc = escapeHtml(tok);
    if (tok.startsWith('//') || tok.startsWith('/*') || (tok.startsWith('#') && !['css', 'html'].includes(lower))) {
      out += `<span class="tok-com">${esc}</span>`;
    } else if (tok.startsWith('"') || tok.startsWith("'") || tok.startsWith('`')) {
      out += `<span class="tok-str">${esc}</span>`;
    } else if (/^\d/.test(tok)) {
      out += `<span class="tok-num">${esc}</span>`;
    } else if (KEYWORDS.has(tok.toLowerCase())) {
      out += `<span class="tok-kw">${esc}</span>`;
    } else if (/^[A-Z][A-Za-z0-9_]*$/.test(tok)) {
      out += `<span class="tok-type">${esc}</span>`;
    } else {
      out += esc;
    }
    lastIndex = TOKEN_RE.lastIndex;
  }

  if (lastIndex < code.length) {
    out += escapeHtml(code.slice(lastIndex));
  }
  return out;
}
