import { SheetHeader } from './SheetHeader';
import { BotTemplatesGallery, useTemplateModal } from './BotTemplatesGallery';
import { attach, type Knowledge, type Resource } from '../state/botKnowledge';
import { botDisplayName } from '../components/common/Avatar';
import React, { useRef, useState } from 'react';
import {
  X,
  Search,
  BookOpen,
  Trash2,
  Upload,
  CheckCircle2,
  Loader2,
  Plug,
  Puzzle,
} from 'lucide-react';
import { toast } from 'sonner';
import { api } from '../api/client';
import { useAppStore } from '../state/store';
import { getMessages } from '../i18n';

export function MarketplaceModal({ targetBotId, knowledge }: { targetBotId?: string; knowledge: Knowledge }) {
  const target = useAppStore(s => s.bots.find(b => b.bot_id === targetBotId));
  const { data, refresh, failed: unavailable } = knowledge;
  const setOpen = useAppStore((s) => s.setMarketplaceOpen);
  const presets = useAppStore((s) => s.presets);
  const packages = useAppStore((s) => s.packages);
  const packageSyncMap = useAppStore((s) => s.packageSyncMap);
  const [category, setCategory] = useState('');
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);

  const [tab, setTab] = useState<'discover' | 'installed' | 'upload'>('discover');
  const [query, setQuery] = useState('');
  const [busyId, setBusyId] = useState<string | null>(null);
  const [dragOver, setDragOver] = useState(false);
  const [selectedFile, setSelectedFile] = useState<File | null>(null);
  const admin = useAppStore(s => s.user?.role?.toUpperCase() === 'ADMIN' || s.user?.admin === true || s.user?.is_admin === true);
  const [scope, setScope] = useState<'USER' | 'GLOBAL'>('USER');
  const [displayName, setDisplayName] = useState('');
  const [uploading, setUploading] = useState(false);
  const fileRef = useRef<HTMLInputElement | null>(null);

  const zh = locale === 'zh-CN';
  const supported = useAppStore(s => s.capabilities?.features?.bot_templates);
  const title = supported ? t.templates.connect : t.marketplace.title;
  const { templates, setTemplates, setInstalling, close } = useTemplateModal(setOpen);
  const tags = [...new Set(presets.flatMap(p => p.tags ?? []).filter(Boolean))];
  const q = query.trim().toLowerCase();
  const results = data?.catalog.filter(item => (!category || item.preset?.tags?.includes(category)) &&
    [item.name, item.description, item.preset?.name, ...item.preset?.tags ?? []].join(' ').toLowerCase().includes(q));
  const busy = knowledge.busy || !!busyId || uploading || unavailable;
  const count = targetBotId ? `${data?.mounted.size ?? '—'} ${zh ? '已挂载' : 'mounted'}`
    : `${new Set(packages.map(p => p.package_id)).size} ${zh ? '已安装' : 'installed'}`;

  function status(item: Resource) {
    const preset = item.preset;
    if (!item.installed && preset) return <button disabled={busy} onClick={() => handleInstall(preset.id)}>{t.marketplace.install}</button>;
    if (!targetBotId) return <span>{zh ? '已在账号库' : 'In library'}</span>;
    const binding = item.parent ?? item.id;
    if (data?.mounted.has(binding)) return <span>✓ {zh ? '已挂载' : 'Mounted'}</span>;
    if (!target || !data?.bundles.has(binding)) return <span>{zh ? '暂不可用' : 'Unavailable'}</span>;
    return <button disabled={busy} onClick={async () => {
      try { await knowledge.update(binding, attach); }
      catch { toast.error(t.common.unknownError); }
    }}>{zh ? '挂载到' : 'Mount to'} {botDisplayName(target)}</button>;
  }

  const handleInstall = async (presetId: string) => {
    setBusyId(presetId);
    try {
      await api.installMarketPreset(presetId);
      if (!await refresh()) return;
      toast.success(t.marketplace.installSuccess);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
    } finally {
      setBusyId(null);
    }
  };

  const handleUninstall = async (packageId: string) => {
    setBusyId(packageId);
    try {
      await api.uninstallMarketPackage(packageId);
      if (!await refresh()) return;
      toast.success(t.marketplace.uninstallSuccess);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
    } finally {
      setBusyId(null);
    }
  };

  const handleUpload = async () => {
    if (!selectedFile) return;
    setUploading(true);
    try {
      await api.uploadMarketPackage(selectedFile, displayName, admin ? scope : 'USER');
      setScope('USER');
      setSelectedFile(null);
      setDisplayName('');
      if (!await refresh()) return;
      setTab('installed');
      toast.success(t.marketplace.uploadSuccess);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
    } finally {
      setUploading(false);
    }
  };

  const handleDrop = (e: React.DragEvent) => {
    e.preventDefault();
    setDragOver(false);
    const file = e.dataTransfer.files?.[0];
    if (file) setSelectedFile(file);
  };

  const renderSyncPill = (pkgId: string, fallbackStatus?: string) => {
    const live = packageSyncMap[pkgId]?.status || fallbackStatus;
    if (!live) return null;
    const up = live.toUpperCase();
    if (up === 'SYNCING' || up === 'PENDING') {
      return (
        <span className="inline-flex items-center gap-1 rounded-full bg-amber-500/15 px-2 py-0.5 text-[10px] font-medium text-amber-600 dark:text-amber-400">
          <Loader2 className="h-2.5 w-2.5 animate-spin" />
          {t.chat.syncSyncing}
        </span>
      );
    }
    if (up === 'FAILED') {
      return (
        <span className="inline-flex items-center gap-1 rounded-full bg-rose-500/15 px-2 py-0.5 text-[10px] font-medium text-rose-600 dark:text-rose-400">
          <span aria-hidden="true" className="h-1.5 w-1.5 rounded-full bg-current" />
          {t.chat.syncFailed}
        </span>
      );
    }
    if (up !== 'SYNCED') return null;
    return (
      <span className="inline-flex items-center gap-1 rounded-full bg-emerald-500/15 px-2 py-0.5 text-[10px] font-medium text-emerald-600 dark:text-emerald-400">
        <CheckCircle2 className="h-2.5 w-2.5" />
        {t.chat.syncSynced}
      </span>
    );
  };

  return (
    <div
      className="grok-backdrop fixed inset-0 z-50 flex items-center justify-center bg-black/45 p-4 backdrop-blur-xs"
      onClick={close}
    >
      <div
        role="dialog" aria-modal="true" aria-label={templates ? t.templates.title : title}
        className="grok-dialog secondary-sheet flex h-[85dvh] w-full max-w-[1040px] flex-col overflow-hidden rounded-[20px] bg-white shadow-2xl ring-1 ring-black/10 dark:bg-[#202020] dark:ring-white/10"
        onClick={(e) => e.stopPropagation()}
      >
        {templates ? <BotTemplatesGallery back={() => setTemplates(false)} onBusyChange={setInstalling} close={close} /> : <>
        <SheetHeader title={`${title} · ${count}`} back={() => setOpen(false)} />
        <div className={`${supported === false ? 'hidden sm:flex' : 'flex'} items-center justify-between gap-4 border-b border-[var(--border-hairline)] px-4 sm:px-6 py-3 sm:py-4`}>
          <div className="hidden sm:block">
            <h2 className="text-lg font-semibold text-[var(--text-primary)]">
              {title} <span className="ml-2 rounded-full bg-current/5 px-2 py-1 text-xs font-normal">{count}</span>
            </h2>

          </div>
          {supported !== false && <button className="tpl-pill ml-auto" disabled={uploading || !!busyId} onClick={() => setTemplates(true)}>{t.templates.title} ↗</button>}
          <button
            type="button"
            onClick={close}
            aria-label={t.common.close}
            className="hidden rounded-xl p-1.5 text-[var(--text-muted)] hover:bg-[var(--bg-subtle)] sm:block"
          >
            <X className="h-4.5 w-4.5" />
          </button>
        </div>

        {/* Tabs + Search */}
        <div className="flex shrink-0 flex-wrap items-center justify-between gap-3 border-b border-[var(--border-hairline)] px-4 sm:px-6 py-3">
          <div className="flex max-w-full gap-1 flex-wrap rounded-xl bg-[var(--bg-subtle)] p-1">
            {(
              [
                ['discover', t.marketplace.tabDiscover],
                ['installed', `${t.marketplace.tabInstalled} (${packages.length})`],
                ['upload', t.marketplace.tabUpload],
              ] as const
            ).map(([id, label]) => (
              <button
                key={id}
                type="button"
                onClick={() => setTab(id)}
                className={`rounded-lg px-3 py-1.5 text-xs font-medium transition ${
                  tab === id
                    ? 'bg-[var(--bg-surface)] text-[var(--text-primary)] shadow-2xs'
                    : 'text-[var(--text-secondary)]'
                }`}
              >
                {label}
              </button>
            ))}
          </div>

          {tab === 'discover' && (
            <div className="relative min-w-0 basis-full sm:min-w-52 sm:flex-1">
              <Search className="pointer-events-none absolute top-1/2 left-3 h-3.5 w-3.5 -translate-y-1/2 text-[var(--text-muted)]" />
              <input
                autoFocus type="text"
                value={query}
                onChange={(e) => setQuery(e.target.value)}
                placeholder={zh ? '搜索应用与技能' : 'Search across apps and skills'}
                className="w-full rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-canvas)] py-1.5 pr-3 pl-8 text-xs text-[var(--text-primary)] outline-none focus:border-amber-500"
              />
            </div>
          )}
        </div>

        {/* Body */}
        <div className="sheet-body flex-1 overflow-y-auto p-4 sm:p-6">
          {unavailable && <button type="button" role="alert" onClick={() => void refresh()} className="mb-3 text-sm text-orange-500">{t.common.unknownError} · {t.common.retry}</button>}
          {!data && !unavailable && <p role="status">{t.common.loading}</p>}
          {tab === 'discover' && !unavailable && data && <>
            <div className="mb-5 flex flex-wrap gap-2 text-xs">
              {['', ...tags.slice(0,5)].map(tag => <button key={tag} aria-pressed={category === tag}
                className="rounded-full bg-current/5 px-3 py-1.5 aria-pressed:bg-[var(--text-primary)] aria-pressed:text-[var(--bg-pane)]"
                onClick={() => setCategory(tag)}>{tag || (zh ? '全部' : 'All')}</button>)}
              {tags.length > 5 && <select className="rounded-full bg-[var(--bg-subtle)] px-3" value={tags.slice(5).includes(category) ? category : ''}
                onChange={e => setCategory(e.target.value)} aria-label={zh ? '更多' : 'More'}>
                <option disabled value="">{zh ? '更多' : 'More'}</option>
                {tags.slice(5).map(tag => <option key={tag}>{tag}</option>)}
              </select>}
            </div>
            {!results?.length && <p>{t.common.empty}</p>}
            <div className="grid gap-x-6 gap-y-5 sm:grid-cols-2">
              {results?.map(item => {
                const Icon = item.id.startsWith('skill:') ? BookOpen : item.source === 'connector' ? Plug : Puzzle;
                return <div key={item.id} className="flex min-w-0 items-center gap-2.5">
                  <div className="grid size-10 shrink-0 place-items-center rounded-xl bg-[var(--bg-subtle)]"><Icon size={20} /></div>
                  <div className="min-w-0 flex-1">
                    <h3 className="truncate text-sm font-medium" title={item.name}>{item.name}</h3>
                    <p className="truncate text-xs text-[var(--text-secondary)]" title={item.description}>{item.description || (item.parent && data.resources.get(item.parent)?.name)}</p>
                    {item.preset && item.installed && renderSyncPill(item.preset.id, item.preset.sync_status)}
                  </div>
                  <div className="max-w-[45%] truncate text-xs text-[var(--text-secondary)] [&>button]:max-w-full [&>button]:truncate [&>button]:rounded-full [&>button]:bg-current/5 [&>button]:px-3 [&>button]:py-1.5 [&>button]:hover:bg-current/10 [&>button]:disabled:opacity-50">
                    {status(item)}
                  </div>
                </div>;
              })}
            </div>
          </>}

          {tab === 'installed' && (
            <div className="space-y-2.5">
              {packages.length === 0 ? (
                <p className="py-12 text-center text-xs text-[var(--text-muted)]">
                  {t.marketplace.emptyInstalled}
                </p>
              ) : (
                packages.map((pkg) => {
                  const removing = busyId === pkg.package_id;
                  const resource = data?.resources.get(`pkg:${pkg.package_id}`);
                  return (
                    <div
                      key={pkg.package_id}
                      className="flex items-center justify-between gap-4 rounded-2xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-4 py-3 transition-colors hover:border-[var(--border-strong)] dark:bg-[#1F1F1F]"
                    >
                      <div className="min-w-0">
                        <div className="flex items-center gap-2">
                          <span className="truncate text-sm font-medium text-[var(--text-primary)]">
                            {pkg.display_name || pkg.package_id}
                          </span>
                          {renderSyncPill(pkg.package_id, pkg.workspace_syncs?.[0]?.status)}
                        </div>
                        <p className="mt-0.5 text-[11px] text-[var(--text-muted)]">
                          {pkg.version}
                        </p>
                      </div>
                      {targetBotId ? <div className="text-xs">{resource && status(resource)}</div> : <button
                        type="button"
                        disabled={busy}
                        onClick={() => handleUninstall(pkg.package_id)}
                        className="inline-flex shrink-0 items-center gap-1 rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-3 py-1.5 text-xs text-[var(--text-secondary)] transition hover:text-rose-500 disabled:opacity-50"
                      >
                        {removing ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Trash2 className="h-3.5 w-3.5" />}
                        {t.marketplace.uninstall}
                      </button>}
                    </div>
                  );
                })
              )}
            </div>
          )}

          {tab === 'upload' && (
            <div className="mx-auto max-w-lg space-y-4">
              <div
                onDragOver={(e) => {
                  e.preventDefault();
                  setDragOver(true);
                }}
                onDragLeave={() => setDragOver(false)}
                onDrop={handleDrop}
                onClick={() => fileRef.current?.click()}
                className={`flex cursor-pointer flex-col items-center gap-2.5 rounded-3xl border-2 border-dashed p-10 text-center transition ${
                  dragOver
                    ? 'border-amber-500 bg-amber-50/70 dark:bg-amber-500/10'
                    : 'border-[var(--border-hairline)] bg-[var(--bg-canvas)] hover:border-zinc-400'
                }`}
              >
                <input
                  ref={fileRef}
                  type="file"
                  accept=".zip,.tar.gz,.tgz,.md"
                  className="hidden"
                  onChange={(e) => {
                    const f = e.target.files?.[0];
                    if (f) setSelectedFile(f);
                  }}
                />
                <div className="flex h-12 w-12 items-center justify-center rounded-2xl bg-[var(--bg-subtle)] text-[var(--text-secondary)]">
                  <Upload className="h-5 w-5" />
                </div>
                <p className="text-sm font-medium text-[var(--text-primary)]">
                  {selectedFile ? selectedFile.name : t.marketplace.dropTitle}
                </p>
                <p className="text-xs text-[var(--text-muted)]">{t.marketplace.dropHint}</p>
              </div>

              {admin && <div className="flex gap-1 rounded-2xl bg-[var(--bg-subtle)] p-1">
                {(['USER', 'GLOBAL'] as const).map(value => <button key={value} type="button" disabled={busy}
                  aria-pressed={scope === value} onClick={() => setScope(value)}
                  className="flex-1 rounded-xl p-2 text-xs aria-pressed:bg-[var(--bg-surface)] aria-pressed:shadow">
                  {value === 'USER' ? t.marketplace.personal : t.marketplace.global}
                </button>)}
              </div>}
              <input
                type="text"
                value={displayName}
                onChange={(e) => setDisplayName(e.target.value)}
                placeholder={t.marketplace.displayNamePlaceholder}
                className="w-full rounded-2xl border border-[var(--border-hairline)] bg-[var(--bg-canvas)] px-3.5 py-2.5 text-xs text-[var(--text-primary)] outline-none focus:border-amber-500"
              />

              <button
                type="button"
                disabled={busy || !selectedFile}
                onClick={handleUpload}
                className="flex w-full items-center justify-center gap-2 rounded-2xl bg-[var(--accent)] py-2.5 text-xs font-semibold text-[var(--accent-fg)] transition hover:opacity-90 disabled:opacity-40"
              >
                {uploading && <Loader2 className="h-4 w-4 animate-spin" />}
                <span>{uploading ? t.marketplace.uploading : t.marketplace.uploadButton}</span>
              </button>
            </div>
          )}
        </div>
        </>}
      </div>
    </div>
  );
}
