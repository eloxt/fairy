import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  apiRequest,
  getAccessToken,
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

  it('coalesces concurrent 401s into a single POST /v1/auth/refresh and retries requests with new token', async () => {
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
        await new Promise((resolve) => setTimeout(resolve, 15));
        return jsonResponse({
          data: {
            access_token: 'fresh-jwt-2',
            access_expires_at: '2026-12-30T12:00:00Z',
            user: {
              id: 'u-1',
              email: 'owner@fairy.test',
              nickname: 'Owner',
              role: 'owner',
              status: 'active',
              token_version: 1,
              created_at: '2026-01-01T00:00:00Z',
              updated_at: '2026-01-01T00:00:00Z',
            },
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
});
