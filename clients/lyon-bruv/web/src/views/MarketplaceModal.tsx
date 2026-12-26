import { SheetHeader } from './SheetHeader';
import { useDialogExit } from './useDialogExit';
import React, { useEffect, useRef, useState } from 'react';
import {
  X,
  Search,
  Download,
  Trash2,
  Upload,
  CheckCircle2,
  Loader2,
  AlertTriangle,
  Sparkles,
  Puzzle,
} from 'lucide-react';
import { toast } from 'sonner';
import { api } from '../api/client';
import { useAppStore } from '../state/store';
import { getMessages } from '../i18n';

export function MarketplaceModal() {
  const open = useAppStore((s) => s.marketplaceOpen);
  const setOpen = useAppStore((s) => s.setMarketplaceOpen);
  const presets = useAppStore((s) => s.presets);
  const packages = useAppStore((s) => s.packages);
  const packageSyncMap = useAppStore((s) => s.packageSyncMap);
  const setMarketData = useAppStore((s) => s.setMarketData);
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);

  const [tab, setTab] = useState<'discover' | 'installed' | 'upload'>('discover');
  const [query, setQuery] = useState('');
  const [busyId, setBusyId] = useState<string | null>(null);
  const [dragOver, setDragOver] = useState(false);
  const [selectedFile, setSelectedFile] = useState<File | null>(null);
  const [displayName, setDisplayName] = useState('');
  const [uploading, setUploading] = useState(false);
  const fileRef = useRef<HTMLInputElement | null>(null);

  const [unavailable, setUnavailable] = useState(false);
  const refresh = async () => {
    try {
      const [pr, pk] = await Promise.all([api.listMarketPresets(), api.listMarketPackages()]);
      setMarketData(pr, pk);
      setUnavailable(false);
      return true;
    } catch {
      setUnavailable(true);
      return false;
    }
  };

  useEffect(() => {
    if (open) void refresh();
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [open]);

  const visible = useDialogExit(open);
  if (!visible) return null;

  const q = query.trim().toLowerCase();
  const filteredPresets = presets.filter((p) => {
    if (!q) return true;
    return (
      (p.display_name || p.name).toLowerCase().includes(q) ||
      (p.description || '').toLowerCase().includes(q) ||
      (p.tags || []).some((tag) => tag.toLowerCase().includes(q))
    );
  });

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
      await api.uploadMarketPackage(selectedFile, displayName);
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
          <AlertTriangle className="h-2.5 w-2.5" />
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
      inert={!open}
      className="grok-backdrop fixed inset-0 z-50 flex items-center justify-center bg-black/45 p-4 backdrop-blur-xs"
      onClick={() => setOpen(false)}
    >
      <div
        role="dialog" aria-modal="true" aria-label={t.marketplace.title}
        className="grok-dialog secondary-sheet flex max-h-[85vh] w-full max-w-3xl flex-col overflow-hidden rounded-[20px] bg-white shadow-2xl ring-1 ring-black/10 dark:bg-[#181818] dark:ring-white/10"
        onClick={(e) => e.stopPropagation()}
      >
        {/* Header */}
        <SheetHeader title={t.marketplace.title} back={() => setOpen(false)} />
        <div className="hidden sm:flex items-start justify-between gap-4 border-b border-[var(--border-hairline)] px-4 sm:px-6 py-4">
          <div>
            <h2 className="text-lg font-semibold text-[var(--text-primary)]">
              {t.marketplace.title}
            </h2>
            <p className="text-xs text-[var(--text-secondary)]">{t.marketplace.subtitle}</p>
          </div>
          <button
            type="button"
            onClick={() => setOpen(false)}
            aria-label={t.common.close}
            className="rounded-xl p-1.5 text-[var(--text-muted)] hover:bg-[var(--bg-subtle)]"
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
            <div className="relative min-w-0 basis-full sm:min-w-52 sm:flex-1 sm:max-w-xs">
              <Search className="pointer-events-none absolute top-1/2 left-3 h-3.5 w-3.5 -translate-y-1/2 text-[var(--text-muted)]" />
              <input
                type="text"
                value={query}
                onChange={(e) => setQuery(e.target.value)}
                placeholder={t.marketplace.searchPlaceholder}
                className="w-full rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-canvas)] py-1.5 pr-3 pl-8 text-xs text-[var(--text-primary)] outline-none focus:border-amber-500"
              />
            </div>
          )}
        </div>

        {/* Body */}
        <div className="sheet-body flex-1 overflow-y-auto p-4 sm:p-6">
          {unavailable && <button type="button" role="alert" onClick={() => void refresh()} className="mb-3 text-sm text-orange-500">{t.common.unknownError} · {t.common.retry}</button>}
          {tab === 'discover' && !unavailable && !filteredPresets.length && <p>{t.common.empty}</p>}
          {tab === 'discover' && (
            <div className="grid gap-3.5 sm:grid-cols-2">
              {filteredPresets.map((preset) => {
                const isTool = preset.kind === 'TOOL_PACK';
                const busy = busyId === preset.id;
                return (
                  <div
                    key={preset.id}
                    className="flex flex-col justify-between gap-3 rounded-2xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] p-4 transition-colors hover:border-[var(--border-strong)] dark:bg-[#1F1F1F]"
                  >
                    <div className="space-y-2">
                      <div className="flex items-start justify-between gap-2">
                        <div className="flex items-center gap-2.5">
                          <div className="flex h-9 w-9 shrink-0 items-center justify-center rounded-xl bg-amber-500/15 text-amber-600 dark:text-amber-400">
                            {isTool ? <Puzzle className="h-4.5 w-4.5" /> : <Sparkles className="h-4.5 w-4.5" />}
                          </div>
                          <div>
                            <div className="text-sm font-semibold text-[var(--text-primary)]">
                              {preset.display_name || preset.name}
                            </div>
                            <div className="flex items-center gap-1.5 text-[10px] text-[var(--text-muted)]">
                              <span>{isTool ? t.marketplace.kindTool : t.marketplace.kindSkill}</span>
                              {preset.builtin && (
                                <span className="rounded bg-[var(--bg-subtle)] px-1.5 py-0.5">
                                  {t.marketplace.builtinBadge}
                                </span>
                              )}
                            </div>
                          </div>
                        </div>
                        {preset.installed && renderSyncPill(preset.id, preset.sync_status)}
                      </div>
                      {preset.description && (
                        <p className="line-clamp-3 text-xs leading-relaxed text-[var(--text-secondary)]">
                          {preset.description}
                        </p>
                      )}
                    </div>

                    <div className="flex items-center justify-between pt-1">
                      <span className="text-[11px] text-[var(--text-muted)]">
                        {preset.version || ''}
                      </span>
                      {preset.installed ? (
                        <button
                          type="button"
                          disabled={busy}
                          onClick={() => handleUninstall(preset.id)}
                          className="inline-flex items-center gap-1 rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-3 py-1.5 text-xs font-medium text-[var(--text-secondary)] transition hover:border-rose-300 hover:text-rose-600 disabled:opacity-50"
                        >
                          {busy ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Trash2 className="h-3.5 w-3.5" />}
                          {busy ? t.marketplace.uninstalling : t.marketplace.uninstall}
                        </button>
                      ) : (
                        <button
                          type="button"
                          disabled={busy}
                          onClick={() => handleInstall(preset.id)}
                          className="inline-flex items-center gap-1 rounded-xl bg-[var(--accent)] px-3.5 py-1.5 text-xs font-medium text-[var(--accent-fg)] transition hover:opacity-90 disabled:opacity-50"
                        >
                          {busy ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Download className="h-3.5 w-3.5" />}
                          {busy ? t.marketplace.installing : t.marketplace.install}
                        </button>
                      )}
                    </div>
                  </div>
                );
              })}
            </div>
          )}

          {tab === 'installed' && (
            <div className="space-y-2.5">
              {packages.length === 0 ? (
                <p className="py-12 text-center text-xs text-[var(--text-muted)]">
                  {t.marketplace.emptyInstalled}
                </p>
              ) : (
                packages.map((pkg) => {
                  const busy = busyId === pkg.package_id;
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
                      <button
                        type="button"
                        disabled={busy}
                        onClick={() => handleUninstall(pkg.package_id)}
                        className="inline-flex shrink-0 items-center gap-1 rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-3 py-1.5 text-xs text-[var(--text-secondary)] transition hover:text-rose-500 disabled:opacity-50"
                      >
                        {busy ? <Loader2 className="h-3.5 w-3.5 animate-spin" /> : <Trash2 className="h-3.5 w-3.5" />}
                        {t.marketplace.uninstall}
                      </button>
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

              <input
                type="text"
                value={displayName}
                onChange={(e) => setDisplayName(e.target.value)}
                placeholder={t.marketplace.displayNamePlaceholder}
                className="w-full rounded-2xl border border-[var(--border-hairline)] bg-[var(--bg-canvas)] px-3.5 py-2.5 text-xs text-[var(--text-primary)] outline-none focus:border-amber-500"
              />

              <button
                type="button"
                disabled={uploading || !selectedFile}
                onClick={handleUpload}
                className="flex w-full items-center justify-center gap-2 rounded-2xl bg-[var(--accent)] py-2.5 text-xs font-semibold text-[var(--accent-fg)] transition hover:opacity-90 disabled:opacity-40"
              >
                {uploading && <Loader2 className="h-4 w-4 animate-spin" />}
                <span>{uploading ? t.marketplace.uploading : t.marketplace.uploadButton}</span>
              </button>
            </div>
          )}
        </div>
      </div>
    </div>
  );
}
