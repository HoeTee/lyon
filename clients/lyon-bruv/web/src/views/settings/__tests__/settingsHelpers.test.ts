import { describe, expect, it } from 'vitest';
import { filterZones, mergeRule, usageShares, vaultItems } from '../settingsHelpers';
import type { BotBundleView } from '../../../api/types';

describe('settings data', () => {
  it('matches IANA cities with spaces, case and underscores', () => {
    const zones = ['America/New_York', 'Asia/Shanghai', 'UTC'];
    expect(filterZones(zones, ' new YORK ')).toEqual(['America/New_York']);
    expect(filterZones(zones, 'asia/')).toEqual(['Asia/Shanghai']);
    expect(filterZones(zones, '')).toEqual(zones);
  });
  it('uses the account denominator, including unattributed tokens and an empty window', () => {
    const groups = [
      { bot_id: 'a', tokens: 3, turns: 1 },
      { bot_id: 'b', tokens: 1, turns: 1 },
    ];
    expect(usageShares(groups, 4).map((g) => g.share)).toEqual([0.75, 0.25]);
    expect(usageShares(groups, 5).map((g) => g.share)).toEqual([0.6, 0.2, 0.2]);
    expect(usageShares([{ tokens: 0, turns: 0 }], 0)).toEqual([]);
  });
  it('projects only masked metadata and deduplicates within a category', () => {
    const model = { provider_id: '1', name: 'model', key_hint: '***1234', api_key: 'discard' };
    const server = { server_id: '1', name: 'server', secret_ref: '***', headers_json: { value: 'discard' } };
    const items = vaultItems(
      [model, model, { provider_id: '2', name: 'empty' }],
      [{ id: '1', name: 'voice', has_secret: true, secret_hint: '***5678' }],
      [server, server],
    );
    expect(items).toEqual([
      { id: 'Models:1', category: 'Models', name: 'model', hint: '••••1234' },
      { id: 'Speech:1', category: 'Speech', name: 'voice', hint: '••••5678' },
      { id: 'MCP:1', category: 'MCP', name: 'server', hint: '••••' },
    ]);
  });
  it('does not replace unreadable permissions or lose unrelated binding fields', () => {
    const bundle: BotBundleView = {
      id: 'mcp:a',
      kind: 'mcp',
      display_name: 'a',
      description: '',
      version: '',
      isolated: true,
      tools_count: 2,
      enabled: true,
      mode: 'ATTACHED',
      disabled_tools: ['other'],
      placement_override: 'AUTO',
    };
    expect(mergeRule(bundle, 'read', 'ASK')).toBeNull();
    expect(mergeRule({ ...bundle, tool_permissions_json: { write: 'DENY' } }, 'read', 'ASK')).toEqual({
      enabled: true,
      disabled_tools: ['other'],
      placement_override: 'AUTO',
      tool_permissions: { write: 'DENY', read: 'ASK' },
    });
  });
});
