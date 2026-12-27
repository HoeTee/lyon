import { useEffect, useMemo, useRef, useState } from 'react';
import { api } from '../api/client';
import type { AccountSkill, BotBundles, BotBundleUpdate, InstalledPackage, MarketPreset, McpServer } from '../api/types';
import { useAppStore } from './store';

export interface AccountPool {
  skills: AccountSkill[];
  servers: McpServer[];
  presets: MarketPreset[];
  packages: InstalledPackage[];
}

export interface Resource {
  id: string;
  name: string;
  description?: string;
  preset?: MarketPreset;
  installed: boolean;
  parent?: string;
  source: 'personal' | 'builtin' | 'plugin' | 'connector' | 'shared' | 'unknown';
}

export function classifyKnowledge(pool: AccountPool, owner: string, bindings?: BotBundles) {
  const mounted = new Map(bindings?.mounted?.filter(item => item.enabled !== false).map(item => [item.id, item]));
  const bundles = new Map([...(bindings?.available ?? []), ...(bindings?.mounted ?? [])].map(item => [item.id, item]));
  const resources = new Map<string, Resource>();
  for (const preset of pool.presets) {
    const id = `pkg:${preset.id}`;
    resources.set(id, { id, preset, name: preset.display_name || preset.name, description: preset.description,
      installed: preset.installed, source: preset.builtin ? 'builtin' : 'plugin' });
  }
  for (const pkg of pool.packages) {
    const id = `pkg:${pkg.package_id}`;
    const preset = resources.get(id)?.preset;
    resources.set(id, { id, preset, installed: true, name: pkg.display_name || preset?.display_name || pkg.package_id,
      description: preset?.description || bundles.get(id)?.description, source: preset?.builtin ? 'builtin' : 'plugin' });
  }
  for (const skill of pool.skills) {
    const id = `skill:${skill.skill_id}`;
    const parent = skill.package_id ? `pkg:${skill.package_id}` : undefined;
    const source = parent ? resources.get(parent)?.source ?? 'unknown' : skill.source === 'SYSTEM' ? 'builtin'
      : owner && skill.owner_user_id === owner ? 'personal' : 'shared';
    resources.set(id, { id, name: skill.name, description: skill.description || skill.summary, parent, source, installed: true });
  }
  for (const server of pool.servers) {
    const id = `mcp:${server.server_id}`;
    resources.set(id, { id, name: server.display_name || server.name || bundles.get(id)?.display_name || server.server_id,
      parent: server.package_id ? `pkg:${server.package_id}` : undefined, source: 'connector', installed: true });
  }
  const catalog = [...resources.values()];
  const skills = catalog.filter(item => item.id.startsWith('skill:') && (!item.parent || resources.get(item.parent)?.installed));
  const own = new Set([...mounted.values()].filter(bundle => bundle.kind === 'skill').map(bundle => bundle.id));
  for (const { id, parent } of skills) {
    if (parent && mounted.has(parent) && bundles.get(id)?.enabled !== false) own.add(id);
  }
  return { mounted, bundles, catalog, resources, own,
    personal: skills.filter(item => item.source === 'personal'),
    builtin: skills.filter(item => item.source === 'builtin'),
    plugins: skills.filter(item => item.source === 'plugin' && item.installed),
  };
}

export const attach = { enabled: true, mode: 'ATTACHED' } as const;

// One account catalogue and at most one managed Bot's binding snapshot per workbench.
export function useKnowledge(open: boolean, botId?: string) {
  const owner = useAppStore(s => s.user?.user_id ?? '');
  const [snapshot, setSnapshot] = useState<{ pool: AccountPool; bindings?: BotBundles }>();
  const [failed, setFailed] = useState(false);
  const [busy, setBusy] = useState(false);
  const generation = useRef(0);
  const context = useMemo(() => ({ active: false }), [open, botId, owner]);
  async function refresh() {
    if (!context.active) return false;
    const request = ++generation.current;
    setFailed(false);
    setBusy(true);
    try {
      const [skills, servers, presets, packages, bindings] = await Promise.all([
        api.listSkills(), api.listMcpServers(), api.listMarketPresets(), api.listMarketPackages(),
        botId ? api.getBotBundles(botId) : undefined,
      ]);
      if (request !== generation.current) return false;
      if (botId !== bindings?.bot_id) throw new Error();
      useAppStore.getState().setMarketData(presets, packages);
      setSnapshot({ pool: { skills, servers, presets, packages }, bindings });
      return true;
    } catch {
      if (request === generation.current) setFailed(true);
      return false;
    } finally {
      if (request === generation.current) setBusy(false);
    }
  }
  useEffect(() => {
    context.active = open;
    if (open) void refresh();
    else setSnapshot(undefined);
    return () => { context.active = false; generation.current++; };
  }, [botId, owner, open]);

  async function update(id: string, patch: BotBundleUpdate) {
    if (!botId || !context.active) throw new Error();
    const request = ++generation.current;
    setBusy(true);
    try {
      const bindings = await api.setBotBundle(botId, id, patch);
      if (bindings.bot_id !== botId) throw new Error();
      if (request === generation.current) setSnapshot(prev => prev && { ...prev, bindings });
    } finally {
      if (request === generation.current) setBusy(false);
    }
  }
  const data = useMemo(() => snapshot && snapshot.bindings?.bot_id === botId
    ? classifyKnowledge(snapshot.pool, owner, snapshot.bindings) : undefined, [snapshot, botId, owner]);
  return { data, busy, failed, refresh, update };
}

export type Knowledge = ReturnType<typeof useKnowledge>;
