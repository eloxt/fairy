import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  apiRequest,
  getAccessToken,
  logoutAdmin,
  refreshSession,
  registerAuthCallbacks,
  resetApiClientStateForTest,
  setAccessToken,
  setApiLanguage,
} from '../api/client';

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

const OWNER_USER = {
  id: 'u-1',
  email: 'owner@fairy.test',
  nickname: 'Owner',
  role: 'owner' as const,
  status: 'active' as const,
  token_version: 1,
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z',
};

describe('api client security & 401 single-flight refresh', () => {
  beforeEach(() => {
    resetApiClientStateForTest();
    window.localStorage.clear();
    window.sessionStorage.clear();
    setApiLanguage('zh-CN');
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it('stores access token strictly in JS memory closure and never touches Web Storage', () => {
    setAccessToken('jwt-in-memory-secret-token');
    expect(getAccessToken()).toBe('jwt-in-memory-secret-token');
    expect(window.localStorage.length).toBe(0);
    expect(window.sessionStorage.length).toBe(0);
    expect(JSON.stringify(window.localStorage)).not.toContain('jwt-in-memory-secret-token');
    expect(JSON.stringify(window.sessionStorage)).not.toContain('jwt-in-memory-secret-token');
  });

  it('coalesces concurrent 401s into a single POST /v1/auth/refresh with JSON body and retries requests with new token', async () => {
    setAccessToken('expired-jwt-1');
    setApiLanguage('en');

    let refreshCalls = 0;
    const fetchMock = vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      const url = typeof input === 'string' ? input : input.toString();
      const headers = new Headers(init?.headers);

      expect(init?.credentials).toBe('same-origin');
      expect(headers.get('Accept-Language')).toBe('en');

      if (url === '/v1/auth/refresh') {
        refreshCalls += 1;
        // P2-3: explicit JSON content type & empty object body.
        expect(headers.get('Content-Type')).toBe('application/json');
        expect(init?.body).toBe('{}');
        await new Promise((resolve) => setTimeout(resolve, 15));
        return jsonResponse({
          data: {
            access_token: 'fresh-jwt-2',
            access_expires_at: '2026-12-30T12:00:00Z',
            user: OWNER_USER,
          },
        });
      }

      if (headers.get('Authorization') === 'Bearer expired-jwt-1') {
        return jsonResponse(
          { error: { code: 'ERR_UNAUTHORIZED', message: 'token expired' } },
          401,
        );
      }

      if (headers.get('Authorization') === 'Bearer fresh-jwt-2') {
        return jsonResponse({ data: { path: url, ok: true } });
      }

      return jsonResponse({ error: { code: 'ERR_UNAUTHORIZED', message: 'bad auth' } }, 401);
    });

    const [resA, resB, resC] = await Promise.all([
      apiRequest<{ path: string; ok: boolean }>('/v1/admin/models'),
      apiRequest<{ path: string; ok: boolean }>('/v1/admin/users'),
      apiRequest<{ path: string; ok: boolean }>('/v1/admin/settings'),
    ]);

    expect(refreshCalls).toBe(1);
    expect(resA).toEqual({ path: '/v1/admin/models', ok: true });
    expect(resB).toEqual({ path: '/v1/admin/users', ok: true });
    expect(resC).toEqual({ path: '/v1/admin/settings', ok: true });
    expect(getAccessToken()).toBe('fresh-jwt-2');
    expect(window.localStorage.length).toBe(0);
    expect(fetchMock).toHaveBeenCalled();
  });

  it('clears memory token and invokes onSessionExpired when Cookie refresh fails', async () => {
    setAccessToken('expired-jwt-1');
    const onExpired = vi.fn();
    registerAuthCallbacks({ onSessionExpired: onExpired });

    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = typeof input === 'string' ? input : input.toString();
      if (url === '/v1/auth/refresh') {
        return jsonResponse({ error: { code: 'ERR_UNAUTHORIZED', message: 'revoked' } }, 401);
      }
      return jsonResponse({ error: { code: 'ERR_UNAUTHORIZED', message: 'expired' } }, 401);
    });

    await expect(apiRequest('/v1/admin/models')).rejects.toThrow();
    expect(getAccessToken()).toBeNull();
    expect(onExpired).toHaveBeenCalledTimes(1);
  });

  it('P1-6: prevents an in-flight refresh from resurrecting a session after logoutAdmin()', async () => {
    setAccessToken('active-jwt-1');
    const onUpdated = vi.fn();
    registerAuthCallbacks({ onSessionUpdated: onUpdated });

    const slowRefreshDeferred: { resolve?: (res: Response) => void } = {};
    let refreshSignalAborted = false;

    vi.spyOn(globalThis, 'fetch').mockImplementation((input, init) => {
      const url = typeof input === 'string' ? input : input.toString();
      if (url === '/v1/auth/refresh') {
        init?.signal?.addEventListener('abort', () => {
          refreshSignalAborted = true;
        });
        return new Promise<Response>((resolve) => {
          slowRefreshDeferred.resolve = resolve;
        });
      }
      if (url === '/v1/auth/logout') {
        return Promise.resolve(jsonResponse({ data: { ok: true } }));
      }
      return Promise.resolve(jsonResponse({ data: {} }));
    });

    const slowRefreshPromise = refreshSession();
    await logoutAdmin();

    expect(refreshSignalAborted).toBe(true);
    expect(getAccessToken()).toBeNull();

    // Even if the underlying fetch resolves after logout (ignoring AbortSignal), epoch guard discards it.
    slowRefreshDeferred.resolve?.(
      jsonResponse({
        data: {
          access_token: 'zombie-jwt-should-be-discarded',
          access_expires_at: '2026-12-30T12:00:00Z',
          user: OWNER_USER,
        },
      }),
    );

    const refreshResult = await slowRefreshPromise;
    expect(refreshResult).toBeNull();
    expect(getAccessToken()).toBeNull();
    expect(onUpdated).not.toHaveBeenCalled();
  });

  it('P2-6: skips auto-refresh on /v1/auth/* 401s, caps non-auth retries to 1, and rejects non-admin refresh payloads', async () => {
    let refreshCalls = 0;
    let modelsCalls = 0;

    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = typeof input === 'string' ? input : input.toString();
      if (url === '/v1/auth/refresh') {
        refreshCalls += 1;
        return jsonResponse({
          data: {
            access_token: 'fresh-jwt-still-401',
            access_expires_at: '2026-12-30T12:00:00Z',
            user: OWNER_USER,
          },
        });
      }
      if (url === '/v1/auth/me') {
        return jsonResponse({ error: { code: 'ERR_UNAUTHORIZED', message: 'unauth' } }, 401);
      }
      if (url === '/v1/admin/models') {
        modelsCalls += 1;
        return jsonResponse({ error: { code: 'ERR_UNAUTHORIZED', message: 'still unauth' } }, 401);
      }
      return jsonResponse({ data: {} });
    });

    // 1. /v1/auth/* 401 must never trigger /v1/auth/refresh.
    await expect(apiRequest('/v1/auth/me')).rejects.toThrow();
    expect(refreshCalls).toBe(0);

    // 2. Non-auth 401 triggers refresh ONCE and retries target ONCE even if retry also returns 401.
    await expect(apiRequest('/v1/admin/models')).rejects.toThrow();
    expect(refreshCalls).toBe(1);
    expect(modelsCalls).toBe(2);

    // 3. refreshSession rejects non-admin user role.
    const onUpdated = vi.fn();
    registerAuthCallbacks({ onSessionUpdated: onUpdated });
    vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(
      jsonResponse({
        data: {
          access_token: 'member-jwt',
          access_expires_at: '2026-12-30T12:00:00Z',
          user: { ...OWNER_USER, role: 'user' },
        },
      }),
    );
    const nonAdmin = await refreshSession();
    expect(nonAdmin).toBeNull();
    expect(getAccessToken()).toBeNull();
    expect(onUpdated).not.toHaveBeenCalled();
  });
});
