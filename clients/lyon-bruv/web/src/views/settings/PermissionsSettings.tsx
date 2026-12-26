import { useEffect, useState } from 'react';
import { Ban, CircleCheck, CirclePause, Monitor } from 'lucide-react';
import { toast } from 'sonner';
import { api } from '../../api/client';
import type { BotBundleView, ToolRule } from '../../api/types';
import { useAppStore } from '../../state/store';
import { mergeRule } from './settingsHelpers';

function tools(bundle: BotBundleView) {
  const prefix = `mcp.${bundle.display_name}.`;
  return (bundle.tool_names ?? [])
    .map((name) => (name.startsWith(prefix) ? name.slice(prefix.length) : name))
    .filter((name) => !bundle.disabled_tools?.some((disabled) => disabled === name || disabled === prefix + name));
}

function Rules({ botId, zh }: { botId: string; zh: boolean }) {
  const [servers, setServers] = useState<BotBundleView[] | null>();
  const [serverId, setServerId] = useState('');
  const [tool, setTool] = useState('');
  const [rule, setRule] = useState<ToolRule>('ASK');
  const [editing, setEditing] = useState(false);
  const [busy, setBusy] = useState(false);
  useEffect(() => {
    let active = true;
    void api
      .getBotBundles(botId)
      .then((data) => {
        if (active) setServers(data.mounted.filter((b) => b.kind === 'mcp'));
      })
      .catch(() => {
        if (active) setServers(null);
      });
    return () => {
      active = false;
    };
  }, [botId]);
  if (servers === undefined) return <p className="p-4">{zh ? '加载中…' : 'Loading…'}</p>;
  if (!servers)
    return (
      <p className="p-4" role="alert">
        {zh ? '无法加载工具' : 'Could not load tools.'}
      </p>
    );
  if (!servers.length)
    return <p className="p-4">{zh ? '当前助手未连接 MCP 服务。' : 'No MCP servers connected to this Bot.'}</p>;
  const selected = servers.find((s) => s.id === serverId) ?? servers[0];
  const permissions = selected.tool_permissions ?? selected.tool_permissions_json;
  const choices = {
    ASK: {
      label: zh ? '始终暂停并询问' : 'Always stop and ask',
      icon: <CirclePause size={17} className="text-orange-400" />,
    },
    ALLOW: { label: zh ? '始终允许' : 'Always allow', icon: <CircleCheck size={17} className="text-green-500" /> },
    DENY: { label: zh ? '始终拒绝' : 'Always deny', icon: <Ban size={17} className="text-red-500" /> },
  };
  async function mount() {
    setBusy(true);
    try {
      await api.upsertBotMcpBinding(botId, selected.id.slice(4), { enabled: true });
      const latest = await api.getBotBundles(botId);
      setServers(latest.mounted.filter(b => b.kind === 'mcp'));
    } catch {
      toast.error(zh ? '无法挂载或刷新服务' : 'Could not mount or refresh this server.');
    } finally {
      setBusy(false);
    }
  }
  async function save(remove?: string) {
    setBusy(true);
    try {
      const latest = await api.getBotBundles(botId);
      const fresh = latest.mounted.find((b) => b.id === selected.id);
      if (fresh?.inherited) {
        setServers(latest.mounted.filter(b => b.kind === 'mcp'));
        setEditing(false);
        return;
      }
      const body = fresh && (remove || tools(fresh).includes(tool)) && mergeRule(fresh, remove || tool, remove ? null : rule);
      if (!body) throw new Error();
      const result = await api.upsertBotMcpBinding(botId, selected.id.slice(4), body);
      setServers(
        latest.mounted
          .filter((b) => b.kind === 'mcp')
          .map((b) =>
            b.id === selected.id
              ? { ...b, tool_permissions: result.tool_permissions_json ?? body.tool_permissions }
              : b,
          ),
      );
      setEditing(false);
      setTool('');
    } catch {
      toast.error(zh ? '无法保存规则' : 'Could not save this rule.');
    } finally {
      setBusy(false);
    }
  }
  return (
    <>
      <label className="settings-line">
        {zh ? 'MCP 服务' : 'MCP server'}
        <select
          disabled={busy}
          style={{ maxWidth: '60%' }}
          value={selected.id}
          onChange={(e) => {
            setServerId(e.target.value);
            setEditing(false);
            setTool('');
            setRule('ASK');
          }}
        >
          {servers.map((s) => (
            <option key={s.id} value={s.id}>
              {s.display_name}
            </option>
          ))}
        </select>
      </label>
      {selected.inherited ? <div className="settings-line">
        <span>{zh ? '从软件包继承' : 'Inherited from package'}</span>
        <button disabled={busy} onClick={mount}>{zh ? '直接挂载以编辑规则' : 'Mount directly to edit rules'}</button>
      </div> : <>
      {permissions &&
        Object.entries(permissions).map(([name, value]) => (
          <div key={name} className="settings-line">
            {name}
            <span className="flex items-center gap-2">
              {choices[value].icon}
              {choices[value].label}
              <button disabled={busy} onClick={() => { setTool(name); setRule(value); setEditing(true); }}>{zh ? '编辑' : 'Edit'}</button>
              <button disabled={busy} onClick={() => void save(name)}>{zh ? '移除' : 'Remove'}</button>
            </span>
          </div>
        ))}
      <div className="settings-line">
        <span className="text-xs text-[var(--text-muted)]">
          {!permissions
            ? zh
              ? '服务端未返回现有权限，无法安全合并规则。'
              : 'This server does not return existing rules. Saving could overwrite them.'
            : !Object.keys(permissions).length && (zh ? '暂无规则' : 'No rules yet.')}
        </span>
        <button className="shrink-0" disabled={busy} onClick={() => setEditing(!editing)}>
          {editing ? (zh ? '取消' : 'Cancel') : zh ? '添加规则' : 'Add rule'}
        </button>
      </div>
      {editing && (
        <fieldset disabled={busy} className="flex min-w-0 flex-wrap items-center gap-2 p-4">
          <select aria-label={zh ? '工具' : 'Tool'} value={tool} onChange={(e) => { setTool(e.target.value); setRule(permissions?.[e.target.value] ?? 'ASK'); }}>
            <option value="">{zh ? '选择工具' : 'Choose tool'}</option>
            {tools(selected).map((name) => (
              <option key={name}>{name}</option>
            ))}
          </select>
          {choices[rule].icon}
          <select
            aria-label={zh ? '权限' : 'Permission'}
            value={rule}
            onChange={(e) => setRule(e.target.value as ToolRule)}
          >
            {Object.entries(choices).map(([key, v]) => (
              <option key={key} value={key}>
                {v.label}
              </option>
            ))}
          </select>
          <button disabled={!tool || !permissions} onClick={() => void save()}>
            {zh ? '保存' : 'Save'}
          </button>
        </fieldset>
      )}
      </>}
    </>
  );
}

