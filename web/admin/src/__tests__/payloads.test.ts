import { describe, expect, it } from 'vitest';
import {
  buildAdminExchangePayload,
  buildLoginPayload,
  buildLogoutPayload,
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

  it('strips UI helper keys from system prompt & system settings update payloads', () => {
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
      max_memories_per_bot: 200,
      max_schedules_per_user: 20,
      sleep_consolidation_enabled: true,
      uiSaving: true,
      testingConnection: false,
    });
    expect(settingsPayload).toEqual({
      max_memories_per_bot: 200,
      max_schedules_per_user: 20,
      sleep_consolidation_enabled: true,
    });
  });
});
