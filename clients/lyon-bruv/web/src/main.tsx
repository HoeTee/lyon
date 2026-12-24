import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import './index.css';
import { App } from './App';

// Apply saved theme before first paint (external module -> 100% CSP script-src 'self' compliant)
try {
  const saved = localStorage.getItem('lyon-bruv:theme');
  const dark = saved ? saved === 'dark' : false;
  document.documentElement.classList.toggle('dark', dark);
  const meta = document.querySelector('meta[name="theme-color"]');
  if (meta) meta.setAttribute('content', dark ? '#141414' : '#f5f5f5');
} catch {
  // Ignore storage restrictions
}

createRoot(document.getElementById('root')!).render(
  <StrictMode>
    <App />
  </StrictMode>,
);
