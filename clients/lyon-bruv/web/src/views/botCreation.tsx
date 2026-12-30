import { useLayoutEffect, useRef, useSyncExternalStore } from 'react';
import { useLocation } from 'wouter';
import { CopyPlus } from 'lucide-react';
import { toast } from 'sonner';
import { api } from '../api/client';
import type { Bot, BotCreationResp, BotTemplateInstallResp } from '../api/types';
import { uuidv7 } from '../api/uuidv7';
import { formatMsg, getMessages } from '../i18n';
import { refreshBots, useAppStore } from '../state/store';

export function navigateAssistant(bot: Bot, navigate: (path: string, options: { replace: boolean }) => void) {
  const state = useAppStore.getState();
  state.setManageBotId(null);
  state.selectBot(bot.bot_id, null);
  navigate(`/assistant/${encodeURIComponent(bot.bot_id)}`, { replace: !!history.state?.lyonOverlay });
}

type Receipt = BotCreationResp | BotTemplateInstallResp;
type Attempt = { requestId: string; promise?: Promise<Receipt> };
const attempts = new Map<string, Attempt>();
const listeners = new Set<() => void>();
function subscribe(listener: () => void) {
  listeners.add(listener);
  return () => { listeners.delete(listener); };
}
function notify() { listeners.forEach(listener => listener()); }
useAppStore.subscribe((state, previous) => {
  if (state.sessionEpoch !== previous.sessionEpoch) {
    attempts.clear();
    notify();
  }
});

export function useBotCreation(key: string, select?: (bot: Bot) => void) {
  const [, navigate] = useLocation();
  const epoch = useAppStore(s => s.sessionEpoch);
  const t = getMessages(useAppStore(s => s.locale));
  const busy = useSyncExternalStore(subscribe, () => !!attempts.get(key)?.promise);
  const owner = useRef<string | null>(null);
  useLayoutEffect(() => {
    owner.current = key;
    return () => { owner.current = null; };
  }, [key]);
  const current = () => {
    const state = useAppStore.getState();
    return state.sessionEpoch === epoch && state.capabilities?.features?.bot_templates !== false;
  };
  const owns = () => owner.current === key && current();

  async function finish(receipt: Receipt, message: string, done?: () => void) {
    if (!owns()) return;
    await refreshBots().catch(() => null);
    if (!owns()) return;
    const state = useAppStore.getState();
    const dto = receipt.bot;
    let bot = state.bots.find(b => b.bot_id === dto.id);
    if (!bot) {
      bot = {
        bot_id: dto.id, slug: dto.id, thread_id: receipt.thread_id,
        main_thread_id: dto.main_thread_id || receipt.thread_id,
        user_id: state.user?.user_id ?? '', session_id: state.session?.session_id ?? '',
        is_primary: false, hidden: false, lifecycle_status: 'ACTIVE', created_at: new Date().toISOString(),
        profile_json: {
          display_name: dto.display_name, instructions: dto.instructions, avatar_shape: dto.avatar_shape,
          avatar_color: dto.avatar_color, accent_tint: dto.accent_tint, model: dto.model, reasoning_effort: dto.reasoning_effort,
        },
      };
      state.upsertBot(bot);
    }
    done?.();
    state.setCreateAssistantOpen(false);
    state.setMarketplaceOpen(false);
    if (select) select(bot);
    else navigateAssistant(bot, navigate);
    const apps = 'missing_apps' in receipt ? receipt.missing_apps : [];
    toast.success(message, apps.length ? {
      description: formatMsg(t.templates.missing, { apps: apps.join(', ') }),
      action: { label: t.templates.connect, onClick: () => { if (current()) state.setMarketplaceOpen(true, dto.id); } },
    } : undefined);
  }

  async function run(send: (requestId: string) => Promise<Receipt>, message: string, failed: () => void, done?: () => void) {
    if (!owns()) return;
    const attempt = attempts.get(key) ?? { requestId: uuidv7() };
    if (attempt.promise) return;
    attempts.set(key, attempt);
    let confirmed = false;
    try {
      attempt.promise = send(attempt.requestId);
      notify();
      const receipt = await attempt.promise;
      confirmed = true;
      await finish(receipt, message, done);
    } catch {
      if (owns()) failed();
    } finally {
      if (attempts.get(key) === attempt) {
        if (confirmed) attempts.delete(key);
        else attempt.promise = undefined;
        notify();
      }
    }
  }
  return { busy, run };
}

export function DuplicateBot({ bot, dismiss }: { bot: Bot; dismiss?: () => void }) {
  const enabled = useAppStore(s => s.capabilities?.features?.bot_templates !== false);
  const t = getMessages(useAppStore(s => s.locale)).templates;
  const { busy, run } = useBotCreation(`duplicate:${bot.bot_id}`);
  if (!enabled) return null;
  function duplicate() {
    return run(request_id => api.duplicateBot(bot.bot_id, { request_id }), t.success, () => toast.error(t.failed), dismiss);
  }
  return <button type="button" disabled={busy} aria-busy={busy} onClick={duplicate}
    className={`flex items-center gap-3 text-left disabled:opacity-50 ${dismiss ? 'w-full rounded-xl p-2 hover:bg-[var(--bg-hover)]' : 'ml-auto rounded-full px-3 py-1 text-[13px] hover:bg-white/5'}`}>
    <CopyPlus size={15} /><span>{dismiss ? t.createCopy : t.duplicate}
      {dismiss && <small className="block text-[var(--text-secondary)]">{t.safe}</small>}</span>
  </button>;
}
