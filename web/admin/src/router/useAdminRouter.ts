import { useCallback, useEffect, useState } from 'react';

export type AdminTabId = 'models' | 'connections' | 'skills' | 'users' | 'system' | 'usage';

export type AdminRoute =
  | { kind: 'login' }
  | { kind: 'sso' }
  | { kind: 'tab'; tab: AdminTabId };

export const ADMIN_BASE_PATH = '/admin';

const VALID_TABS: readonly AdminTabId[] = ['models', 'connections', 'skills', 'users', 'system', 'usage'];

export function isAdminTab(segment: string): segment is AdminTabId {
  return (VALID_TABS as readonly string[]).includes(segment);
}

export function parseAdminRoute(pathname: string): AdminRoute {
  const normalized = pathname.replace(/\/+$/, '') || '/';
  const sub = normalized.startsWith(ADMIN_BASE_PATH)
    ? normalized.slice(ADMIN_BASE_PATH.length).replace(/^\/+/, '')
    : normalized.replace(/^\/+/, '');

  const firstSegment = sub.split('/')[0] ?? '';

  if (firstSegment === 'login') {
    return { kind: 'login' };
  }
  if (firstSegment === 'sso') {
    return { kind: 'sso' };
  }
  if (isAdminTab(firstSegment)) {
    return { kind: 'tab', tab: firstSegment };
  }
  return { kind: 'tab', tab: 'models' };
}

export function routeToPath(route: AdminRoute): string {
  if (route.kind === 'login') return `${ADMIN_BASE_PATH}/login`;
  if (route.kind === 'sso') return `${ADMIN_BASE_PATH}/sso`;
  return `${ADMIN_BASE_PATH}/${route.tab}`;
}

export function useAdminRouter() {
  const [pathname, setPathname] = useState<string>(() => window.location.pathname);

  useEffect(() => {
    const onPopState = () => {
      setPathname(window.location.pathname);
    };
    window.addEventListener('popstate', onPopState);
    return () => window.removeEventListener('popstate', onPopState);
  }, []);

  const navigate = useCallback((route: AdminRoute, options?: { replace?: boolean }) => {
    const nextPath = routeToPath(route);
    if (options?.replace) {
      window.history.replaceState(null, '', nextPath);
    } else if (window.location.pathname !== nextPath) {
      window.history.pushState(null, '', nextPath);
    }
    setPathname(nextPath);
  }, []);

  const route = parseAdminRoute(pathname);
  return { route, pathname, navigate };
}
