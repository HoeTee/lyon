import { defineConfig } from 'vitest/config';

export default defineConfig({
  test: {
    environment: 'node',
    css: { include: /index\.css/ },
    setupFiles: ['./src/i18n/__tests__/setup.ts'],
    include: ['src/**/__tests__/*.test.{ts,tsx}'],
  },
});
