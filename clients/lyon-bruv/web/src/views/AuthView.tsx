import React, { useEffect, useState } from 'react';
import { Sparkles, Loader2, ExternalLink, Sun, Moon, Languages } from 'lucide-react';
import { toast } from 'sonner';
import { api } from '../api/client';
import type { AuthMethodItem } from '../api/types';
import { useAppStore } from '../state/store';
import { getMessages } from '../i18n';

export function AuthView({ onAuthenticated }: { onAuthenticated: () => void }) {
  const [mode, setMode] = useState<'login' | 'register'>('login');
  const [methods, setMethods] = useState<AuthMethodItem[]>([]);
  const [allowRegister, setAllowRegister] = useState(true);
  const [username, setUsername] = useState('');
  const [password, setPassword] = useState('');
  const [displayName, setDisplayName] = useState('');
  const [email, setEmail] = useState('');
  const [inviteCode, setInviteCode] = useState('');
  const [submitting, setSubmitting] = useState(false);
  const [oauthBusy, setOauthBusy] = useState<string | null>(null);

  const theme = useAppStore((s) => s.theme);
  const setTheme = useAppStore((s) => s.setTheme);
  const locale = useAppStore((s) => s.locale);
  const setLocale = useAppStore((s) => s.setLocale);
  const setAuthState = useAppStore((s) => s.setAuthState);
  const t = getMessages(locale);

  useEffect(() => {
    void api
      .getAuthMethods()
      .then((res) => {
        setMethods(res.methods || []);
        setAllowRegister(res.allow_register !== false);
      })
      .catch(() => {
        setMethods([{ id: 'password', label: t.auth.tabLogin, flow: 'password', enabled: true }]);
      });
  }, [t.auth.tabLogin]);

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
      setAuthState(resp.user, true);
      onAuthenticated();
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
    } finally {
      setSubmitting(false);
    }
  };

  const handleOAuth = async (providerId: string) => {
    setOauthBusy(providerId);
    try {
      const res = await api.startOAuth(providerId);
      const url = res.auth_url || res.authorize_url;
      if (url) {
        window.location.assign(url);
      } else {
        toast.error(t.common.unknownError);
      }
    } catch (err) {
      toast.error(err instanceof Error ? err.message : t.common.unknownError);
    } finally {
      setOauthBusy(null);
    }
  };

  return (
    <div className="relative flex min-h-full flex-col items-center justify-center bg-[var(--bg-canvas)] px-4 py-12">
      {/* Top-right subtle utility controls */}
      <div className="absolute top-4 right-4 flex items-center gap-1.5">
        <button
          type="button"
          onClick={() => setTheme(theme === 'dark' ? 'light' : 'dark')}
          className="rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] p-2 text-[var(--text-secondary)] transition hover:bg-[var(--bg-subtle)]"
        >
          {theme === 'dark' ? <Sun className="h-4 w-4" /> : <Moon className="h-4 w-4" />}
        </button>
        <button
          type="button"
          onClick={() => setLocale(locale === 'zh-CN' ? 'en-US' : 'zh-CN')}
          className="rounded-xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] p-2 text-[var(--text-secondary)] transition hover:bg-[var(--bg-subtle)]"
        >
          <Languages className="h-4 w-4" />
        </button>
      </div>

      <div className="w-full max-w-md space-y-6 rounded-3xl border border-[var(--border-hairline)] bg-[var(--bg-surface)] p-7 shadow-lg shadow-black/5">
        {/* Brand mark */}
        <div className="flex flex-col items-center space-y-3 text-center">
          <div className="flex h-12 w-12 items-center justify-center rounded-2xl bg-zinc-900 text-amber-400 shadow-sm dark:bg-zinc-100 dark:text-amber-600">
            <Sparkles className="h-6 w-6" />
          </div>
          <div className="space-y-1">
            <h1 className="text-xl font-semibold tracking-tight text-[var(--text-primary)]">
              {mode === 'login' ? t.auth.welcomeTitle : t.auth.registerTitle}
            </h1>
            <p className="text-xs leading-relaxed text-[var(--text-secondary)]">
              {mode === 'login' ? t.auth.welcomeSubtitle : t.auth.registerSubtitle}
            </p>
          </div>
        </div>

        {/* Mode switch */}
        {allowRegister && (
          <div className="grid grid-cols-2 gap-1 rounded-2xl bg-[var(--bg-subtle)] p-1">
            <button
              type="button"
              onClick={() => setMode('login')}
              className={`rounded-xl py-2 text-xs font-medium transition ${
                mode === 'login'
                  ? 'bg-[var(--bg-surface)] text-[var(--text-primary)] shadow-2xs'
                  : 'text-[var(--text-secondary)]'
              }`}
            >
              {t.auth.tabLogin}
            </button>
            <button
              type="button"
              onClick={() => setMode('register')}
              className={`rounded-xl py-2 text-xs font-medium transition ${
                mode === 'register'
                  ? 'bg-[var(--bg-surface)] text-[var(--text-primary)] shadow-2xs'
                  : 'text-[var(--text-secondary)]'
              }`}
            >
              {t.auth.tabRegister}
            </button>
          </div>
        )}

        <form onSubmit={handleSubmit} className="space-y-3.5">
          <div className="space-y-1.5">
            <label className="block text-xs font-medium text-[var(--text-primary)]">
              {t.auth.usernameLabel}
            </label>
            <input
              type="text"
              required
              autoComplete="username"
              value={username}
              onChange={(e) => setUsername(e.target.value)}
              placeholder={t.auth.usernamePlaceholder}
              className="w-full rounded-2xl border border-[var(--border-hairline)] bg-[var(--bg-canvas)] px-3.5 py-2.5 text-sm text-[var(--text-primary)] outline-none transition focus:border-amber-500"
            />
          </div>

          <div className="space-y-1.5">
            <label className="block text-xs font-medium text-[var(--text-primary)]">
              {t.auth.passwordLabel}
            </label>
            <input
              type="password"
              required
              autoComplete={mode === 'login' ? 'current-password' : 'new-password'}
              value={password}
              onChange={(e) => setPassword(e.target.value)}
              placeholder={t.auth.passwordPlaceholder}
              className="w-full rounded-2xl border border-[var(--border-hairline)] bg-[var(--bg-canvas)] px-3.5 py-2.5 text-sm text-[var(--text-primary)] outline-none transition focus:border-amber-500"
            />
          </div>

          {mode === 'register' && (
            <>
              <div className="space-y-1.5">
                <label className="block text-xs font-medium text-[var(--text-primary)]">
                  {t.auth.displayNameLabel}
                </label>
                <input
                  type="text"
                  value={displayName}
                  onChange={(e) => setDisplayName(e.target.value)}
                  placeholder={t.auth.displayNamePlaceholder}
                  className="w-full rounded-2xl border border-[var(--border-hairline)] bg-[var(--bg-canvas)] px-3.5 py-2.5 text-sm text-[var(--text-primary)] outline-none transition focus:border-amber-500"
                />
              </div>

              <div className="grid gap-3 sm:grid-cols-2">
                <div className="space-y-1.5">
                  <label className="block text-xs font-medium text-[var(--text-primary)]">
                    {t.auth.emailLabel}
                  </label>
                  <input
                    type="email"
                    value={email}
                    onChange={(e) => setEmail(e.target.value)}
                    placeholder={t.auth.emailPlaceholder}
                    className="w-full rounded-2xl border border-[var(--border-hairline)] bg-[var(--bg-canvas)] px-3.5 py-2 text-xs text-[var(--text-primary)] outline-none transition focus:border-amber-500"
                  />
                </div>
                <div className="space-y-1.5">
                  <label className="block text-xs font-medium text-[var(--text-primary)]">
                    {t.auth.inviteCodeLabel}
                  </label>
                  <input
                    type="text"
                    value={inviteCode}
                    onChange={(e) => setInviteCode(e.target.value)}
                    placeholder={t.auth.inviteCodePlaceholder}
                    className="w-full rounded-2xl border border-[var(--border-hairline)] bg-[var(--bg-canvas)] px-3.5 py-2 text-xs text-[var(--text-primary)] outline-none transition focus:border-amber-500"
                  />
                </div>
              </div>
            </>
          )}

          <button
            type="submit"
            disabled={submitting}
            className="mt-2 flex w-full items-center justify-center gap-2 rounded-2xl bg-[var(--accent)] py-2.5 text-sm font-medium text-[var(--accent-fg)] shadow-xs transition hover:opacity-90 disabled:opacity-50"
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

        {/* Server-enabled OAuth methods ONLY */}
        {oauthMethods.length > 0 && (
          <div className="space-y-3 pt-1">
            <div className="flex items-center gap-3">
              <div className="h-px flex-1 bg-[var(--border-hairline)]" />
              <span className="text-[11px] text-[var(--text-muted)]">{t.auth.orContinueWith}</span>
              <div className="h-px flex-1 bg-[var(--border-hairline)]" />
            </div>
            <div className="space-y-2">
              {oauthMethods.map((m) => (
                <button
                  key={m.id}
                  type="button"
                  disabled={oauthBusy !== null}
                  onClick={() => handleOAuth(m.id)}
                  className="flex w-full items-center justify-center gap-2 rounded-2xl border border-[var(--border-hairline)] bg-[var(--bg-canvas)] py-2.5 text-xs font-medium text-[var(--text-primary)] transition hover:bg-[var(--bg-subtle)] disabled:opacity-50"
                >
                  {oauthBusy === m.id ? (
                    <Loader2 className="h-3.5 w-3.5 animate-spin" />
                  ) : (
                    <ExternalLink className="h-3.5 w-3.5 text-[var(--text-muted)]" />
                  )}
                  <span>{m.label}</span>
                </button>
              ))}
            </div>
          </div>
        )}
      </div>
    </div>
  );
}
