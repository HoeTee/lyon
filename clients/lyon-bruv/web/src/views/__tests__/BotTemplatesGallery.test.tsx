// @vitest-environment jsdom
import { act } from 'react';
import { createRoot, type Root } from 'react-dom/client';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { toast, type Action } from 'sonner';
import { api } from '../../api/client';
import css from '../../index.css?raw';
import type { Bot, BotTemplateDetail } from '../../api/types';
import { useAppStore } from '../../state/store';
import type { Knowledge } from '../../state/botKnowledge';
import { DuplicateBot } from '../botCreation';
import { MarketplaceModal } from '../MarketplaceModal';
import { CreateAssistantModal } from '../CreateAssistantModal';

const templates = ['Scout', 'Engineer Supervisor', 'Sketch', 'Atlas', 'Guide'].map((display_name, i) => ({
  id: `id/${i}`, slug: display_name.toLowerCase(), display_name, featured: i < 4, author: i ? 'Mina' : 'Lyon Team',
  teams: i === 1 ? ['研发'] : [],
  category: i ? 'design' : 'research', description: 'Find sources. Never publish.', required_apps: ['Docs'],
}));
const detail: BotTemplateDetail = { ...templates[0], instructions: 'Check all citations.', seed_memories: ['Source standards'],
  guardrails_note: 'Ask before editing.', playbooks: [{ name: 'Review', instructions: 'Use when checking a draft.' }],
  routines: [{ name: 'Daily digest', cron: '0 9 * * *', timezone: 'UTC', prompt: 'List updates.' }] };
