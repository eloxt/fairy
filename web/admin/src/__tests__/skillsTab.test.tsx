import { useRef } from 'react';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import {
  APIError,
  exportAdminSkillZip,
  resetApiClientStateForTest,
  setAccessToken,
} from '../api/client';
import type { SkillDetailDTO, SkillSummaryDTO, UserDTO } from '../api/types';
import { ToastProvider } from '../components/ui/Toast';
import { I18nProvider } from '../i18n/I18nProvider';
import { messages } from '../i18n/messages';
import { AdminShell } from '../layout/AdminShell';
import {
  SkillsHeaderActions,
  SkillsTab,
  formatSkillError,
} from '../tabs/SkillsTab';
import type { SkillsTabHandle } from '../tabs/SkillsTab';
import { ThemeProvider } from '../theme/ThemeProvider';

function jsonResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { 'Content-Type': 'application/json' },
  });
}

function createDeferred<T>() {
  let resolve!: (value: T | PromiseLike<T>) => void;
  let reject!: (reason?: unknown) => void;
  const promise = new Promise<T>((res, rej) => {
    resolve = res;
    reject = rej;
  });
  return { promise, resolve, reject };
}

const ADMIN_USER: UserDTO = {
  id: 'admin-1',
  email: 'owner@fairy.test',
  nickname: 'Owner',
  role: 'owner',
  status: 'active',
  token_version: 1,
  created_at: '2026-12-30T00:00:00Z',
  updated_at: '2026-12-30T00:00:00Z',
};

// Matches real Go shared/protocol/skills.go wire JSON (file_count + top-level adaptation_hints; no created_at on assets).
const SAMPLE_SKILL: SkillSummaryDTO = {
  id: 'skill-1',
  scope: 'global',
  slug: 'weekly-report',
  name: 'Weekly Report',
  description: 'Generate structured weekly status summaries for leadership',
  file_count: 1,
  asset_count: 1,
  is_enabled: true,
  sort_order: 0,
  version: 2,
  adaptation_hints: ['contains_local_scripts'],
  created_by: 'admin',
  created_at: '2026-12-30T00:00:00Z',
  updated_at: '2026-12-30T00:00:00Z',
};

const SECOND_SKILL: SkillSummaryDTO = {
  id: 'skill-2',
  scope: 'global',
  slug: 'release-notes',
  name: 'Release Notes',
  description: 'Compile clean customer-facing changelog release notes from commits',
  file_count: 0,
  asset_count: 0,
  is_enabled: false,
  sort_order: 1,
  version: 1,
  created_by: 'admin',
  created_at: '2026-12-30T00:00:00Z',
  updated_at: '2026-12-30T00:00:00Z',
};

const SAMPLE_SKILL_DETAIL: SkillDetailDTO = {
  ...SAMPLE_SKILL,
  content: '# Weekly Report\nFollow references/guide.md strictly.',
  frontmatter_meta: {
    adaptation_hints: ['contains_local_scripts'],
  },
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
    },
  ],
};

const SECOND_SKILL_DETAIL: SkillDetailDTO = {
  ...SECOND_SKILL,
  content: '# Release Notes\nGroup entries by Features and Fixes.',
  frontmatter_meta: {},
  files: [],
  assets: [],
};

function SkillsHarness() {
  const ref = useRef<SkillsTabHandle | null>(null);
  return (
    <ThemeProvider>
      <I18nProvider>
        <ToastProvider>
          <AdminShell
            activeTab="skills"
            onSelectTab={() => {}}
            user={ADMIN_USER}
            pendingUsersCount={0}
            onSignOut={() => {}}
            headerAction={
              <SkillsHeaderActions
                onImport={() => ref.current?.openImport()}
                onCreate={() => ref.current?.openCreate()}
              />
            }
          >
            <SkillsTab ref={ref} />
          </AdminShell>
        </ToastProvider>
      </I18nProvider>
    </ThemeProvider>
  );
}

