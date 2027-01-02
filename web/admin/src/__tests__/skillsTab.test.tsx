import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { APIError, resetApiClientStateForTest, setAccessToken } from '../api/client';
import type { SkillDetailDTO, SkillSummaryDTO } from '../api/types';
import { ToastProvider } from '../components/ui/Toast';
import { I18nProvider } from '../i18n/I18nProvider';
import { messages } from '../i18n/messages';
import { SkillsTab, formatSkillError } from '../tabs/SkillsTab';

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

const SAMPLE_SKILL: SkillSummaryDTO = {
  id: 'skill-1',
  scope: 'global',
  slug: 'weekly-report',
  name: 'Weekly Report',
  description: 'Generate structured weekly status summaries for leadership',
  is_enabled: true,
  sort_order: 0,
  version: 2,
  companion_file_count: 1,
  asset_count: 1,
  frontmatter_meta: {
    adaptation_hints: ['contains_local_scripts'],
  },
  created_by: 'admin',
  created_at: '2026-12-30T00:00:00Z',
  updated_at: '2026-12-30T00:00:00Z',
};

const SAMPLE_SKILL_DETAIL: SkillDetailDTO = {
  ...SAMPLE_SKILL,
  content: '# Weekly Report\nFollow references/guide.md strictly.',
  files: [
    {
      file_path: 'references/guide.md',
      content: '## Highlights\n## Blockers\n',
      size_bytes: 26,
    },
  ],
  assets: [
    {
      id: 'asset-1',
      path: 'assets/template.xlsx',
      filename: 'template.xlsx',
      mime_type: 'application/vnd.openxmlformats-officedocument.spreadsheetml.sheet',
      size_bytes: 2048,
      sha256: 'deadbeef',
      created_at: '2026-12-30T00:00:00Z',
    },
  ],
};

function renderSkillsTab() {
  return render(
    <I18nProvider>
      <ToastProvider>
        <SkillsTab />
      </ToastProvider>
    </I18nProvider>,
  );
}

