import { useState } from 'react';
import { ChunkedMarkdown } from './ChunkedMarkdown';

function temperature(value: unknown, unit: string) {
  if (typeof value !== 'string' && typeof value !== 'number') return;
  const match = String(value).trim().match(/^(-?\d{1,3}(?:\.\d+)?)\s*°?\s*([CF]|℃|℉)?$/i);
  if (match) return `${match[1]}°${(match[2] || unit).replace('℃', 'C').replace('℉', 'F').toUpperCase()}`;
}

export function weatherSummary(text: string) {
  const block = text.match(/```(?:weather|json)\s*([\s\S]*?)```/i);
  const source = block?.[1] ?? text.trim();
  let fields: Record<string, unknown>;
  if (source.startsWith('{')) {
    try {
      const data = JSON.parse(source);
      fields = data.weather ?? data;
    } catch { return; }
  } else {
    if (!/最高|\bhigh\b/i.test(source)) return;
    fields = Object.fromEntries(source.replaceAll('**', '').split(/[\n，,；;|]/).map(line => {
      const [, key, value] = line.trim().match(/^(?:[-*] )?([^:：]+)[:：]\s*(.+)$/) ?? [];
      return [key?.trim().toLowerCase(), value?.trim()];
    }));
  }
  const location = fields.location ?? fields.city ?? fields.地点 ?? fields.城市;
  const condition = fields.condition ?? fields.天气;
  const advisory = fields.advisory ?? fields.建议 ?? fields.提示 ?? '';
  const unit = fields.unit === 'F' || fields.unit === '°F' ? 'F' : '';
  const current = temperature(fields.current ?? fields.temperature ?? fields.temp ?? fields.当前温度 ?? fields.气温, unit);
  if (!current || typeof location !== 'string' || !location.trim() || typeof condition !== 'string' || !condition.trim() || typeof advisory !== 'string') return;
  const high = temperature(fields.high ?? fields.最高 ?? fields.最高温度, current.split('°')[1]);
  const low = temperature(fields.low ?? fields.最低 ?? fields.最低温度, current.split('°')[1]);
  if (high && low) return { location, condition, advisory, current, high, low, summary: block ? text.replace(block[0], '').trim() : '' };
}

export function AssistantContent({ content, streaming, zh }: { content: string; streaming: boolean; zh: boolean }) {
  const [full, setFull] = useState(false);
  const weather = !streaming && weatherSummary(content);
  if (!weather) return <ChunkedMarkdown content={content} streaming={streaming} />;
  return <>
    <section className="my-1 min-w-[min(15rem,50vw)] rounded-2xl bg-gradient-to-br from-slate-700 to-slate-950 p-4 text-white">
      <h3 className="font-medium">{weather.location}</h3>
      <div className="my-2 flex flex-wrap items-center justify-between gap-3">
        <span className="text-4xl font-light tabular-nums">{weather.current}</span>
        <div>{weather.condition}<p className="text-xs text-slate-200">{zh ? '最高' : 'High'} {weather.high} · {zh ? '最低' : 'Low'} {weather.low}</p></div>
      </div>
      {weather.advisory && <p className="border-t border-white/15 pt-2 text-sm">{weather.advisory}</p>}
    </section>
    {(full || weather.summary) && <ChunkedMarkdown content={full ? content : weather.summary} streaming={false} />}
    <button className="text-xs text-[var(--text-secondary)] hover:underline" aria-expanded={full} onClick={() => setFull(!full)}>
      {full ? (zh ? '收起原文' : 'Hide original') : (zh ? '查看原文' : 'Show original')}
    </button>
  </>;
}
