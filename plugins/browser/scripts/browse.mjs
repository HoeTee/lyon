#!/usr/bin/env node
/**
 * Lysen built-in headless browser CLI powered by Playwright Chromium.
 * Works out-of-the-box in the Debian Bookworm workspace image by honoring
 * PLAYWRIGHT_BROWSERS_PATH and NODE_PATH.
 *
 * Usage:
 *   node browse.mjs open <url> [--wait <ms>]
 *   node browse.mjs text <url> [--wait <ms>] [--max <chars>]
 *   node browse.mjs screenshot <url> <out.png> [--full] [--width <px>] [--height <px>] [--wait <ms>]
 *   node browse.mjs eval <url> <js_expression> [--wait <ms>]
 */

import { createRequire } from 'node:module';
import path from 'node:path';
import fs from 'node:fs';

function loadPlaywright() {
  const require = createRequire(import.meta.url);
  const candidates = [];
  if (process.env.NODE_PATH) {
    for (const p of process.env.NODE_PATH.split(path.delimiter)) {
      if (p.trim()) candidates.push(path.join(p.trim(), 'playwright'));
    }
  }
  candidates.push('playwright', '/usr/local/lib/node_modules/playwright', '/usr/lib/node_modules/playwright');

  let lastErr;
  for (const mod of candidates) {
    try {
      return require(mod);
    } catch (err) {
      lastErr = err;
    }
  }
  throw new Error(
    `Playwright module not found (NODE_PATH=${process.env.NODE_PATH || '<unset>'}). ` +
      `Ensure this runs in a Lysen cloud workspace or install playwright: ${lastErr?.message || lastErr}`
  );
}

function parseFlags(args) {
  const positional = [];
  const flags = {};
  for (let i = 0; i < args.length; i++) {
    const a = args[i];
    if (a === '--full') {
      flags.full = true;
    } else if (a.startsWith('--') && i + 1 < args.length) {
      flags[a.slice(2)] = args[++i];
    } else {
      positional.push(a);
    }
  }
  return { positional, flags };
}

function validateURL(raw) {
  let u;
  try {
    u = new URL(raw);
  } catch {
    throw new Error(`Invalid URL: ${raw}`);
  }
  if (u.protocol !== 'http:' && u.protocol !== 'https:') {
    throw new Error(`Unsupported URL protocol: ${u.protocol} (only http/https allowed)`);
  }
  return u.toString();
}

async function withPage(url, flags, fn) {
  const { chromium } = loadPlaywright();
  const width = Number.parseInt(flags.width || '1280', 10) || 1280;
  const height = Number.parseInt(flags.height || '800', 10) || 800;
  const waitMs = Number.parseInt(flags.wait || '0', 10) || 0;
  const timeoutMs = Number.parseInt(flags.timeout || '30000', 10) || 30000;

  const launchOpts = {
    headless: true,
    args: [
      '--no-sandbox',
      '--disable-setuid-sandbox',
      '--disable-dev-shm-usage',
      '--disable-gpu',
    ],
  };

  const browser = await chromium.launch(launchOpts);
  try {
    const context = await browser.newContext({
      viewport: { width, height },
      locale: flags.locale || 'zh-CN',
    });
    const page = await context.newPage();
    page.setDefaultTimeout(timeoutMs);
    const resp = await page.goto(url, { waitUntil: 'domcontentloaded', timeout: timeoutMs });
    await page.waitForLoadState('networkidle', { timeout: Math.min(8000, timeoutMs) }).catch(() => {});
    if (waitMs > 0) {
      await page.waitForTimeout(Math.min(waitMs, 30000));
    }
    return await fn(page, resp);
  } finally {
    await browser.close();
  }
}

async function main() {
  const [cmd, ...rest] = process.argv.slice(2);
  if (!cmd || cmd === '-h' || cmd === '--help') {
    console.log(
      'Usage:\n' +
        '  browse.mjs open <url> [--wait <ms>]\n' +
        '  browse.mjs text <url> [--wait <ms>] [--max <chars>]\n' +
        '  browse.mjs screenshot <url> <out.png> [--full] [--width <px>] [--height <px>]\n' +
        '  browse.mjs eval <url> <js_expression>'
    );
    process.exit(0);
  }

  const { positional, flags } = parseFlags(rest);
  const rawURL = positional[0];
  if (!rawURL) {
    throw new Error(`Command "${cmd}" requires a <url> argument`);
  }
  const url = validateURL(rawURL);

  switch (cmd) {
    case 'open': {
      const result = await withPage(url, flags, async (page, resp) => {
        const title = await page.title();
        const text = await page.evaluate(() => (document.body?.innerText || '').trim());
        const links = await page.evaluate(() =>
          Array.from(document.querySelectorAll('a[href]'))
            .slice(0, 20)
            .map((a) => ({ text: (a.textContent || '').trim().slice(0, 80), href: a.href }))
        );
        return {
          status: resp ? resp.status() : 0,
          url: page.url(),
          title,
          excerpt: text.slice(0, 4000),
          links,
        };
      });
      console.log(JSON.stringify(result, null, 2));
      break;
    }

    case 'text': {
      const maxChars = Number.parseInt(flags.max || '20000', 10) || 20000;
      const result = await withPage(url, flags, async (page) => {
        const title = await page.title();
        const text = await page.evaluate(() => (document.body?.innerText || '').trim());
        return { title, url: page.url(), text: text.slice(0, maxChars) };
      });
      console.log(`# ${result.title}\nURL: ${result.url}\n\n${result.text}`);
      break;
    }

    case 'screenshot': {
      const outPath = positional[1] || 'screenshot.png';
      const absOut = path.resolve(outPath);
      fs.mkdirSync(path.dirname(absOut), { recursive: true });
      const result = await withPage(url, flags, async (page, resp) => {
        const title = await page.title();
        await page.screenshot({ path: absOut, fullPage: Boolean(flags.full) });
        const stat = fs.statSync(absOut);
        return {
          status: resp ? resp.status() : 0,
          url: page.url(),
          title,
          path: absOut,
          bytes: stat.size,
          full_page: Boolean(flags.full),
        };
      });
      console.log(JSON.stringify(result, null, 2));
      break;
    }

    case 'eval': {
      const expr = positional[1];
      if (!expr) {
        throw new Error('Command "eval" requires <js_expression>');
      }
      const result = await withPage(url, flags, async (page) => {
        const value = await page.evaluate((code) => {
          // eslint-disable-next-line no-eval
          return (0, eval)(code);
        }, expr);
        return { url: page.url(), value };
      });
      console.log(JSON.stringify(result, null, 2));
      break;
    }

    default:
      throw new Error(`Unknown command "${cmd}". Expected: open | text | screenshot | eval`);
  }
}

main().catch((err) => {
  console.error(JSON.stringify({ error: err?.message || String(err) }));
  process.exit(1);
});
