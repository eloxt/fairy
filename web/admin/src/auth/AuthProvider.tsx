import { createContext, useCallback, useContext, useEffect, useMemo, useState } from 'react';
import type { ReactNode } from 'react';
import {
  APIError,
  clearAccessToken,
  exchangeAdminSSO,
  getAccessToken,
  loginAdmin,
  logoutAdmin,
  refreshSession,
  registerAuthCallbacks,
  setAccessToken,
} from '../api/client';
import { isAdminRole } from '../api/types';
import type { AdminSessionResponse, UserDTO } from '../api/types';

export type AuthStatus = 'checking' | 'authenticated' | 'unauthenticated';

interface AuthContextValue {
  status: AuthStatus;
  user: UserDTO | null;
  ssoExpiredNotice: boolean;
  clearSsoExpiredNotice: () => void;
  markSsoExpired: () => void;
  signIn: (email: string, password: string) => Promise<{ ok: true } | { ok: false; errorCode: string; status: number }>;
  completeSsoExchange: (code: string) => Promise<boolean>;
  signOut: () => Promise<void>;
}

const AuthContext = createContext<AuthContextValue | null>(null);

// Deduplicate single-use SSO code exchange across React 19 StrictMode double-effect mounts.
const inflightSsoExchanges = new Map<string, Promise<AdminSessionResponse>>();

export function resetSsoExchangeCacheForTest(): void {
  inflightSsoExchanges.clear();
}

export function AuthProvider({
  initialPath,
  children,
}: {
  initialPath?: string;
  children: ReactNode;
}) {
  const isInitialSso = (initialPath ?? window.location.pathname).replace(/\/+$/, '') === '/admin/sso';
  const [status, setStatus] = useState<AuthStatus>(() =>
    getAccessToken() ? 'authenticated' : isInitialSso ? 'unauthenticated' : 'checking',
  );
  const [user, setUser] = useState<UserDTO | null>(null);
  const [ssoExpiredNotice, setSsoExpiredNotice] = useState(false);

  const clearSsoExpiredNotice = useCallback(() => {
    setSsoExpiredNotice(false);
  }, []);

  const markSsoExpired = useCallback(() => {
    setSsoExpiredNotice(true);
  }, []);

  useEffect(() => {
    return registerAuthCallbacks({
      onSessionUpdated: (session) => {
        if (isAdminRole(session.user?.role)) {
          setUser(session.user);
          setStatus('authenticated');
        } else {
          clearAccessToken();
          setUser(null);
          setStatus('unauthenticated');
        }
      },
      onSessionExpired: () => {
        clearAccessToken();
        setUser(null);
        setStatus('unauthenticated');
      },
    });
  }, []);

  // Silent Cookie-based session restoration on initial load (skipped on /admin/sso).
  useEffect(() => {
    if (isInitialSso || status !== 'checking') {
      return;
    }
    let cancelled = false;
    void (async () => {
      const session = await refreshSession();
      if (cancelled) return;
      if (session && session.access_token && isAdminRole(session.user?.role)) {
        setAccessToken(session.access_token);
        setUser(session.user);
        setStatus('authenticated');
      } else {
        clearAccessToken();
        setUser(null);
        setStatus('unauthenticated');
      }
    })();
    return () => {
      cancelled = true;
    };
  }, [isInitialSso, status]);

  const signIn = useCallback(async (email: string, password: string) => {
    setSsoExpiredNotice(false);
    try {
      const session = await loginAdmin({ email, password });
      if (!isAdminRole(session.user?.role)) {
        // Non-admin user: revoke temporary session and clear memory state immediately.
        await logoutAdmin({ tokenOverride: session.access_token }).catch(() => {});
        clearAccessToken();
        setUser(null);
        setStatus('unauthenticated');
        return { ok: false as const, errorCode: 'ERR_FORBIDDEN', status: 403 };
      }
      setAccessToken(session.access_token);
      setUser(session.user);
      setStatus('authenticated');
      return { ok: true as const };
    } catch (err) {
      clearAccessToken();
      if (err instanceof APIError) {
        return { ok: false as const, errorCode: err.code, status: err.status };
      }
      return { ok: false as const, errorCode: 'ERR_NETWORK', status: 0 };
    }
  }, []);

  const completeSsoExchange = useCallback(async (code: string): Promise<boolean> => {
    const trimmed = code.trim();
    if (!trimmed) {
      setSsoExpiredNotice(true);
      setStatus('unauthenticated');
      return false;
    }

    let pending = inflightSsoExchanges.get(trimmed);
    if (!pending) {
      pending = exchangeAdminSSO({ code: trimmed });
      inflightSsoExchanges.set(trimmed, pending);
    }

    try {
      const session = await pending;
      if (!session?.access_token || !isAdminRole(session.user?.role)) {
        await logoutAdmin({ tokenOverride: session?.access_token }).catch(() => {});
        clearAccessToken();
        setUser(null);
        setStatus('unauthenticated');
        setSsoExpiredNotice(true);
        return false;
      }
      setAccessToken(session.access_token);
      setUser(session.user);
      setStatus('authenticated');
      setSsoExpiredNotice(false);
      return true;
    } catch {
      clearAccessToken();
      setUser(null);
      setStatus('unauthenticated');
      setSsoExpiredNotice(true);
      return false;
    } finally {
      window.setTimeout(() => {
        inflightSsoExchanges.delete(trimmed);
      }, 2000);
    }
  }, []);

  const signOut = useCallback(async () => {
    try {
      await logoutAdmin();
    } catch {
      // Ensure local session clears even if the logout request fails offline.
    } finally {
      clearAccessToken();
      setUser(null);
      setStatus('unauthenticated');
    }
  }, []);

  const value = useMemo(
    () => ({
      status,
      user,
      ssoExpiredNotice,
      clearSsoExpiredNotice,
      markSsoExpired,
      signIn,
      completeSsoExchange,
      signOut,
    }),
    [
      status,
      user,
      ssoExpiredNotice,
      clearSsoExpiredNotice,
      markSsoExpired,
      signIn,
      completeSsoExchange,
      signOut,
    ],
  );

  return <AuthContext.Provider value={value}>{children}</AuthContext.Provider>;
}

export function useAuth(): AuthContextValue {
  const ctx = useContext(AuthContext);
  if (!ctx) {
    throw new Error('useAuth must be used within AuthProvider');
  }
  return ctx;
}
