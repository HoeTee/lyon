import type { Bot } from '../../api/types';
import { botAppearance } from '../../utils/botAppearance';

const sizes = { xs: 20, sm: 24, md: 38, lg: 58, xl: 64 };
const silhouettes = {
  capsule: <rect y="11" width="64" height="42" rx="21" />,
  'tilted-oval': <rect y="9" width="64" height="46" rx="23" />,
  hexagon: <path d="M22 3Q26 1 30 3L51 13Q55 15 56 19L61 40Q62 45 58 48L42 60Q38 63 33 61L12 51Q8 49 7 45L3 24Q2 20 6 17Z" />,
  squircle: <rect x="6" y="6" width="52" height="52" rx="11" />,
  clover: <path d="M32 9C49 -3 68 16 56 32C68 49 49 67 32 55C15 67 -4 48 8 32C-4 15 15 -3 32 9Z" />,
  blob: <path d="M8 19C15 -3 31 1 44 9S67 35 58 48S27 66 13 56S3 34 8 19Z" />,
};

export function botDisplayName(bot: Pick<Bot, 'is_primary' | 'slug' | 'profile_json'>): string {
  const custom = bot.profile_json?.display_name;
  if (typeof custom === 'string' && custom.trim()) return custom.trim();
  return bot.is_primary ? 'Lyon' : bot.slug;
}

export function AssistantAvatar({ bot, size = 'md', working = false }: {
  bot: Pick<Bot, 'is_primary' | 'slug' | 'profile_json'> & Partial<Pick<Bot, 'bot_id'>>;
  size?: keyof typeof sizes;
  working?: boolean;
}) {
  const { avatarFill, shape, tiltDeg } = botAppearance(bot);
  return (
    <svg aria-hidden="true" viewBox="0 0 64 64" width={sizes[size]} height={sizes[size]}
      className={`shrink-0 ${working ? 'bot-working' : ''}`} fill={avatarFill}>
      <g transform={`rotate(${tiltDeg} 32 32)`}>
        {silhouettes[shape]}
        <g fill="#090909" transform={shape === 'capsule' ? undefined : 'translate(6 -4) rotate(-10 32 32)'}>
          <g className="bot-eyes">
            <rect x="19" y="24" width="7" height="16" rx="3.5" />
            <rect x="37" y="24" width="7" height="16" rx="3.5" />
          </g>
        </g>
      </g>
    </svg>
  );
}
