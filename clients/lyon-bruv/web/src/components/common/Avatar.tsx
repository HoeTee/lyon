import type { Bot } from '../../api/types';
import { botAppearance } from '../../utils/botAppearance';

const sizes = { mention: 15, xs: 20, sm: 24, md: 38, lg: 58, xl: 64, preview: 72 };
const silhouettes = {
  circle: <circle cx="32" cy="32" r="30" />,
  'hex-flower': <path d="M21 12C22 -2 42 -2 43 12C56 6 66 23 54 32C66 41 56 58 43 52C42 66 22 66 21 52C8 58 -2 41 10 32C-2 23 8 6 21 12Z" />,
  'six-star': <path d="M27 5Q32 -4 37 5L42 14L53 13Q64 12 58 23L52 32L58 41Q64 52 53 51L42 50L37 59Q32 68 27 59L22 50L11 51Q0 52 6 41L12 32L6 23Q0 12 11 13L22 14Z" />,
  diamond: <rect x="9" y="9" width="46" height="46" rx="9" transform="rotate(45 32 32)" />,
  shield: <path d="M5 14Q5 9 10 8L29 2Q32 1 35 2L54 8Q59 9 59 14V28Q59 50 32 63Q5 50 5 28Z" />,
  cloud: <path d="M16 54A15 15 0 0 1 13 24A19 19 0 0 1 51 24A15 15 0 0 1 48 54Z" />,
  pentagon: <path d="M27 4Q32 0 37 4L59 20Q63 23 61 28L53 55Q52 60 46 60H18Q12 60 11 55L3 28Q1 23 5 20Z" />,
  capsule: <rect y="11" width="64" height="42" rx="21" />,
  'tilted-oval': <rect y="9" width="64" height="46" rx="23" />,
  hexagon: <path d="M22 3Q26 1 30 3L51 13Q55 15 56 19L61 40Q62 45 58 48L42 60Q38 63 33 61L12 51Q8 49 7 45L3 24Q2 20 6 17Z" />,
  squircle: <rect x="6" y="6" width="52" height="52" rx="11" />,
  'quad-clover': <path d="M32 9C49 -3 68 16 56 32C68 49 49 67 32 55C15 67 -4 48 8 32C-4 15 15 -3 32 9Z" />,
  blob: <path d="M8 19C15 -3 31 1 44 9S67 35 58 48S27 66 13 56S3 34 8 19Z" />,
};

export function botDisplayName(bot: Pick<Bot, 'is_primary' | 'slug' | 'profile_json'>): string {
  const custom = bot.profile_json?.display_name;
  if (typeof custom === 'string' && custom.trim()) return custom.trim();
  if (bot.is_primary) return 'Lyon';
  return /^-*$/.test(bot.slug.trim()) ? 'Assistant' : bot.slug;
}

export function AssistantAvatar({ bot, size = 'md', working = false, switchKey }: {
  bot: Pick<Bot, 'is_primary' | 'slug' | 'profile_json'> & Partial<Pick<Bot, 'bot_id'>>;
  size?: keyof typeof sizes;
  working?: boolean;
  switchKey?: string;
}) {
  const { avatarFill, shape, tiltDeg } = botAppearance(bot);
  return (
    <svg key={switchKey} aria-hidden="true" viewBox="0 0 64 64" width={sizes[size]} height={sizes[size]}
      className={`shrink-0 ${working ? 'bot-working' : ''} ${switchKey ? 'bot-switch' : ''}`} fill={avatarFill}>
      <g transform={`rotate(${tiltDeg} 32 32)`}>
        {silhouettes[shape]}
        <g fill="#090909">
          <g className="bot-eyes">
            <rect x="19" y="24" width="7" height="16" rx="3.5" />
            <rect x="37" y="24" width="7" height="16" rx="3.5" />
          </g>
        </g>
      </g>
    </svg>
  );
}
