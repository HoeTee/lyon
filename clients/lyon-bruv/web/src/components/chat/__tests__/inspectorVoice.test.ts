// @vitest-environment jsdom
import { act, createElement } from 'react';
import { createRoot } from 'react-dom/client';
import { expect, it, vi } from 'vitest';
import { api } from '../../../api/client';
import type { Bot } from '../../../api/types';
import { useAppStore } from '../../../state/store';
import { DetailsDrawer } from '../../drawer/DetailsDrawer';

it('portals the Inspector picker, allows toast activation, and closes on Escape or outside input', async () => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true);
  const initial = useAppStore.getState();
  const container = document.body.appendChild(document.createElement('div'));
  const root = createRoot(container);
  const toast = document.body.appendChild(document.createElement('div'));
  toast.dataset.sonnerToast = '';
  const play = toast.appendChild(document.createElement('button'));
  vi.spyOn(api, 'listSchedules').mockResolvedValue([]);
  vi.spyOn(api, 'listWorkspaces').mockResolvedValue([]);
  vi.spyOn(api, 'listAudioVoices').mockResolvedValue({ voices: [], default_voice: '', num_speakers: 0 });
  const wake = vi.spyOn(api, 'wakeCloudComputer');
  useAppStore.setState({ locale: 'en-US', drawerTab: 'activity', voiceEngine: 'cloud', speechProviderId: 'p' });
  try {
    await act(async () => root.render(createElement(DetailsDrawer, {
      bot: { bot_id: 'test', slug: 'test' } as Bot, onVoice: vi.fn(), onWatch: vi.fn(),
    })));
    const trigger = container.querySelector<HTMLButtonElement>('[aria-haspopup="dialog"]')!;
    expect(container.textContent).toContain("Ask me to get to work");
    expect(container.textContent).toContain("Bot's computer");
    expect(container.textContent).not.toMatch(/Suggested|Schedules/);
    expect(trigger.textContent).not.toContain('·');
    expect(wake).not.toHaveBeenCalled();
    await act(async () => trigger.click());
    const menu = document.body.querySelector('[data-popover]');
    expect(menu?.parentNode).toBe(document.body);
    await act(async () => {
      play.dispatchEvent(new Event('pointerdown', { bubbles: true }));
      play.focus();
      play.click();
    });
    expect(menu?.isConnected).toBe(true);
    await act(async () => { document.dispatchEvent(new KeyboardEvent('keydown', { key: 'Escape', bubbles: true })); });
    expect(menu?.isConnected).toBe(false);
    expect(document.activeElement).toBe(trigger);
    await act(async () => trigger.click());
    await act(async () => { container.dispatchEvent(new Event('pointerdown', { bubbles: true })); });
    expect(trigger.getAttribute('aria-expanded')).toBe('false');
  } finally {
    await act(async () => root.unmount());
    container.remove();
    toast.remove();
    useAppStore.setState(initial);
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  }
});
