import { ArtifactDownload, useArtifactPreview } from '../common/ArtifactAccess';
import { useEffect, useState } from 'react';
import { FileText, Film, Image, ListFilter, Music, Search } from 'lucide-react';
import { toast } from 'sonner';
import { api } from '../../api/client';
import type { ArtifactKind, ThreadArtifact } from '../../api/types';
import { getMessages } from '../../i18n';
import { isPointAndChat, useAppStore, type ChatArtifactRef } from '../../state/store';

type Item = ChatArtifactRef & { createdAt?: string; seq: number };

export function artifactType({ filename, mimeType }: ChatArtifactRef) {
  const mime = mimeType?.toLowerCase() || '';
  if (mime.startsWith('video/') || /\.(mp4|webm|mov|avi|mkv|m4v)$/i.test(filename)) return 'video';
  if (mime.startsWith('audio/') || /\.(mp3|wav|ogg|m4a|aac|flac|opus)$/i.test(filename)) return 'audio';
  if (mime.startsWith('image/') || /\.(png|jpe?g|webp|gif|bmp|avif|svg|heic)$/i.test(filename)) return 'image';
  if (mime.startsWith('text/') || /^application\/(json|javascript|xml)/.test(mime) ||
    /\.(txt|mdx?|markdown|csv|tsv|log|jsonl?|ya?ml|toml|xml|html?|css|[cm]?[jt]sx?|py|rb|go|rs|java|php|c|cpp|h|sh|sql|vue|swift|kt)$/i.test(filename)) return 'text';
  return 'binary';
}

function timestamp(item: Item) {
  return item.createdAt && !item.createdAt.startsWith('0001-') ? Date.parse(item.createdAt) : NaN;
}

export function groupArtifacts(items: Item[], oldest: boolean, now = new Date()) {
  const monday = new Date(now.getFullYear(), now.getMonth(), now.getDate() - (now.getDay() + 6) % 7);
  const groups = new Map<'week' | 'earlier' | 'undated', Item[]>();
  items.sort((a, b) => {
    const x = timestamp(a), y = timestamp(b);
    if (isNaN(x) !== isNaN(y)) return isNaN(x) ? 1 : -1;
    return (oldest ? 1 : -1) * (x - y || a.seq - b.seq);
  });
  for (const item of items) {
    const time = timestamp(item);
    const key = isNaN(time) ? 'undated' : time >= monday.getTime() ? 'week' : 'earlier';
    if (!groups.has(key)) groups.set(key, []);
    groups.get(key)!.push(item);
  }
  return groups;
}

let previewVersion = 0;

function ArtifactRow({ item, tid }: { item: Item; tid: string }) {
  const t = getMessages(useAppStore(s => s.locale));
  const type = artifactType(item);
  const Icon = type === 'video' ? Film : type === 'audio' ? Music : type === 'image' ? Image : FileText;
  const downloadUrl = api.artifactDownloadUrl(item.artifactId);
  const thumbnail = useArtifactPreview(isPointAndChat(item) ? api.artifactInlineUrl(item.artifactId) : undefined);
  const content = <><Icon size={18} className="shrink-0 text-[var(--text-secondary)]" /><span className="truncate">{item.filename}</span></>;
  const className = 'flex w-full items-center gap-2.5 px-3 py-2 text-left text-sm hover:bg-[var(--bg-hover)]';
  if (type === 'image') return <button className={className} title={item.filename} onContextMenu={e => e.preventDefault()} onClick={() => {
    useAppStore.getState().setFullscreenFile({ path: item.filename, content: '', previewUrl: api.artifactInlineUrl(item.artifactId), downloadUrl,
      attachment: { threadId: tid, file: item } });
  }}>{thumbnail ? <><img loading="lazy" className="size-9 rounded-md object-cover" src={thumbnail} alt="" /><span className="truncate">{item.filename}</span></> : content}</button>;
  if (type !== 'text' || (item.sizeBytes ?? 0) > 2 * 1024 * 1024) {
    return <ArtifactDownload className={className} href={downloadUrl} filename={item.filename} title={`${t.cards.artifactDownload} · ${item.filename}`}>{content}</ArtifactDownload>;
  }
  return <button className={className} title={item.filename} onClick={async () => {
    try {
      const version = ++previewVersion;
      const { session, selectedBotId, fullscreenPreviewVersion } = useAppStore.getState();
      const text = await api.fetchArtifactText(item.artifactId);
      const state = useAppStore.getState();
      if (version !== previewVersion || fullscreenPreviewVersion !== state.fullscreenPreviewVersion || session !== state.session || selectedBotId !== state.selectedBotId) return;
      state.setFullscreenFile({ path: item.filename, content: text, downloadUrl });
    } catch { toast.error(t.common.unknownError); }
  }}>{content}</button>;
}

