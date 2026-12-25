import { describe, expect, it } from 'vitest';
import { BOT_SHAPES, BOT_HUES, botAppearance } from '../botAppearance';

const peer = { is_primary: false, slug: 'helper', bot_id: 'bot-2' };

describe('bot appearance', () => {
  it('keeps the same identity across renames and falls back to the slug', () => {
    expect(botAppearance(peer)).toEqual(botAppearance({ ...peer, slug: 'renamed' }));
    expect(botAppearance({ ...peer, bot_id: '', slug: peer.bot_id })).toEqual(botAppearance(peer));
  });

  it('defaults the primary to an orange capsule and respects valid profile choices', () => {
    const primary = { ...peer, is_primary: true };
    expect(botAppearance(primary)).toMatchObject({ hueId: 'orange', shape: 'capsule', avatarFill: '#F07B32', userBubbleBg: '#B75C27' });
    expect(botAppearance({ ...primary, profile_json: { hue: 'blue', shape: 'hexagon' } }))
      .toMatchObject({ hueId: 'blue', shape: 'hexagon' });
  });

  it('varies hues and shapes across peers', () => {
    const bots = Array.from({ length: 8 }, (_, i) => botAppearance({ ...peer, bot_id: `bot-${i}` }));
    expect(new Set(bots.map((b) => b.hueId)).size).toBe(8);
    expect(new Set(bots.map((b) => b.shape)).size).toBe(8);
  });

  it('REQ-UI-003 resolves every picker combination without falling back', () => {
    expect(new Set(BOT_SHAPES).size).toBe(13);
    expect(Object.keys(BOT_HUES)).toHaveLength(12);
    for (const shape of BOT_SHAPES) {
      for (const [hue_id, [userBubbleBg, avatarFill]] of Object.entries(BOT_HUES)) {
        expect(botAppearance({ ...peer, profile_json: { shape, hue_id } }))
          .toMatchObject({ shape, hueId: hue_id, userBubbleBg, avatarFill });
      }
    }
  });

  it('recognizes legacy pink and clover profiles', () => {
    expect(botAppearance({ ...peer, profile_json: { shape: 'clover', hue: 'pink' } }))
      .toMatchObject({ shape: 'quad-clover', hueId: 'rose' });
  });

  it.each(['', '🤖/测试', '__proto__'])('returns safe colors for %j and invalid customizations', (slug) => {
    const bot = { is_primary: false, slug };
    const result = botAppearance({ ...bot, profile_json: { hue: 'constructor', shape: '<invalid>' } });
    expect(result).toEqual(botAppearance(bot));
    for (const color of [result.avatarFill, result.userBubbleBg, result.accent, result.accentSoft]) {
      expect(color).toMatch(/^#[a-f\d]{6}([a-f\d]{2})?$/i);
    }
  });
});
