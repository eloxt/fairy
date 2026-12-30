import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { resetApiClientStateForTest, setAccessToken } from '../api/client';
import { ToastProvider } from '../components/ui/Toast';
import { I18nProvider } from '../i18n/I18nProvider';
import { SystemTab } from '../tabs/SystemTab';
import { DEFAULT_PLACEHOLDER_SPECS } from '../utils/promptTemplate';

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

function renderSystemTab() {
  return render(
    <I18nProvider>
      <ToastProvider>
        <SystemTab />
      </ToastProvider>
    </I18nProvider>,
  );
}

const VALID_TEMPLATE = [
  'You are {{bot_name}} on {{local_date}}.',
  'Always reply via send_message.',
  'Use <fairy_status> for progress.',
  'Isolate <retrieved_context> safely.',
  '{{procedural_preferences}}',
].join('\n');

function baseSystemMocks(overrides?: {
  onPromptPut?: (body: Record<string, unknown>) => Response;
  onStoragePut?: (body: Record<string, unknown>) => Response;
  onStorageTest?: (body: Record<string, unknown>) => Response;
  onWebSearchTest?: (body: Record<string, unknown>) => Response;
  onWebSearchPut?: (body: Record<string, unknown>) => Response;
}) {
  return vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
    const url = typeof input === 'string' ? input : input.toString();
    const method = init?.method ?? 'GET';
    if (url === '/v1/admin/settings' && method === 'GET') {
      return jsonResponse({
        data: {
          memory_budget: { hot_max_tokens: 2500, hot_max_count: 100, soft_buffer_ratio: 0.2 },
          schedule_policy: {
            max_active_per_user: 20,
            catchup_window_minutes: 15,
            once_late_notice_max_hours: 24,
            max_consecutive_failures: 3,
          },
          memory_sleep: {
            enabled: true,
            daily_time: '03:00',
            temporary_grace_days: 7,
            similarity_merge_threshold: 0.95,
            llm_merge_low: 0.75,
            llm_batch_size: 20,
            max_cluster_size: 50,
            max_llm_calls_per_user_run: 10,
            max_users_per_tick: 20,
            consecutive_fail_backoff: 3,
          },
          memory_extract_health: {
            status: 'degraded',
            consecutive_failures: 3,
            last_error_summary: 'provider timeout',
          },
          outbound_ssrf_mode: 'strict',
          outbound_ssrf_fakeip_cidrs: '198.18.0.0/15',
        },
      });
    }
    if (url === '/v1/admin/system-prompt' && method === 'GET') {
      return jsonResponse({
        data: {
          template: VALID_TEMPLATE,
          default_template: VALID_TEMPLATE,
          is_default: true,
          version: 4,
          force_effective_version: 0,
          sha256_prefix: 'abcdef12',
          placeholders: DEFAULT_PLACEHOLDER_SPECS,
          validation: {
            valid: true,
            blockers: [],
            warnings: [],
            used_placeholders: ['bot_name', 'local_date', 'procedural_preferences'],
            rune_count: VALID_TEMPLATE.length,
            sha256_prefix: 'abcdef12',
          },
        },
      });
    }
    if (url === '/v1/admin/system-prompt' && method === 'PUT') {
      const body = JSON.parse(String(init?.body ?? '{}')) as Record<string, unknown>;
      if (overrides?.onPromptPut) return overrides.onPromptPut(body);
      return jsonResponse({
        data: {
          template: String(body.template ?? ''),
          default_template: VALID_TEMPLATE,
          is_default: false,
          version: 5,
          force_effective_version: body.apply_immediately ? 5 : 0,
          sha256_prefix: '11223344',
          placeholders: DEFAULT_PLACEHOLDER_SPECS,
          validation: {
            valid: true,
            blockers: [],
            warnings: [],
            used_placeholders: [],
            rune_count: 10,
            sha256_prefix: '11223344',
          },
        },
      });
    }
    if (url === '/v1/admin/settings/web-search' && method === 'GET') {
      return jsonResponse({
        data: {
          enabled: true,
          provider: 'exa',
          base_url: 'https://api.exa.ai',
          has_api_key: true,
          api_key_masked: 'exa-***99',
          search_type: 'auto',
          content_mode: 'highlights',
          num_results: 5,
          max_characters: 2000,
          max_age_hours: 24,
          timeout_seconds: 15,
        },
      });
    }
    if (url === '/v1/admin/settings/web-search/test' && method === 'POST') {
      const body = JSON.parse(String(init?.body ?? '{}')) as Record<string, unknown>;
      if (overrides?.onWebSearchTest) return overrides.onWebSearchTest(body);
      return jsonResponse({ data: { ok: true, latency_ms: 88, count: 3 } });
    }
    if (url === '/v1/admin/settings/web-search' && method === 'PUT') {
      const body = JSON.parse(String(init?.body ?? '{}')) as Record<string, unknown>;
      if (overrides?.onWebSearchPut) return overrides.onWebSearchPut(body);
      return jsonResponse({ data: { ...body, has_api_key: true, api_key_masked: 'exa-***99' } });
    }
    if (url === '/v1/admin/attachment-storage' && method === 'GET') {
      return jsonResponse({
        data: {
          driver: 'local',
          source: 'default',
        },
      });
    }
    if (url === '/v1/admin/attachment-storage/test' && method === 'POST') {
      const body = JSON.parse(String(init?.body ?? '{}')) as Record<string, unknown>;
      if (overrides?.onStorageTest) return overrides.onStorageTest(body);
      return jsonResponse({
        data: { ok: true, stage: 'put_delete', latency_ms: 55, message: 'ok' },
      });
    }
    if (url === '/v1/admin/attachment-storage' && method === 'PUT') {
      const body = JSON.parse(String(init?.body ?? '{}')) as Record<string, unknown>;
      if (overrides?.onStoragePut) return overrides.onStoragePut(body);
      return jsonResponse({ data: { driver: body.driver, source: 'admin_setting', s3: body.s3 } });
    }
    return jsonResponse({ data: {} });
  });
}

