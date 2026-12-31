import type { Page, TestInfo } from '@playwright/test';

// Render only panel geometry. Even a login redirect or a new overlay must be safe.
export async function maskedScreenshot(page: Page, info: TestInfo) {
  const panels = await page.locator('aside, main, main textarea').evaluateAll(elements =>
    elements.map(element => {
      const { x, y, width, height } = element.getBoundingClientRect();
      return { x, y, width, height };
    }));
  if (!panels.length) throw new Error('No workbench panels to capture');
  const outline = await page.context().browser()!.newPage({ viewport: page.viewportSize() });
  try {
    await outline.evaluate(rects => {
      for (const { x, y, width, height } of rects) {
        const box = document.createElement('div');
        box.style.cssText = `position:fixed;left:${x}px;top:${y}px;width:${width}px;height:${height}px;box-sizing:border-box;border:2px solid #456;background:#4562`;
        document.body.append(box);
      }
    }, panels);
    await outline.screenshot({ path: info.outputPath('masked-layout.png') });
  } finally {
    await outline.close();
  }
}
