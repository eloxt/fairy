import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { resetApiClientStateForTest, setAccessToken } from '../api/client';
import { ToastProvider } from '../components/ui/Toast';
import { I18nProvider } from '../i18n/I18nProvider';
import { ModelsTab } from '../tabs/ModelsTab';

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

function renderModelsTab() {
  return render(
    <I18nProvider>
      <ToastProvider>
        <ModelsTab />
      </ToastProvider>
    </I18nProvider>,
  );
}

const MODEL_A = {
  id: 'm-1',
  provider: 'anthropic' as const,
  provider_model_id: 'claude-sonnet-4-20250514',
  display_name: 'Claude Sonnet 4',
  supports_tools: true,
  supports_caching: true,
  supports_vision: true,
  context_window: 200000,
  max_output_tokens: 8192,
  price_input_micros: 3000000,
  price_cache_write_micros: 3750000,
  price_cache_read_micros: 300000,
  price_output_micros: 15000000,
  is_default: true,
  is_enabled: true,
  sort_order: 1,
  created_at: '2026-01-01T00:00:00Z',
  updated_at: '2026-01-01T00:00:00Z',
  api_key_masked: 'sk-ant-***99',
  has_api_key: true,
};

const MODEL_B = {
  ...MODEL_A,
  id: 'm-2',
  provider: 'openai_compat' as const,
  provider_model_id: 'gpt-4o',
  display_name: 'GPT-4o',
  is_default: false,
  api_key_masked: 'sk-***42',
};

