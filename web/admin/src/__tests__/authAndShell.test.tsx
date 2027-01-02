import { StrictMode, useState } from 'react';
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
import { ToastProvider, useToast } from '../components/ui/Toast';
import { I18nProvider, useI18n } from '../i18n/I18nProvider';
import { AdminShell } from '../layout/AdminShell';
import { ThemeProvider } from '../theme/ThemeProvider';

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

  it('scrubs #code= via history.replaceState on first frame under React StrictMode, exchanges once, enters /admin/models without persisting token', async () => {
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
      if (url === '/v1/admin/settings') {
        return jsonResponse({
          data: {
            memory_budget: { hot_max_tokens: 2500, hot_max_count: 150, soft_buffer_ratio: 0.2 },
            schedule_policy: {
              max_active_per_user: 25,
              catchup_window_minutes: 15,
              once_late_notice_max_hours: 24,
              max_consecutive_failures: 3,
            },
          },
        });
      }
      return jsonResponse({ data: {} });
    });

    render(
      <StrictMode>
        <App />
      </StrictMode>,
    );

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

    // Navigate to System tab and verify real backend nested fields render in editable inputs.
    const systemBtns = screen.getAllByRole('button', { name: /系统/ });
    expect(systemBtns.length).toBeGreaterThan(0);
    fireEvent.click(systemBtns[0]!);
    await waitFor(() => {
      expect(screen.getByDisplayValue('150')).toBeInTheDocument();
      expect(screen.getByDisplayValue('25')).toBeInTheDocument();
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

  it('supports nested Modal LIFO Escape handling, backdrop attenuation, and accessible Switch', () => {
    const onToggle = vi.fn();
    const onOuterClose = vi.fn();
    const onInnerClose = vi.fn();

    function NestedModalHarness() {
      const [outerOpen, setOuterOpen] = useState(true);
      const [innerOpen, setInnerOpen] = useState(true);
      return (
        <div>
          <Switch checked={false} onChange={onToggle} ariaLabel="Enable feature" />
          <Modal
            open={outerOpen}
            title="Outer Modal"
            onClose={() => {
              onOuterClose();
              setOuterOpen(false);
            }}
          >
            <div>Outer</div>
            <Modal
              open={innerOpen}
              title="Inner Confirm"
              size="sm"
              onClose={() => {
                onInnerClose();
                setInnerOpen(false);
              }}
            >
              <div>Inner</div>
            </Modal>
          </Modal>
        </div>
      );
    }

    render(<NestedModalHarness />);

    const sw = screen.getByRole('switch', { name: 'Enable feature' });
    expect(sw).toHaveAttribute('aria-checked', 'false');
    fireEvent.click(sw);
    expect(onToggle).toHaveBeenCalledWith(true);

    const dialogs = screen.getAllByRole('dialog');
    expect(dialogs).toHaveLength(2);
    expect(dialogs[0]).toHaveAttribute('data-modal-depth', '1');
    expect(dialogs[1]).toHaveAttribute('data-modal-depth', '2');

    // P2-7: First Escape closes ONLY the top-most (inner) modal.
    fireEvent.keyDown(window, { key: 'Escape' });
    expect(onInnerClose).toHaveBeenCalledTimes(1);
    expect(onOuterClose).toHaveBeenCalledTimes(0);
    expect(screen.getAllByRole('dialog')).toHaveLength(1);

    // Second Escape closes the now top-most outer modal.
    fireEvent.keyDown(window, { key: 'Escape' });
    expect(onOuterClose).toHaveBeenCalledTimes(1);
    expect(screen.queryAllByRole('dialog')).toHaveLength(0);
  });

  it('hot-switches theme system -> light -> dark and renders mobile sticky 6-tab bar', () => {
    const onSelectTab = vi.fn();
    render(
      <ThemeProvider>
        <I18nProvider>
          <AdminShell
            activeTab="models"
            onSelectTab={onSelectTab}
            user={OWNER_USER}
            pendingUsersCount={2}
            onSignOut={() => {}}
          >
            <div>Tab Body</div>
          </AdminShell>
        </I18nProvider>
      </ThemeProvider>,
    );

    // Theme cycling: system -> light -> dark on desktop sidebar theme control.
    const themeSystemBtn = screen.getAllByRole('button', { name: '外观: 跟随系统' })[0]!;
    fireEvent.click(themeSystemBtn);
    expect(document.documentElement.dataset.theme).toBe('light');
    expect(window.localStorage.getItem('fairy_admin_theme')).toBe('light');

    const themeLightBtn = screen.getAllByRole('button', { name: '外观: 浅色' })[0]!;
    fireEvent.click(themeLightBtn);
    expect(document.documentElement.dataset.theme).toBe('dark');
    expect(window.localStorage.getItem('fairy_admin_theme')).toBe('dark');

    // Mobile sticky horizontal 6-tab strip (no bottom fixed tab bar).
    const mobileStickyBar = document.querySelector('div.sticky.top-0');
    expect(mobileStickyBar).not.toBeNull();
    expect(document.querySelector('nav.fixed.bottom-0')).toBeNull();

    const mobileTabs = mobileStickyBar!.querySelectorAll('nav button');
    expect(mobileTabs).toHaveLength(6);
    fireEvent.click(mobileTabs[2]!); // Skills tab (right after Connections)
    expect(onSelectTab).toHaveBeenCalledWith('skills');
    fireEvent.click(mobileTabs[3]!); // Users tab
    expect(onSelectTab).toHaveBeenCalledWith('users');
  });

  it('P2-8: Toast dismiss button uses localized aria-label and fairy-focus-ring', () => {
    function ToastHarness() {
      const { pushToast } = useToast();
      const { setLanguage } = useI18n();
      return (
        <div>
          <button type="button" onClick={() => pushToast('Saved successfully', 'success')}>
            Push Toast
          </button>
          <button type="button" onClick={() => setLanguage('en')}>
            To English
          </button>
        </div>
      );
    }

    render(
      <I18nProvider>
        <ToastProvider>
          <ToastHarness />
        </ToastProvider>
      </I18nProvider>,
    );

    fireEvent.click(screen.getByRole('button', { name: 'Push Toast' }));
    const dismissZh = screen.getByRole('button', { name: '关闭' });
    expect(dismissZh).toHaveClass('fairy-focus-ring');

    fireEvent.click(screen.getByRole('button', { name: 'To English' }));
    const dismissEn = screen.getByRole('button', { name: 'Close' });
    expect(dismissEn).toHaveClass('fairy-focus-ring');
  });
});