const receipt = {
  bot: { id: 'new', display_name: 'My Scout', main_thread_id: 'fresh', avatar_shape: 'hexagon', avatar_color: '#F07B32', accent_tint: '#F07B3226' },
  thread_id: 'fresh', missing_apps: ['Docs'], installed_skills: [], created_routines: 1,
};
let root: Root, host: HTMLElement;
const click = async (text: string) => act(async () => {
  const button = [...host.querySelectorAll('button')].find(b => !b.closest('[hidden],[inert]') && b.textContent?.startsWith(text));
  expect(button, text).toBeDefined();
  button!.click();
});
function type(selector: string, value: string) {
  const el = host.querySelector<HTMLInputElement>(selector)!;
  act(() => {
    Object.getOwnPropertyDescriptor(HTMLInputElement.prototype, 'value')!.set!.call(el, value);
    el.dispatchEvent(new Event('input', { bubbles: true }));
  });
}
beforeEach(() => {
  vi.stubGlobal('IS_REACT_ACT_ENVIRONMENT', true);
  useAppStore.getState().resetSessionState();
  useAppStore.setState({ locale: 'en-US', capabilities: null });
  host = document.body.appendChild(document.createElement('div'));
  root = createRoot(host);
  vi.spyOn(api, 'listBotTemplates').mockResolvedValue({ templates, categories: [{ id: 'featured', label: 'Featured', count: 4 }, { id: 'lyon_team', label: 'From Lyon Team' }, { id: 'research', label: 'Research' }] });
  vi.spyOn(api, 'getBotTemplate').mockResolvedValue(detail);
});
afterEach(() => {
  act(() => root.unmount());
  host.remove();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

it('keeps search focus and unchecked switch contrast above 3:1 in both themes', () => {
  function luminance(hex: string) {
    const [r, g, b] = hex.match(/../g)!.map(pair => {
      const c = parseInt(pair, 16) / 255;
      return c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4;
    });
    return 0.2126 * r + 0.7152 * g + 0.0722 * b;
  }
  for (const [selector, property] of [['.template-search:focus-within', 'outline'], ['.template-preview [role=switch]', 'background']]) {
    const rule = css.split('}').find(block => block.includes(selector) && block.includes(`${property}:`))!;
    const token = rule.match(new RegExp(`${property}:[^;]*var\\((--[\\w-]+)\\)`))![1];
    for (const [theme, surface] of [[':root', 'ffffff'], ['.dark', '202020']]) {
      const block = css.split(`${theme} {`)[1].split('}')[0];
      const color = block.match(new RegExp(`${token}:\\s*#([\\da-f]{6})`, 'i'))![1];
      const [low, high] = [color, surface].map(luminance).sort((a, b) => a - b);
      expect((high + 0.05) / (low + 0.05)).toBeGreaterThanOrEqual(3);
    }
  }
});

it('switches inside Apps, filters by category and maker, restores search and scroll after detail', async () => {
  await act(async () => root.render(<MarketplaceModal knowledge={{} as Knowledge} />));
  const dialog = host.querySelector('[role=dialog]');
  await click('Bot templates');
  expect(host.querySelector('[role=dialog]')).toBe(dialog);
  expect(host.querySelectorAll('.template-showcase article')).toHaveLength(4);
  expect(host.querySelectorAll('.template-list article')).toHaveLength(5);
  await click('Featured');
  expect(host.querySelectorAll('.template-row')).toHaveLength(4);
  type('[type=search]', '研发');
  expect(host.querySelector('.template-list')?.textContent).toContain('Engineer Supervisor');
  expect(host.querySelectorAll('.template-row')).toHaveLength(1);
  type('[type=search]', '');
  await click('Research');
  expect(host.querySelector('[placeholder="Search Research"]')).toBeTruthy();
  type('[type=search]', 'Mina');
  expect(host.textContent).toContain('No templates match “Mina”');
  await click('Clear search');
  expect(host.querySelectorAll('.template-row')).toHaveLength(1);
  type('[type=search]', 'Lyon');
  const catalog = host.querySelector('.template-catalog')!;
  catalog.scrollTop = 110;
  await click('Scout');
  expect(api.getBotTemplate).toHaveBeenCalledWith('id/0');
  for (const text of ['Check all citations.', 'Use when checking a draft.', '0 9 * * * · UTC', 'Paused by default', 'Ask before editing.', 'Docs']) {
    expect(host.querySelector('.template-detail')?.textContent).toContain(text);
  }
  await click('Add to Lyon');
  await click('Cancel');
  await click('Back to templates');
  expect(host.querySelector('[aria-pressed=true]')?.textContent).toBe('Research');
  expect(host.querySelector<HTMLInputElement>('[type=search]')?.value).toBe('Lyon');
  expect(host.querySelector('.template-catalog')?.scrollTop).toBe(110);
  await click('Apps');
  expect(host.querySelector('[role=dialog]')).toBe(dialog);
});

it('previews directly, reuses only unchanged attempts, then offers targeted app setup', async () => {
  const bot = { bot_id: receipt.bot.id, slug: 'scout', main_thread_id: 'fresh', thread_id: 'fresh' } as Bot;
  const install = vi.spyOn(api, 'installBotTemplate').mockRejectedValueOnce(new Error()).mockRejectedValueOnce(new Error())
    .mockResolvedValue(receipt);
  vi.spyOn(api, 'listBots').mockResolvedValue([bot]);
  const success = vi.spyOn(toast, 'success');
  const select = vi.fn();
  useAppStore.getState().setCreateAssistantOpen(true);
  await act(async () => root.render(<CreateAssistantModal select={select} />));
  await click('From template');
  await click('Add');
  expect(host.querySelector('.template-detail')).toBeNull();
  const form = host.querySelector('form')!;
  act(() => form.querySelector<HTMLButtonElement>('[data-disclosure] > button')!.click());
  expect(form.textContent).toContain('Check all citations.');
  expect(form.textContent).toContain('Source standards');
  const toggle = form.querySelector<HTMLInputElement>('[role=switch]')!;
  expect(toggle.checked).toBe(false);
  await click('Add Bot');
  await click('Add Bot');
  expect(install.mock.calls[0]).toEqual(install.mock.calls[1]);
  expect(install.mock.calls[0][1]).toMatchObject({ display_name: 'Scout', enable_routines: false });
  install.mockRejectedValueOnce(new Error());
  act(() => toggle.click());
  await click('Add Bot');
  expect(install.mock.calls[2][1].request_id).not.toBe(install.mock.calls[0][1].request_id);
  type('form input:not([type])', 'My Scout');
  await click('Add Bot');
  expect(install).toHaveBeenLastCalledWith('id/0', { request_id: expect.stringMatching(/^[\da-f]{8}-[\da-f]{4}-7[\da-f]{3}-[89ab][\da-f]{3}-[\da-f]{12}$/), display_name: 'My Scout', enable_routines: true });
  expect(install.mock.calls[3][1].request_id).not.toBe(install.mock.calls[2][1].request_id);
  expect(api.listBots).toHaveBeenCalledOnce();
  expect(select.mock.calls[0][0]).toBe(bot);
  expect(useAppStore.getState().bots).toEqual([bot]);
  expect(host.querySelector('[role=dialog]')).toBeNull();
  const action = success.mock.calls[0][1]?.action as Action;
  expect(action.label).toBe('Connect apps');
  act(() => { action.onClick({} as React.MouseEvent<HTMLButtonElement>); });
  expect(useAppStore.getState()).toMatchObject({ marketplaceOpen: true, marketplaceTarget: 'new' });
});

it('localizes the catalog and recovers from a failed load', async () => {
  useAppStore.setState({ locale: 'zh-CN', capabilities: { api_major: 1, contract_version: '1', features: { bot_templates: true } } });
  vi.mocked(api.listBotTemplates).mockRejectedValueOnce(new Error());
  await act(async () => root.render(<MarketplaceModal knowledge={{} as Knowledge} />));
  expect(host.querySelector('[role=dialog]')?.ariaLabel).toBe('连接应用');
  await click('助手模板');
  await act(async () => host.querySelector<HTMLButtonElement>('[role=alert]')!.click());
  await click('Lyon 团队出品');
  expect(host.querySelectorAll('.template-row')).toHaveLength(1);
  await click('研究');
  expect(host.querySelector('[placeholder="搜索「研究」中的模板"]')).toBeTruthy();
});

it('hides the gallery switch on servers that disable templates', async () => {
  useAppStore.setState({ capabilities: { api_major: 1, contract_version: '1', features: { bot_templates: false } } });
  await act(async () => root.render(<MarketplaceModal knowledge={{} as Knowledge} />));
  expect(host.textContent).not.toContain('Bot templates');
  expect(api.listBotTemplates).not.toHaveBeenCalled();
});

async function openGallery(kind: string, select = vi.fn()) {
  const create = kind === 'create';
  await act(async () => {
    if (create) useAppStore.getState().setCreateAssistantOpen(true);
    else useAppStore.getState().setMarketplaceOpen(true);
    root.render(create ? <CreateAssistantModal select={select} /> : <MarketplaceModal knowledge={{} as Knowledge} />);
  });
  await click(create ? 'From template' : 'Bot templates');
  await click('Add');
}

it.each(['marketplace', 'create'])('locks %s until installation completes and normalizes a missing list entry', async kind => {
  let resolve!: (value: typeof receipt) => void;
  const install = vi.spyOn(api, 'installBotTemplate').mockImplementation(() => new Promise(done => { resolve = done; }));
  const list = vi.spyOn(api, 'listBots');
  if (kind === 'create') list.mockRejectedValue(new Error());
  else list.mockResolvedValue([]);
  const select = vi.fn();
  await openGallery(kind, select);
  await click('Add Bot');
  act(() => {
    (host.firstElementChild as HTMLElement).click();
    host.querySelector<HTMLButtonElement>('[aria-label="Close"]')!.click();
    host.querySelector<HTMLButtonElement>('[data-template-back]')!.click();
    host.querySelector('form')!.requestSubmit();
  });
  expect(kind === 'create' ? useAppStore.getState().createAssistantOpen : useAppStore.getState().marketplaceOpen).toBe(true);
  expect(host.querySelector('form')).toBeTruthy();
  expect(install).toHaveBeenCalledOnce();
  await act(async () => resolve(receipt));
  const state = useAppStore.getState();
  expect(state.bots).toEqual([expect.objectContaining({ bot_id: receipt.bot.id, slug: receipt.bot.id, main_thread_id: 'fresh',
    thread_id: 'fresh', lifecycle_status: 'ACTIVE', profile_json: expect.objectContaining({ display_name: 'My Scout', avatar_shape: 'hexagon' }) })]);
  expect(kind === 'create' ? select.mock.calls[0][0].bot_id : state.selectedBotId).toBe(receipt.bot.id);
  act(() => history.replaceState(null, '', '/'));
});

it.each(['marketplace', 'create'])('exits %s gallery when capability resolves false', async kind => {
  await openGallery(kind);
  act(() => useAppStore.getState().setCapabilities({ api_major: 1, contract_version: '1', features: { bot_templates: false } }));
  expect(host.querySelector('.templates')).toBeNull();
  expect(host.querySelector('[role=dialog]')).toBeTruthy();
  expect(host.textContent).not.toContain(kind === 'create' ? 'From template' : 'Bot templates');
});

it('ignores stale install navigation after the owner unmounts', async () => {
  let resolve!: (value: typeof receipt) => void;
  vi.spyOn(api, 'installBotTemplate').mockImplementation(() => new Promise(done => { resolve = done; }));
  vi.spyOn(api, 'listBots').mockResolvedValue([]);
  const select = vi.fn();
  await openGallery('create', select);
  await click('Add Bot');
  act(() => useAppStore.getState().setCreateAssistantOpen(false));
  await openGallery('create', select);
  act(() => host.querySelector('form')!.requestSubmit());
  expect(api.installBotTemplate).toHaveBeenCalledOnce();
  await act(async () => resolve(receipt));
  expect(select).not.toHaveBeenCalled();
  expect(useAppStore.getState().createAssistantOpen).toBe(true);
});

it('shares a pending duplicate across Share remounts and preserves its retry ID', async () => {
  let reject!: () => void;
  const duplicate = vi.spyOn(api, 'duplicateBot').mockImplementationOnce(() => new Promise((_, fail) => { reject = fail; }))
    .mockRejectedValue(new Error());
  const render = () => act(async () => root.render(<DuplicateBot bot={{ bot_id: 'source' } as Bot} dismiss={vi.fn()} />));
  await render();
  await click('Create a copy');
  act(() => root.render(null));
  await render();
  expect(host.querySelector('button')!.disabled).toBe(true);
  await click('Create a copy');
  expect(duplicate).toHaveBeenCalledOnce();
  await act(async () => reject());
  await click('Create a copy');
  expect(duplicate.mock.calls[1]).toEqual(duplicate.mock.calls[0]);
  act(() => useAppStore.getState().resetSessionState());
  await click('Create a copy');
  expect(duplicate.mock.calls[2][1]?.request_id).not.toBe(duplicate.mock.calls[0][1]?.request_id);
});

it('includes official, Lyon-authored and explicitly categorized team templates', async () => {
  vi.mocked(api.listBotTemplates).mockResolvedValue({ categories: [], templates: [
    { ...templates[0], author: 'Lyon Labs' }, { ...templates[1], author_badge: 'official' },
    { ...templates[2], category: 'lyon_team' }, templates[3],
  ] });
  await act(async () => root.render(<MarketplaceModal knowledge={{} as Knowledge} />));
  await click('Bot templates');
  await click('From Lyon Team');
  expect(host.querySelectorAll('.template-row')).toHaveLength(3);
  type('[type=search]', 'lyon_team');
  expect(host.querySelectorAll('.template-row')).toHaveLength(1);
  expect(host.querySelector('.template-list')?.textContent).toContain('Sketch');
});
