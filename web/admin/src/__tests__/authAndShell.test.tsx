import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { App } from '../App';
import {
  getAccessToken,
  getApiLanguage,
  resetApiClientStateForTest,
} from '../api/client';
import { resetSsoExchangeCacheForTest } from '../auth/AuthProvider';
import { Modal } from '../components/ui/Modal';
import { Switch } from '../components/ui/Switch';

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

const OWNER_USER = {
  id: 'owner-1',
  email: 'owner@fairy.test',
  nickname: 'Admin Owner',
  role: 'owner' as const,
  status: 'active' as const,
  token_version: 1,
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z',
};

const MEMBER_USER = {
  id: 'member-1',
  email: 'member@fairy.test',
  nickname: 'Regular Member',
  role: 'user' as const,
  status: 'active' as const,
  token_version: 1,
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z',
};

describe('Admin Web SSO, role gating, bilingual switching & UI primitives', () => {
  beforeEach(() => {
    resetApiClientStateForTest();
    resetSsoExchangeCacheForTest();
    window.localStorage.clear();
    window.sessionStorage.clear();
    window.localStorage.setItem('fairy_admin_lang', 'zh-CN');
    window.history.replaceState(null, '', '/admin/login');
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it('scrubs #code= via history.replaceState on first frame, exchanges once, enters /admin/models without persisting token', async () => {
    window.history.replaceState(null, '', '/admin/sso#code=secret-sso-999');
    const replaceSpy = vi.spyOn(window.history, 'replaceState');

    let exchangeCalls = 0;
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      const url = typeof input === 'string' ? input : input.toString();
      if (url === '/v1/auth/admin-exchange') {
        exchangeCalls += 1;
        const parsed = JSON.parse(String(init?.body ?? '{}')) as Record<string, unknown>;
        expect(parsed).toEqual({ code: 'secret-sso-999' });
        return jsonResponse({
          data: {
            access_token: 'sso-memory-jwt',
            access_expires_at: '2026-12-30T12:00:00Z',
            user: OWNER_USER,
          },
        });
      }
      if (url.startsWith('/v1/admin/users')) {
        return jsonResponse({ data: [{ ...MEMBER_USER, status: 'pending' }] });
      }
      if (url === '/v1/admin/models') {
        return jsonResponse({ data: [] });
      }
      return jsonResponse({ data: {} });
    });

    render(<App />);

    // First-frame scrub must erase #code= immediately.
    expect(replaceSpy).toHaveBeenCalledWith(null, '', '/admin/');
    expect(window.location.hash).toBe('');

    await waitFor(() => {
      expect(window.location.pathname).toBe('/admin/models');
    });

    expect(exchangeCalls).toBe(1);
    expect(getAccessToken()).toBe('sso-memory-jwt');
    expect(window.localStorage.getItem('access_token')).toBeNull();
    expect(JSON.stringify(window.localStorage)).not.toContain('sso-memory-jwt');
    expect(window.sessionStorage.length).toBe(0);

    // Pending users badge (1) should be rendered in navigation.
    await waitFor(() => {
      expect(screen.getAllByText('1').length).toBeGreaterThan(0);
    });
  });

  it('redirects expired SSO exchange (401) to /admin/login with amber notice', async () => {
    window.history.replaceState(null, '', '/admin/sso#code=expired-sso-code');

    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = typeof input === 'string' ? input : input.toString();
      if (url === '/v1/auth/admin-exchange') {
        return jsonResponse({ error: { code: 'ERR_UNAUTHORIZED', message: 'expired' } }, 401);
      }
      return jsonResponse({ error: { code: 'ERR_UNAUTHORIZED', message: 'no session' } }, 401);
    });

    render(<App />);

    await waitFor(() => {
      expect(window.location.pathname).toBe('/admin/login');
    });
    expect(screen.getByRole('status')).toHaveTextContent('快捷登录链接已过期');
    expect(getAccessToken()).toBeNull();
  });

  it('blocks non-admin (member) login, revokes temporary session, and shows admin-required error', async () => {
    window.history.replaceState(null, '', '/admin/login');
    let logoutCalled = false;

    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = typeof input === 'string' ? input : input.toString();
      if (url === '/v1/auth/refresh') {
        return jsonResponse({ error: { code: 'ERR_UNAUTHORIZED', message: 'no cookie' } }, 401);
      }
      if (url === '/v1/auth/login') {
        return jsonResponse({
          data: {
            access_token: 'member-temp-jwt',
            access_expires_at: '2026-12-30T12:00:00Z',
            user: MEMBER_USER,
          },
        });
      }
      if (url === '/v1/auth/logout') {
        logoutCalled = true;
        return jsonResponse({ data: { ok: true } });
      }
      return jsonResponse({ data: {} });
    });

    render(<App />);

    const emailInput = await screen.findByLabelText('邮箱');
    const passwordInput = screen.getByLabelText('密码');
    fireEvent.change(emailInput, { target: { value: 'member@fairy.test' } });
    fireEvent.change(passwordInput, { target: { value: 'Password123!' } });
    fireEvent.click(screen.getByRole('button', { name: '登录' }));

    await waitFor(() => {
      expect(screen.getByRole('alert')).toHaveTextContent('当前账号无管理员权限');
    });
    expect(logoutCalled).toBe(true);
    expect(getAccessToken()).toBeNull();
    expect(window.location.pathname).toBe('/admin/login');
  });

  it('hot-switches zh-CN <-> English without reload and updates Accept-Language', async () => {
    window.history.replaceState(null, '', '/admin/login');

    vi.spyOn(globalThis, 'fetch').mockImplementation(async () =>
      jsonResponse({ error: { code: 'ERR_UNAUTHORIZED', message: 'no cookie' } }, 401),
    );

    render(<App />);

    await screen.findByText('Fairy 管理后台');
    expect(getApiLanguage()).toBe('zh-CN');

    fireEvent.click(screen.getByRole('button', { name: 'English' }));

    expect(screen.getByText('Fairy Admin')).toBeInTheDocument();
    expect(getApiLanguage()).toBe('en');
    expect(window.localStorage.getItem('fairy_admin_lang')).toBe('en');
  });

  it('supports nested Modal backdrop attenuation and accessible Switch', () => {
    const onToggle = vi.fn();
    render(
      <div>
        <Switch checked={false} onChange={onToggle} ariaLabel="Enable feature" />
        <Modal open title="Outer Modal" onClose={() => {}}>
          <div>Outer</div>
          <Modal open title="Inner Confirm" size="sm" onClose={() => {}}>
            <div>Inner</div>
          </Modal>
        </Modal>
      </div>,
    );

    const sw = screen.getByRole('switch', { name: 'Enable feature' });
    expect(sw).toHaveAttribute('aria-checked', 'false');
    fireEvent.click(sw);
    expect(onToggle).toHaveBeenCalledWith(true);

    const dialogs = screen.getAllByRole('dialog');
    expect(dialogs).toHaveLength(2);
    expect(dialogs[0]).toHaveAttribute('data-modal-depth', '1');
    expect(dialogs[1]).toHaveAttribute('data-modal-depth', '2');
  });
});
