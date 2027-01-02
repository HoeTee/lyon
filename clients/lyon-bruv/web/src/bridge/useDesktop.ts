import { useEffect, useRef, useState } from 'react';
import { toast } from 'sonner';
import type { Bot } from '../api/types';
import { botDisplayName } from '../components/common/Avatar';
import { isBotWorking, submitChatTurn, useAppStore } from '../state/store';
import { botAppearance } from '../utils/botAppearance';
import { desktop, isDesktop, listen, selectionKey, type DesktopTrigger, type PointSelection } from './desktop';

type Trigger = DesktopTrigger & { selection?: PointSelection };

export function useDesktop(bots: Bot[], active: Bot | undefined, voiceThread: string | undefined,
  select: (bot: Bot) => void, openVoice: () => void) {
  const [queue, setQueue] = useState<Trigger[]>([]);
  const previousVoice = useRef(voiceThread);
  const ended = previousVoice.current && !voiceThread;
  const trigger = ended ? undefined : queue[0];
  const consume = () => setQueue(items => items[0] === trigger ? items.slice(1) : items);
  useEffect(() => {
    previousVoice.current = voiceThread;
    if (ended) setQueue(items => items.filter(item => !item.autoVoiceOnPac));
  }, [voiceThread, ended]);
  const [bound, setBound] = useState<string | null>();
  const widget = bots.find(b => b.bot_id === bound) ?? bots[0];
  const thinking = useAppStore(s => {
    if (!widget) return false;
    const thread = s.threads[widget.main_thread_id || widget.thread_id];
    return isBotWorking(widget, thread) || !!thread?.streamingThinking;
  });
  const expression = voiceThread ? 'VoiceHappy' : thinking ? 'ThinkingDots' : 'Normal';
  const epoch = useAppStore(s => s.sessionEpoch);
  useEffect(() => {
    if (!isDesktop()) return;
    const run = new AbortController();
    const seen = new Set<string>();
    const enqueue = (item: Trigger) => setQueue(items => [...items, item]);
    const clearPending = () => setQueue(items => items.filter(item => item.selection));
    const refresh = () => void desktop.getSettings().then(s => {
      if (!run.signal.aborted) setBound(s.widget_bound_bot_id);
    }).catch(() => {});
    refresh();
    window.addEventListener('focus', refresh, { signal: run.signal });
    // M1 binding changes in the floating menu don't emit a settings event.
    const timer = setInterval(refresh, 3000);
    void Promise.all([
      listen('desktop-settings', run.signal, () => useAppStore.getState().setSettingsOpen(true, 'general')),
      listen('desktop-pac', run.signal, enqueue),
      listen('desktop-voice', run.signal, data => enqueue({ ...data, autoVoiceOnPac: true })),
      listen('desktop-message', run.signal, ({ botId, text }) => {
        const bot = useAppStore.getState().bots.find(b => b.bot_id === botId);
        if (!bot || !text.trim()) return;
        select(bot);
        void submitChatTurn(bot.main_thread_id || bot.thread_id, { text }).catch(() => toast.error('Could not send message'));
      }),
      // Spotlight owns its picker. Composer requests have their own correlated listeners.
      listen('point://completed', run.signal, selection => {
        const { botId } = selection;
        if (selection.requestId || !botId) return;
        const key = selectionKey(selection);
        if (key && seen.has(key)) return;
        if (key) seen.add(key);
        enqueue({ botId, selection, autoVoiceOnPac: selection.entry?.toLowerCase() === 'voice' });
      }),
      listen('point://cancelled', run.signal, data => { if (!data.requestId) clearPending(); }),
      listen('point://failed', run.signal, data => {
        if (data.requestId) return;
        clearPending();
        toast.error('Could not capture the screen');
      }),
    ]).catch(() => { if (!run.signal.aborted) toast.error('Desktop events unavailable'); });
    return () => { run.abort(); clearInterval(timer); setQueue([]); };
  }, [epoch]);
  useEffect(() => {
    if (isDesktop()) void desktop.syncBots(bots.map(bot => {
      const { avatarFill, shape } = botAppearance(bot);
      return { id: bot.bot_id, name: botDisplayName(bot), color: avatarFill, shape, eyes: 'pill' };
    })).catch(() => {});
  }, [bots]);
  useEffect(() => {
    if (isDesktop()) void desktop.setWidgetExpression(expression).catch(() => {});
  }, [expression]);
  const target = trigger && bots.find(b => voiceThread
    ? (b.main_thread_id || b.thread_id) === voiceThread : b.bot_id === trigger.botId);
  useEffect(() => {
    if (!trigger || !target) return;
    if (target !== active) { select(target); return; }
    if (!voiceThread && trigger.autoVoiceOnPac) openVoice();
    if (!trigger.selection) consume();
  }, [trigger, active, target, voiceThread]);
  if (trigger?.selection && (!trigger.autoVoiceOnPac || voiceThread) && active && target === active) {
    return { selection: trigger.selection, consume };
  }
}
