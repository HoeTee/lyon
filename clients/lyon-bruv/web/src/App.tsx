import { logoutPending, signOut } from './state/logout';
import { useEffect, useState } from 'react';
import { Toaster } from 'sonner';
import { Loader2 } from 'lucide-react';
import { api, APIError } from './api/client';
import { useAppStore } from './state/store';
import { AuthView } from './views/AuthView';
import { WorkbenchView } from './views/WorkbenchView';
import { ErrorBoundary } from './components/common/ErrorBoundary';

export function App() {
  const [offline, setOffline] = useState(false);
  const [attempt, setAttempt] = useState(0);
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

      if (cancelled) return;
      if (logoutPending()) {
        setAuthState(null);
        await signOut();
        return;
      }
      try {
        const me = await api.getMe();
        if (!cancelled) setAuthState(me, true);
      } catch (error) {
        if (cancelled) return;
        if (error instanceof APIError && [401, 403].includes(error.status)) setAuthState(null, true);
        else setOffline(true);
      }
    };
    void init();
    return () => {
      cancelled = true;
    };
  }, [setAuthState, setCapabilities, attempt]);

  return (
    <ErrorBoundary regionName="root">
      <div className="h-full w-full">
        {!authChecked ? (
          <div className="flex h-full items-center justify-center bg-[var(--bg-canvas)]">
            {offline ? <button onClick={() => { setOffline(false); setAttempt(n => n + 1); }}>Retry session check / 重试</button>
              : <Loader2 className="h-5 w-5 animate-spin text-[var(--text-muted)]" />}
          </div>
        ) : user ? (
          <WorkbenchView key={user.user_id} />
        ) : (
          <AuthView
            onAuthenticated={() => {
              void api
                .getCapabilities()
                .then((caps) => setCapabilities(caps))
                .catch(() => {});
            }}
          />
        )}
        <Toaster position="top-center" offset={64} mobileOffset={64} richColors theme={theme} />
      </div>
    </ErrorBoundary>
  );
}

export default App;
