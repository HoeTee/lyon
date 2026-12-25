import { useEffect, useState } from 'react';
import { X, Loader2, Trash2, Check } from 'lucide-react';
import { toast } from 'sonner';
import { api } from '../api/client';
import { useAppStore } from '../state/store';
import { getMessages } from '../i18n';
import { BotPicker } from '../components/common/BotPicker';
import { BOT_HUES, botAppearance, type BotStyle } from '../utils/botAppearance';
import { botDisplayName } from '../components/common/Avatar';

export function BotManageModal() {
  const manageBotId = useAppStore((s) => s.manageBotId);
  const setManageBotId = useAppStore((s) => s.setManageBotId);
  const bots = useAppStore((s) => s.bots);
  const setBots = useAppStore((s) => s.setBots);
  const upsertBot = useAppStore((s) => s.upsertBot);
  const models = useAppStore((s) => s.models);
  const packages = useAppStore((s) => s.packages);
  const locale = useAppStore((s) => s.locale);
  const t = getMessages(locale);

  const bot = bots.find((b) => b.bot_id === manageBotId) || null;

  const [name, setName] = useState('');
  const [style, setStyle] = useState<BotStyle>({ shape: 'circle', hue_id: 'rose' });
  const [instructions, setInstructions] = useState('');
  const [model, setModel] = useState('');
  const [effort, setEffort] = useState<'low' | 'medium' | 'high'>('medium');
  const [saving, setSaving] = useState(false);
  const [deleting, setDeleting] = useState(false);

  useEffect(() => {
    if (!bot) return;
    const { shape, hueId } = botAppearance(bot);
    setName(botDisplayName(bot));
    setStyle({ shape, hue_id: hueId });
    setInstructions(
      (typeof bot.profile_json?.instructions === 'string' && bot.profile_json.instructions) ||
        (typeof bot.profile_json?.system_prompt === 'string' && bot.profile_json.system_prompt) ||
        '',
    );
    setModel(typeof bot.profile_json?.model === 'string' ? bot.profile_json.model : '');
    const rawEffort = bot.profile_json?.reasoning_effort;
    setEffort(rawEffort === 'low' || rawEffort === 'high' ? rawEffort : 'medium');
  }, [bot]);

  if (!bot) return null;

  const handleSave = async () => {
    setSaving(true);
    try {
      const updated = await api.patchBot(bot.bot_id, {
        profile_json: { ...bot.profile_json, display_name: name.trim(), ...style },
        instructions,
        model: model || undefined,
        reasoning_effort: effort,
      });
      upsertBot(updated);
      toast.success(t.botManage.saved);
      setManageBotId(null);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
    } finally {
      setSaving(false);
    }
  };

  const handleDelete = async () => {
    if (bot.is_primary) return;
    if (!window.confirm(t.botManage.deleteConfirm)) return;
    setDeleting(true);
    try {
      await api.deleteBot(bot.bot_id);
      setBots(bots.filter((b) => b.bot_id !== bot.bot_id));
      setManageBotId(null);
      toast.success(t.botManage.deleted);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
    } finally {
      setDeleting(false);
    }
  };

  return (
    <div
      className="fixed inset-0 z-50 flex items-center justify-center bg-black/45 p-4 backdrop-blur-xs"
      onClick={() => setManageBotId(null)}
    >
      <div
        role="dialog" aria-modal="true" aria-label={t.inspector.identity}
        className="flex max-h-[85vh] w-full max-w-lg flex-col overflow-hidden rounded-[20px] bg-white ring-1 ring-black/10 dark:bg-[#1C1C1C] dark:ring-white/[0.08]"
        onClick={(e) => e.stopPropagation()}
      >
        <div className="flex items-center justify-between border-b border-[var(--border-hairline)] px-5 py-4"
          style={{ background: `linear-gradient(110deg, ${BOT_HUES[style.hue_id][1]}45, transparent)` }}>
          <h2 className="truncate text-base font-semibold text-[var(--text-primary)]">
            {name.trim() || t.inspector.identity}
          </h2>
          <button
            type="button"
            onClick={() => setManageBotId(null)}
            className="rounded-lg p-1.5 text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
          >
            <X className="h-4 w-4" />
          </button>
        </div>

        <div className="flex-1 space-y-5 overflow-y-auto p-5">
          <BotPicker value={style} onChange={setStyle} name={name} onNameChange={setName} />
          {/* Instructions */}
          <div className="space-y-1.5">
            <label className="block text-xs font-medium text-[var(--text-secondary)]">
              {t.botManage.instructionsLabel}
            </label>
            <textarea
              rows={5}
              value={instructions}
              onChange={(e) => setInstructions(e.target.value)}
              placeholder={t.drawer.overview.rolePlaceholder}
              className="w-full rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] p-3 text-xs leading-relaxed text-[var(--text-primary)] outline-none focus:border-[var(--border-strong)]"
            />
          </div>

          <section className="space-y-3 border-t border-[var(--border-hairline)] pt-4">
            <h3 className="text-sm font-semibold">
              {t.botManage.modelLabel} · {t.botManage.effortLabel}
            </h3>
            {models.length > 0 && (
              <div className="space-y-1.5">
                <label className="block text-xs font-medium text-[var(--text-secondary)]">
                  {t.botManage.modelLabel}
                </label>
                <div className="grid max-h-36 gap-1 overflow-y-auto rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] p-1.5">
                  <button
                    type="button"
                    onClick={() => setModel('')}
                    className="flex items-center justify-between rounded-lg px-2.5 py-1.5 text-left text-xs text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
                  >
                    <span>{t.chat.defaultModel}</span>
                    {!model && <Check className="h-3.5 w-3.5 text-[var(--accent-blue)]" />}
                  </button>
                  {models.map((m) => (
                    <button
                      key={m.id}
                      type="button"
                      onClick={() => setModel(m.id)}
                      className="flex items-center justify-between rounded-lg px-2.5 py-1.5 text-left text-xs text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
                    >
                      <span className="truncate">{m.display_name || m.id}</span>
                      {model === m.id && <Check className="h-3.5 w-3.5 text-[var(--accent-blue)]" />}
                    </button>
                  ))}
                </div>
              </div>
            )}

            {/* Effort */}
            <div className="space-y-1.5">
              <label className="block text-xs font-medium text-[var(--text-secondary)]">
                {t.botManage.effortLabel}
              </label>
              <div className="grid grid-cols-3 gap-1.5">
                {(
                  [
                    ['low', t.chat.effortLow],
                    ['medium', t.chat.effortMedium],
                    ['high', t.chat.effortHigh],
                  ] as const
                ).map(([lvl, label]) => (
                  <button
                    key={lvl}
                    type="button"
                    onClick={() => setEffort(lvl)}
                    className={`rounded-xl border py-2 text-xs font-medium transition ${
                      effort === lvl
                        ? 'border-[var(--border-strong)] bg-[var(--bg-active)] text-[var(--text-primary)]'
                        : 'border-[var(--border-hairline)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]'
                    }`}
                  >
                    {label}
                  </button>
                ))}
              </div>
            </div>
          </section>
          {/* Installed capabilities */}
          <div className="space-y-1.5">
            <div className="text-xs font-medium text-[var(--text-secondary)]">{t.botManage.skillsLabel}</div>
            {packages.length === 0 ? (
              <p className="text-xs text-[var(--text-muted)]">{t.drawer.overview.noCapabilities}</p>
            ) : (
              <div className="flex flex-wrap gap-1.5">
                {packages.map((pkg) => (
                  <span
                    key={pkg.package_id}
                    className="rounded-lg border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-2.5 py-1 text-[11px] text-[var(--text-secondary)]"
                  >
                    {pkg.display_name || pkg.package_id}
                  </span>
                ))}
              </div>
            )}
          </div>
          {!bot.is_primary && (
            <section className="flex items-center justify-between rounded-xl border border-rose-500/25 p-3">
              <h3 className="text-xs font-medium text-rose-500">{t.inspector.danger}</h3>
              <button
                type="button"
                disabled={deleting}
                onClick={handleDelete}
                className="inline-flex items-center gap-1.5 rounded-xl px-3 py-1.5 text-xs text-rose-400 hover:bg-[var(--bg-hover)] disabled:opacity-40"
              >
                {deleting ? (
                  <Loader2 className="h-3.5 w-3.5 animate-spin" />
                ) : (
                  <Trash2 className="h-3.5 w-3.5" />
                )}
                <span>{t.botManage.deleteBot}</span>
              </button>
            </section>
          )}
        </div>

        <div className="flex items-center justify-end gap-2 border-t border-[var(--border-hairline)] px-5 py-3.5">
          <div className="flex items-center gap-2">
            <button
              type="button"
              onClick={() => setManageBotId(null)}
              className="rounded-xl border border-[var(--border-hairline)] px-3.5 py-1.5 text-xs text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]"
            >
              {t.common.cancel}
            </button>
            <button
              type="button"
              disabled={saving || !name.trim()}
              onClick={handleSave}
              className="inline-flex items-center gap-1.5 rounded-xl bg-[var(--accent)] px-4 py-1.5 text-xs font-medium text-[var(--accent-fg)] hover:opacity-90 disabled:opacity-40"
            >
              {saving && <Loader2 className="h-3.5 w-3.5 animate-spin" />}
              <span>{saving ? t.common.saving : t.common.save}</span>
            </button>
          </div>
        </div>
      </div>
    </div>
  );
}
