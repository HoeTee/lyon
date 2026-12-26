import React, { useEffect, useRef, useState } from 'react';
import { Sparkles, Loader2, ChevronDown, Sun, Moon, Languages } from 'lucide-react';
import { toast } from 'sonner';
import { api, APIError } from '../api/client';
import type { AuthMethodItem } from '../api/types';
import { useAppStore } from '../state/store';
import { clearPendingLogout } from '../state/logout';
import { getMessages } from '../i18n';

interface AndroidBridge {
  openExternalUrl?: (url: string) => void;
}

function getAndroidBridge(): AndroidBridge | null {
  if (typeof window === 'undefined') return null;
  const w = window as unknown as { LyonAndroid?: AndroidBridge };
  if (w.LyonAndroid && typeof w.LyonAndroid.openExternalUrl === 'function') {
    return w.LyonAndroid;
  }
  return null;
}

function isAndroidWebView(): boolean {
  if (typeof navigator === 'undefined') return false;
  return Boolean(getAndroidBridge()) || /LyonBotAndroid/i.test(navigator.userAgent);
}

function GoogleMark() {
  return (
    <svg className="h-4 w-4 shrink-0" viewBox="0 0 24 24" aria-hidden="true">
      <path
        fill="#4285F4"
        d="M23.49 12.27c0-.79-.07-1.54-.2-2.27H12v4.3h6.45a5.52 5.52 0 0 1-2.39 3.62v3.01h3.87c2.26-2.08 3.56-5.15 3.56-8.66z"
      />
      <path
        fill="#34A853"
        d="M12 24c3.24 0 5.95-1.07 7.93-2.91l-3.87-3.01c-1.07.72-2.45 1.15-4.06 1.15-3.12 0-5.77-2.11-6.71-4.95H1.29v3.11A12 12 0 0 0 12 24z"
      />
      <path
        fill="#FBBC05"
        d="M5.29 14.28A7.2 7.2 0 0 1 4.91 12c0-.79.14-1.56.38-2.28V6.61H1.29A12 12 0 0 0 0 12c0 1.94.46 3.77 1.29 5.39l4-3.11z"
      />
      <path
        fill="#EA4335"
        d="M12 4.77c1.76 0 3.34.61 4.58 1.8l3.44-3.44C17.95 1.19 15.24 0 12 0A12 12 0 0 0 1.29 6.61l4 3.11c.94-2.84 3.59-4.95 6.71-4.95z"
      />
    </svg>
  );
}

