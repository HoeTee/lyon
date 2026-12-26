import { useEffect, useState } from 'react';
import { api } from '../../api/client';
import type { AccountUsage } from '../../api/types';
import { usageShares } from './settingsHelpers';

const colors = ['#5386f5', '#eaa13c', '#5eb9a1'];
const sources = ['you', 'routines', 'bot'] as const;

export function UsageSettings({ zh }: { zh: boolean }) {
  const [usage, setUsage] = useState<AccountUsage | null>();
  const [byBot, setByBot] = useState(false);
  useEffect(() => {
    let active = true;
    void api
      .getAccountUsage(7)
      .then((data) => {
        if (active) setUsage(data);
      })
      .catch(() => {
        if (active) setUsage(null);
      });
    return () => {
      active = false;
    };
  }, []);
  if (usage === undefined) return <p role="status">{zh ? '加载中…' : 'Loading…'}</p>;
  if (!usage) return <p role="alert">{zh ? '无法加载用量' : 'Could not load usage'}</p>;
  const labels = zh ? ['你', '例行任务', '助手'] : ['You', 'Routines', 'Bot'];
  const groups = usageShares(byBot ? usage.by_bot : usage.by_source, usage.total_tokens).map((g, i) => {
    const index = g.source ? sources.indexOf(g.source) : i;
    return {
      ...g,
      color: colors[index] ?? `hsl(${index * 137} 62% 62%)`,
      label: g.source ? labels[index] : g.display_name || g.bot_id || (zh ? '未归属' : 'Unassigned'),
    };
  });
  const peak = Math.max(...usage.daily.map((d) => d.total_tokens), 1);
  const compact = new Intl.NumberFormat(zh ? 'zh-CN' : 'en-US', { notation: 'compact', maximumFractionDigits: 1 });
  return (
    <section className="settings-card space-y-4 divide-y-0 p-4 tabular-nums">
      <div className="flex flex-wrap items-start justify-between gap-2">
        <div>
          <strong className="text-2xl">{usage.total_tokens.toLocaleString()}</strong> tokens
          <p className="text-xs text-[var(--text-muted)]">
            {usage.window_start} – {usage.window_end} UTC
          </p>
        </div>
        <div className="rounded-full bg-black/5 dark:bg-white/5">
          <button aria-pressed={!byBot} onClick={() => setByBot(false)}>
            {zh ? '按来源' : 'By source'}
          </button>
          <button aria-pressed={byBot} onClick={() => setByBot(true)}>
            {zh ? '按助手' : 'By Bot'}
          </button>
        </div>
      </div>
      <p className="text-[var(--text-muted)]">
        {usage.input_tokens.toLocaleString()} {zh ? '输入' : 'input'} · {usage.output_tokens.toLocaleString()}{' '}
        {zh ? '输出' : 'output'} · {usage.turns.toLocaleString()} {zh ? '轮' : 'turns'}
      </p>
      {!groups.length ? (
        <p>{zh ? '此期间暂无用量' : 'No usage in this period.'}</p>
      ) : (
        <>
          <div className="flex h-2 overflow-hidden rounded-full">
            {groups.map((g, i) => (
              <div key={i} style={{ width: `${100 * g.share}%`, background: g.color }} />
            ))}
          </div>
          <div className="grid grid-cols-3 gap-3 text-xs">
            {groups.map((g, i) => (
              <div key={i}>
                <span className="mr-1 inline-block size-2 rounded-full" style={{ background: g.color }} />
                {g.label}
                <div className="mt-1">
                  {g.tokens.toLocaleString()} ·{' '}
                  {g.share.toLocaleString(undefined, { style: 'percent', maximumFractionDigits: 1 })}
                </div>
              </div>
            ))}
          </div>
          <p className="text-xs text-[var(--text-muted)]">
            {zh ? '每日用量（按来源）' : 'Daily tokens by source'}
          </p>
          {byBot && (
            <div className="flex gap-3 text-xs">
              {labels.map((l, i) => (
                <span key={l}>
                  <span style={{ color: colors[i] }}>●</span> {l}
                </span>
              ))}
            </div>
          )}
          <svg
            viewBox="0 0 490 168"
            role="img"
            aria-label={zh ? '每日用量' : 'Daily token usage'}
            className="w-full fill-current text-[13px] text-[var(--text-muted)]"
          >
            {[0, 1, 2, 3].map((n) => (
              <g key={n}>
                <path d={`M50 ${138 - n * 42}h435`} stroke="currentColor" opacity=".18" />
                <text x={45} y={142 - n * 42} textAnchor="end">
                  {compact.format((peak * n) / 3)}
                </text>
              </g>
            ))}
            {usage.daily.map((day, i) => {
              const x = 50 + ((i + 0.5) * 435) / usage.daily.length;
              let y = 138;
              return (
                <g key={day.date}>
                  <title>
                    {day.date}: {day.total_tokens}
                  </title>
                  {sources.map((source, j) => {
                    const height = (126 * day[`${source}_tokens`]) / peak;
                    y -= height;
                    return <rect key={source} x={x - 17} y={y} width={34} height={height} fill={colors[j]} />;
                  })}
                  <text x={x} y={160} textAnchor="middle">
                    {day.date.slice(5)}
                  </text>
                </g>
              );
            })}
          </svg>
        </>
      )}
    </section>
  );
}
