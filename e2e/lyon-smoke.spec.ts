import { test as base, expect, type Page } from '@playwright/test';

function monitor(page: Page) {
  const errors = { pageerrors: 0, consoleErrors: 0 };
  page.on('pageerror', () => errors.pageerrors++);
  page.on('console', message => { if (message.type() === 'error') errors.consoleErrors++; });
  return errors;
}

const test = base.extend({
  page: async ({ page }, use) => {
    const errors = monitor(page);
    await use(page);
    expect(errors).toEqual({ pageerrors: 0, consoleErrors: 0 });
    console.log('0 pageerrors, 0 console errors');
  },
});

test('health', async ({ request }) => {
  const response = await request.get('/healthz', { maxRedirects: 0 });
  expect(response.status()).toBe(200);
  expect(response.headers()['content-type']).toBe('application/json; charset=utf-8');
  expect(await response.text()).toBe('{"status":"ok"}\n');
});

test('workbench boot', async ({ page }) => {
  expect((await page.goto('/'))?.ok()).toBe(true);
  await expect(page.locator('main textarea')).toBeVisible();
  await expect(page.locator('aside nav[aria-label]')).toBeVisible();
});

test('blank right-click suppressed; message and editor text select, sidebar does not', async ({ page }) => {
  await page.goto('/');
  const message = page.locator('main [data-index] p:visible').filter({ hasText: /\S/ }).first();
  await message.dblclick({ position: { x: 6, y: 10 } });
  expect(await page.evaluate(() => getSelection()?.toString().trim())).toBeTruthy();
  const editor = page.locator('main textarea');
  await editor.fill('Lyon selection');
  await editor.press('ControlOrMeta+a');
  expect(await editor.evaluate(el => {
    const input = el as HTMLTextAreaElement;
    return input.value.slice(input.selectionStart, input.selectionEnd);
  })).toBe('Lyon selection');
  await editor.press('ArrowRight');
  const button = page.locator('nav [data-bot-entry] button[aria-haspopup="menu"]').first();
  await button.hover();
  const box = (await button.boundingBox())!;
  await page.mouse.move(box.x + 2, box.y + box.height / 2);
  await page.mouse.down();
  await page.mouse.move(box.x + box.width - 2, box.y + box.height / 2, { steps: 10 });
  await page.mouse.up();
  expect(await page.evaluate(() => String(getSelection()))).toBe('');

  const point = await page.locator('main').evaluate(main => {
    window.addEventListener('contextmenu', event => {
      // Inspect after all listeners, even when the app stops propagation.
      setTimeout(() => { main.dataset.qaBlocked = String(event.isTrusted && event.defaultPrevented); });
    }, { capture: true, once: true });
    const rect = main.getBoundingClientRect();
    for (let y = rect.top + 80; y < rect.bottom - 80; y += 30) {
      const x = rect.left + 12;
      const el = document.elementFromPoint(x, y);
      if (el && main.contains(el) && el.matches('main, div, section') &&
          !el.closest('button, a, [role="button"]') &&
          !Array.from(el.childNodes).some(n => n.nodeType === Node.TEXT_NODE && n.textContent?.trim())) return { x, y };
    }
    throw Error('No blank workbench area');
  });
  await page.mouse.click(point.x, point.y, { button: 'right' });
  await expect(page.locator('main')).toHaveAttribute('data-qa-blocked', 'true');
});

test('sidebar context menu moves an unpinned bot into a named section', async ({ page }) => {
  await page.goto('/');
  const bot = page.locator('nav [data-bot-entry]:not([data-pin] *)').first();
  const id = await bot.getAttribute('data-bot-entry');
  await bot.locator('button[aria-haspopup="menu"]').click({ button: 'right' });
  const menu = page.locator('[data-sidebar-menu][role="menu"]');
  await expect(menu).toBeVisible();
  const hasSections = await page.locator('nav section').count();
  if (hasSections) await menu.getByRole('menuitem', { name: /^(Move to|移动到)$/ }).click();
  await menu.getByRole('menuitem', { name: hasSections ? /^(New section|新建分组)$/ : /^(Move to new section|移动到新分组)$/ }).click();
  const edit = page.locator('nav input[data-sidebar-edit]');
  await edit.fill('Lyon QA');
  await edit.press('Enter');
  await expect(page.locator('nav section[aria-label="Lyon QA"] [data-bot-entry]')).toHaveAttribute('data-bot-entry', id!);
  await expect(menu).toBeHidden();
});

test('composer + actions and voice session entry', async ({ page }) => {
  await page.goto('/');
  const plus = page.getByRole('button', { name: /^(Composer actions|输入框操作)$/ });
  await plus.click();
  await expect(plus).toHaveAttribute('aria-expanded', 'true');
  await expect(page.locator('[data-popover]').getByText(/Attach files|添加文件/)).toBeVisible();
  await plus.click();
  await expect(plus).toHaveAttribute('aria-expanded', 'false');
  const voice = page.getByRole('button', { name: /^(Start voice chat|开始语音聊天)$/ });
  await expect(voice).toBeVisible();
  await expect(voice).toBeEnabled();
});
