import type { Bot } from '../../api/types';

const AVATAR_TONES = [
  'bg-gradient-to-b from-[#2b2b2f] to-[#141416] text-white dark:from-[#f0f0f2] dark:to-[#d4d4d8] dark:text-[#141414]',
  'bg-gradient-to-b from-[#3b82f6] to-[#1d4ed8] text-white',
  'bg-gradient-to-b from-[#10b981] to-[#047857] text-white',
  'bg-gradient-to-b from-[#8b5cf6] to-[#6d28d9] text-white',
  'bg-gradient-to-b from-[#f59e0b] to-[#d97706] text-white',
  'bg-gradient-to-b from-[#f43f5e] to-[#be123c] text-white',
];

function hashIndex(seed: string): number {
  let h = 0;
  for (let i = 0; i < seed.length; i++) {
    h = (h * 31 + seed.charCodeAt(i)) >>> 0;
  }
  return 1 + (h % (AVATAR_TONES.length - 1));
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
  size?: 'xs' | 'sm' | 'md' | 'lg';
}) {
  const dims =
    size === 'xs'
      ? 'h-5 w-5 text-[10px]'
      : size === 'sm'
        ? 'h-6 w-6 text-[11px]'
        : size === 'lg'
          ? 'h-11 w-11 text-base'
          : 'h-8 w-8 text-xs';

  if (bot.is_primary) {
    return (
      <div
        className={`relative flex shrink-0 items-center justify-center rounded-full shadow-2xs ${AVATAR_TONES[0]} ${dims}`}
      >
        <svg
          viewBox="0 0 24 24"
          fill="currentColor"
          className={
            size === 'xs'
              ? 'h-2.5 w-2.5'
              : size === 'sm'
                ? 'h-3 w-3'
                : size === 'lg'
                  ? 'h-5 w-5'
                  : 'h-3.5 w-3.5'
          }
          aria-hidden="true"
        >
          <path d="M12 2.5L14.3 9.7L21.5 12L14.3 14.3L12 21.5L9.7 14.3L2.5 12L9.7 9.7L12 2.5Z" />
        </svg>
      </div>
    );
  }

  const label = botDisplayName(bot);
  const initial = (label.trim()[0] || 'A').toUpperCase();
  const tone = AVATAR_TONES[hashIndex(bot.slug || label)];

  return (
    <div
      className={`flex shrink-0 items-center justify-center rounded-full font-semibold tracking-tight shadow-2xs ${tone} ${dims}`}
    >
      {initial}
    </div>
  );
}