describe('SkillsTab (/admin/skills)', () => {
  beforeEach(() => {
    resetApiClientStateForTest();
    setAccessToken('admin-test-jwt');
    window.localStorage.clear();
    window.localStorage.setItem('fairy_admin_lang', 'zh-CN');
  });

  afterEach(() => {
    vi.restoreAllMocks();
  });

  it('renders global skills without status badges, displays companion file & script plain suffixes, and rolls back failed optimistic toggle', async () => {
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      const url = typeof input === 'string' ? input : input.toString();
      if (url === '/v1/admin/skills' && (!init?.method || init.method === 'GET')) {
        return jsonResponse({ data: { skills: [SAMPLE_SKILL] } });
      }
      if (url === '/v1/admin/skills/skill-1' && init?.method === 'PATCH') {
        return jsonResponse(
          { error: { code: 'ERR_INTERNAL', message: 'boom' } },
          500,
        );
      }
      return jsonResponse({ data: {} });
    });

    renderSkillsTab();

    await waitFor(() => {
      expect(screen.getByText('Weekly Report')).toBeTruthy();
    });
    expect(screen.getByText(/2 个附属文件/)).toBeTruthy();
    expect(screen.getByText(/含辅助脚本/)).toBeTruthy();

    // Switch starts checked, optimistically unchecks, then rolls back on 500 error.
    const switches = screen.getAllByRole('switch', { name: '切换全局技能 Weekly Report 启用状态' });
    const desktopSwitch = switches[switches.length - 1]!;
    expect(desktopSwitch.getAttribute('aria-checked')).toBe('true');

    fireEvent.click(desktopSwitch);

    await waitFor(() => {
      expect(desktopSwitch.getAttribute('aria-checked')).toBe('true');
    });
  });

  it('imports a skill package via FormData without manual Content-Type, handles 409 skill_slug_conflict overwrite flow, and shows adaptation_hints info toast', async () => {
    let importCalls = 0;
    const seenUrls: string[] = [];

    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      const url = typeof input === 'string' ? input : input.toString();
      if (url === '/v1/admin/skills' && (!init?.method || init.method === 'GET')) {
        return jsonResponse({ data: { skills: importCalls >= 2 ? [SAMPLE_SKILL] : [] } });
      }
      if (url.startsWith('/v1/admin/skills/import') && init?.method === 'POST') {
        importCalls += 1;
        seenUrls.push(url);
        // Must NOT manually set Content-Type for FormData.
        const headers = (init.headers ?? {}) as Record<string, string>;
        expect(headers['Content-Type']).toBeUndefined();
        expect(init.body instanceof FormData).toBe(true);

        if (importCalls === 1) {
          return jsonResponse(
            {
              error: {
                code: 'skill_slug_conflict',
                message: 'slug exists',
                details: { slug: 'weekly-report', existing_name: 'Weekly Report' },
              },
            },
            409,
          );
        }
        return jsonResponse({ data: SAMPLE_SKILL_DETAIL }, 200);
      }
      return jsonResponse({ data: {} });
    });

    renderSkillsTab();

    await waitFor(() => {
      expect(screen.getByText('暂无全局技能')).toBeTruthy();
    });

    fireEvent.click(screen.getAllByRole('button', { name: '导入技能' })[0]!);

    const fileInput = screen.getByTestId('skills-import-file-input');
    const pkgFile = new File(['---\nname: Weekly Report\n---'], 'weekly-report.zip', {
      type: 'application/zip',
    });
    fireEvent.change(fileInput, { target: { files: [pkgFile] } });

    const submitBtn = screen.getByRole('button', { name: '导入' });
    fireEvent.click(submitBtn);

    // 409 skill_slug_conflict triggers nested ConfirmModal.
    await waitFor(() => {
      expect(screen.getByText('覆盖同名全局技能？')).toBeTruthy();
    });

    fireEvent.click(screen.getByRole('button', { name: '覆盖导入' }));

    await waitFor(() => {
      expect(importCalls).toBe(2);
    });
    expect(seenUrls[0]).toBe('/v1/admin/skills/import?is_enabled=true');
    expect(seenUrls[1]).toBe('/v1/admin/skills/import?overwrite=true&is_enabled=true');

    // Non-blocking adaptation_hints info toast shown.
    await waitFor(() => {
      expect(
        screen.getByText(messages['zh-CN']['skills.hint.contains_local_scripts']),
      ).toBeTruthy();
    });
  });

  it('opens edit modal with companion files, neutral adaptation_hints bar, exclude_file_paths / delete_asset_paths, and handles 409 version conflict rebase', async () => {
    let patchCount = 0;
    let lastPatchBody: Record<string, unknown> | null = null;

    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      const url = typeof input === 'string' ? input : input.toString();
      if (url === '/v1/admin/skills' && (!init?.method || init.method === 'GET')) {
        return jsonResponse({ data: { skills: [SAMPLE_SKILL] } });
      }
      if (url === '/v1/admin/skills/skill-1' && (!init?.method || init.method === 'GET')) {
        return jsonResponse({ data: SAMPLE_SKILL_DETAIL });
      }
      if (url === '/v1/admin/skills/skill-1' && init?.method === 'PATCH') {
        patchCount += 1;
        lastPatchBody = JSON.parse(String(init.body ?? '{}')) as Record<string, unknown>;
        if (patchCount === 1) {
          return jsonResponse(
            {
              error: {
                code: 'conflict',
                message: 'version conflict',
                details: { current_version: 5 },
              },
            },
            409,
          );
        }
        return jsonResponse({ data: { ...SAMPLE_SKILL_DETAIL, version: 6 } });
      }
      return jsonResponse({ data: {} });
    });

    renderSkillsTab();

    await waitFor(() => {
      expect(screen.getByText('Weekly Report')).toBeTruthy();
    });

    fireEvent.click(screen.getByText('Weekly Report'));

    await waitFor(() => {
      expect(screen.getByText('编辑技能')).toBeTruthy();
    });
    expect(screen.getByText('v2')).toBeTruthy();
    expect(screen.getByText('references/guide.md')).toBeTruthy();
    expect(screen.getByText('assets/template.xlsx')).toBeTruthy();
    expect(
      screen.getByText(messages['zh-CN']['skills.hint.contains_local_scripts']),
    ).toBeTruthy();

    // Mark both companion text file and binary asset for removal.
    const removeButtons = screen.getAllByRole('button', { name: '移除' });
    fireEvent.click(removeButtons[0]!);
    fireEvent.click(removeButtons[1]!);

    // Save -> 409 conflict modal opens.
    fireEvent.click(screen.getByRole('button', { name: '保存' }));

    await waitFor(() => {
      expect(screen.getByText('技能版本已更新')).toBeTruthy();
    });

    // Rebase local draft onto v5 and re-save.
    fireEvent.click(screen.getByRole('button', { name: '保留本地草稿（基于 v5）' }));

    await waitFor(() => {
      expect(screen.getByText('v5')).toBeTruthy();
    });

    fireEvent.click(screen.getByRole('button', { name: '保存' }));

    await waitFor(() => {
      expect(patchCount).toBe(2);
    });
    expect(lastPatchBody).toMatchObject({
      expected_version: 5,
      exclude_file_paths: ['references/guide.md'],
      delete_asset_paths: ['assets/template.xlsx'],
    });
  });

  it('maps all 16 PRD error codes to localized human-friendly messages in both zh-CN and en', () => {
    const codes = [
      'skill_package_too_large',
      'skill_uncompressed_too_large',
      'skill_too_many_entries',
      'skill_missing_entrypoint',
      'skill_invalid_frontmatter',
      'skill_content_invalid',
      'skill_companion_file_invalid',
      'skill_asset_invalid',
      'skill_executable_forbidden',
      'skill_unsafe_archive_entry',
      'skill_missing_referenced_file',
      'skill_contains_credentials',
      'global_skill_readonly',
      'ERR_NOT_FOUND',
      'skill_slug_conflict',
      'conflict',
    ];
    for (const lang of ['zh-CN', 'en'] as const) {
      const t = (key: keyof (typeof messages)['zh-CN']) => messages[lang][key];
      for (const code of codes) {
        const msg = formatSkillError(new APIError(400, code, 'raw tech msg'), t);
        expect(msg).not.toBe('raw tech msg');
        expect(msg.length).toBeGreaterThan(8);
      }
    }
  });
});
