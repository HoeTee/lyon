import { SheetHeader } from './SheetHeader';
import { useState } from 'react';
import {
  Check,
  Sparkles,
  CalendarCheck,
  Search,
  PenTool,
  Code2,
  BarChart3,
  Loader2,
} from 'lucide-react';
import { api } from '../api/client';
import { useAppStore } from '../state/store';
import { formatMsg, getMessages } from '../i18n';

type TemplateKey = 'daily' | 'research' | 'writing' | 'coding' | 'data';

const TEMPLATE_META: Array<{
  key: TemplateKey;
  icon: typeof CalendarCheck;
  recommendedPresets: string[];
}> = [
  { key: 'daily', icon: CalendarCheck, recommendedPresets: [] },
  { key: 'research', icon: Search, recommendedPresets: ['browser'] },
  { key: 'writing', icon: PenTool, recommendedPresets: [] },
  { key: 'coding', icon: Code2, recommendedPresets: ['shipwright'] },
  { key: 'data', icon: BarChart3, recommendedPresets: ['browser'] },
];

export function OnboardingModal({ onCompleted }: { onCompleted: () => void }) {
  const [selected, setSelected] = useState<TemplateKey[]>(['daily']);
  const [busy, setBusy] = useState(false);
  const session = useAppStore((s) => s.session);
  const presets = useAppStore((s) => s.presets);
  const dismissOnboarding = useAppStore((s) => s.dismissOnboarding);
  const setWorkspaces = useAppStore((s) => s.setWorkspaces);
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);

  const toggle = (key: TemplateKey) => {
    setSelected((prev) => {
      if (prev.includes(key)) {
        return prev.length > 1 ? prev.filter((k) => k !== key) : prev;
      }
      if (prev.length >= 3) return prev;
      return [...prev, key];
    });
  };

  const handleStart = async () => {
    setBusy(true);
    try {
      // 1. Silently wake cloud computer in background / best-effort
      void api
        .wakeCloudComputer(session?.session_id)
        .then(() => api.listWorkspaces().then(list => { if (session === useAppStore.getState().session) setWorkspaces(list); }))
        .catch(() => {});

      // 2. Install recommended presets that exist and are not yet installed
      const wantPresets = new Set<string>();
      for (const key of selected) {
        const meta = TEMPLATE_META.find((m) => m.key === key);
        meta?.recommendedPresets.forEach((p) => wantPresets.add(p));
      }
      const installJobs = Array.from(wantPresets)
        .filter((pid) => presets.some((pr) => pr.id === pid && !pr.installed))
        .map((pid) => api.installMarketPreset(pid).catch(() => {}));

      // 3. Save user role preference memory
      const titles = selected.map((k) => t.onboarding.templates[k].title);
      const memJob = api
        .createMemory({
          key: locale === 'zh-CN' ? '常用工作场景' : 'Focus areas',
          content: titles.join('、'),
          scope: 'USER',
        })
        .catch(() => {});

      await Promise.allSettled([...installJobs, memJob]);

      // Build 3 starter cards from selected templates
      const starters: string[] = [];
      for (const k of selected) {
        const list = t.onboarding.templates[k].starters;
        if (list[0]) starters.push(list[0]);
      }
      for (const k of selected) {
        for (const s of t.onboarding.templates[k].starters) {
          if (starters.length >= 3) break;
          if (!starters.includes(s)) starters.push(s);
        }
      }

      if (session !== useAppStore.getState().session) return;
      dismissOnboarding(starters.slice(0, 3));
      onCompleted();
    } finally {
      setBusy(false);
    }
  };

  return (
    <div className="fixed inset-0 z-50 flex items-center justify-center bg-black/45 p-4 backdrop-blur-xs">
      <div role="dialog" aria-modal="true" aria-label={t.onboarding.title} className="secondary-sheet flex max-h-[90dvh] w-full max-w-2xl flex-col overflow-hidden rounded-3xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] shadow-2xl">
        <SheetHeader title={t.onboarding.title} back={() => dismissOnboarding()} disabled={busy} />
        <div className="sheet-body overflow-y-auto p-5 sm:p-8">
        <div className="flex items-start justify-between gap-4">
          <div className="space-y-1.5">
            <div className="inline-flex items-center gap-1.5 rounded-full bg-amber-500/15 px-3 py-1 text-xs font-medium text-amber-600 dark:text-amber-400">
              <Sparkles className="h-3.5 w-3.5" />
              <span>{t.brand.name}</span>
            </div>
            <h2 className="hidden sm:block text-xl font-semibold tracking-tight text-[var(--text-primary)]">
              {t.onboarding.title}
            </h2>
            <p className="text-xs leading-relaxed text-[var(--text-secondary)]">
              {t.onboarding.subtitle}
            </p>
          </div>
          <button
            type="button"
            disabled={busy} onClick={() => dismissOnboarding()}
            className="shrink-0 rounded-xl px-2.5 py-1 text-xs text-[var(--text-muted)] hover:bg-[var(--bg-subtle)]"
          >
            {t.onboarding.skip}
          </button>
        </div>

        <div className="mt-6 grid gap-3 sm:grid-cols-2">
          {TEMPLATE_META.map(({ key, icon: Icon }) => {
            const tpl = t.onboarding.templates[key];
            const active = selected.includes(key);
            return (
              <button
                key={key}
                type="button"
                aria-pressed={active} disabled={busy} onClick={() => toggle(key)}
                className={`flex items-start gap-3 rounded-2xl border p-4 text-left transition ${
                  active
                    ? 'border-amber-500 bg-amber-50/70 shadow-xs dark:bg-amber-500/10'
                    : 'border-[var(--border-hairline)] bg-[var(--bg-canvas)] hover:border-zinc-300 dark:hover:border-zinc-700'
                }`}
              >
                <div
                  className={`mt-0.5 flex h-9 w-9 shrink-0 items-center justify-center rounded-xl ${
                    active
                      ? 'bg-amber-500 text-white'
                      : 'bg-[var(--bg-subtle)] text-[var(--text-secondary)]'
                  }`}
                >
                  <Icon className="h-4.5 w-4.5" />
                </div>
                <div className="min-w-0 flex-1">
                  <div className="flex items-center justify-between gap-2">
                    <span className="text-sm font-semibold text-[var(--text-primary)]">
                      {tpl.title}
                    </span>
                    {active && (
                      <span className="flex h-5 w-5 items-center justify-center rounded-full bg-amber-500 text-white">
                        <Check className="h-3 w-3" />
                      </span>
                    )}
                  </div>
                  <p className="mt-1 text-xs leading-relaxed text-[var(--text-secondary)]">
                    {tpl.desc}
                  </p>
                </div>
              </button>
            );
          })}
        </div>

        </div>
        <div className="sheet-footer sticky bottom-0 flex shrink-0 items-center justify-between gap-4 border-t border-[var(--border-hairline)] p-4 sm:px-8">
          <span className="text-xs text-[var(--text-muted)]">
            {formatMsg(t.onboarding.selectedCount, { count: selected.length })}
          </span>
          <button
            type="button"
            disabled={busy || selected.length === 0}
            onClick={handleStart}
            className="inline-flex shrink-0 items-center gap-2 rounded-2xl bg-[var(--accent)] px-5 py-2.5 text-xs font-semibold text-[var(--accent-fg)] shadow-xs transition hover:opacity-90 disabled:opacity-50"
          >
            {busy && <Loader2 className="h-4 w-4 animate-spin" />}
            <span>{busy ? t.onboarding.settingUp : t.onboarding.startButton}</span>
          </button>
        </div>
      </div>
    </div>
  );
}
