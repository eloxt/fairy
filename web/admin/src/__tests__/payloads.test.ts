import { describe, expect, it } from 'vitest';
import {
  buildAdminExchangePayload,
  buildLoginPayload,
  buildLogoutPayload,
  buildUpdatePersonalMCPPolicyPayload,
  buildUpdateSystemPromptPayload,
  buildUpdateSystemSettingsPayload,
} from '../api/payloads';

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

  it('strips extra fields from admin-exchange payload', () => {
    const payload = buildAdminExchangePayload({
      code: '  one-time-code-xyz  ',
      hashRaw: '#code=one-time-code-xyz',
      attempt: 1,
    });
    expect(payload).toEqual({ code: 'one-time-code-xyz' });
    expect(Object.keys(payload)).toEqual(['code']);
  });

  it('builds minimal logout payload without unknown fields', () => {
    expect(buildLogoutPayload({ all_devices: false, reason: 'ui-click' })).toEqual({});
    expect(buildLogoutPayload({ all_devices: true, reason: 'ui-click' })).toEqual({
      all_devices: true,
    });
  });

  it('strips UI helper keys from system prompt, system settings (nested V25), and personal MCP policy payloads', () => {
    const promptPayload = buildUpdateSystemPromptPayload({
      template: 'You are {{bot_name}}',
      expected_version: 3,
      apply_immediately: false,
      previewOpen: true,
      warningsCount: 2,
      localDraftDirty: true,
    });
    expect(promptPayload).toEqual({
      template: 'You are {{bot_name}}',
      expected_version: 3,
      apply_immediately: false,
    });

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
      // Legacy/unknown keys must be stripped so backend DisallowUnknownFields never returns 400.
      max_memories_per_bot: 200,
      max_schedules_per_user: 20,
      sleep_consolidation_enabled: true,
      allow_user_custom_mcp: true,
      uiSaving: true,
      testingConnection: false,
    });
    expect(settingsPayload).toEqual({
      extract_model_id: 'model-extract-1',
      context_compact_model_id: 'model-compact-1',
      outbound_ssrf_mode: 'strict',
      outbound_ssrf_fakeip_cidrs: '198.18.0.0/15',
      memory_budget: {
        hot_max_tokens: 2500,
        hot_max_count: 100,
        soft_buffer_ratio: 0.2,
      },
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
    });

    const mcpPolicyPayload = buildUpdatePersonalMCPPolicyPayload({
      allow_personal_mcp: true,
      max_per_user: 10,
      localEditing: true,
      unknownKey: 'strip-me',
    });
    expect(mcpPolicyPayload).toEqual({
      allow_personal_mcp: true,
      max_per_user: 10,
    });
  });
});
