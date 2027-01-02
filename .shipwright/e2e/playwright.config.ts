import { defineConfig } from '@playwright/test';

const live = process.env.LYON_E2E_URL;
const local = 'http://127.0.0.1:4173';

export default defineConfig({
  outputDir: '../evidence/e2e',
  reporter: 'list',
  use: {
    browserName: 'chromium', headless: true,
    launchOptions: { args: ['--use-fake-device-for-media-stream', '--use-fake-ui-for-media-stream'] },
    screenshot: live ? 'off' : 'only-on-failure',
    baseURL: live || local,
    storageState: live ? process.env.LYON_E2E_STORAGE_STATE : undefined,
  },
  webServer: live ? undefined : { command: 'node mock.mjs', url: local },
});
