import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { resetApiClientStateForTest, setAccessToken } from '../api/client';
import { AuthProvider } from '../auth/AuthProvider';
import { ToastProvider } from '../components/ui/Toast';
import { I18nProvider } from '../i18n/I18nProvider';
import { UsersTab } from '../tabs/UsersTab';

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

const OWNER_USER = {
  id: 'u-owner',
  email: 'owner@fairy.test',
  nickname: 'Owner Boss',
  role: 'owner' as const,
  status: 'active' as const,
  token_version: 1,
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z',
};

const PENDING_USER = {
  id: 'u-pending',
  email: 'alice@fairy.test',
  nickname: 'Alice Pending',
  signup_note: 'Hi, please approve!',
  role: 'user' as const,
  status: 'pending' as const,
  token_version: 1,
  created_at: '2026-02-01T00:00:00Z',
  updated_at: '2026-02-01T00:00:00Z',
};

const ACTIVE_MEMBER = {
  id: 'u-member',
  email: 'bob@fairy.test',
  nickname: 'Bob Active',
  role: 'user' as const,
  status: 'active' as const,
  token_version: 1,
  created_at: '2026-01-15T00:00:00Z',
  updated_at: '2026-01-15T00:00:00Z',
};

describe('UsersTab filtering, pending badge sync, reset code & owner protection', () => {
  beforeEach(() => {
    resetApiClientStateForTest();
    setAccessToken('admin-jwt');
    window.localStorage.setItem('fairy_admin_lang', 'zh-CN');
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it('syncs pending count on approve, protects owner from disable, and generates reset code', async () => {
    const onPendingCountChange = vi.fn();

    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      const url = typeof input === 'string' ? input : input.toString();
      const method = init?.method ?? 'GET';
      if (url === '/v1/auth/refresh') {
        return jsonResponse({
          data: {
            access_token: 'admin-jwt',
            access_expires_at: '2026-12-30T12:00:00Z',
            user: OWNER_USER,
          },
        });
      }
      if (url === '/v1/admin/users' && method === 'GET') {
        return jsonResponse({ data: [OWNER_USER, PENDING_USER, ACTIVE_MEMBER] });
      }
      if (url === '/v1/admin/users/u-pending/approve' && method === 'POST') {
        return jsonResponse({
          data: { user: { ...PENDING_USER, status: 'active' } },
        });
      }
      if (url === '/v1/admin/users/u-member/reset-code' && method === 'POST') {
        return jsonResponse({
          data: {
            user_id: 'u-member',
            code: 'RESET-8842-XY',
            expires_at: '2026-12-30T15:00:00Z',
          },
        });
      }
      return jsonResponse({ data: {} });
    });

    render(
      <I18nProvider>
        <ToastProvider>
          <AuthProvider>
            <UsersTab onPendingCountChange={onPendingCountChange} />
          </AuthProvider>
        </ToastProvider>
      </I18nProvider>,
    );

    await screen.findAllByText('Owner Boss');
    expect(onPendingCountChange).toHaveBeenCalledWith(1);

    // Owner disable button is disabled; Bob's disable button is enabled
    const disableBtns = screen.getAllByRole('button', { name: '停用' });
    // Desktop table + mobile cards both render; first disable button corresponds to Owner Boss
    expect(disableBtns[0]).toBeDisabled();

    // Approve Alice -> pending count updates to 0
    const approveBtns = screen.getAllByRole('button', { name: '通过' });
    fireEvent.click(approveBtns[0]!);
    await waitFor(() => {
      expect(onPendingCountChange).toHaveBeenCalledWith(0);
    });

    // Search filters by email
    const searchInput = screen.getByPlaceholderText('搜索昵称或邮箱…');
    fireEvent.change(searchInput, { target: { value: 'bob@' } });
    expect(screen.queryByText('Owner Boss')).not.toBeInTheDocument();
    expect(screen.getAllByText('Bob Active').length).toBeGreaterThan(0);

    // Generate reset password code for Bob
    const resetBtns = screen.getAllByRole('button', { name: '重置密码' });
    fireEvent.click(resetBtns[0]!);
    const resetDialog = await screen.findByRole('dialog', { name: '一次性重置码' });
    expect(within(resetDialog).getByText('RESET-8842-XY')).toBeInTheDocument();
  });

  it('[P2-8] protects non-owner admin from disabling themselves', async () => {
    setAccessToken(null);
    const SELF_ADMIN = {
      id: 'u-admin-self',
      email: 'admin@fairy.test',
      nickname: 'Admin Self',
      role: 'admin' as const,
      status: 'active' as const,
      token_version: 1,
      created_at: '2026-01-05T00:00:00Z',
      updated_at: '2026-01-05T00:00:00Z',
    };

    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = typeof input === 'string' ? input : input.toString();
      if (url === '/v1/auth/refresh') {
        return jsonResponse({
          data: {
            access_token: 'admin-jwt',
            access_expires_at: '2026-12-30T12:00:00Z',
            user: SELF_ADMIN,
          },
        });
      }
      if (url === '/v1/admin/users') {
        return jsonResponse({ data: [SELF_ADMIN, ACTIVE_MEMBER] });
      }
      return jsonResponse({ data: {} });
    });

    render(
      <I18nProvider>
        <ToastProvider>
          <AuthProvider>
            <UsersTab />
          </AuthProvider>
        </ToastProvider>
      </I18nProvider>,
    );

    await screen.findAllByText('Admin Self');
    await waitFor(() => {
      const disableBtns = screen.getAllByRole('button', { name: '停用' });
      // Self admin disable button is disabled with self-protection tooltip; Bob's is enabled
      const selfBtn = disableBtns.find(
        (btn) => btn.getAttribute('title') === '当前登录账号不可停用',
      );
      expect(selfBtn).toBeDefined();
      expect(selfBtn).toBeDisabled();
      const otherBtn = disableBtns.find((btn) => !btn.hasAttribute('disabled'));
      expect(otherBtn).toBeDefined();
    });
  });
});