function renderSkillsTab() {
  return render(<SkillsHarness />);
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

  it('hoists header actions without duplicate h2, renders wire file_count & adaptation_hints, and rolls back failed optimistic toggle with deferred promise', async () => {
    const patchDeferred = createDeferred<Response>();
    let patchCalls = 0;
    let patchBody: Record<string, unknown> | null = null;

    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      const url = typeof input === 'string' ? input : input.toString();
      if (url === '/v1/admin/skills' && (!init?.method || init.method === 'GET')) {
        return jsonResponse({ data: { skills: [SAMPLE_SKILL] } });
      }
      if (url === '/v1/admin/skills/skill-1' && init?.method === 'PATCH') {
        patchCalls += 1;
        patchBody = JSON.parse(String(init.body ?? '{}')) as Record<string, unknown>;
        return patchDeferred.promise;
      }
      return jsonResponse({ data: {} });
    });

    renderSkillsTab();

    await waitFor(() => {
      expect(screen.getByText('Weekly Report')).toBeTruthy();
    });
    // UI&UX P1-3: Single <h1>技能</h1> header with hoisted actions; no duplicate <h2>全局技能</h2>.
    expect(screen.getByRole('heading', { level: 1, name: '技能' })).toBeTruthy();
    expect(screen.queryByRole('heading', { level: 2, name: '全局技能' })).toBeNull();
    // Wire DTO fields: file_count (1) + asset_count (1) = 2 个附属文件, top-level adaptation_hints -> 含辅助脚本.
    expect(screen.getByText(/2 个附属文件/)).toBeTruthy();
    expect(screen.getByText(/含辅助脚本/)).toBeTruthy();

    const switches = screen.getAllByRole('switch', { name: '切换全局技能 Weekly Report 启用状态' });
    const desktopSwitch = switches[switches.length - 1]!;
    expect(desktopSwitch.getAttribute('aria-checked')).toBe('true');

    // Click twice rapidly: second click must be suppressed by synchronous togglingIdsRef guard.
    fireEvent.click(desktopSwitch);
    fireEvent.click(desktopSwitch);
    expect(patchCalls).toBe(1);
    expect(patchBody).toEqual({ expected_version: 2, is_enabled: false });

    // Intermediate optimistic state BEFORE server responds.
    expect(desktopSwitch.getAttribute('aria-checked')).toBe('false');

    // Reject PATCH with 500 -> must roll back to true and show error Toast.
    patchDeferred.resolve(
      jsonResponse({ error: { code: 'ERR_INTERNAL', message: 'boom toggle failed' } }, 500),
    );

    await waitFor(() => {
      expect(desktopSwitch.getAttribute('aria-checked')).toBe('true');
      expect(screen.getByText('boom toggle failed')).toBeTruthy();
    });
  });

  it('imports via full-card drop and FormData without manual Content-Type, handles 409 overwrite, and displays all adaptation_hints in info toast', async () => {
    let importCalls = 0;
    const seenUrls: string[] = [];

    const multiHintDetail: SkillDetailDTO = {
      ...SAMPLE_SKILL_DETAIL,
      adaptation_hints: ['contains_local_scripts', 'contains_host_paths'],
      frontmatter_meta: {
        adaptation_hints: ['contains_local_scripts', 'contains_host_paths'],
      },
    };

    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      const url = typeof input === 'string' ? input : input.toString();
      if (url === '/v1/admin/skills' && (!init?.method || init.method === 'GET')) {
        return jsonResponse({ data: { skills: importCalls >= 2 ? [SAMPLE_SKILL] : [] } });
      }
      if (url.startsWith('/v1/admin/skills/import') && init?.method === 'POST') {
        importCalls += 1;
        seenUrls.push(url);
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
        return jsonResponse({ data: multiHintDetail }, 200);
      }
      return jsonResponse({ data: {} });
    });

    renderSkillsTab();

    await waitFor(() => {
      expect(screen.getByText('暂无全局技能')).toBeTruthy();
    });

    // Simulate full-card drag-and-drop opening the import modal with the dropped file pre-selected.
    const emptyCardTitle = screen.getByText('暂无全局技能');
    const pkgFile = new File(['---\nname: Weekly Report\n---'], 'weekly-report.zip', {
      type: 'application/zip',
    });
    fireEvent.dragEnter(emptyCardTitle, { dataTransfer: { types: ['Files'] } });
    expect(screen.getByTestId('skills-drop-overlay')).toBeTruthy();
    fireEvent.drop(emptyCardTitle, { dataTransfer: { files: [pkgFile] } });

    await waitFor(() => {
      expect(screen.getByText('weekly-report.zip')).toBeTruthy();
    });

    // Verify import dropzone depth counter prevents premature hover clear on child leave.
    const dropzone = screen.getByTestId('skills-import-dropzone');
    fireEvent.dragEnter(dropzone);
    fireEvent.dragEnter(dropzone);
    fireEvent.dragLeave(dropzone);
    expect(dropzone.className).toContain('border-[var(--text-primary)]');
    fireEvent.dragLeave(dropzone);
    expect(dropzone.className).not.toContain('border-[var(--text-primary)]');

    fireEvent.click(screen.getByRole('button', { name: '导入' }));

    await waitFor(() => {
      expect(screen.getByText('覆盖同名全局技能？')).toBeTruthy();
    });

    fireEvent.click(screen.getByRole('button', { name: '覆盖导入' }));

    await waitFor(() => {
      expect(importCalls).toBe(2);
    });
    expect(seenUrls[0]).toBe('/v1/admin/skills/import?is_enabled=true');
    expect(seenUrls[1]).toBe('/v1/admin/skills/import?overwrite=true&is_enabled=true');

    // Both adaptation hints must be presented together (hints[1] must NOT be dropped).
    await waitFor(() => {
      const expected = `${messages['zh-CN']['skills.hint.contains_local_scripts']} ${messages['zh-CN']['skills.hint.contains_host_paths']}`;
      expect(screen.getByText(expected)).toBeTruthy();
    });
  });

  it('validates name rune overflow, slug regex, companion limits, and submits Create modal via Cmd/Ctrl+Enter', async () => {
    let createdPayload: Record<string, unknown> | null = null;

    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      const url = typeof input === 'string' ? input : input.toString();
      if (url === '/v1/admin/skills' && (!init?.method || init.method === 'GET')) {
        return jsonResponse({ data: { skills: createdPayload ? [SECOND_SKILL] : [] } });
      }
      if (url === '/v1/admin/skills' && init?.method === 'POST') {
        createdPayload = JSON.parse(String(init.body ?? '{}')) as Record<string, unknown>;
        return jsonResponse({ data: SECOND_SKILL_DETAIL }, 201);
      }
      return jsonResponse({ data: {} });
    });

    renderSkillsTab();

    await waitFor(() => {
      expect(screen.getByText('暂无全局技能')).toBeTruthy();
    });

    // Click hoisted header button "新建技能".
    fireEvent.click(screen.getAllByRole('button', { name: '新建技能' })[0]!);

    const nameInput = screen.getByLabelText('名称') as HTMLInputElement;
    const slugInput = screen.getByLabelText('标识') as HTMLInputElement;
    const descInput = screen.getByLabelText('触发说明') as HTMLTextAreaElement;
    const contentInput = screen.getByLabelText('指令正文') as HTMLTextAreaElement;

    // UI&UX P2-2: No silent HTML maxLength truncation; >128 runes shows explicit error & disables submit.
    expect(nameInput.getAttribute('maxlength')).toBeNull();
    expect(slugInput.getAttribute('maxlength')).toBeNull();
    fireEvent.change(nameInput, { target: { value: 'A'.repeat(129) } });
    fireEvent.change(slugInput, { target: { value: 'Invalid Slug!' } });
    fireEvent.change(descInput, {
      target: { value: 'Compile clean customer-facing changelog release notes' },
    });
    fireEvent.change(contentInput, { target: { value: '# Release Notes\nSteps.' } });

    expect(screen.getByText(messages['zh-CN']['skills.err.nameTooLong'])).toBeTruthy();
    expect(screen.getByText(messages['zh-CN']['skills.err.invalidSlug'])).toBeTruthy();
    expect((screen.getByRole('button', { name: '创建' }) as HTMLButtonElement).disabled).toBe(true);

    // Fix name & slug -> submit via Cmd+Enter shortcut.
    fireEvent.change(nameInput, { target: { value: 'Release Notes' } });
    fireEvent.change(slugInput, { target: { value: 'release-notes' } });
    expect((screen.getByRole('button', { name: '创建' }) as HTMLButtonElement).disabled).toBe(false);

    fireEvent.keyDown(contentInput, { key: 'Enter', metaKey: true });

    await waitFor(() => {
      expect(createdPayload).toMatchObject({
        name: 'Release Notes',
        slug: 'release-notes',
        description: 'Compile clean customer-facing changelog release notes',
        content: '# Release Notes\nSteps.',
      });
    });
  });

  it('aborts stale edit detail fetches on rapid skill switch (P1-5) and prevents cross-skill overwrites', async () => {
    const skill1Deferred = createDeferred<Response>();
    let skill1Signal: AbortSignal | undefined;

    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      const url = typeof input === 'string' ? input : input.toString();
      if (url === '/v1/admin/skills' && (!init?.method || init.method === 'GET')) {
        return jsonResponse({ data: { skills: [SAMPLE_SKILL, SECOND_SKILL] } });
      }
      if (url === '/v1/admin/skills/skill-1' && (!init?.method || init.method === 'GET')) {
        skill1Signal = init?.signal ?? undefined;
        return skill1Deferred.promise;
      }
      if (url === '/v1/admin/skills/skill-2' && (!init?.method || init.method === 'GET')) {
        return jsonResponse({ data: SECOND_SKILL_DETAIL });
      }
      return jsonResponse({ data: {} });
    });

    renderSkillsTab();

    await waitFor(() => {
      expect(screen.getByText('Weekly Report')).toBeTruthy();
      expect(screen.getByText('Release Notes')).toBeTruthy();
    });

    // Open skill-1 (slow), immediately close and open skill-2 (fast).
    fireEvent.click(screen.getByText('Weekly Report'));
    expect(screen.getByText('编辑技能')).toBeTruthy();

    fireEvent.click(screen.getByRole('button', { name: '关闭' }));
    expect(skill1Signal?.aborted).toBe(true);

    fireEvent.click(screen.getByText('Release Notes'));
    await waitFor(() => {
      expect((screen.getByLabelText('名称') as HTMLInputElement).value).toBe('Release Notes');
    });

    // Even if stale promise resolves late, editor must remain on skill-2.
    skill1Deferred.resolve(jsonResponse({ data: SAMPLE_SKILL_DETAIL }));
    await new Promise((r) => setTimeout(r, 20));
    expect((screen.getByLabelText('名称') as HTMLInputElement).value).toBe('Release Notes');
  });

  it('handles case-insensitive companion re-add, 409 ERR_CONFLICT rebase & pull-latest reset, export, and delete', async () => {
    let patchCount = 0;
    let lastPatchBody: Record<string, unknown> | null = null;
    let detailFetchCount = 0;
    let deleteCalled = false;

    const latestDetail: SkillDetailDTO = {
      ...SAMPLE_SKILL_DETAIL,
      version: 5,
      content: '# Weekly Report v5\nUpdated from server.',
      files: [
        {
          file_path: 'references/guide.md',
          content: '## Server v5 Guide\n',
          size_bytes: 19,
        },
      ],
    };

    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      const url = typeof input === 'string' ? input : input.toString();
      if (url === '/v1/admin/skills' && (!init?.method || init.method === 'GET')) {
        return jsonResponse({ data: { skills: deleteCalled ? [] : [SAMPLE_SKILL] } });
      }
      if (url === '/v1/admin/skills/skill-1' && (!init?.method || init.method === 'GET')) {
        detailFetchCount += 1;
        return jsonResponse({
          data: detailFetchCount === 1 ? SAMPLE_SKILL_DETAIL : latestDetail,
        });
      }
      if (url === '/v1/admin/skills/skill-1' && init?.method === 'PATCH') {
        patchCount += 1;
        lastPatchBody = JSON.parse(String(init.body ?? '{}')) as Record<string, unknown>;
        if (patchCount === 1) {
          return jsonResponse(
            {
              error: {
                code: 'ERR_CONFLICT',
                message: 'version conflict',
                details: { current_version: 5 },
              },
            },
            409,
          );
        }
        return jsonResponse({ data: { ...latestDetail, version: 6 } });
      }
      if (url === '/v1/admin/skills/skill-1' && init?.method === 'DELETE') {
        deleteCalled = true;
        return jsonResponse({ data: { deleted: true } });
      }
      if (url === '/v1/admin/skills/skill-1/export') {
        return new Response(new Blob(['PK\x03\x04'], { type: 'application/zip' }), {
          status: 200,
          headers: { 'Content-Disposition': 'attachment; filename="weekly-report.zip"' },
        });
      }
      if (url === '/v1/admin/skills/skill-empty-slug/export') {
        return new Response(new Blob(['PK\x03\x04'], { type: 'application/zip' }), {
          status: 200,
        });
      }
      return jsonResponse({ data: {} });
    });

    // Mock URL object helpers and anchor click so jsdom does not log navigation errors.
    const createObjectURL = vi.fn(() => 'blob:mock-zip');
    const revokeObjectURL = vi.fn();
    vi.stubGlobal('URL', { ...URL, createObjectURL, revokeObjectURL });
    const anchorClickSpy = vi
      .spyOn(HTMLAnchorElement.prototype, 'click')
      .mockImplementation(() => {});

    renderSkillsTab();

    await waitFor(() => {
      expect(screen.getByText('Weekly Report')).toBeTruthy();
    });

    // 1. Export .zip from row action button
    fireEvent.click(screen.getByRole('button', { name: '导出技能 Weekly Report' }));
    await waitFor(() => {
      expect(createObjectURL).toHaveBeenCalledTimes(1);
      expect(anchorClickSpy).toHaveBeenCalledTimes(1);
    });

    // Also verify empty fallbackSlug sanitization on exportAdminSkillZip when header is absent.
    const exportedEmptyFallback = await exportAdminSkillZip('skill-empty-slug', '   ');
    expect(exportedEmptyFallback.filename).toBe('skill.zip');

    // 2. Open Edit modal -> mark references/guide.md removed, then re-add References/guide.md (case-insensitive)
    fireEvent.click(screen.getByText('Weekly Report'));
    await waitFor(() => {
      expect(screen.getByText('references/guide.md')).toBeTruthy();
    });

    // Expand file editor and also mark it removed
    const removeButtons = screen.getAllByRole('button', { name: '移除' });
    fireEvent.click(removeButtons[0]!); // removes references/guide.md
    expect(screen.getByText(/保存后移除/)).toBeTruthy();

    // Re-add with different casing: References/guide.md -> must clear excludeFilePaths & replace cleanly
    fireEvent.click(screen.getByRole('button', { name: '添加参考文件' }));
    fireEvent.change(screen.getByPlaceholderText('相对路径，例如 references/guide.md'), {
      target: { value: 'References/guide.md' },
    });
    fireEvent.change(screen.getByPlaceholderText('输入参考文本内容…'), {
      target: { value: '## Re-added guide\n' },
    });
    fireEvent.click(screen.getByRole('button', { name: '添加文件' }));

    expect(screen.getByText('References/guide.md')).toBeTruthy();
    expect(screen.queryByText('references/guide.md')).toBeNull();
    expect(screen.queryByText(/保存后移除/)).toBeNull();

    // Expand the companion editor, test P2-10 oversize limit blocking Save, then restore valid content.
    fireEvent.click(screen.getByRole('button', { name: '查看/编辑' }));
    const companionTextarea = screen.getByDisplayValue(/Re-added guide/) as HTMLTextAreaElement;
    fireEvent.change(companionTextarea, { target: { value: 'x'.repeat(60001) } });
    expect(screen.getByText(messages['zh-CN']['skills.companionLimitError'])).toBeTruthy();
    expect((screen.getByRole('button', { name: '保存' }) as HTMLButtonElement).disabled).toBe(true);
    fireEvent.change(companionTextarea, { target: { value: '## Re-added guide\n' } });
    expect((screen.getByRole('button', { name: '保存' }) as HTMLButtonElement).disabled).toBe(false);

    // Also open add-file form, then hit Save -> 409 ERR_CONFLICT -> Pull latest
    fireEvent.click(screen.getByRole('button', { name: '添加参考文件' }));
    fireEvent.click(screen.getByRole('button', { name: '保存' }));

    await waitFor(() => {
      expect(screen.getByText('技能版本已更新')).toBeTruthy();
    });

    // Pull latest server content: must reset expandedFilePaths and addingFile inline form (P2-7)
    fireEvent.click(screen.getByRole('button', { name: '拉取最新内容覆盖' }));
    await waitFor(() => {
      expect(screen.getByText('v5')).toBeTruthy();
      expect(screen.getByText('references/guide.md')).toBeTruthy();
    });
    expect(screen.queryByPlaceholderText('相对路径，例如 references/guide.md')).toBeNull();
    expect(screen.getByRole('button', { name: '查看/编辑' })).toBeTruthy();

    // Save v5 -> succeeds with expected_version: 5
    fireEvent.click(screen.getByRole('button', { name: '保存' }));
    await waitFor(() => {
      expect(patchCount).toBe(2);
    });
    const finalPatch = lastPatchBody as Record<string, unknown> | null;
    expect(finalPatch).toMatchObject({
      expected_version: 5,
      files: [{ file_path: 'references/guide.md', content: '## Server v5 Guide\n' }],
    });
    expect(finalPatch?.exclude_file_paths).toBeUndefined();

    // 3. Delete skill via confirmation modal
    fireEvent.click(screen.getByRole('button', { name: '删除技能 Weekly Report' }));
    await waitFor(() => {
      expect(screen.getByText('删除全局技能？')).toBeTruthy();
    });
    fireEvent.click(screen.getByRole('button', { name: '删除' }));
    await waitFor(() => {
      expect(deleteCalled).toBe(true);
      expect(screen.getByText('暂无全局技能')).toBeTruthy();
    });
  });

  it('maps all 16 PRD error codes, avoids generic 403 misclassification, and maps network TypeError to auth.networkError', () => {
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
      'ERR_CONFLICT',
    ];
    for (const lang of ['zh-CN', 'en'] as const) {
      const t = (key: keyof (typeof messages)['zh-CN']) => messages[lang][key];
      for (const code of codes) {
        const msg = formatSkillError(new APIError(400, code, 'raw tech msg'), t);
        expect(msg).not.toBe('raw tech msg');
        expect(msg.length).toBeGreaterThan(8);
      }
      // P2-5: Non-global_skill_readonly 403 (e.g. admin permission denied) must NOT claim global_skill_readonly.
      const forbiddenMsg = formatSkillError(
        new APIError(403, 'ERR_FORBIDDEN', 'Admin role required'),
        t,
      );
      expect(forbiddenMsg).toBe('Admin role required');
      // P2-5: Fetch network TypeError maps to localized auth.networkError.
      expect(formatSkillError(new TypeError('Failed to fetch'), t)).toBe(t('auth.networkError'));
    }
  });
});
