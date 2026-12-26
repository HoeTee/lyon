import { useEffect, useMemo, useRef, useState } from 'react';
import { Check, ChevronDown, Download, Search, X } from 'lucide-react';
import { toast } from 'sonner';
import { api } from '../../api/client';
import { uuidv7 } from '../../api/uuidv7';
import { useAppStore } from '../../state/store';
import { filterZones } from './settingsHelpers';
import { usePreferences } from './Preferences';

const fallback = [
  'America/Los_Angeles',
  'America/Denver',
  'America/Chicago',
  'America/New_York',
  'America/Sao_Paulo',
  'Europe/London',
  'Europe/Paris',
  'Africa/Cairo',
  'Asia/Dubai',
  'Asia/Kolkata',
  'Asia/Bangkok',
  'Asia/Shanghai',
  'Asia/Singapore',
  'Asia/Tokyo',
  'Australia/Sydney',
  'Pacific/Auckland',
];
const prompt = `Export all of my stored memories and any context you've learned about me from past conversations. Preserve my words verbatim where possible, especially for instructions and preferences.

Group the results by preferences, personal context, ongoing projects and instructions. Leave out credentials and omit anything you are unsure about.`;

function zoneOffset(timeZone: string) {
  const offset = new Intl.DateTimeFormat('en-US', { timeZone, timeZoneName: 'longOffset' })
    .formatToParts()
    .find((p) => p.type === 'timeZoneName')?.value;
  return offset === 'GMT' ? 'GMT+00:00' : offset;
}

function ZonePicker({ zh }: { zh: boolean }) {
  const { timezone, saving, save } = usePreferences();
  const [open, setOpen] = useState(false);
  const [query, setQuery] = useState('');
  const local = Intl.DateTimeFormat().resolvedOptions().timeZone || 'UTC';
  const auto = `${zh ? '自动检测' : 'Auto-detect'} (${local})`;
  const zones = useMemo(() => {
    if (!open) return [];
    const ids = new Set(['UTC', local, ...(Intl.supportedValuesOf?.('timeZone') ?? fallback)]);
    return ['auto', ...ids].map((id) => ({ id, offset: zoneOffset(id === 'auto' ? local : id) }));
  }, [local, open]);
  const matching = new Set(
    filterZones(
      zones.map((z) => (z.id === 'auto' ? auto : z.id)),
      query,
    ),
  );
  return (
    <div
      className="settings-line relative"
      onBlur={(e) => {
        if (!e.currentTarget.contains(e.relatedTarget)) setOpen(false);
      }}
      onKeyDown={(e) => {
        if (e.key === 'Escape') setOpen(false);
      }}
    >
      <span>{zh ? '时区' : 'Time zone'}</span>
      <button
        className="flex min-w-0 items-center gap-1"
        style={{ maxWidth: '72%' }}
        disabled={saving}
        aria-expanded={open}
        onClick={() => {
          setQuery('');
          setOpen(!open);
        }}
      >
        <span className="truncate">{timezone === 'auto' ? auto : timezone}</span>
        <ChevronDown size={14} className="shrink-0" />
      </button>
      {open && (
        <div
          data-popover
          className="absolute top-full right-2 z-10 w-[calc(100%-1rem)] max-w-[450px] rounded-2xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] shadow-xl"
        >
          <div className="flex items-center gap-2 p-2">
            <Search size={16} />
            <input
              type="search"
              autoFocus
              className="flex-1"
              placeholder={zh ? '搜索时区' : 'Search timezone'}
              value={query}
              onChange={(e) => setQuery(e.target.value)}
            />
            <button aria-label={zh ? '关闭' : 'Close'} onClick={() => setOpen(false)}>
              <X size={14} />
            </button>
          </div>
          <div className="max-h-[min(370px,44dvh)] overflow-y-auto overscroll-contain p-1">
            {!matching.size && <p className="p-3">{zh ? '未找到时区' : 'No matching time zones'}</p>}
            {zones.map(({ id, offset }) => {
              const label = id === 'auto' ? auto : id;
              return (
                matching.has(label) && (
                  <button
                    key={id}
                    className="flex w-full items-center gap-2 bg-transparent! text-left hover:bg-black/10!"
                    onClick={() => {
                      setOpen(false);
                      void save({ timezone: id });
                    }}
                  >
                    <Check size={14} className={timezone === id ? 'shrink-0' : 'invisible shrink-0'} />
                    <span className="shrink-0 tabular-nums text-[var(--text-muted)]">{offset}</span>
                    {label}
                  </button>
                )
              );
            })}
          </div>
        </div>
      )}
    </div>
  );
}