export function Library({ tid }: { tid: string }) {
  const epoch = useAppStore(s => s.sessionEpoch);
  return <ThreadLibrary key={`${epoch}:${tid}`} tid={tid} />;
}

function ThreadLibrary({ tid }: { tid: string }) {
  useEffect(() => () => { previewVersion++; }, [tid]);
  const locale = useAppStore(s => s.locale);
  const zh = locale === 'zh-CN';
  const t = getMessages(locale);
  const messages = useAppStore(s => s.threads[tid]?.messages);
  const captures = useAppStore(s => s.threads[tid]?.captures);
  const tools = useAppStore(s => s.threads[tid]?.activeTools);
  const [hasOutputs, setHasOutputs] = useState(false);
  const [query, setQuery] = useState('');
  const [q, setQ] = useState('');
  useEffect(() => {
    if (!query.trim()) return setQ('');
    const timer = setTimeout(() => setQ(query.trim()), 220);
    return () => clearTimeout(timer);
  }, [query]);
  const [kind, setKind] = useState<ArtifactKind>('all');
  const [oldest, setOldest] = useState(false);
  const [retry, setRetry] = useState(0);
  const [items, setItems] = useState<ThreadArtifact[]>([]);
  const [status, setStatus] = useState<'loading' | 'error' | 'ready'>('loading');
  const [cursor, setCursor] = useState<number>();
  const [before, setBefore] = useState<number>();
  useEffect(() => {
    let active = true;
    setStatus('loading');
    if (!before) setItems([]);
    if (query.trim() !== q) return;
    void (async () => {
      try {
        let found = false;
        let next = before;
        do {
          const page = await api.listThreadArtifacts(tid, { kind, q, limit: 100, beforeSeq: next });
          if (!active) return;
          const rows = page.items.filter(a => a.origin !== 'user' || a.point_context || isPointAndChat({ source: a.source, artifactId: a.artifact_id, filename: a.filename || '', mimeType: a.mime_type }));
          if (rows.length) { found = true; setHasOutputs(true); }
          setItems(prev => prev.concat(rows));
          const cursor = page.has_more ? page.next_before_seq : undefined;
          if (cursor && next && cursor >= next) throw new Error('Invalid cursor');
          next = cursor;
          if (!oldest && rows.length) break;
        } while (next);
        if (!before && !q && kind === 'all' && !found) setHasOutputs(false);
        setCursor(next);
        setStatus('ready');
      } catch { if (active) setStatus('error'); }
    })();
    return () => { active = false; };
  }, [tid, kind, query, q, before, retry, oldest]);

  const files = new Map<string, Item>();
  for (const a of captures ?? []) files.set(a.artifactId, { ...a, seq: 0 });
  for (const m of messages ?? []) {
    for (const a of m.artifacts ?? []) {
      if (m.role === 'assistant' || isPointAndChat(a)) {
        files.set(a.artifactId, { ...a, createdAt: m.createdAt, seq: m.seq });
      }
    }
  }
  for (const step of tools ?? []) {
    for (const a of step.artifacts ?? []) files.set(a.artifactId, { ...a, seq: 0 });
  }
  for (const a of items) {
    const live = files.get(a.artifact_id);
    files.set(a.artifact_id, {
      artifactId: a.artifact_id, filename: a.filename || live?.filename || a.artifact_id,
      source: a.point_context ? 'point_and_chat' : a.source ?? live?.source,
      mimeType: a.mime_type || live?.mimeType, sizeBytes: a.size_bytes || live?.sizeBytes,
      seq: a.seq, createdAt: a.created_at || live?.createdAt,
    });
  }
  const groups = groupArtifacts([...files.values()].filter(item => {
    const media = ['video', 'audio', 'image'].includes(artifactType(item));
    return (kind === 'all' || media === (kind === 'media')) && item.filename.toLowerCase().includes(q.toLowerCase());
  }), oldest);
  const labels = zh ? { all: '全部', media: '媒体', files: '文件', week: '本周', earlier: '更早', undated: '日期未知' }
    : { all: 'All', media: 'Media', files: 'Files', week: 'This week', earlier: 'Earlier', undated: 'Unknown date' };
  const search = zh ? '搜索' : 'Search';
  if (!hasOutputs && !files.size) {
    if (status === 'error') return <button className="mx-auto block text-xs opacity-70" onClick={() => setRetry(n => n + 1)}>{t.common.unknownError} · {t.common.retry}</button>;
    return <p role="status" className="mx-auto grid min-h-[calc(100dvh-16rem)] max-w-56 place-items-center text-center text-[13px] text-[var(--text-secondary)]">
      {zh ? '助手生成的页面、文件和应用会显示在这里' : 'Pages, files, and apps this Bot makes show up here'}
    </p>;
  }
  return <div className="space-y-5">
    <label className="flex h-9 items-center gap-3 rounded-full border border-current/10 bg-black/5 px-3 text-[var(--text-secondary)] dark:bg-[#171717]">
      <Search size={16} /><input type="search" aria-label={search} placeholder={search} value={query}
        onChange={e => { setBefore(undefined); setQuery(e.target.value); }} className="min-w-0 flex-1 bg-transparent text-sm outline-none" />
    </label>
    <div className="flex items-center gap-1.5 px-2 text-sm">
      {(['all', 'media', 'files'] as const).map(id => <button key={id} aria-pressed={id === kind}
        onClick={() => { setBefore(undefined); setKind(id); }}
        className="rounded-full bg-[var(--bg-subtle)] px-2.5 py-1 aria-pressed:bg-black aria-pressed:text-white dark:bg-[#1c1c1c] dark:aria-pressed:bg-white dark:aria-pressed:text-black">{labels[id]}</button>)}
      <button className="ml-auto p-1 text-[var(--text-secondary)] aria-pressed:rotate-180" aria-pressed={oldest}
        title={zh ? '最早优先' : 'Oldest first'} onClick={() => { setBefore(undefined); setOldest(!oldest); }}><ListFilter size={17} /></button>
    </div>
    {[...groups].map(([key, rows]) => <section key={key}>
      <h3 className="mb-2 px-3 text-[13px] text-[var(--text-secondary)]">{labels[key]}</h3>
      <div className="overflow-hidden rounded-[14px] border border-current/5 bg-[var(--bg-subtle)] py-1 dark:bg-[#1F1F1F]">
        {rows.map(item => <ArtifactRow key={item.artifactId} item={item} tid={tid} />)}
      </div>
    </section>)}
    <div role="status" className="text-center text-[13px] text-[var(--text-secondary)]">
      {status === 'loading' ? t.common.loading : status === 'error' ? <button onClick={() => setRetry(n => n + 1)}>{t.common.unknownError} · {t.common.retry}</button>
        : cursor ? <button onClick={() => setBefore(cursor)}>{t.chat.loadOlder}</button>
        : !groups.size && <p className="mx-auto grid min-h-[45vh] max-w-56 place-items-center">{zh ? '没有匹配的结果' : 'No matches'}</p>}
    </div>
  </div>;
}