export function PermissionsSettings({ zh }: { zh: boolean }) {
  const bots = useAppStore((s) => s.bots);
  const [id, setId] = useState(useAppStore.getState().selectedBotId);
  const botId = bots.find((b) => b.bot_id === id)?.bot_id ?? bots[0]?.bot_id;
  const loaded = useAppStore((s) => s.workspacesLoaded);
  const computers = useAppStore((s) => s.workspaces).filter(
    (w) => w.execution_kind === 'LOCAL' && w.status !== 'DELETED',
  );
  return (
    <>
      <h3 className="settings-heading">{zh ? '审批和工具规则' : 'Approvals & Tool Rules'}</h3>
      <section className="settings-card">
        {botId ? (
          <>
            <label className="settings-line">
              Bot
              <select style={{ maxWidth: '72%' }} value={botId} onChange={(e) => setId(e.target.value)}>
                {bots.map((b) => (
                  <option key={b.bot_id} value={b.bot_id}>
                    {b.profile_json?.display_name || b.slug}
                  </option>
                ))}
              </select>
            </label>
            <Rules key={botId} botId={botId} zh={zh} />
          </>
        ) : (
          <p className="p-4">{zh ? '暂无助手' : 'No Bots yet.'}</p>
        )}
        <div className="settings-line">
          {zh ? '应用权限' : 'App permissions'}
          <button
            onClick={() => {
              const state = useAppStore.getState();
              state.setSettingsOpen(false);
              state.setMarketplaceOpen(true);
            }}
          >
            {zh ? '打开应用' : 'Open apps'}
          </button>
        </div>
      </section>
      <h3 className="settings-heading">{zh ? '已配对电脑' : 'Paired computers'}</h3>
      <section className="settings-card">
        {!loaded ? (
          <p className="p-4" role="alert">
            {zh ? '无法获取电脑状态' : 'Computer status unavailable.'}
          </p>
        ) : computers.length ? (
          computers.map((w) => {
            const online = ['RUNNING', 'ONLINE', 'AWAKE'].includes(w.status);
            return (
              <div className="settings-line" key={w.workspace_id}>
                <Monitor size={17} className="shrink-0" />
                <div className="flex-1">
                  {w.local_root_hint || w.workspace_id}
                  <p className="text-xs text-[var(--text-muted)]">
                    <span className={online ? 'text-green-500' : 'text-gray-400'}>●</span>{' '}
                    {online ? (zh ? '在线' : 'Online') : zh ? '离线' : 'Offline'} {w.os_arch}{' '}
                    {w.last_seen_at && `· ${new Date(w.last_seen_at).toLocaleString()}`}
                  </p>
                </div>
              </div>
            );
          })
        ) : (
          <p className="p-4">{zh ? '暂无配对电脑' : 'No paired computers.'}</p>
        )}
      </section>
    </>
  );
}