describe('ModelsTab interactions & backend contract', () => {
  beforeEach(() => {
    resetApiClientStateForTest();
    setAccessToken('admin-jwt');
    window.localStorage.setItem('fairy_admin_lang', 'zh-CN');
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it('protects active model from deletion, activates alternate model, and updates auxiliary model', async () => {
    let settingsPutBody: Record<string, unknown> | null = null;
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      const url = typeof input === 'string' ? input : input.toString();
      const method = init?.method ?? 'GET';
      if (url === '/v1/admin/models' && method === 'GET') {
        return jsonResponse({ data: [MODEL_A, MODEL_B] });
      }
      if (url === '/v1/admin/models/m-2/activate' && method === 'POST') {
        return jsonResponse({
          data: {
            model: { ...MODEL_B, is_default: true },
            models: [
              { ...MODEL_A, is_default: false },
              { ...MODEL_B, is_default: true },
            ],
          },
        });
      }
      if (url === '/v1/admin/settings' && method === 'GET') {
        return jsonResponse({ data: { extract_model_id: '', context_compact_model_id: '' } });
      }
      if (url === '/v1/admin/settings' && method === 'PUT') {
        settingsPutBody = JSON.parse(String(init?.body ?? '{}')) as Record<string, unknown>;
        return jsonResponse({ data: settingsPutBody });
      }
      if (url === '/v1/admin/decision-config') {
        return jsonResponse({
          data: {
            enabled: false,
            protocol: 'openai_decisions',
            base_url: '',
            has_api_key: false,
            api_key_masked: '',
            model_id: '',
            display_name: '',
            price_input_micros: 100000,
            allow_private_ip: false,
          },
        });
      }
      if (url === '/v1/admin/embedding-config') {
        return jsonResponse({
          data: {
            provider: 'openai_compat',
            base_url: '',
            provider_model_id: 'text-embedding-3-small',
            display_name: 'Small',
            api_key_masked: 'sk-***11',
            has_api_key: true,
            dimensions: 1536,
            price_input_micros: 20000,
            enabled: true,
          },
        });
      }
      return jsonResponse({ data: {} });
    });

    renderModelsTab();

    await screen.findByText('claude-sonnet-4-20250514');
    expect(screen.getByText('使用中')).toBeInTheDocument();

    // Active model delete button is disabled; inactive model delete button is enabled.
    const deleteButtons = screen.getAllByRole('button', { name: '删除' });
    expect(deleteButtons[0]).toBeDisabled();
    expect(deleteButtons[1]).not.toBeDisabled();

    // Activate Model B
    fireEvent.click(screen.getByRole('button', { name: '设为使用' }));
    await waitFor(() => {
      expect(screen.getByText('已切换主对话模型')).toBeInTheDocument();
    });

    // Select auxiliary Memory Extraction model
    const extractSelect = screen.getByLabelText('记忆提取');
    fireEvent.change(extractSelect, { target: { value: 'm-2' } });
    await waitFor(() => {
      expect(settingsPutBody).toEqual({ extract_model_id: 'm-2' });
    });
  });

  it('decision modal has NO enable switch, auto-enables on first save, updates protocol defaults, and tests latency+prob', async () => {
    let savedDecisionBody: Record<string, unknown> | null = null;
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      const url = typeof input === 'string' ? input : input.toString();
      const method = init?.method ?? 'GET';
      if (url === '/v1/admin/models') return jsonResponse({ data: [MODEL_A] });
      if (url === '/v1/admin/settings') return jsonResponse({ data: {} });
      if (url === '/v1/admin/decision-config' && method === 'GET') {
        return jsonResponse({
          data: {
            enabled: false,
            protocol: 'openai_decisions',
            base_url: '',
            has_api_key: false,
            api_key_masked: '',
            model_id: '',
            display_name: '',
            price_input_micros: 100000,
            allow_private_ip: false,
          },
        });
      }
      if (url === '/v1/admin/decision-config/test' && method === 'POST') {
        return jsonResponse({
          data: {
            ok: true,
            protocol: 'systemone',
            model_id: 'jev-latest',
            latency_ms: 42,
            probability: 0.94,
            message: 'ok',
          },
        });
      }
      if (url === '/v1/admin/decision-config' && method === 'PUT') {
        savedDecisionBody = JSON.parse(String(init?.body ?? '{}')) as Record<string, unknown>;
        return jsonResponse({
          data: { ...savedDecisionBody, has_api_key: true, api_key_masked: 'sk-***88' },
        });
      }
      if (url === '/v1/admin/embedding-config') {
        return jsonResponse({
          data: {
            provider: 'openai_compat',
            base_url: '',
            provider_model_id: '',
            display_name: '',
            api_key_masked: '',
            has_api_key: false,
            dimensions: 1536,
            price_input_micros: 0,
            enabled: false,
          },
        });
      }
      return jsonResponse({ data: {} });
    });

    renderModelsTab();
    await screen.findByText('claude-sonnet-4-20250514');

    const configureBtns = screen.getAllByRole('button', { name: '配置…' });
    fireEvent.click(configureBtns[0]!); // Decision model Configure button

    const dialog = screen.getByRole('dialog', { name: '配置决策模型' });
    // Only 1 switch inside modal: allow_private_ip (NO enable switch inside modal per V5.11).
    const switches = within(dialog).getAllByRole('switch');
    expect(switches).toHaveLength(1);
    expect(switches[0]).toHaveAttribute('aria-label', '允许访问本地或内网地址');

    // Switch protocol to systemone -> base_url & model_id auto-update
    fireEvent.change(within(dialog).getByLabelText('决策协议'), {
      target: { value: 'systemone' },
    });
    expect(within(dialog).getByLabelText('Base URL')).toHaveValue('https://api.typesafe.ai/v1');
    expect(within(dialog).getByLabelText('模型 ID')).toHaveValue('jev-latest');

    // Test connection displays ms + probability
    fireEvent.click(within(dialog).getByRole('button', { name: '测试连接' }));
    await waitFor(() => {
      expect(within(dialog).getByRole('status')).toHaveTextContent('42 ms');
      expect(within(dialog).getByRole('status')).toHaveTextContent('0.94');
    });

    // First-time save sends enabled: true
    fireEvent.click(within(dialog).getByRole('button', { name: '保存' }));
    await waitFor(() => {
      expect(savedDecisionBody).not.toBeNull();
      expect(savedDecisionBody?.enabled).toBe(true);
      expect(savedDecisionBody?.protocol).toBe('systemone');
      expect(savedDecisionBody?.price_input_micros).toBe(100000);
    });
  });

  it('prompts nested rebuild warning when changing configured embedding dimensions', async () => {
    let embeddingPutCalled = false;
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      const url = typeof input === 'string' ? input : input.toString();
      const method = init?.method ?? 'GET';
      if (url === '/v1/admin/models') return jsonResponse({ data: [MODEL_A] });
      if (url === '/v1/admin/settings') return jsonResponse({ data: {} });
      if (url === '/v1/admin/decision-config') return jsonResponse({ data: {} });
      if (url === '/v1/admin/embedding-config' && method === 'GET') {
        return jsonResponse({
          data: {
            provider: 'openai_compat',
            base_url: 'https://api.openai.com/v1',
            provider_model_id: 'text-embedding-3-small',
            display_name: 'Small',
            api_key_masked: 'sk-***11',
            has_api_key: true,
            dimensions: 1536,
            price_input_micros: 20000,
            enabled: true,
          },
        });
      }
      if (url === '/v1/admin/embedding-config' && method === 'PUT') {
        embeddingPutCalled = true;
        return jsonResponse({
          data: {
            provider: 'openai_compat',
            base_url: 'https://api.openai.com/v1',
            provider_model_id: 'text-embedding-3-small',
            display_name: 'Small',
            api_key_masked: 'sk-***11',
            has_api_key: true,
            dimensions: 3072,
            price_input_micros: 20000,
            enabled: true,
          },
        });
      }
      return jsonResponse({ data: {} });
    });

    renderModelsTab();
    await screen.findByText('claude-sonnet-4-20250514');

    const configureBtns = screen.getAllByRole('button', { name: '配置…' });
    fireEvent.click(configureBtns[1]!); // Embedding model

    const dialog = screen.getByRole('dialog', { name: '配置向量模型' });
    fireEvent.change(within(dialog).getByLabelText('向量维度'), { target: { value: '3072' } });
    fireEvent.click(within(dialog).getByRole('button', { name: '保存' }));

    // Nested confirm modal appears and PUT has NOT been called yet.
    const confirmDialog = await screen.findByRole('dialog', { name: '确认更改向量模型配置' });
    expect(confirmDialog).toHaveAttribute('data-modal-depth', '2');
    expect(embeddingPutCalled).toBe(false);

    fireEvent.click(within(confirmDialog).getByRole('button', { name: '仍要保存' }));
    await waitFor(() => {
      expect(embeddingPutCalled).toBe(true);
    });
  });

  it('[P0-1] editing standby model omits is_enabled and creating model sends is_enabled:false while syncing single active row', async () => {
    let putBody: Record<string, unknown> | null = null;
    let postBody: Record<string, unknown> | null = null;

    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      const url = typeof input === 'string' ? input : input.toString();
      const method = init?.method ?? 'GET';
      if (url === '/v1/admin/models' && method === 'GET') {
        return jsonResponse({ data: [MODEL_A, MODEL_B] });
      }
      if (url === '/v1/admin/models/m-2' && method === 'PATCH') {
        putBody = JSON.parse(String(init?.body ?? '{}')) as Record<string, unknown>;
        return jsonResponse({
          data: { ...MODEL_B, display_name: String(putBody.display_name ?? MODEL_B.display_name) },
        });
      }
      if (url === '/v1/admin/models' && method === 'POST') {
        postBody = JSON.parse(String(init?.body ?? '{}')) as Record<string, unknown>;
        return jsonResponse({
          data: {
            ...MODEL_B,
            id: 'm-3',
            provider_model_id: String(postBody.provider_model_id),
            display_name: String(postBody.display_name),
            is_default: true,
            is_enabled: true,
          },
        });
      }
      if (url === '/v1/admin/settings') return jsonResponse({ data: {} });
      if (url === '/v1/admin/decision-config') return jsonResponse({ data: {} });
      if (url === '/v1/admin/embedding-config') return jsonResponse({ data: {} });
      return jsonResponse({ data: {} });
    });

    renderModelsTab();
    await screen.findByText('gpt-4o');

    // Edit standby MODEL_B -> PUT must NOT include is_enabled
    const editButtons = screen.getAllByRole('button', { name: '编辑' });
    fireEvent.click(editButtons[1]!);
    const editDialog = screen.getByRole('dialog', { name: '编辑模型' });
    fireEvent.change(within(editDialog).getByLabelText('显示名称'), {
      target: { value: 'GPT-4o Updated' },
    });
    fireEvent.click(within(editDialog).getByRole('button', { name: '保存' }));

    await waitFor(() => {
      expect(putBody).not.toBeNull();
      expect(putBody).not.toHaveProperty('is_enabled');
      expect(putBody?.display_name).toBe('GPT-4o Updated');
    });
    expect(screen.getAllByText('使用中')).toHaveLength(1);

    // Create new model -> POST sends is_enabled: false; if server returns is_default: true, old active badge clears
    fireEvent.click(screen.getByRole('button', { name: '添加模型' }));
    const addDialog = screen.getByRole('dialog', { name: '添加模型' });
    fireEvent.change(within(addDialog).getByLabelText('模型 ID'), {
      target: { value: 'claude-opus-4' },
    });
    fireEvent.change(within(addDialog).getByLabelText('显示名称'), {
      target: { value: 'Claude Opus 4' },
    });
    fireEvent.click(within(addDialog).getByRole('button', { name: '保存' }));

    await waitFor(() => {
      expect(postBody).not.toBeNull();
      expect(postBody?.is_enabled).toBe(false);
    });
    expect(screen.getAllByText('使用中')).toHaveLength(1);
  });

  it('[P2-3] rejects negative embedding price and out-of-range dimensions without silent clamping', async () => {
    let embeddingMutateCalls = 0;
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      const url = typeof input === 'string' ? input : input.toString();
      const method = init?.method ?? 'GET';
      if (url === '/v1/admin/models') return jsonResponse({ data: [MODEL_A] });
      if (url === '/v1/admin/settings') return jsonResponse({ data: {} });
      if (url === '/v1/admin/decision-config') return jsonResponse({ data: {} });
      if (url === '/v1/admin/embedding-config' && method === 'GET') {
        return jsonResponse({
          data: {
            provider: 'openai_compat',
            base_url: 'https://api.openai.com/v1',
            provider_model_id: 'text-embedding-3-small',
            display_name: 'Small',
            api_key_masked: 'sk-***11',
            has_api_key: true,
            dimensions: 1536,
            price_input_micros: 20000,
            enabled: true,
          },
        });
      }
      if (url.startsWith('/v1/admin/embedding-config') && method !== 'GET') {
        embeddingMutateCalls += 1;
      }
      return jsonResponse({ data: {} });
    });

    renderModelsTab();
    await screen.findByText('claude-sonnet-4-20250514');

    const configureBtns = screen.getAllByRole('button', { name: '配置…' });
    fireEvent.click(configureBtns[1]!);

    const dialog = screen.getByRole('dialog', { name: '配置向量模型' });

    // Dimensions = 0 -> rejected
    fireEvent.change(within(dialog).getByLabelText('向量维度'), { target: { value: '0' } });
    fireEvent.click(within(dialog).getByRole('button', { name: '保存' }));
    expect(within(dialog).getByRole('alert')).toHaveTextContent('1 到 4096');
    expect(embeddingMutateCalls).toBe(0);

    // Dimensions = 5000 -> rejected on Test too
    fireEvent.change(within(dialog).getByLabelText('向量维度'), { target: { value: '5000' } });
    fireEvent.click(within(dialog).getByRole('button', { name: '测试连接' }));
    expect(within(dialog).getByRole('alert')).toHaveTextContent('1 到 4096');
    expect(embeddingMutateCalls).toBe(0);

    // Valid dimensions = 1536, negative price = -0.5 -> rejected
    fireEvent.change(within(dialog).getByLabelText('向量维度'), { target: { value: '1536' } });
    fireEvent.change(within(dialog).getByLabelText('输入单价 ($/1M)'), {
      target: { value: '-0.5' },
    });
    fireEvent.click(within(dialog).getByRole('button', { name: '保存' }));
    expect(within(dialog).getByRole('alert')).toHaveTextContent('不能为负数');
    expect(embeddingMutateCalls).toBe(0);
  });
});