describe('SystemTab prompt editor, Exa lite constraint, S3 untested guard & health status', () => {
  beforeEach(() => {
    resetApiClientStateForTest();
    setAccessToken('admin-jwt');
    window.localStorage.setItem('fairy_admin_lang', 'zh-CN');
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it('inserts placeholder chip at cursor, blocks save on unknown placeholder, opens warning confirm & handles 409 conflict', async () => {
    let putCalls = 0;
    baseSystemMocks({
      onPromptPut: () => {
        putCalls += 1;
        return jsonResponse(
          {
            error: {
              code: 'ERR_CONFLICT',
              message: 'version conflict',
              details: { current_version: 7 },
            },
          },
          409,
        );
      },
    });

    renderSystemTab();

    const editor = (await screen.findByLabelText('全局系统提示词')) as HTMLTextAreaElement;
    expect(screen.getByText('v4')).toBeInTheDocument();
    // Extraction degraded status is rendered compactly
    expect(screen.getByText('连续失败 3 次')).toBeInTheDocument();

    // 6 placeholder chips are rendered inside the horizontal chip strip
    const chipBar = screen.getByTestId('placeholder-chips-bar');
    expect(within(chipBar).getAllByRole('button')).toHaveLength(6);

    // Insert {{timezone}} at selection position 0
    editor.setSelectionRange(0, 0);
    fireEvent.click(within(chipBar).getByRole('button', { name: '{{timezone}}' }));
    expect(editor.value.startsWith('{{timezone}}')).toBe(true);

    // Enter forbidden {{current_time}} -> red blocker disables Save button
    fireEvent.change(editor, { target: { value: 'Hello {{current_time}}' } });
    expect(screen.getByRole('alert')).toHaveTextContent('{{current_time}}');
    const promptSaveBtn = screen.getAllByRole('button', { name: '保存' })[0]!;
    expect(promptSaveBtn).toBeDisabled();

    // Enter syntactically valid prompt missing send_message -> soft warning opens confirm modal -> 409 triggers conflict modal
    fireEvent.change(editor, { target: { value: 'You are {{bot_name}}.' } });
    expect(promptSaveBtn).not.toBeDisabled();
    fireEvent.click(promptSaveBtn);

    const warnDialog = await screen.findByRole('dialog', { name: '确认保存（存在软预警）' });
    fireEvent.click(within(warnDialog).getByRole('button', { name: '仍要保存' }));

    const conflictDialog = await screen.findByRole('dialog', { name: '版本冲突（409）' });
    expect(conflictDialog).toHaveTextContent('v7');
    expect(putCalls).toBe(1);
  });

  it('disables Exa freshness select when search_type is lite', async () => {
    baseSystemMocks();
    renderSystemTab();

    await screen.findByText('v4');
    fireEvent.click(screen.getByRole('button', { name: '配置…' }));

    const exaDialog = screen.getByRole('dialog', { name: '配置联网搜索（Exa）' });
    const searchTypeSelect = within(exaDialog).getByLabelText('搜索模式');
    const freshnessSelect = within(exaDialog).getByLabelText('新鲜度');
    expect(freshnessSelect).not.toBeDisabled();

    fireEvent.change(searchTypeSelect, { target: { value: 'lite' } });
    expect(freshnessSelect).toBeDisabled();
    expect(within(exaDialog).getByText(/仅使用索引缓存/)).toBeInTheDocument();
  });

  it('guards untested S3 attachment storage save with warning confirm modal', async () => {
    let storageSaved = false;
    baseSystemMocks({
      onStoragePut: (body) => {
        storageSaved = true;
        return jsonResponse({ data: { driver: body.driver, source: 'admin_setting', s3: body.s3 } });
      },
    });
    renderSystemTab();

    await screen.findByText('v4');

    // Switch attachment storage to S3
    const s3Radio = screen.getByRole('radio', { name: '对象存储（S3 兼容）' });
    fireEvent.click(s3Radio);

    fireEvent.change(screen.getByLabelText('Bucket'), { target: { value: 'my-bucket' } });
    fireEvent.click(screen.getByRole('button', { name: '保存配置' }));

    // Untested S3 warning confirm appears with left '先测试连接' and right '仍要保存'
    const confirmDialog = await screen.findByRole('dialog', { name: '尚未测试对象存储连接' });
    expect(storageSaved).toBe(false);
    expect(within(confirmDialog).getByRole('button', { name: '先测试连接' })).toBeInTheDocument();

    fireEvent.click(within(confirmDialog).getByRole('button', { name: '仍要保存' }));
    await waitFor(() => {
      expect(storageSaved).toBe(true);
    });
  });

  it('[P1-6] 409 Keep Local Draft rebases expected_version and renders synchronized highlight marks after CJK text', async () => {
    const putVersions: number[] = [];
    baseSystemMocks({
      onPromptPut: (body) => {
        const expectedVersion = Number(body.expected_version);
        putVersions.push(expectedVersion);
        if (putVersions.length === 1) {
          return jsonResponse(
            {
              error: {
                code: 'ERR_CONFLICT',
                message: 'version conflict',
                details: { current_version: 7 },
              },
            },
            409,
          );
        }
        return jsonResponse({
          data: {
            template: String(body.template ?? ''),
            default_template: VALID_TEMPLATE,
            is_default: false,
            version: 8,
            force_effective_version: 0,
            sha256_prefix: '88888888',
            placeholders: DEFAULT_PLACEHOLDER_SPECS,
            validation: {
              valid: true,
              blockers: [],
              warnings: [],
              used_placeholders: ['bot_name'],
              rune_count: 20,
              sha256_prefix: '88888888',
            },
          },
        });
      },
    });

    renderSystemTab();
    const editor = (await screen.findByLabelText('全局系统提示词')) as HTMLTextAreaElement;

    // Verify highlight backdrop renders valid_placeholder & syntax_error after Chinese characters
    fireEvent.change(editor, {
      target: { value: '你好世界 {{bot_name}} 与 {{current_time}}' },
    });
    const backdrop = screen.getByTestId('prompt-highlight-backdrop');
    const validMarks = backdrop.querySelectorAll('mark[data-highlight-kind="valid_placeholder"]');
    const errorMarks = backdrop.querySelectorAll('mark[data-highlight-kind="syntax_error"]');
    expect(validMarks).toHaveLength(1);
    expect(validMarks[0]?.textContent).toBe('{{bot_name}}');
    expect(errorMarks).toHaveLength(1);
    expect(errorMarks[0]?.textContent).toBe('{{current_time}}');

    // Now use a syntactically valid prompt (with all protocol anchors to skip warning confirm)
    fireEvent.change(editor, {
      target: {
        value: `${VALID_TEMPLATE}\nCustom local edit`,
      },
    });

    const promptSaveBtn = screen.getAllByRole('button', { name: '保存' })[0]!;
    fireEvent.click(promptSaveBtn);

    const conflictDialog = await screen.findByRole('dialog', { name: '版本冲突（409）' });
    fireEvent.click(
      within(conflictDialog).getByRole('button', { name: '基于最新版本保留草稿继续编辑' }),
    );

    // Rebased to v7 with notice visible
    expect(screen.getByText('v7')).toBeInTheDocument();
    expect(screen.getByTestId('prompt-rebased-notice')).toHaveTextContent('v7');

    // Second Save sends expected_version: 7 and succeeds to v8
    fireEvent.click(promptSaveBtn);
    await waitFor(() => {
      expect(putVersions).toEqual([4, 7]);
      expect(screen.getByText('v8')).toBeInTheDocument();
    });
    expect(screen.queryByTestId('prompt-rebased-notice')).not.toBeInTheDocument();
  });

  it('[P2-1] Exa lite mode forces max_age_hours: -1 on test request', async () => {
    let testBody: Record<string, unknown> | null = null;
    baseSystemMocks({
      onWebSearchTest: (body) => {
        testBody = body;
        return jsonResponse({ data: { ok: true, latency_ms: 60, count: 2 } });
      },
    });

    renderSystemTab();
    await screen.findByText('v4');
    fireEvent.click(screen.getByRole('button', { name: '配置…' }));

    const exaDialog = screen.getByRole('dialog', { name: '配置联网搜索（Exa）' });
    // Loaded config has max_age_hours: 24; switch search_type to lite and click Test
    fireEvent.change(within(exaDialog).getByLabelText('搜索模式'), {
      target: { value: 'lite' },
    });
    fireEvent.click(within(exaDialog).getByRole('button', { name: '测试搜索' }));

    await waitFor(() => {
      expect(testBody).not.toBeNull();
      expect(testBody?.search_type).toBe('lite');
      expect(testBody?.max_age_hours).toBe(-1);
    });
  });

  it('[P2-7] localizes placeholder chip tooltips in English mode with zero CJK characters', async () => {
    window.localStorage.setItem('fairy_admin_lang', 'en');
    baseSystemMocks();

    renderSystemTab();
    const chipBar = await screen.findByTestId('placeholder-chips-bar');
    const chips = within(chipBar).getAllByRole('button');
    expect(chips).toHaveLength(6);
    for (const chip of chips) {
      const title = chip.getAttribute('title') ?? '';
      expect(title.length).toBeGreaterThan(0);
      expect(/[\u4e00-\u9fff]/.test(title)).toBe(false);
    }
  });
});
