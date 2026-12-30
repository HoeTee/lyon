import type { Bot } from '../../api/types';
import { botAppearance } from '../../utils/botAppearance';

const sizes = { mention: 15, xs: 20, sm: 24, md: 38, role: 48, lg: 58, xl: 64, preview: 72, hero: 96 };
const legacy = {
  circle: <path d="M31 2C49 1 62 15 62 32S49 62 32 62S2 50 2 33S14 3 31 2Z" />,
  'hex-flower': <path d="M20 10C24 -2 41 -1 44 11C57 6 66 21 56 32C66 44 56 58 44 53C40 66 23 65 20 53C6 58 -2 42 8 32C-2 21 7 6 20 10Z" />,
  'six-star': <path d="M24 10C29 -2 36 -1 41 10Q43 15 50 13C62 10 65 17 57 27Q53 32 57 38C65 49 59 54 48 51Q42 49 39 55C34 66 27 65 23 54Q21 49 14 51C2 54 0 46 7 37Q11 32 7 26C0 16 5 10 17 13Q22 15 24 10Z" />,
  diamond: <path d="M18 9Q32 -5 46 9L55 18Q69 32 55 46L46 55Q32 69 18 55L9 46Q-5 32 9 18Z" />,
  shield: <path d="M4 22C3 11 12 7 26 4Q32 2 40 5C56 9 62 12 60 27C58 47 41 62 32 62S5 47 4 22Z" />,
  cloud: <path d="M18 55C-2 56 -4 30 11 24C16 -2 49 -2 53 25C69 32 63 56 46 55Z" />,
  pentagon: <path d="M21 7Q31 -1 43 7L54 15Q64 21 60 34L55 50Q52 61 40 61H23Q11 61 8 49L4 33Q0 21 11 14Z" />,
  capsule: <path d="M23 10C-5 10 -6 54 23 54H41C70 54 69 10 41 10Z" />,
  'tilted-oval': <path d="M27 8C-7 8 -6 56 26 56H38C71 56 70 8 39 8Z" />,
  hexagon: <path d="M17 7Q25 0 36 4L48 10Q56 13 58 23L61 36Q63 46 54 52L44 59Q36 65 25 60L14 55Q5 51 4 41L3 28Q1 18 9 13Z" />,
  squircle: <path d="M32 4C54 4 60 10 60 32S54 60 32 60S4 54 4 32S10 4 32 4Z" />,
  'quad-clover': <path d="M28 8Q32 11 36 8C52 -4 69 14 57 29Q55 32 57 35C68 51 51 68 35 56Q32 54 28 57C12 68 -4 51 7 35Q9 32 7 29C-4 13 12 -3 28 8Z" />,
  blob: <path d="M44 3C54 5 62 23 60 39C58 56 43 64 26 61C8 58 -1 43 6 28C10 19 33 1 44 3Z" />,
};

const silhouettes = {
  ...legacy,
  square: legacy.squircle,
  sparkle: <path d="M27 6Q32 -3 37 6L44 19L58 27Q67 32 58 37L44 45L37 58Q32 67 27 58L20 45L6 37Q-3 32 6 27L20 19Z" />,
  clover: legacy['quad-clover'],
  heart: <path d="M32 13C14 -7 -7 15 7 36Q32 73 42 54C85 15 49 -7 32 13Z" />,
  flower: legacy['hex-flower'],
  teardrop: <path d="M26 6Q32 -1 38 6C49 17 59 27 59 38A27 24 0 1 1 5 38C5 27 15 17 26 6Z" />,
  tablet: legacy.capsule,
  wedge: <path d="M5 25Q4 18 12 16L50 4Q60 1 60 12V51Q60 60 50 60H14Q5 60 5 51Z" />,
  house: legacy.pentagon,
  star: legacy['six-star'],
  hex: legacy.hexagon,
};

export function botDisplayName(bot: Pick<Bot, 'is_primary' | 'slug' | 'profile_json'>): string {
  const custom = bot.profile_json?.display_name;
  if (typeof custom === 'string' && custom.trim()) return custom.trim();
  if (bot.is_primary) return 'Lyon';
  return /^-*$/.test(bot.slug.trim()) ? 'Assistant' : bot.slug;
}

export function AssistantAvatar({ bot, size = 'md', working = false, switchKey, mood, celebrateKey }: {
  bot: Pick<Bot, 'is_primary' | 'slug' | 'profile_json'> & Partial<Pick<Bot, 'bot_id'>>;
  size?: keyof typeof sizes;
  working?: boolean;
  switchKey?: string;
  mood?: 'idle' | 'working' | 'waiting' | 'celebrate';
  celebrateKey?: number;
}) {
  const { avatarFill, shape, tiltDeg, blinkDelay } = botAppearance(bot);
  return (
    <svg key={mood === 'celebrate' ? celebrateKey : switchKey} aria-hidden="true" viewBox="0 0 64 64" width={sizes[size]} height={sizes[size]}
      className={`shrink-0 ${mood ? `bot-mood bot-${mood}` : working ? 'bot-working' : ''} ${switchKey ? 'bot-switch' : ''}`} fill={avatarFill}>
      <g className="bot-body" style={{ '--bot-tilt': `${tiltDeg}deg`, '--blink-delay': `${blinkDelay}ms` } as React.CSSProperties}>
        {silhouettes[shape]}
        <g className="bot-gaze" fill="#090909">
          {mood === 'celebrate' ? <path className="bot-smile" d="M16 35 Q22 22 28 35 M36 35 Q42 22 48 35"
            fill="none" stroke="#090909" strokeWidth="5" strokeLinecap="round" /> : <g className="bot-eyes">
            <rect x="19" y="24" width="7" height="16" rx="3.5" />
            <rect x="37" y="24" width="7" height="16" rx="3.5" />
          </g>}
          {mood === 'waiting' && <path className="bot-squint" d="M19 26 L28 32 19 38 M45 26 L36 32 45 38"
            fill="none" stroke="#090909" strokeWidth="5" strokeLinecap="round" strokeLinejoin="round" />}
        </g>
      </g>
    </svg>
  );
}
