import { defineConfig } from 'vitest/config';

export default defineConfig({
  test: {
    environment: 'node',
    setupFiles: ['./src/i18n/__tests__/setup.ts'],
    include: ['src/**/__tests__/*.test.ts'],
  },
});