export function AuthView({ onAuthenticated }: { onAuthenticated: () => void }) {
  const [mode, setMode] = useState<'login' | 'register'>('login');
  const [methods, setMethods] = useState<AuthMethodItem[]>([]);
  const [allowRegister, setAllowRegister] = useState(true);
  const [showPasswordForm, setShowPasswordForm] = useState(false);
  const [username, setUsername] = useState('');
  const [password, setPassword] = useState('');
  const [displayName, setDisplayName] = useState('');
  const [email, setEmail] = useState('');
  const [inviteCode, setInviteCode] = useState('');
  const [submitting, setSubmitting] = useState(false);
  const [oauthBusy, setOauthBusy] = useState<string | null>(null);
  const [pollingState, setPollingState] = useState<string | null>(null);
  const pollTimerRef = useRef<number | null>(null);

  const theme = useAppStore((s) => s.theme);
  const setTheme = useAppStore((s) => s.setTheme);
  const locale = useAppStore((s) => s.locale);
  const setLocale = useAppStore((s) => s.setLocale);
  const setAuthState = useAppStore((s) => s.setAuthState);
  async function confirmSession(id: string) {
    try {
      const me = await api.getMe();
      if (me.user_id !== id) throw new Error(t.auth.sessionExpired);
      clearPendingLogout();
      setAuthState(me, true);
      onAuthenticated();
    } catch (error) {
      api.setBearerToken(null);
      toast.error(error instanceof APIError && error.status === 401 ? 'Session unavailable. Check browser cookies.' : t.common.unknownError);
    }
  }
  const t = getMessages(locale);

  useEffect(() => {
    void api
      .getAuthMethods()
      .then((res) => {
        const list = res.methods || [];
        setMethods(list);
        setAllowRegister(res.allow_register !== false);
        const hasOAuth = list.some(
          (m) => m.enabled && m.flow === 'oauth_poll' && m.id !== 'password' && m.id !== 'register',
        );
        if (!hasOAuth) setShowPasswordForm(true);
      })
      .catch(() => {
        setMethods([{ id: 'password', label: t.auth.tabLogin, flow: 'password', enabled: true }]);
        setShowPasswordForm(true);
      });
  }, [t.auth.tabLogin]);

  // Poll /v1/auth/oauth-poll/{state} when authenticating via Android Chrome Custom Tabs
  useEffect(() => {
    if (!pollingState) return;
    let cancelled = false;
    const poll = async () => {
      try {
        const res = await api.pollOAuth(pollingState);
        if (cancelled) return;
        if (res.status === 'failed') throw new Error('Login failed');
        if (res.status === 'completed' && res.user) {
          if (res.token) api.setBearerToken(res.token);
          setPollingState(null);
          setOauthBusy(null);
          await confirmSession(res.user.user_id);
          return;
        }
      } catch (err) {
        if (!cancelled) {
          const msg = err instanceof Error ? err.message : t.common.unknownError;
          if ((err instanceof APIError && [400, 401, 403].includes(err.status)) || /expired|failed|unauthorized/i.test(msg)) {
            toast.error(msg);
            setPollingState(null);
            setOauthBusy(null);
            return;
          }
        }
      }
      if (!cancelled) {
        pollTimerRef.current = window.setTimeout(() => void poll(), 1500);
      }
    };
    pollTimerRef.current = window.setTimeout(() => void poll(), 1200);
    return () => {
      cancelled = true;
      if (pollTimerRef.current !== null) {
        window.clearTimeout(pollTimerRef.current);
        pollTimerRef.current = null;
      }
    };
  }, [pollingState, setAuthState, onAuthenticated, t.common.unknownError]);

  const oauthMethods = methods.filter(
    (m) => m.enabled && m.flow === 'oauth_poll' && m.id !== 'password' && m.id !== 'register',
  );

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    if (!username.trim() || !password) return;
    setSubmitting(true);
    try {
      const resp =
        mode === 'login'
          ? await api.login({ username: username.trim(), password })
          : await api.register({
              username: username.trim(),
              password,
              display_name: displayName.trim() || undefined,
              email: email.trim() || undefined,
              invite_code: inviteCode.trim() || undefined,
            });
      if (resp.token) {
        api.setBearerToken(resp.token);
      }
      await confirmSession(resp.user.user_id);
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
    } finally {
      setSubmitting(false);
    }
  };

  const handleOAuth = async (providerId: string) => {
    setOauthBusy(providerId);
    try {
      const useMobilePoll = isAndroidWebView();
      const res = await api.startOAuth(providerId, useMobilePoll ? 'android' : 'web');
      const url = res.auth_url || res.authorize_url;
      if (!url) {
        toast.error(t.common.unknownError);
        setOauthBusy(null);
        return;
      }
      if (useMobilePoll && res.state) {
        setPollingState(res.state);
        const bridge = getAndroidBridge();
        if (bridge?.openExternalUrl) {
          bridge.openExternalUrl(url);
        } else {
          window.open(url, '_blank', 'noopener,noreferrer');
        }
      } else {
        window.location.assign(url);
      }
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
      setOauthBusy(null);
    }
  };

  return (
    <div className="relative flex min-h-full flex-col items-center justify-center bg-[var(--bg-canvas)] px-5 py-12 pt-safe pb-safe">
      {/* Subtle top-right theme/lang icons */}
      <div className="absolute top-4 right-4 flex items-center gap-1 pt-safe">
        <button
          type="button"
          onClick={() => setTheme(theme === 'dark' ? 'light' : 'dark')}
          className="sand-transition rounded-lg p-2 text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
        >
          {theme === 'dark' ? <Sun className="h-4 w-4" /> : <Moon className="h-4 w-4" />}
        </button>
        <button
          type="button"
          onClick={() => setLocale(locale === 'zh-CN' ? 'en-US' : 'zh-CN')}
          className="sand-transition rounded-lg p-2 text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
        >
          <Languages className="h-4 w-4" />
        </button>
      </div>

      <div className="w-full max-w-sm space-y-6">
        {/* Minimal Brand Mark */}
        <div className="flex flex-col items-center space-y-3 text-center">
          <div className="flex h-11 w-11 items-center justify-center rounded-2xl bg-[var(--accent)] text-[var(--accent-fg)]">
            <Sparkles className="h-5 w-5" />
          </div>
          <div className="space-y-1">
            <h1 className="text-xl font-semibold tracking-tight text-[var(--text-primary)]">
              Lyon
            </h1>
            <p className="text-xs text-[var(--text-secondary)]">
              {mode === 'login' ? t.auth.welcomeSubtitle : t.auth.registerSubtitle}
            </p>
          </div>
        </div>

        {/* Polling banner for native Android Chrome Custom Tabs OAuth */}
        {pollingState && (
          <div className="flex items-center justify-between rounded-2xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] px-4 py-3 text-xs text-[var(--text-secondary)]">
            <span className="inline-flex items-center gap-2">
              <Loader2 className="h-3.5 w-3.5 animate-spin text-[var(--accent-blue)]" />
              <span>{t.auth.oauthWaiting}</span>
            </span>
            <button
              type="button"
              onClick={() => {
                setPollingState(null);
                setOauthBusy(null);
              }}
              className="text-[var(--text-muted)] hover:text-[var(--text-primary)]"
            >
              {t.auth.oauthCancel}
            </button>
          </div>
        )}

        {/* Primary OAuth Buttons (Google First) */}
        {oauthMethods.length > 0 && (
          <div className="space-y-2.5">
            {oauthMethods.map((m) => {
              const isGoogle = m.id.toLowerCase() === 'google';
              return (
                <button
                  key={m.id}
                  type="button"
                  disabled={oauthBusy !== null}
                  onClick={() => handleOAuth(m.id)}
                  className={`sand-transition flex w-full items-center justify-center gap-2.5 rounded-2xl py-3 text-sm font-medium disabled:opacity-50 ${
                    isGoogle
                      ? 'bg-[var(--accent)] text-[var(--accent-fg)] hover:opacity-90'
                      : 'border border-[var(--border-hairline)] bg-[var(--bg-surface)] text-[var(--text-primary)] hover:bg-[var(--bg-hover)]'
                  }`}
                >
                  {oauthBusy === m.id ? (
                    <Loader2 className="h-4 w-4 animate-spin" />
                  ) : isGoogle ? (
                    <GoogleMark />
                  ) : null}
                  <span>{m.label}</span>
                </button>
              );
            })}
          </div>
        )}

        {/* Quiet Collapsible Password Sign-In */}
        {oauthMethods.length > 0 && !showPasswordForm ? (
          <button
            type="button"
            onClick={() => setShowPasswordForm(true)}
            className="sand-transition flex w-full items-center justify-center gap-1.5 py-1.5 text-xs text-[var(--text-muted)] hover:text-[var(--text-primary)]"
          >
            <span>{t.auth.usePasswordToggle}</span>
            <ChevronDown className="h-3.5 w-3.5" />
          </button>
        ) : (
          <div className="space-y-4 rounded-2xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] p-5">
            {allowRegister && (
              <div className="grid grid-cols-2 gap-1 rounded-xl bg-[var(--bg-subtle)] p-1">
                <button
                  type="button"
                  onClick={() => setMode('login')}
                  className={`rounded-lg py-1.5 text-xs font-medium transition ${
                    mode === 'login'
                      ? 'bg-[var(--bg-elevated)] text-[var(--text-primary)]'
                      : 'text-[var(--text-secondary)]'
                  }`}
                >
                  {t.auth.tabLogin}
                </button>
                <button
                  type="button"
                  onClick={() => setMode('register')}
                  className={`rounded-lg py-1.5 text-xs font-medium transition ${
                    mode === 'register'
                      ? 'bg-[var(--bg-elevated)] text-[var(--text-primary)]'
                      : 'text-[var(--text-secondary)]'
                  }`}
                >
                  {t.auth.tabRegister}
                </button>
              </div>
            )}

            <form onSubmit={handleSubmit} className="space-y-3">
              <input
                type="text"
                required
                autoComplete="username"
                value={username}
                onChange={(e) => setUsername(e.target.value)}
                placeholder={t.auth.usernamePlaceholder}
                className="w-full rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-canvas)] px-3.5 py-2.5 text-sm text-[var(--text-primary)] placeholder:text-[var(--text-muted)] outline-none focus:border-[var(--border-strong)]"
              />

              <input
                type="password"
                required
                autoComplete={mode === 'login' ? 'current-password' : 'new-password'}
                value={password}
                onChange={(e) => setPassword(e.target.value)}
                placeholder={t.auth.passwordPlaceholder}
                className="w-full rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-canvas)] px-3.5 py-2.5 text-sm text-[var(--text-primary)] placeholder:text-[var(--text-muted)] outline-none focus:border-[var(--border-strong)]"
              />

              {mode === 'register' && (
                <>
                  <input
                    type="text"
                    value={displayName}
                    onChange={(e) => setDisplayName(e.target.value)}
                    placeholder={t.auth.displayNamePlaceholder}
                    className="w-full rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-canvas)] px-3.5 py-2 text-xs text-[var(--text-primary)] placeholder:text-[var(--text-muted)] outline-none focus:border-[var(--border-strong)]"
                  />
                  <div className="grid gap-2.5 sm:grid-cols-2">
                    <input
                      type="email"
                      value={email}
                      onChange={(e) => setEmail(e.target.value)}
                      placeholder={t.auth.emailPlaceholder}
                      className="w-full rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-canvas)] px-3 py-2 text-xs text-[var(--text-primary)] placeholder:text-[var(--text-muted)] outline-none focus:border-[var(--border-strong)]"
                    />
                    <input
                      type="text"
                      value={inviteCode}
                      onChange={(e) => setInviteCode(e.target.value)}
                      placeholder={t.auth.inviteCodePlaceholder}
                      className="w-full rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-canvas)] px-3 py-2 text-xs text-[var(--text-primary)] placeholder:text-[var(--text-muted)] outline-none focus:border-[var(--border-strong)]"
                    />
                  </div>
                </>
              )}

              <button
                type="submit"
                disabled={submitting}
                className="flex w-full items-center justify-center gap-2 rounded-xl bg-[var(--accent)] py-2.5 text-sm font-medium text-[var(--accent-fg)] transition hover:opacity-90 disabled:opacity-50"
              >
                {submitting && <Loader2 className="h-4 w-4 animate-spin" />}
                <span>
                  {submitting
                    ? t.auth.signingIn
                    : mode === 'login'
                      ? t.auth.loginButton
                      : t.auth.registerButton}
                </span>
              </button>
            </form>
          </div>
        )}
      </div>
    </div>
  );
}
