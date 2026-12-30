import type { DevicePlatform } from './types';

/**
 * Strict allowlist picker to enforce compatibility with server/internal/httpx/httpx.go
 * json.Decoder.DisallowUnknownFields(). Never pass raw UI form state directly to JSON.stringify.
 */
export function pickAllowedKeys<K extends string>(
  source: Record<string, unknown>,
  allowedKeys: readonly K[],
): Partial<Record<K, unknown>> {
  const out: Partial<Record<K, unknown>> = {};
  for (const key of allowedKeys) {
    if (Object.prototype.hasOwnProperty.call(source, key)) {
      const value = source[key];
      if (value !== undefined) {
        out[key] = value;
      }
    }
  }
  return out;
}

export interface LoginPayload {
  email: string;
  password: string;
  device_id?: string;
  platform: DevicePlatform;
}

export function buildLoginPayload(
  input: { email: string; password: string; device_id?: string } & Record<string, unknown>,
): LoginPayload {
  const payload: LoginPayload = {
    email: String(input.email ?? '').trim(),
    password: String(input.password ?? ''),
    platform: 'web',
  };
  if (typeof input.device_id === 'string' && input.device_id.trim() !== '') {
    payload.device_id = input.device_id.trim();
  }
  return payload;
}

export interface AdminExchangePayload {
  code: string;
}

export function buildAdminExchangePayload(
  input: { code: string } & Record<string, unknown>,
): AdminExchangePayload {
  return {
    code: String(input.code ?? '').trim(),
  };
}

export interface LogoutPayload {
  all_devices?: boolean;
}

export function buildLogoutPayload(
  input?: ({ all_devices?: boolean } & Record<string, unknown>) | null,
): LogoutPayload {
  const payload: LogoutPayload = {};
  if (input && input.all_devices === true) {
    payload.all_devices = true;
  }
  return payload;
}

const SYSTEM_PROMPT_UPDATE_KEYS = [
  'template',
  'expected_version',
  'apply_immediately',
] as const;

export function buildUpdateSystemPromptPayload(
  input: Record<string, unknown>,
): Partial<Record<(typeof SYSTEM_PROMPT_UPDATE_KEYS)[number], unknown>> {
  return pickAllowedKeys(input, SYSTEM_PROMPT_UPDATE_KEYS);
}

const SYSTEM_SETTINGS_UPDATE_KEYS = [
  'memory_extraction_model_id',
  'context_compaction_model_id',
  'max_memories_per_bot',
  'max_schedules_per_user',
  'sleep_consolidation_enabled',
  'allow_user_custom_mcp',
  'max_user_custom_mcp',
  'outbound_ssrf_mode',
  'outbound_ssrf_fakeip_cidrs',
] as const;

export function buildUpdateSystemSettingsPayload(
  input: Record<string, unknown>,
): Partial<Record<(typeof SYSTEM_SETTINGS_UPDATE_KEYS)[number], unknown>> {
  return pickAllowedKeys(input, SYSTEM_SETTINGS_UPDATE_KEYS);
}
