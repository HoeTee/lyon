import type { Bot } from '../api/types';

const palette = {
  orange: ['#B75C27', '#F07B32'],
  blue: ['#426DC5', '#5B8FF9'],
  green: ['#509964', '#59B972'],
  teal: ['#348E8A', '#4DC0B5'],
  purple: ['#7B52C7', '#9B74F2'],
  pink: ['#C24583', '#EC6BA9'],
  brown: ['#8B6342', '#B0825B'],
  slate: ['#5A5E66', '#8B909A'],
} as const;
const hues = Object.keys(palette) as (keyof typeof palette)[];
const shapes = ['capsule', 'tilted-oval', 'hexagon', 'squircle', 'clover', 'blob'] as const;

type Identity = Pick<Bot, 'is_primary' | 'slug' | 'profile_json'> & Partial<Pick<Bot, 'bot_id'>>;

export function botAppearance(bot?: Identity) {
  let hash = 0;
  if (bot && !bot.is_primary) {
    for (const char of bot.bot_id || bot.slug || '') hash = (hash * 31 + char.codePointAt(0)!) >>> 0;
  }
  const profile = bot?.profile_json;
  const hueId = hues.find((h) => h === (profile?.hue_id ?? profile?.hue)) ?? hues[hash % hues.length]!;
  const shape = shapes.find((s) => s === profile?.shape) ?? shapes[hash % shapes.length]!;
  const [userBubbleBg, avatarFill] = palette[hueId];
  const tiltDeg = shape === 'capsule' ? 0 : shape === 'tilted-oval' ? -16 : (hash % 13) - 20;
  return { hueId, avatarFill, userBubbleBg, accent: avatarFill, accentSoft: `${avatarFill}26`, shape, tiltDeg };
}
