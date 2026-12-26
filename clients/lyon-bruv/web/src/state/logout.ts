import { toast } from 'sonner';
import { api } from '../api/client';
import { getMessages } from '../i18n';
import { useAppStore } from './store';

const pendingKey = 'lyon-bruv:logoutPending';
export function logoutPending() {
  try { return sessionStorage.getItem(pendingKey) === '1'; } catch { return false; }
}

export function clearPendingLogout() {
  try { sessionStorage.removeItem(pendingKey); } catch { /* storage unavailable */ }
}

export async function signOut() {
  const { locale, resetSessionState } = useAppStore.getState();
  const t = getMessages(locale);
  try { sessionStorage.setItem(pendingKey, '1'); } catch { /* storage unavailable */ }
  const request = api.logout();
  resetSessionState();
  try {
    await request;
    clearPendingLogout();
    toast.success(t.auth.logoutDone);
  } catch {
    toast.error(locale === 'zh-CN' ? '本机已退出，服务器会话撤销未确认。' : 'Signed out locally. Server revocation unconfirmed.', {
      duration: Infinity, action: { label: t.common.retry, onClick: () => { if (!useAppStore.getState().user) void signOut(); } },
    });
  }
}
