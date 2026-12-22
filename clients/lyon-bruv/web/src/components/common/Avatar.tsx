import { Sparkles } from 'lucide-react';
import type { Bot } from '../../api/types';

const PALETTES = [
  'from-amber-500 to-orange-500 text-white',
  'from-sky-500 to-indigo-500 text-white',
  'from-emerald-500 to-teal-500 text-white',
  'from-rose-500 to-pink-500 text-white',
  'from-violet-500 to-purple-600 text-white',
  'from-cyan-500 to-blue-600 text-white',
];

function hashIndex(seed: string): number {
  let h = 0;
  for (let i = 0; i < seed.length; i++) {
    h = (h * 31 + seed.charCodeAt(i)) >>> 0;
  }
  return h % PALETTES.length;
}

export function botDisplayName(bot: Pick<Bot, 'is_primary' | 'slug' | 'profile_json'>): string {
  if (bot.is_primary) return 'Lyon Bruv';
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
    size === 'sm' ? 'h-7 w-7 text-xs' : size === 'lg' ? 'h-11 w-11 text-base' : 'h-9 w-9 text-sm';

  if (bot.is_primary) {
    return (
      <div
        className={`relative flex shrink-0 items-center justify-center rounded-xl bg-zinc-900 text-amber-400 shadow-xs dark:bg-zinc-100 dark:text-amber-600 ${dims}`}
      >
        <Sparkles className={size === 'sm' ? 'h-3.5 w-3.5' : size === 'lg' ? 'h-5 w-5' : 'h-4 w-4'} />
      </div>
    );
  }

  const label = botDisplayName(bot);
  const initial = (label.trim()[0] || 'A').toUpperCase();
  const gradient = PALETTES[hashIndex(bot.slug || label)];

  return (
    <div
      className={`flex shrink-0 items-center justify-center rounded-xl bg-gradient-to-br font-semibold shadow-xs ${gradient} ${dims}`}
    >
      {initial}
    </div>
  );
}