function ImportMemory({ zh, close }: { zh: boolean; close: () => void }) {
  const dialog = useRef<HTMLDialogElement>(null);
  const [text, setText] = useState('');
  const [busy, setBusy] = useState(false);
  const [failed, setFailed] = useState(false);
  useEffect(() => {
    const el = dialog.current!;
    el.showModal();
    return () => el.close();
  }, []);
  async function submit() {
    setBusy(true);
    try {
      const owner = useAppStore.getState().sessionEpoch;
      const memory = await api.createMemory({
        scope: 'USER',
        key: `import-${Date.now()}-${uuidv7()}`,
        content: text.trim(),
      });
      if (useAppStore.getState().sessionEpoch !== owner) return;
      useAppStore.setState((s) => ({
        memories: [memory, ...s.memories.filter((m) => m.memory_id !== memory.memory_id)],
      }));
      toast.success(zh ? '已添加记忆' : 'Memory added');
      close();
    } catch {
      setFailed(true);
      setBusy(false);
    }
  }
  const cancel = zh ? '取消' : 'Cancel';
  return (
    <dialog
      ref={dialog}
      data-popover
      aria-labelledby="import-title"
      onCancel={(e) => {
        e.preventDefault();
        if (!busy) close();
      }}
      className="m-auto max-h-[90dvh] w-[min(530px,92vw)] space-y-5 overflow-auto rounded-2xl bg-[var(--bg-surface)] p-5 text-[var(--text-primary)] backdrop:bg-black/70"
    >
      <h3 id="import-title" className="flex items-center gap-2 font-medium">
        <Download size={16} />
        {zh ? '导入记忆到 Lyon' : 'Import memory to Lyon'}
        <button className="ml-auto" disabled={busy} aria-label={cancel} onClick={close}>
          <X size={16} />
        </button>
      </h3>
      <div>
        1 · {zh ? '复制提示词，发送给其他 AI 助手' : 'Copy this prompt into a chat with your other AI assistant'}
        <textarea
          className="mt-2 block w-full rounded-lg border border-[var(--border-hairline)] p-2 text-[var(--text-secondary)]"
          readOnly
          rows={5}
          value={prompt}
        />
        <button
          className="mt-1 ml-auto block"
          onClick={async () => {
            try {
              await navigator.clipboard.writeText(prompt);
              toast.success(zh ? '已复制' : 'Copied');
            } catch {
              toast.error(zh ? '请手动复制' : 'Select the prompt and copy it manually.');
            }
          }}
        >
          {zh ? '复制' : 'Copy'}
        </button>
      </div>
      <label className="block">
        2 · {zh ? '粘贴结果以添加到 Lyon 记忆' : 'Paste the results below to add them to Lyon’s memory'}
        <textarea
          className="mt-2 block w-full rounded-lg border border-[var(--border-strong)] p-2"
          rows={5}
          disabled={busy}
          value={text}
          onChange={(e) => setText(e.target.value)}
          placeholder={zh ? '在此粘贴记忆详情' : 'Paste your memory details here'}
        />
      </label>
      {failed && <p role="alert">{zh ? '导入失败' : 'Could not import memory.'}</p>}
      <div className="flex justify-end gap-2">
        <button disabled={busy} onClick={close}>
          {cancel}
        </button>
        <button
          className="bg-[var(--accent)]! text-[var(--accent-fg)]"
          disabled={busy || !text.trim()}
          onClick={submit}
        >
          {zh ? '添加到记忆' : 'Add to memory'}
        </button>
      </div>
    </dialog>
  );
}

export function BotSettings({ zh }: { zh: boolean }) {
  const [importing, setImporting] = useState(false);
  const loaded = useAppStore((s) => s.workspacesLoaded);
  const clouds = useAppStore((s) => s.workspaces).filter(
    (w) => w.execution_kind === 'CLOUD' && w.status !== 'DELETED',
  );
  const status: Record<string, string> = {
    RUNNING: zh ? '运行中' : 'Running',
    AWAKE: zh ? '运行中' : 'Running',
    SLEEPING: zh ? '休眠中' : 'Sleeping',
  };
  return (
    <>
      <h3 className="settings-heading">{zh ? '个性化' : 'Personalization'}</h3>
      <div className="settings-card">
        <ZonePicker zh={zh} />
        <div className="settings-line">
          <div>
            {zh ? '导入记忆' : 'Import memory'}
            <p className="text-xs text-[var(--text-muted)]">
              {zh
                ? '从其他 AI 助手迁移偏好和上下文'
                : 'Transfer your preferences and context from another AI assistant'}
            </p>
          </div>
          <button className="shrink-0" onClick={() => setImporting(true)}>
            {zh ? '开始导入' : 'Start import'}
          </button>
        </div>
      </div>
      <h3 className="settings-heading">{zh ? '云电脑' : 'Cloud computer'}</h3>
      <div className="settings-card">
        {!loaded ? (
          <p className="p-4" role="alert">
            {zh ? '无法获取电脑状态' : 'Computer status unavailable.'}
          </p>
        ) : clouds.length ? (
          clouds.map((w) => (
            <div key={w.workspace_id} className="settings-line">
              {w.workspace_id}
              <span className="shrink-0 rounded-full bg-blue-500/10 px-3 py-1 text-xs text-blue-500">
                {status[w.status] || w.status}
              </span>
            </div>
          ))
        ) : (
          <div className="settings-line">
            <span className="rounded-full bg-black/10 px-3 py-1">{zh ? '未配置' : 'Not provisioned'}</span>
          </div>
        )}
      </div>
      {importing && <ImportMemory zh={zh} close={() => setImporting(false)} />}
    </>
  );
}
