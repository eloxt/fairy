import { describe, expect, it } from 'vitest';
import {
  buildAdminExchangePayload,
  buildCreateMCPServerPayload,
  buildCreateModelPayload,
  buildCreateSkillPayload,
  buildDiscoverModelsPayload,
  buildLoginPayload,
  buildLogoutPayload,
  buildLookupModelMetadataPayload,
  buildPreviewSystemPromptPayload,
  buildResetSystemPromptPayload,
  buildTestAttachmentStoragePayload,
  buildTestDecisionConfigPayload,
  buildTestEmbeddingConfigPayload,
  buildTestMCPServerPayload,
  buildTestWebSearchPayload,
  buildUpdateAttachmentStoragePayload,
  buildUpdateDecisionConfigPayload,
  buildUpdateEmbeddingConfigPayload,
  buildUpdateMCPServerPayload,
  buildUpdateModelPayload,
  buildUpdatePersonalMCPPolicyPayload,
  buildUpdateSkillPayload,
  buildUpdateSystemPromptPayload,
  buildUpdateSystemSettingsPayload,
  buildUpdateWebSearchPayload,
  buildUpsertOAuthAppPayload,
} from '../api/payloads';
import { messages } from '../i18n/messages';

describe('strict allowlist payload builders (DisallowUnknownFields guard)', () => {
  it('strips extra UI state fields from login payload and forces platform=web', () => {
    const rawForm = {
      email: '  owner@fairy.test ',
      password: 'Password123!',
      dirty: true,
      showPassword: true,
      submitting: false,
      extraHint: 'should-not-pass',
    };
    const payload = buildLoginPayload(rawForm);
    expect(payload).toEqual({
      email: 'owner@fairy.test',
      password: 'Password123!',
      platform: 'web',
    });
    expect(Object.keys(payload).sort()).toEqual(['email', 'password', 'platform']);
  });

  it('strips extra fields from admin-exchange and logout payloads', () => {
    const payload = buildAdminExchangePayload({
      code: '  one-time-code-xyz  ',
      hashRaw: '#code=one-time-code-xyz',
      attempt: 1,
    });
    expect(payload).toEqual({ code: 'one-time-code-xyz' });

    expect(buildLogoutPayload({ all_devices: false, reason: 'ui-click' })).toEqual({});
    expect(buildLogoutPayload({ all_devices: true, reason: 'ui-click' })).toEqual({
      all_devices: true,
    });
  });

  it('omits blank secret keys and strips unknown fields across Models, Decision, and Embedding builders', () => {
    const createdModel = buildCreateModelPayload({
      provider: 'openai_compat',
      provider_model_id: 'gpt-4o',
      api_format: 'openai_responses',
      base_url: 'https://api.openai.com/v1',
      api_key: '   ',
      display_name: 'GPT-4o',
      context_window: 128000,
      max_output_tokens: 16384,
      price_input_micros: 2500000,
      price_output_micros: 10000000,
      supports_tools: true,
      uiDirty: true,
      discoveredCount: 12,
    });
    expect(createdModel).not.toHaveProperty('api_key');
    expect(createdModel).not.toHaveProperty('uiDirty');
    expect(createdModel).not.toHaveProperty('discoveredCount');

    const updatedModel = buildUpdateModelPayload({
      display_name: 'GPT-4o Updated',
      api_key: '',
      unknownField: 'nope',
    });
    expect(updatedModel).toEqual({ display_name: 'GPT-4o Updated' });

    expect(
      buildDiscoverModelsPayload({
        provider: 'anthropic',
        base_url: '',
        api_key: '  ',
        existing_model_id: '',
        extraFlag: true,
      }),
    ).toEqual({ provider: 'anthropic', base_url: '' });

    expect(
      buildLookupModelMetadataPayload({
        provider: 'anthropic',
        model_id: 'claude-sonnet-4-20250514',
        dirty: true,
      }),
    ).toEqual({ provider: 'anthropic', model_id: 'claude-sonnet-4-20250514' });

    const decUpdate = buildUpdateDecisionConfigPayload({
      enabled: true,
      protocol: 'systemone',
      base_url: 'https://api.typesafe.ai/v1',
      api_key: '',
      model_id: 'jev-latest',
      display_name: 'System One',
      price_input_micros: 100000,
      allow_private_ip: false,
      localTestMs: 88,
    });
    expect(decUpdate).not.toHaveProperty('api_key');
    expect(decUpdate).not.toHaveProperty('localTestMs');

    const decTest = buildTestDecisionConfigPayload({
      protocol: 'gemini_decisions',
      base_url: 'https://generativelanguage.googleapis.com/v1beta',
      api_key: 'secret-k',
      model_id: 'gemini-decision-1',
      allow_private_ip: false,
      enabled: true, // must be stripped from test payload
    });
    expect(decTest).not.toHaveProperty('enabled');
    expect(decTest.api_key).toBe('secret-k');

    const embUpdate = buildUpdateEmbeddingConfigPayload({
      provider: 'openai_compat',
      base_url: 'https://api.openai.com/v1',
      provider_model_id: 'text-embedding-3-small',
      display_name: 'Small',
      api_key: '  ',
      dimensions: 1536,
      price_input_micros: 20000,
      enabled: true,
      rebuildConfirmed: true,
    });
    expect(embUpdate).not.toHaveProperty('api_key');
    expect(embUpdate).not.toHaveProperty('rebuildConfirmed');

    const embTest = buildTestEmbeddingConfigPayload({
      provider: 'gemini',
      base_url: '',
      provider_model_id: 'text-embedding-004',
      api_key: '',
      dimensions: 768,
      enabled: true,
    });
    expect(embTest).not.toHaveProperty('enabled');
    expect(embTest).not.toHaveProperty('api_key');
  });

  it('strips unknown fields and blank secrets for OAuth, Shared MCP, Personal Policy, Web Search, and Attachment Storage', () => {
    const oauthPayload = buildUpsertOAuthAppPayload({
      name: 'Notion',
      mcp_endpoint_url: 'https://mcp.notion.com',
      config_mode: 'auto',
      manual_client_secret: '',
      force_read_only: true,
      allow_private_ip: false,
      pendingIconFile: 'blob:123',
      iconCleared: false,
    });
    expect(oauthPayload).not.toHaveProperty('manual_client_secret');
    expect(oauthPayload).not.toHaveProperty('pendingIconFile');
    expect(oauthPayload).not.toHaveProperty('iconCleared');

    const mcpCreate = buildCreateMCPServerPayload({
      name: 'Linear',
      endpoint_url: 'https://mcp.linear.app',
      transport: 'streamable_http',
      auth_type: 'bearer',
      auth_secret: '   ',
      force_read_only: false,
      allow_private_ip: true,
      testing: true,
    });
    expect(mcpCreate).not.toHaveProperty('auth_secret');
    expect(mcpCreate).not.toHaveProperty('testing');

    const mcpUpdate = buildUpdateMCPServerPayload({
      is_enabled: false,
      auth_secret: '',
      uiRowBusy: true,
    });
    expect(mcpUpdate).toEqual({ is_enabled: false });

    const mcpTest = buildTestMCPServerPayload({
      server_id: '',
      name: 'Linear',
      endpoint_url: 'https://mcp.linear.app',
      transport: 'streamable_http',
      auth_type: 'none',
      auth_secret: '',
      is_enabled: true,
    });
    expect(mcpTest).not.toHaveProperty('server_id');
    expect(mcpTest).not.toHaveProperty('is_enabled');

    expect(
      buildUpdatePersonalMCPPolicyPayload({
        allow_personal_mcp: true,
        max_per_user: 10,
        localEditing: true,
      }),
    ).toEqual({ allow_personal_mcp: true, max_per_user: 10 });

    const exaUpdate = buildUpdateWebSearchPayload({
      enabled: true,
      provider: 'exa',
      base_url: 'https://api.exa.ai',
      api_key: '',
      search_type: 'lite',
      content_mode: 'highlights',
      num_results: 5,
      max_characters: 2000,
      max_age_hours: -1,
      timeout_seconds: 15,
      extraUi: 1,
    });
    expect(exaUpdate).not.toHaveProperty('api_key');
    expect(exaUpdate).not.toHaveProperty('extraUi');

    const exaTest = buildTestWebSearchPayload({
      base_url: 'https://api.exa.ai',
      api_key: '',
      search_type: 'auto',
      content_mode: 'text',
      max_characters: 2000,
      max_age_hours: 24,
      timeout_seconds: 15,
      enabled: true,
    });
    expect(exaTest).not.toHaveProperty('enabled');
    expect(exaTest).not.toHaveProperty('api_key');

    const s3Update = buildUpdateAttachmentStoragePayload({
      driver: 's3',
      source: 'admin_setting', // read-only field must be stripped
      s3: {
        bucket: 'fairy-files',
        region: 'us-east-1',
        endpoint: 'https://s3.amazonaws.com',
        access_key_id: 'AKIA...',
        secret_access_key: '',
        path_style: false,
        allow_private_endpoint: false,
        has_secret_key: true, // read-only field must be stripped
      },
    });
    expect(s3Update).toEqual({
      driver: 's3',
      s3: {
        bucket: 'fairy-files',
        region: 'us-east-1',
        endpoint: 'https://s3.amazonaws.com',
        access_key_id: 'AKIA...',
        path_style: false,
        allow_private_endpoint: false,
      },
    });

    const s3Test = buildTestAttachmentStoragePayload({
      driver: 's3',
      s3: {
        bucket: 'fairy-files',
        secret_access_key: '   ',
        extraField: 'drop',
      },
    });
    expect(s3Test).toEqual({ s3: { bucket: 'fairy-files' } });
  });

  it('strips UI helper keys from system prompt & nested system settings payloads', () => {
    expect(
      buildUpdateSystemPromptPayload({
        template: 'You are {{bot_name}}',
        expected_version: 3,
        apply_immediately: false,
        previewOpen: true,
      }),
    ).toEqual({
      template: 'You are {{bot_name}}',
      expected_version: 3,
      apply_immediately: false,
    });

    expect(
      buildResetSystemPromptPayload({ apply_immediately: true, extra: 1 }),
    ).toEqual({ apply_immediately: true });

    expect(
      buildPreviewSystemPromptPayload({
        template: 'Hi {{bot_name}}',
        empty_procedural: true,
        localCount: 99,
      }),
    ).toEqual({ template: 'Hi {{bot_name}}', empty_procedural: true });

    const settingsPayload = buildUpdateSystemSettingsPayload({
      extract_model_id: 'model-extract-1',
      context_compact_model_id: 'model-compact-1',
      outbound_ssrf_mode: 'strict',
      outbound_ssrf_fakeip_cidrs: '198.18.0.0/15',
      memory_budget: {
        hot_max_tokens: 2500,
        hot_max_count: 100,
        soft_buffer_ratio: 0.2,
        uiSliderDragging: true,
      },
      schedule_policy: {
        max_active_per_user: 20,
        catchup_window_minutes: 15,
        once_late_notice_max_hours: 24,
        max_consecutive_failures: 3,
        dirtyFlag: true,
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
        previewTooltip: 'strip-me',
      },
      max_memories_per_bot: 200,
      uiSaving: true,
    });
    expect(settingsPayload).not.toHaveProperty('max_memories_per_bot');
    expect(settingsPayload).not.toHaveProperty('uiSaving');
    expect(settingsPayload.memory_budget).not.toHaveProperty('uiSliderDragging');
    expect(settingsPayload.schedule_policy).not.toHaveProperty('dirtyFlag');
    expect(settingsPayload.memory_sleep).not.toHaveProperty('previewTooltip');
  });

  it('strips forbidden and UI-only fields from V4.5 skill create/update payloads (DisallowUnknownFields)', () => {
    const createPayload = buildCreateSkillPayload({
      name: 'Weekly Report',
      slug: '   ',
      description: 'Generate executive weekly status summaries',
      content: '# Weekly Report\nSummary first.',
      files: [
        { file_path: 'references/guide.md', content: 'Guide text', size_bytes: 10, expanded: true },
      ],
      default_enabled: true,
      bot_skill_overrides: [],
      adaptation_hints: ['contains_local_scripts'],
      uiDirty: true,
    });
    expect(createPayload).toEqual({
      name: 'Weekly Report',
      description: 'Generate executive weekly status summaries',
      content: '# Weekly Report\nSummary first.',
      files: [{ file_path: 'references/guide.md', content: 'Guide text' }],
    });
    expect(createPayload).not.toHaveProperty('slug');
    expect(createPayload).not.toHaveProperty('default_enabled');
    expect(createPayload).not.toHaveProperty('bot_skill_overrides');
    expect(createPayload).not.toHaveProperty('uiDirty');

    const updatePayload = buildUpdateSkillPayload({
      expected_version: 2,
      name: 'Weekly Report v2',
      slug: 'weekly-report',
      description: 'Updated description for weekly summaries',
      content: '# Updated',
      files: [{ file_path: 'references/a.md', content: 'A', size_bytes: 1 }],
      exclude_file_paths: ['references/old.md', '  '],
      delete_asset_paths: ['assets/old.xlsx'],
      is_enabled: true,
      version: 2,
      default_enabled: false,
      extraUiField: 'strip-me',
    });
    expect(updatePayload).toEqual({
      expected_version: 2,
      name: 'Weekly Report v2',
      slug: 'weekly-report',
      description: 'Updated description for weekly summaries',
      content: '# Updated',
      files: [{ file_path: 'references/a.md', content: 'A' }],
      exclude_file_paths: ['references/old.md'],
      delete_asset_paths: ['assets/old.xlsx'],
      is_enabled: true,
    });
    expect(updatePayload).not.toHaveProperty('version');
    expect(updatePayload).not.toHaveProperty('default_enabled');
    expect(updatePayload).not.toHaveProperty('extraUiField');
  });

  it('maintains 100% key parity between zh-CN and en dictionaries with non-empty values', () => {
    const zhKeys = Object.keys(messages['zh-CN']).sort();
    const enKeys = Object.keys(messages.en).sort();
    expect(enKeys).toEqual(zhKeys);
    for (const key of zhKeys as Array<keyof (typeof messages)['zh-CN']>) {
      expect(messages['zh-CN'][key].trim().length).toBeGreaterThan(0);
      expect(messages.en[key].trim().length).toBeGreaterThan(0);
    }
  });
});
