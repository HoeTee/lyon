import { useEffect, useState } from 'react';
import { toast } from 'sonner';
import type { Bot } from '../api/types';
import { botDisplayName } from '../components/common/Avatar';
import { isBotWorking, submitChatTurn, useAppStore } from '../state/store';
import { botAppearance } from '../utils/botAppearance';
import { desktop, isDesktop, listen, type DesktopTrigger, type PointSelection } from './desktop';

export function useDesktop(bots: Bot[], active: Bot | undefined, voiceThread: string | undefined,
  select: (bot: Bot) => void, openVoice: () => void) {
  const [trigger, setTrigger] = useState<DesktopTrigger & { selection?: PointSelection }>();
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
    const refresh = () => void desktop.getSettings().then(s => {
      if (!run.signal.aborted) setBound(s.widget_bound_bot_id);
    }).catch(() => {});
    refresh();
    window.addEventListener('focus', refresh, { signal: run.signal });
    // M1 binding changes in the floating menu don't emit a settings event.
    const timer = setInterval(refresh, 3000);
    void Promise.all([
      listen('desktop-settings', run.signal, () => useAppStore.getState().setSettingsOpen(true, 'general')),
      listen('desktop-pac', run.signal, setTrigger),
      listen('desktop-voice', run.signal, data => setTrigger({ ...data, autoVoiceOnPac: true })),
      listen('desktop-message', run.signal, ({ botId, text }) => {
        const bot = useAppStore.getState().bots.find(b => b.bot_id === botId);
        if (!bot || !text.trim()) return;
        select(bot);
        void submitChatTurn(bot.main_thread_id || bot.thread_id, { text }).catch(() => toast.error('Could not send message'));
      }),
      // Spotlight owns its picker. Composer requests have their own correlated listeners.
      listen('point://completed', run.signal, selection => {
        if (selection.requestId || !selection.botId) return;
        setTrigger({ botId: selection.botId, selection, autoVoiceOnPac: selection.entry?.toLowerCase() === 'voice' });
      }),
      listen('point://failed', run.signal, data => { if (!data.requestId) toast.error('Could not capture the screen'); }),
    ]).catch(() => { if (!run.signal.aborted) toast.error('Desktop events unavailable'); });
    return () => { run.abort(); clearInterval(timer); setTrigger(undefined); };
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
    if (!trigger.selection) setTrigger(undefined);
  }, [trigger, active, target, voiceThread]);
  if (trigger?.selection && (!trigger.autoVoiceOnPac || voiceThread) && active && target === active) {
    return { selection: trigger.selection, consume: () => setTrigger(undefined) };
  }
}
