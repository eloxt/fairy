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

const EMBEDDING_MODEL_KEYS = [
  'provider',
  'provider_model_id',
  'base_url',
  'api_key_ref',
  'dimensions',
  'price_input_micros',
] as const;

const MEMORY_BUDGET_KEYS = [
  'hot_max_tokens',
  'hot_max_count',
  'soft_buffer_ratio',
] as const;

const SCHEDULE_POLICY_KEYS = [
  'max_active_per_user',
  'catchup_window_minutes',
  'once_late_notice_max_hours',
  'max_consecutive_failures',
] as const;

const MEMORY_SLEEP_POLICY_KEYS = [
  'enabled',
  'daily_time',
  'temporary_grace_days',
  'similarity_merge_threshold',
  'llm_merge_low',
  'llm_batch_size',
  'max_cluster_size',
  'max_llm_calls_per_user_run',
  'max_users_per_tick',
  'consecutive_fail_backoff',
] as const;

/** Mirrors server/internal/admin.UpdateSystemSettingsRequestV25 (PUT /v1/admin/settings). */
const SYSTEM_SETTINGS_SCALAR_KEYS = [
  'extract_model_id',
  'context_compact_model_id',
  'outbound_ssrf_mode',
  'outbound_ssrf_fakeip_cidrs',
] as const;

function isPlainRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

export function buildUpdateSystemSettingsPayload(
  input: Record<string, unknown>,
): Record<string, unknown> {
  const out: Record<string, unknown> = pickAllowedKeys(input, SYSTEM_SETTINGS_SCALAR_KEYS);
  if (isPlainRecord(input.embedding_model)) {
    out.embedding_model = pickAllowedKeys(input.embedding_model, EMBEDDING_MODEL_KEYS);
  }
  if (isPlainRecord(input.memory_budget)) {
    out.memory_budget = pickAllowedKeys(input.memory_budget, MEMORY_BUDGET_KEYS);
  }
  if (isPlainRecord(input.schedule_policy)) {
    out.schedule_policy = pickAllowedKeys(input.schedule_policy, SCHEDULE_POLICY_KEYS);
  }
  if (isPlainRecord(input.memory_sleep)) {
    out.memory_sleep = pickAllowedKeys(input.memory_sleep, MEMORY_SLEEP_POLICY_KEYS);
  }
  return out;
}

/** Mirrors shared/protocol.PersonalMCPPolicyDTO (PUT /v1/admin/connections/policy). */
const PERSONAL_MCP_POLICY_KEYS = ['allow_personal_mcp', 'max_per_user'] as const;

export function buildUpdatePersonalMCPPolicyPayload(
  input: Record<string, unknown>,
): Partial<Record<(typeof PERSONAL_MCP_POLICY_KEYS)[number], unknown>> {
  return pickAllowedKeys(input, PERSONAL_MCP_POLICY_KEYS);
}
