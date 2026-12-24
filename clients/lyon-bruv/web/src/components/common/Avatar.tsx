import { Sparkles } from 'lucide-react';
import type { Bot } from '../../api/types';

const SUBTLE_TONES = [
  'bg-zinc-800 text-zinc-100 dark:bg-zinc-200 dark:text-zinc-900',
  'bg-[#1680f3]/15 text-[#1680f3] dark:bg-[#71aeff]/15 dark:text-[#71aeff]',
  'bg-emerald-500/15 text-emerald-600 dark:text-emerald-400',
  'bg-violet-500/15 text-violet-600 dark:text-violet-400',
  'bg-amber-500/15 text-amber-600 dark:text-amber-400',
  'bg-rose-500/15 text-rose-600 dark:text-rose-400',
];

function hashIndex(seed: string): number {
  let h = 0;
  for (let i = 0; i < seed.length; i++) {
    h = (h * 31 + seed.charCodeAt(i)) >>> 0;
  }
  return h % SUBTLE_TONES.length;
}

export function botDisplayName(bot: Pick<Bot, 'is_primary' | 'slug' | 'profile_json'>): string {
  if (bot.is_primary) return 'Lyon';
  const custom = bot.profile_json?.display_name;
  if (typeof custom === 'string' && custom.trim()) return custom.trim();
  return bot.slug;
}

export function AssistantAvatar({
  bot,
  size = 'md',
}: {
  bot: Pick<Bot, 'is_primary' | 'slug' | 'profile_json'>;
  size?: 'sm' | 'md' | 'lg';
}) {
  const dims =
    size === 'sm'
      ? 'h-6 w-6 text-[11px] rounded-lg'
      : size === 'lg'
        ? 'h-10 w-10 text-sm rounded-2xl'
        : 'h-7 w-7 text-xs rounded-lg';

  if (bot.is_primary) {
    return (
      <div
        className={`relative flex shrink-0 items-center justify-center border border-[var(--border-hairline)] bg-[var(--accent)] text-[var(--accent-fg)] ${dims}`}
      >
        <Sparkles className={size === 'sm' ? 'h-3 w-3' : size === 'lg' ? 'h-4.5 w-4.5' : 'h-3.5 w-3.5'} />
      </div>
    );
  }

  const label = botDisplayName(bot);
  const initial = (label.trim()[0] || 'A').toUpperCase();
  const tone = SUBTLE_TONES[hashIndex(bot.slug || label)];

  return (
    <div
      className={`flex shrink-0 items-center justify-center border border-[var(--border-hairline)] font-semibold ${tone} ${dims}`}
    >
      {initial}
    </div>
  );
}
