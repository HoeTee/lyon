import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import './index.css';
import { App } from './App';
import { loadLocale } from './i18n';
import { useAppStore } from './state/store';
import { applyUiScale, getUiScale } from './utils/uiScale';

applyUiScale(getUiScale());

// Apply saved theme before first paint (external module -> 100% CSP script-src 'self' compliant)
try {
  const saved = localStorage.getItem('lyon-bruv:theme');
  const dark = saved === 'system' ? matchMedia('(prefers-color-scheme: dark)').matches : saved !== 'light';
  document.documentElement.classList.toggle('dark', dark);
  const meta = document.querySelector('meta[name="theme-color"]');
  if (meta) meta.setAttribute('content', dark ? '#0e0e0e' : '#f5f5f5');
} catch {
  // Ignore storage restrictions
}

await loadLocale(useAppStore.getState().locale);
createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <App />
  </StrictMode>,
);
