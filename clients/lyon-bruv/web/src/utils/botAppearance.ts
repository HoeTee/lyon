import type { Bot } from '../api/types';

export const BOT_HUES = {
  rose: ['#A83668', '#E45395'],
  orange: ['#B75C27', '#F07B32'],
  amber: ['#906017', '#EBAF44'],
  green: ['#347047', '#59B972'],
  teal: ['#286E62', '#63BEAA'],
  yellow: ['#835A09', '#EAB308'],
  blue: ['#385BA4', '#5B8FF9'],
  indigo: ['#494AAB', '#818CF8'],
  purple: ['#7042B1', '#986CF5'],
  white: ['#575757', '#F5F5F5'],
  brown: ['#825B3C', '#C08B63'],
  slate: ['#535862', '#939AA6'],
} as const;
export const BOT_SHAPES = [
  'circle', 'capsule', 'tilted-oval', 'quad-clover', 'hex-flower',
  'six-star', 'hexagon', 'squircle', 'blob', 'diamond',
  'shield', 'cloud', 'pentagon',
] as const;

export type BotStyle = { shape: typeof BOT_SHAPES[number]; hue_id: keyof typeof BOT_HUES };
export const hueIds: BotStyle['hue_id'][] = [
  'white', 'brown', 'indigo', 'orange', 'amber', 'yellow',
  'green', 'teal', 'blue', 'purple', 'rose', 'slate',
];
const fallbackHues = Object.keys(BOT_HUES) as BotStyle['hue_id'][];

type Identity = Pick<Bot, 'is_primary' | 'slug' | 'profile_json'> & Partial<Pick<Bot, 'bot_id'>>;

export function botAppearance(bot?: Identity) {
  let hash = 0;
  const peer = bot && !bot.is_primary;
  if (peer) {
    for (const char of bot.bot_id || bot.slug || '') hash = (hash * 31 + char.codePointAt(0)!) >>> 0;
  }
  const profile = bot?.profile_json;
  const hue = profile?.hue_id ?? profile?.hue;
  const legacyHue = hue === 'cyan' ? 'teal' : hue === 'magenta' ? 'purple' : hue === 'pink' ? 'rose' : hue;
  const hueId = hueIds.find((h) => h === legacyHue)
    ?? (peer ? fallbackHues[hash % fallbackHues.length] : 'orange');
  const shape = BOT_SHAPES.find((s) => s === (profile?.shape === 'clover' ? 'quad-clover' : profile?.shape))
    ?? (peer ? BOT_SHAPES[hash % BOT_SHAPES.length] : 'capsule');
  const [userBubbleBg, avatarFill] = BOT_HUES[hueId];
  const tiltDeg = shape === 'tilted-oval' ? -22 : shape === 'capsule' ? -9 : (hash % 13) - 6;
  return { hueId, avatarFill, userBubbleBg, accent: avatarFill, accentSoft: `${avatarFill}26`, shape, tiltDeg, blinkDelay: -(hash % 5300) };
}
