import type {
  BotBundleView,
  LLMProvider,
  McpBindingUpdate,
  McpServer,
  SpeechProvider,
  ToolRule,
  UsageGroup,
} from '../../api/types';

export function usageShares(groups: UsageGroup[], total: number) {
  if (total <= 0) return [];
  const remainder = total - groups.reduce((sum, g) => sum + g.tokens, 0);
  const breakdown: Pick<UsageGroup, 'source' | 'tokens' | 'bot_id' | 'display_name'>[] = [...groups];
  if (remainder > 0) breakdown.push({ tokens: remainder });
  return breakdown.map((g) => ({ ...g, share: g.tokens / total }));
}

export function filterZones(zones: string[], query: string) {
  const normalize = (s: string) => s.toLowerCase().replaceAll('_', ' ').trim();
  const term = normalize(query);
  return zones.filter((zone) => normalize(zone).includes(term));
}

export function mergeRule(bundle: BotBundleView, tool: string, rule: ToolRule | null): McpBindingUpdate | null {
  const existing = bundle.tool_permissions ?? bundle.tool_permissions_json;
  // The PUT replaces the whole binding. Missing permission data is not an empty map.
  if (!existing || !tool || !bundle.enabled) return null;
  const permissions = { ...existing };
  if (rule === null) delete permissions[tool];
  else permissions[tool] = rule;
  return {
    enabled: bundle.enabled,
    disabled_tools: bundle.disabled_tools,
    placement_override: bundle.placement_override,
    tool_permissions: permissions,
  };
}

type VaultItem = { id: string; category: 'Models' | 'Speech' | 'MCP'; name: string; hint: string };

export function vaultItems(
  models: Pick<LLMProvider, 'name' | 'provider_id' | 'key_hint'>[],
  speech: Pick<SpeechProvider, 'id' | 'name' | 'has_secret' | 'secret_hint'>[],
  servers: McpServer[],
) {
  const index = new Map<string, VaultItem>();
  function add(category: VaultItem['category'], key: string, name: string, hint = '') {
    const id = `${category}:${key}`;
    const suffix = hint.match(/[\p{L}\d]{1,4}$/u)?.[0];
    index.set(id, { id, category, name, hint: `••••${hint.length > 4 && suffix ? suffix : ''}` });
  }
  for (const p of models)
    if (p.key_hint && p.key_hint !== '(none)') add('Models', p.provider_id, p.name, p.key_hint);
  for (const p of speech) if (p.has_secret || p.secret_hint) add('Speech', p.id, p.name, p.secret_hint);
  for (const p of servers)
    if (p.has_credentials || p.has_secret || p.secret_ref === '***' || p.auth_hint || p.secret_hint)
      add('MCP', p.server_id, p.display_name || p.name, p.auth_hint || p.secret_hint);
  return [...index.values()];
}
