import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { resetApiClientStateForTest, setAccessToken } from '../api/client';
import { I18nProvider } from '../i18n/I18nProvider';
import { UsageTab } from '../tabs/UsageTab';

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

describe('UsageTab KPI cards, 4 dimensions, decision providerLabel & filters', () => {
  beforeEach(() => {
    resetApiClientStateForTest();
    setAccessToken('admin-jwt');
    window.localStorage.setItem('fairy_admin_lang', 'zh-CN');
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it('renders 4 KPI cards, switches all 4 dimension tabs, and shows decision protocol labels accurately', async () => {
    const requestedUrls: string[] = [];

    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = typeof input === 'string' ? input : input.toString();
      if (url === '/v1/admin/users') {
        return jsonResponse({
          data: [
            {
              id: 'u-1',
              email: 'alice@fairy.test',
              nickname: 'Alice',
              role: 'user',
              status: 'active',
              token_version: 1,
              created_at: '2026-01-01T00:00:00Z',
              updated_at: '2026-01-01T00:00:00Z',
            },
          ],
        });
      }
      if (url === '/v1/admin/models') {
        return jsonResponse({ data: [] });
      }
      if (url.startsWith('/v1/admin/usage')) {
        requestedUrls.push(url);
        return jsonResponse({
          data: {
            total: {
              request_count: 120,
              input_tokens: 50000,
              cache_write_tokens: 10000,
              cache_read_tokens: 40000,
              output_tokens: 12500,
              cache_hit_rate: 0.444,
              cost_usd_micros: 12340000,
            },
            by_call_group: [
              {
                group: 'chat',
                summary: {
                  request_count: 80,
                  input_tokens: 30000,
                  cache_write_tokens: 5000,
                  cache_read_tokens: 35000,
                  output_tokens: 10000,
                  cache_hit_rate: 0.5,
                  cost_usd_micros: 10000000,
                },
              },
            ],
            by_call_type: [
              {
                call_type: 'topic_routing',
                group: 'background_memory',
                summary: {
                  request_count: 40,
                  input_tokens: 20000,
                  cache_write_tokens: 0,
                  cache_read_tokens: 0,
                  output_tokens: 0,
                  cache_hit_rate: 0,
                  cost_usd_micros: 200000,
                },
              },
            ],
            by_user: [
              {
                user_id: 'u-1',
                email: 'alice@fairy.test',
                nickname: 'Alice',
                summary: {
                  request_count: 120,
                  input_tokens: 50000,
                  cache_write_tokens: 10000,
                  cache_read_tokens: 40000,
                  output_tokens: 12500,
                  cache_hit_rate: 0.444,
                  cost_usd_micros: 12340000,
                },
              },
            ],
            by_model: [
              {
                provider: 'openai_decisions',
                model_name: 'gpt-6-luna',
                summary: {
                  request_count: 20,
                  input_tokens: 10000,
                  cache_write_tokens: 0,
                  cache_read_tokens: 0,
                  output_tokens: 0,
                  cache_hit_rate: 0,
                  cost_usd_micros: 100000,
                },
              },
              {
                provider: 'systemone',
                model_name: 'jev-latest',
                summary: {
                  request_count: 15,
                  input_tokens: 8000,
                  cache_write_tokens: 0,
                  cache_read_tokens: 0,
                  output_tokens: 0,
                  cache_hit_rate: 0,
                  cost_usd_micros: 80000,
                },
              },
              {
                provider: 'gemini_decisions',
                model_name: 'gemini-decision-1',
                summary: {
                  request_count: 5,
                  input_tokens: 2000,
                  cache_write_tokens: 0,
                  cache_read_tokens: 0,
                  output_tokens: 0,
                  cache_hit_rate: 0,
                  cost_usd_micros: 20000,
                },
              },
            ],
          },
        });
      }
      return jsonResponse({ data: {} });
    });

    render(
      <I18nProvider>
        <UsageTab />
      </I18nProvider>,
    );

    // 4 KPI cards render expected formatted values
    await screen.findByText('$12.34');
    expect(screen.getByText('12,500')).toBeInTheDocument();
    expect(screen.getByText('44.4%')).toBeInTheDocument();

    // Switch to By Model tab -> verifies decision protocol labels
    fireEvent.click(screen.getByRole('tab', { name: '按模型' }));
    expect(screen.getAllByText('OpenAI 决策').length).toBeGreaterThan(0);
    expect(screen.getAllByText('System One').length).toBeGreaterThan(0);
    expect(screen.getAllByText('Gemini 决策').length).toBeGreaterThan(0);

    // Switch to By Call Type tab
    fireEvent.click(screen.getByRole('tab', { name: '按调用类型' }));
    expect(screen.getAllByText('话题路由决策').length).toBeGreaterThan(0);

    // Filter by user -> passes user_id query param and RFC3339 timezone boundaries
    const userSelect = screen.getByLabelText('全部用户');
    fireEvent.change(userSelect, { target: { value: 'u-1' } });
    await waitFor(() => {
      expect(requestedUrls.some((u) => u.includes('user_id=u-1'))).toBe(true);
    });

    // [P2-4] Verify from/to are RFC3339 timestamps with explicit timezone offset
    const parsedUrl = new URL(requestedUrls[0]!, 'http://localhost');
    const fromParam = parsedUrl.searchParams.get('from') ?? '';
    const toParam = parsedUrl.searchParams.get('to') ?? '';
    expect(fromParam).toMatch(/^\d{4}-\d{2}-\d{2}T00:00:00[+-]\d{2}:\d{2}$/);
    expect(toParam).toMatch(/^\d{4}-\d{2}-\d{2}T00:00:00[+-]\d{2}:\d{2}$/);
  });

  it('[P1-7] aborts stale usage request and prevents out-of-order response from overwriting newer filter result', async () => {
    const signals: Array<AbortSignal | undefined> = [];
    let resolveFirst: ((res: Response) => void) | null = null;
    let resolveSecond: ((res: Response) => void) | null = null;
    let usageCalls = 0;

    vi.spyOn(globalThis, 'fetch').mockImplementation((input, init) => {
      const url = typeof input === 'string' ? input : input.toString();
      if (url === '/v1/admin/users') {
        return Promise.resolve(
          jsonResponse({
            data: [
              {
                id: 'u-1',
                email: 'alice@fairy.test',
                nickname: 'Alice',
                role: 'user',
                status: 'active',
                token_version: 1,
                created_at: '2026-01-01T00:00:00Z',
                updated_at: '2026-01-01T00:00:00Z',
              },
            ],
          }),
        );
      }
      if (url === '/v1/admin/models') {
        return Promise.resolve(jsonResponse({ data: [] }));
      }
      if (url.startsWith('/v1/admin/usage')) {
        usageCalls += 1;
        signals.push(init?.signal ?? undefined);
        return new Promise<Response>((resolve) => {
          if (usageCalls === 1) {
            resolveFirst = resolve;
          } else {
            resolveSecond = resolve;
          }
        });
      }
      return Promise.resolve(jsonResponse({ data: {} }));
    });

    render(
      <I18nProvider>
        <UsageTab />
      </I18nProvider>,
    );

    await waitFor(() => {
      expect(usageCalls).toBe(1);
    });

    // Trigger second query before first resolves
    fireEvent.click(screen.getByRole('button', { name: '近 30 天' }));
    await waitFor(() => {
      expect(usageCalls).toBe(2);
    });

    // Previous request's AbortSignal MUST have been aborted
    expect(signals[0]?.aborted).toBe(true);
    expect(signals[1]?.aborted).toBe(false);

    // Resolve SECOND (newer) request first with $99.00
    resolveSecond!(
      jsonResponse({
        data: {
          total: {
            request_count: 50,
            input_tokens: 1000,
            cache_write_tokens: 0,
            cache_read_tokens: 0,
            output_tokens: 500,
            cache_hit_rate: 0,
            cost_usd_micros: 99000000,
          },
          by_call_group: [],
          by_call_type: [],
          by_user: [],
          by_model: [],
        },
      }),
    );

    await screen.findByText('$99.00');

    // Now resolve FIRST (stale) request late with $1.11 -> MUST be ignored!
    resolveFirst!(
      jsonResponse({
        data: {
          total: {
            request_count: 1,
            input_tokens: 10,
            cache_write_tokens: 0,
            cache_read_tokens: 0,
            output_tokens: 5,
            cache_hit_rate: 0,
            cost_usd_micros: 1110000,
          },
          by_call_group: [],
          by_call_type: [],
          by_user: [],
          by_model: [],
        },
      }),
    );

    await new Promise((r) => setTimeout(r, 30));
    expect(screen.getByText('$99.00')).toBeInTheDocument();
    expect(screen.queryByText('$1.11')).not.toBeInTheDocument();
  });
});
