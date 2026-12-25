import { describe, expect, it } from 'vitest';
import { botDisplayName } from '../../components/common/Avatar';
import { buildBotSlug } from '../botSlug';

describe('REQ-UI-001 bot identity', () => {
  it('preserves ASCII identifiers and collapses separators', () => {
    expect(buildBotSlug(' --Demo_1.0---QA! ')).toBe('demo_1.0-qa');
    expect(buildBotSlug('UI演示助手 Demo')).toBe('ui-demo');
  });

  it.each(['企微助手', '🤖', '   ', '--._!'])('generates a stable slug for %j', (name) => {
    expect(buildBotSlug(name)).toMatch(/^bot-[0-9a-f]{6}$/);
    expect(buildBotSlug(name)).toBe(buildBotSlug(` ${name} `));
    expect(buildBotSlug(name)).not.toBe(buildBotSlug('其他助手'));
  });

  it('prefers the profile name even on primary bots and hides legacy dashes', () => {
    const bot = { slug: '----', is_primary: true };
    expect(botDisplayName({ ...bot, profile_json: { display_name: '企微助手' } })).toBe('企微助手');
    expect(botDisplayName(bot)).toBe('Lyon');
    expect(botDisplayName({ ...bot, is_primary: false })).toBe('Assistant');
  });
});
