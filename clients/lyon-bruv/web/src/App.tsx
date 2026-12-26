import { useEffect } from 'react';
import { Toaster } from 'sonner';
import { Loader2 } from 'lucide-react';
import { api } from './api/client';
import { useAppStore } from './state/store';
import { AuthView } from './views/AuthView';
import { WorkbenchView } from './views/WorkbenchView';
import { ErrorBoundary } from './components/common/ErrorBoundary';

export function App() {
  const authChecked = useAppStore((s) => s.authChecked);
  const user = useAppStore((s) => s.user);
  const theme = useAppStore((s) => s.theme);
  const setCapabilities = useAppStore((s) => s.setCapabilities);
  const setAuthState = useAppStore((s) => s.setAuthState);

  useEffect(() => {
    const system = window.matchMedia('(prefers-color-scheme: dark)');
    const apply = () => {
      const dark = theme === 'system' ? system.matches : theme === 'dark';
      document.documentElement.classList.toggle('dark', dark);
      document.querySelector('meta[name="theme-color"]')?.setAttribute('content', dark ? '#0e0e0e' : '#f5f5f5');
    };
    apply();
    if (theme !== 'system') return;
    system.addEventListener('change', apply);
    return () => system.removeEventListener('change', apply);
  }, [theme]);

  useEffect(() => {
    let cancelled = false;
    const init = async () => {
      // Negotiate /v1/capabilities first (detects cookie_auth, features)
      await api
        .getCapabilities()
        .then((caps) => {
          if (!cancelled) setCapabilities(caps);
        })
        .catch(() => {});

      try {
        const me = await api.getMe();
        if (!cancelled) setAuthState(me, true);
      } catch {
        if (!cancelled) setAuthState(null, true);
      }
    };
    void init();
    return () => {
      cancelled = true;
    };
  }, [setAuthState, setCapabilities]);

  return (
    <ErrorBoundary regionName="root">
      <div className="h-full w-full">
        {!authChecked ? (
          <div className="flex h-full items-center justify-center bg-[var(--bg-canvas)]">
            <Loader2 className="h-5 w-5 animate-spin text-[var(--text-muted)]" />
          </div>
        ) : user ? (
          <WorkbenchView />
        ) : (
          <AuthView
            onAuthenticated={() => {
              void api
                .getCapabilities()
                .then((caps) => setCapabilities(caps))
                .catch(() => {});
              void api
                .getMe()
                .then((me) => setAuthState(me, true))
                .catch(() => {});
            }}
          />
        )}
        <Toaster position="top-center" richColors theme={theme} />
      </div>
    </ErrorBoundary>
  );
}

export default App;
