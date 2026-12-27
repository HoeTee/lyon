import { useLayoutEffect, useRef } from 'react';
import type { Bot } from '../../api/types';
import { useAppStore } from '../../state/store';
import { BotEntry, type EntryProps } from './BotEntry';

type Slot = { node: HTMLElement; x: number; y: number; width: number };

export function PinnedBotGrid({ bots, dragging, ...entry }: EntryProps & { bots: Bot[]; dragging: boolean }) {
  const width = useAppStore(s => s.sidebarWidth);
  const grid = useRef<HTMLDivElement>(null);
  const exits = useRef<HTMLDivElement>(null);
  const previous = useRef(new Map<string, Slot>());
  const order = JSON.stringify(bots.map(bot => bot.bot_id));
  const previousOrder = useRef(order);
  useLayoutEffect(() => {
    const container = grid.current!;
    const layer = exits.current!;
    const animate = order !== previousOrder.current && !dragging && !!container.animate && !window.matchMedia?.('(prefers-reduced-motion: reduce)').matches;
    previousOrder.current = order;
    if (dragging || entry.rail) layer.replaceChildren();
    const timing = { duration: 220, easing: 'ease-out' };
    const next = new Map<string, Slot>();
    for (const node of container.querySelectorAll<HTMLElement>('[data-pin]')) {
      if (dragging) node.getAnimations?.().forEach(animation => animation.cancel());
      const id = node.dataset.pin!;
      const x = node.offsetLeft, y = node.offsetTop;
      next.set(id, { node, x, y, width: node.offsetWidth });
      const old = previous.current.get(id);
      if (animate && old && (old.x !== x || old.y !== y)) {
        node.animate([{ transform: `translate(${old.x - x}px, ${old.y - y}px)` }, { transform: 'none' }], timing);
      }
    }
    if (animate) for (const [id, slot] of previous.current) {
      if (next.has(id)) continue;
      const ghost = slot.node.cloneNode(true) as HTMLElement;
      Object.assign(ghost.style, { position: 'absolute', left: `${slot.x}px`, top: `${slot.y}px`, width: `${slot.width}px` });
      layer.append(ghost);
      const animation = ghost.animate([{ opacity: 1 }, { opacity: 0, transform: 'scale(.75)' }], timing);
      animation.onfinish = animation.oncancel = () => ghost.remove();
    }
    previous.current = next;
    const observer = typeof ResizeObserver !== 'undefined' && new ResizeObserver(() => {
      for (const slot of next.values()) {
        slot.x = slot.node.offsetLeft;
        slot.y = slot.node.offsetTop;
        slot.width = slot.node.offsetWidth;
      }
    });
    if (observer) observer.observe(container);
    return () => { if (observer) observer.disconnect(); };
  }, [order, width, dragging, entry.rail]);

  return <div className="relative">
    <div ref={grid} className={`flex flex-wrap justify-center ${bots.length ? 'pt-2 pb-1' : ''}`}>
      {bots.map(bot => <div key={bot.bot_id} data-pin={bot.bot_id} className="min-w-0 flex-none"
        style={{ flexBasis: entry.rail ? '100%' : `max(25%, ${Math.max(80, (width - 1) / 4)}px)` }}>
        <BotEntry {...entry} pinned bot={bot} />
      </div>)}
    </div>
    <div ref={exits} inert aria-hidden className="pointer-events-none absolute inset-0" />
  </div>;
}
