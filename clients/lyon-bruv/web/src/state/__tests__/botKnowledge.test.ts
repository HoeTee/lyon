import { beforeEach, describe, expect, it } from 'vitest';
import type { Bot, BotBundleView, InstalledPackage } from '../../api/types';
import { classifyKnowledge, type AccountPool } from '../botKnowledge';
import { partitionBots, useAppStore } from '../store';

const bot: Bot = {
  bot_id: 'a', user_id: 'me', session_id: 'session', thread_id: 'a', main_thread_id: 'a', slug: 'a',
  hidden: false, is_primary: true, lifecycle_status: 'ACTIVE', created_at: '2026-01-01',
};
const state = useAppStore.getState;

describe('sidebar projection', () => {
  beforeEach(() => state().resetSessionState());
  it('seeds reply watermarks, then celebrates each new reply once independently of selection and manual marks', () => {
    state().setBots([bot, { ...bot, bot_id: 'b', is_primary: false, progress_json: { last_reply_seq: 7 } }]);
    state().markBotRead('b');
    const progress = (feed_seq: number, last_reply_seq: number, bot_id = 'b') => state().applyPlane1Event({
      feed_seq, kind: 'bot.progress', payload: { bot_id, last_reply_seq, status: 'IDLE' },
    });
    progress(1, 7);
    expect(state().celebrateNonceByBot.b).toBeUndefined();
    expect(state().unreadByBot.b).toBeUndefined();
    progress(2, 8);
    expect(state().unreadByBot.b).toBe(true);
    state().selectBot('b');
    progress(3, 8);
    progress(4, 6);
    expect(state().unreadByBot.b).toBeUndefined();
    state().markBotUnread('b');
    expect(state().celebrateNonceByBot.b).toBe(1);
    state().selectBot('b');
    progress(5, 9);
    expect(state().celebrateNonceByBot.b).toBe(2);
    expect(state().unreadByBot.b).toBeUndefined();
  });

  it('keeps a manual unread mark on the active Bot across progress and refresh until reopened', () => {
    state().setBots([bot]);
    state().markBotUnread('a');
    state().applyPlane1Event({ feed_seq: 1, kind: 'bot.progress', payload: { bot_id: 'a', status: 'RUNNING' } });
    state().setBots([bot]);
    expect(state().unreadByBot.a).toBe(true);
    state().selectBot('a');
    expect(state().unreadByBot.a).toBeUndefined();
    state().applyPlane1Event({ feed_seq: 2, kind: 'bot.progress', payload: { bot_id: 'a', status: 'IDLE' } });
    expect(state().unreadByBot.a).toBeUndefined();
  });

  it('excludes hidden pins and selects only visible Bots, including after refresh', () => {
    const other = { ...bot, bot_id: 'b', is_primary: false };
    state().setBots([bot, other]);
    expect(state().pinnedBotIds).toEqual(['a']);
    state().upsertBot({ ...bot, hidden: true });
    expect(state().selectedBotId).toBe('b');
    expect(state().pinnedBotIds).toEqual([]);
    expect(partitionBots(state().bots)).toEqual({ visible: [other], hidden: [{ ...bot, hidden: true }] });
    state().setBots([{ ...bot, hidden: true }]);
    expect(state().selectedBotId).toBeNull();
    state().upsertBot(bot);
    expect(state().selectedBotId).toBe('a');
  });
});

const skill: BotBundleView = {
  id: 'skill:one', kind: 'skill', display_name: 'Same', description: '', version: '', isolated: false,
  tools_count: 0, enabled: true, mode: 'ATTACHED',
};
const pkg: InstalledPackage = {
  package_id: 'one', display_name: 'Same', kind: 'TOOL_PACK', scope: 'USER', source_ref: '',
  version: '', skill_count: 1, created_at: '', updated_at: '',
};
const pool: AccountPool = {
  skills: [
    { skill_id: 'one', owner_user_id: 'me', name: 'Same' },
    { skill_id: 'one', owner_user_id: 'me', name: 'Same' },
    { skill_id: 'two', owner_user_id: 'me', name: 'Same' },
    { skill_id: 'system', source: 'SYSTEM', name: 'Same' },
    { skill_id: 'shared', name: 'Same' },
    { skill_id: 'child', owner_user_id: 'me', package_id: 'one', name: 'Same' },
  ],
  servers: [{ server_id: 'one', name: 'Same' }],
  presets: [{ id: 'base', name: 'Same', builtin: true, installed: true, kind: 'SKILL_PACK' }],
  packages: [pkg, { ...pkg, package_id: 'base' }],
};

describe('shared knowledge', () => {
  it('honors an explicit disabled child even in a mounted package projection', () => {
    const child = { ...skill, id: 'skill:child', enabled: false };
    const data = classifyKnowledge(pool, 'me', { bot_id: 'a', available: [], mounted: [
      { ...skill, id: 'pkg:one', kind: 'package' }, child,
    ] });
    expect(data.own.has(child.id)).toBe(false);
    expect(data.mounted.has(child.id)).toBe(false);
    expect(data.bundles.get(child.id)).toEqual(child);
  });

  it('uses each Bot’s complete mounted partition without mutating the account pool', () => {
    const a = classifyKnowledge(pool, 'me', { bot_id: 'a', mounted: [skill, skill], available: [] });
    const b = classifyKnowledge(pool, 'me', { bot_id: 'b', mounted: [], available: [skill] });
    expect([...a.mounted.keys()]).toEqual(['skill:one']);
    expect(b.mounted.has('skill:one')).toBe(false);
    expect(b.bundles.has('skill:one')).toBe(true);
    expect(a.personal).toEqual(b.personal);
    expect(b.personal.map(item => item.id)).toEqual(['skill:one', 'skill:two']);
  });

  it('keeps namespaced IDs distinct and counts child skills instead of packages', () => {
    const data = classifyKnowledge(pool, 'me');
    expect(data.builtin.map(item => item.id)).toEqual(['skill:system']);
    expect(data.plugins.map(item => item.id)).toEqual(['skill:child']);
    expect(data.resources.get('mcp:one')?.source).toBe('connector');
    expect(data.resources.get('skill:shared')?.source).toBe('shared');
    expect(data.resources.get('skill:child')?.parent).toBe('pkg:one');
    expect(data.resources.get('skill:child')?.source).toBe('plugin');
  });
});
