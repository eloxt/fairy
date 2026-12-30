import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { resetApiClientStateForTest, setAccessToken } from '../api/client';
import { ToastProvider } from '../components/ui/Toast';
import { I18nProvider } from '../i18n/I18nProvider';
import { ConnectionsTab } from '../tabs/ConnectionsTab';

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

function renderConnectionsTab() {
  return render(
    <I18nProvider>
      <ToastProvider>
        <ConnectionsTab />
      </ToastProvider>
    </I18nProvider>,
  );
}

describe('ConnectionsTab OAuth icon validation, zero dirty write, Shared MCP & Policy', () => {
  const createObjectURLMock = vi.fn(() => 'blob:local-preview-icon');
  const revokeObjectURLMock = vi.fn();

  beforeEach(() => {
    resetApiClientStateForTest();
    setAccessToken('admin-jwt');
    window.localStorage.setItem('fairy_admin_lang', 'zh-CN');
    createObjectURLMock.mockClear();
    revokeObjectURLMock.mockClear();
    Object.defineProperty(URL, 'createObjectURL', {
      configurable: true,
      writable: true,
      value: createObjectURLMock,
    });
    Object.defineProperty(URL, 'revokeObjectURL', {
      configurable: true,
      writable: true,
      value: revokeObjectURLMock,
    });
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it('rejects SVG and >2MB icons, previews valid PNG locally with zero dirty upload until Save', async () => {
    let iconUploadCalls = 0;
    let createAppCalls = 0;

    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      const url = typeof input === 'string' ? input : input.toString();
      const method = init?.method ?? 'GET';
      if (url === '/v1/admin/connections/oauth-apps' && method === 'GET') {
        return jsonResponse({
          data: { callback_url: 'https://fairy.example/v1/connectors/oauth/callback', apps: [] },
        });
      }
      if (url === '/v1/admin/connections/mcp-servers' && method === 'GET') {
        return jsonResponse({ data: { servers: [] } });
      }
      if (url === '/v1/admin/connections/policy' && method === 'GET') {
        return jsonResponse({ data: { allow_personal_mcp: true, max_per_user: 5 } });
      }
      if (url === '/v1/admin/connections/oauth-apps' && method === 'POST') {
        createAppCalls += 1;
        return jsonResponse({
          data: {
            id: 'app-new-1',
            name: 'Notion',
            description: '',
            icon: '',
            color: '',
            mcp_endpoint_url: 'https://mcp.notion.com',
            allow_private_ip: false,
            config_mode: 'auto',
            callback_url: 'https://fairy.example/v1/connectors/oauth/callback',
            has_manual_client_secret: false,
            auth_mode: 'oauth',
            has_dcr_client: false,
            resolved_supports_dcr: true,
            force_read_only: false,
            is_enabled: true,
            sort_order: 1,
            connected_user_count: 0,
            created_at: '2026-01-01T00:00:00Z',
            updated_at: '2026-01-01T00:00:00Z',
          },
        });
      }
      if (url === '/v1/admin/connections/oauth-apps/app-new-1/icon' && method === 'PUT') {
        iconUploadCalls += 1;
        expect(init?.body).toBeInstanceOf(FormData);
        return jsonResponse({
          data: {
            id: 'app-new-1',
            name: 'Notion',
            description: '',
            icon: '',
            color: '',
            icon_url: '/v1/connectors/oauth-apps/app-new-1/icon',
            mcp_endpoint_url: 'https://mcp.notion.com',
            allow_private_ip: false,
            config_mode: 'auto',
            callback_url: 'https://fairy.example/v1/connectors/oauth/callback',
            has_manual_client_secret: false,
            auth_mode: 'oauth',
            has_dcr_client: false,
            resolved_supports_dcr: true,
            force_read_only: false,
            is_enabled: true,
            sort_order: 1,
            connected_user_count: 0,
            created_at: '2026-01-01T00:00:00Z',
            updated_at: '2026-01-01T00:00:00Z',
          },
        });
      }
      return jsonResponse({ data: {} });
    });

    renderConnectionsTab();
    await screen.findByText('尚未配置 OAuth 连接器');

    fireEvent.click(screen.getByRole('button', { name: '添加连接器' }));
    const dialog = screen.getByRole('dialog', { name: '添加连接器' });
    const fileInput = dialog.querySelector('input[type="file"]') as HTMLInputElement;
    expect(fileInput).not.toBeNull();

    // 1) Reject SVG with explicit security alert
    const svgFile = new File(['<svg></svg>'], 'evil.svg', { type: 'image/svg+xml' });
    fireEvent.change(fileInput, { target: { files: [svgFile] } });
    expect(within(dialog).getByRole('alert')).toHaveTextContent('SVG');
    expect(iconUploadCalls).toBe(0);

    // 2) Reject > 2MB PNG
    const oversized = new File([new Uint8Array(2 * 1024 * 1024 + 10)], 'huge.png', {
      type: 'image/png',
    });
    fireEvent.change(fileInput, { target: { files: [oversized] } });
    expect(within(dialog).getByRole('alert')).toHaveTextContent('2 MB');
    expect(iconUploadCalls).toBe(0);

    // 3) Valid PNG creates local blob preview WITHOUT calling upload endpoint (zero dirty write)
    const validPng = new File([new Uint8Array([137, 80, 78, 71])], 'notion.png', {
      type: 'image/png',
    });
    fireEvent.change(fileInput, { target: { files: [validPng] } });
    expect(URL.createObjectURL).toHaveBeenCalledWith(validPng);
    expect(iconUploadCalls).toBe(0);

    // 4) Fill required fields and click Save -> creates app then uploads icon
    fireEvent.change(within(dialog).getByLabelText('名称'), { target: { value: 'Notion' } });
    fireEvent.change(within(dialog).getByLabelText('MCP 服务地址'), {
      target: { value: 'https://mcp.notion.com' },
    });
    fireEvent.click(within(dialog).getByRole('button', { name: '保存' }));

    await waitFor(() => {
      expect(createAppCalls).toBe(1);
      expect(iconUploadCalls).toBe(1);
    });
  });

  it('toggles shared MCP with rollback on failure and saves personal MCP policy', async () => {
    let policyBody: Record<string, unknown> | null = null;

    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      const url = typeof input === 'string' ? input : input.toString();
      const method = init?.method ?? 'GET';
      if (url === '/v1/admin/connections/oauth-apps') {
        return jsonResponse({ data: { callback_url: '', apps: [] } });
      }
      if (url === '/v1/admin/connections/mcp-servers' && method === 'GET') {
        return jsonResponse({
          data: {
            servers: [
              {
                id: 'mcp-1',
                scope: 'global',
                name: 'Docs MCP',
                description: '',
                endpoint_url: 'https://mcp.docs.internal',
                transport: 'streamable_http',
                allow_private_ip: true,
                auth_type: 'none',
                has_auth_secret: false,
                force_read_only: true,
                is_enabled: true,
                tool_count: 4,
                created_at: '2026-01-01T00:00:00Z',
                updated_at: '2026-01-01T00:00:00Z',
              },
            ],
          },
        });
      }
      if (url === '/v1/admin/connections/mcp-servers/mcp-1' && method === 'PATCH') {
        return jsonResponse({ error: { code: 'ERR_INTERNAL', message: 'db down' } }, 500);
      }
      if (url === '/v1/admin/connections/policy' && method === 'GET') {
        return jsonResponse({ data: { allow_personal_mcp: true, max_per_user: 5 } });
      }
      if (url === '/v1/admin/connections/policy' && method === 'PUT') {
        policyBody = JSON.parse(String(init?.body ?? '{}')) as Record<string, unknown>;
        return jsonResponse({ data: policyBody });
      }
      return jsonResponse({ data: {} });
    });

    renderConnectionsTab();
    await screen.findByText('Docs MCP');
    expect(screen.getByText('仅只读')).toBeInTheDocument();
    expect(screen.getByText('内网')).toBeInTheDocument();

    // Toggle fails -> switch rolls back to checked=true
    const mcpSwitch = screen.getByRole('switch', { name: '启用或停用共享 MCP: Docs MCP' });
    expect(mcpSwitch).toHaveAttribute('aria-checked', 'true');
    fireEvent.click(mcpSwitch);
    await waitFor(() => {
      expect(mcpSwitch).toHaveAttribute('aria-checked', 'true');
      expect(screen.getByText('db down')).toBeInTheDocument();
    });

    // Update personal MCP policy max_per_user
    fireEvent.change(screen.getByLabelText('单用户数量上限'), { target: { value: '12' } });
    fireEvent.click(screen.getByRole('button', { name: '保存' }));
    await waitFor(() => {
      expect(policyBody).toEqual({ allow_personal_mcp: true, max_per_user: 12 });
    });
  });
});
