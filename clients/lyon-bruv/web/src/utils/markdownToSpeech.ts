import { marked, type Token } from 'marked';

function prose(tokens: Token[]): string {
  return tokens.map(token => {
    switch (token.type) {
      case 'code': case 'html': case 'hr': case 'def': return ' ';
      case 'space': case 'br': return '\n';
      case 'list': return token.items.map((item: Token) => prose([item])).join('\n');
      case 'table': return [token.header, ...token.rows].map(row =>
        row.map((cell: { tokens: Token[] }) => prose(cell.tokens)).join(', ')).join('\n');
      default: {
        const text = 'tokens' in token && token.tokens ? prose(token.tokens) : 'text' in token ? token.text : '';
        return ['heading', 'paragraph', 'blockquote'].includes(token.type) ? `${text}\n` : text;
      }
    }
  }).join('');
}

export function markdownToSpeech(markdown: string) {
  return prose(marked.lexer(markdown)).replace(/(?:https?:\/\/|www\.)[^\s<>，。！？]+/giu, '')
    .replace(/&amp;/g, '&').replace(/&lt;/g, '<').replace(/&gt;/g, '>').replace(/&quot;/g, '"')
    .replace(/\s+/g, ' ').trim();
}

export function hasSpeech(markdown: string) {
  return /[\p{L}\p{N}]/u.test(markdownToSpeech(markdown));
}

export function speechChunks(text: string, limit = 3500) {
  const chunks: string[] = [];
  let chunk = '';
  const append = (part: string) => {
    if (chunk && chunk.length + part.length > limit) {
      chunks.push(chunk);
      chunk = '';
    }
    chunk += part;
  };
  const sentences = new Intl.Segmenter(undefined, { granularity: 'sentence' });
  const graphemes = new Intl.Segmenter(undefined, { granularity: 'grapheme' });
  for (const { segment } of sentences.segment(text)) {
    if (segment.length <= limit) append(segment);
    else for (const part of graphemes.segment(segment)) append(part.segment);
  }
  if (chunk) chunks.push(chunk);
  return chunks;
}
