import { Context } from '@deepseek-ai/cordis';
import { CoreStateService } from './core-state.js';
import { GoPluginLoaderService } from './go-plugin-loader.js';
import { ToolRegistryService } from './tool-registry.js';

export * from './types.js';
export * from './tool-registry.js';
export * from './go-plugin-loader.js';
export * from './core-state.js';
export * from './gateway.js';

/**
 * Bootstraps a Lyon Platform Core instance powered by @deepseek-ai/cordis.
 */
export async function createLyonPlatform(): Promise<Context> {
  const ctx = new Context();
  ctx.plugin(ToolRegistryService);
  ctx.plugin(CoreStateService);
  ctx.plugin(GoPluginLoaderService);
  await new Promise<void>((resolve) => {
    ctx.inject(['tools', 'state', 'goPlugins'], () => {
      resolve();
    });
  });
  return ctx;
}
