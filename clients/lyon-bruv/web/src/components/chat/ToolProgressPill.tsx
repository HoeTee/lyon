import type { Bot } from '../../api/types';
import { botAppearance } from '../../utils/botAppearance';
import { AssistantAvatar } from '../common/Avatar';

type Indicator = 'dots' | 'avatar' | 'static';

export function BotIndicator({ bot, indicator, size = 'md' }: { bot: Bot; indicator: Indicator; size?: 'sm' | 'md' | 'lg' }) {
  if (indicator !== 'dots') return <AssistantAvatar bot={bot} size={size} working={indicator === 'avatar'} />;
  return <span aria-hidden="true" style={{ '--bot-accent': botAppearance(bot).accent } as React.CSSProperties}
    className={`flex shrink-0 items-center justify-center gap-[5px] ${size === 'lg' ? 'size-14' : size === 'md' ? 'size-[38px]' : 'size-8'}`}>
    <i className="grok-dot" /><i className="grok-dot" /><i className="grok-dot" />
  </span>;
}

export function ToolProgressPill({ live }: {
  live?: { bot: Bot; label: string; indicator: Indicator; badge?: string };
}) {
  if (!live) return null;

  return (
    <div role="status" className="flex min-w-0 items-center gap-2 text-sm text-[var(--text-muted)]">
      <BotIndicator bot={live.bot} indicator={live.indicator} size="sm" />
      <span className="min-w-0 truncate">
        <span key={live.label} className={live.indicator !== 'static' ? 'grok-live-status' : undefined}>{live.label}</span>
      </span>
      {live.badge && <span className="grok-cloud-badge">{live.badge}</span>}
    </div>
  );
}
