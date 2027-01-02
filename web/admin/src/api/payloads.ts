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

function isPlainRecord(value: unknown): value is Record<string, unknown> {
  return typeof value === 'object' && value !== null && !Array.isArray(value);
}

// --- Auth ---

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

// --- Models (shared/protocol/admin.go) ---

const CREATE_MODEL_KEYS = [
  'provider',
  'provider_model_id',
  'api_format',
  'base_url',
  'api_key',
  'api_key_ref',
  'display_name',
  'supports_tools',
  'supports_caching',
  'supports_vision',
  'context_window',
  'max_output_tokens',
  'price_input_micros',
  'price_cache_write_micros',
  'price_cache_read_micros',
  'price_output_micros',
  'is_default',
  'is_enabled',
  'sort_order',
] as const;

export function buildCreateModelPayload(
  input: Record<string, unknown>,
): Partial<Record<(typeof CREATE_MODEL_KEYS)[number], unknown>> {
  const picked = pickAllowedKeys(input, CREATE_MODEL_KEYS);
  if (typeof picked.api_key === 'string' && picked.api_key.trim() === '') {
    delete picked.api_key;
  }
  return picked;
}

const UPDATE_MODEL_KEYS = CREATE_MODEL_KEYS;

export function buildUpdateModelPayload(
  input: Record<string, unknown>,
): Partial<Record<(typeof UPDATE_MODEL_KEYS)[number], unknown>> {
  const picked = pickAllowedKeys(input, UPDATE_MODEL_KEYS);
  // Blank api_key preserves stored secret on server; omit so we never overwrite or leak placeholder.
  if (typeof picked.api_key === 'string' && picked.api_key.trim() === '') {
    delete picked.api_key;
  }
  return picked;
}

const DISCOVER_MODELS_KEYS = [
  'provider',
  'base_url',
  'api_key',
  'existing_model_id',
] as const;

export function buildDiscoverModelsPayload(
  input: Record<string, unknown>,
): Partial<Record<(typeof DISCOVER_MODELS_KEYS)[number], unknown>> {
  const picked = pickAllowedKeys(input, DISCOVER_MODELS_KEYS);
  if (typeof picked.api_key === 'string' && picked.api_key.trim() === '') {
    delete picked.api_key;
  }
  if (typeof picked.existing_model_id === 'string' && picked.existing_model_id.trim() === '') {
    delete picked.existing_model_id;
  }
  return picked;
}

const LOOKUP_MODEL_METADATA_KEYS = ['provider', 'model_id'] as const;

export function buildLookupModelMetadataPayload(
  input: Record<string, unknown>,
): Partial<Record<(typeof LOOKUP_MODEL_METADATA_KEYS)[number], unknown>> {
  return pickAllowedKeys(input, LOOKUP_MODEL_METADATA_KEYS);
}

// --- Decision Config (shared/protocol/admin.go) ---

const UPDATE_DECISION_CONFIG_KEYS = [
  'enabled',
  'protocol',
  'base_url',
  'api_key',
  'model_id',
  'display_name',
  'price_input_micros',
  'allow_private_ip',
] as const;

export function buildUpdateDecisionConfigPayload(
  input: Record<string, unknown>,
): Partial<Record<(typeof UPDATE_DECISION_CONFIG_KEYS)[number], unknown>> {
  const picked = pickAllowedKeys(input, UPDATE_DECISION_CONFIG_KEYS);
  if (typeof picked.api_key === 'string' && picked.api_key.trim() === '') {
    delete picked.api_key;
  }
  return picked;
}

const TEST_DECISION_CONFIG_KEYS = [
  'protocol',
  'base_url',
  'api_key',
  'model_id',
  'allow_private_ip',
] as const;

export function buildTestDecisionConfigPayload(
  input: Record<string, unknown>,
): Partial<Record<(typeof TEST_DECISION_CONFIG_KEYS)[number], unknown>> {
  const picked = pickAllowedKeys(input, TEST_DECISION_CONFIG_KEYS);
  if (typeof picked.api_key === 'string' && picked.api_key.trim() === '') {
    delete picked.api_key;
  }
  return picked;
}

// --- Embedding Config (shared/protocol/admin.go) ---

const UPDATE_EMBEDDING_CONFIG_KEYS = [
  'provider',
  'base_url',
  'provider_model_id',
  'display_name',
  'api_key',
  'dimensions',
  'price_input_micros',
  'enabled',
] as const;

export function buildUpdateEmbeddingConfigPayload(
  input: Record<string, unknown>,
): Partial<Record<(typeof UPDATE_EMBEDDING_CONFIG_KEYS)[number], unknown>> {
  const picked = pickAllowedKeys(input, UPDATE_EMBEDDING_CONFIG_KEYS);
  if (typeof picked.api_key === 'string' && picked.api_key.trim() === '') {
    delete picked.api_key;
  }
  return picked;
}

const TEST_EMBEDDING_CONFIG_KEYS = [
  'provider',
  'base_url',
  'provider_model_id',
  'api_key',
  'dimensions',
] as const;

export function buildTestEmbeddingConfigPayload(
  input: Record<string, unknown>,
): Partial<Record<(typeof TEST_EMBEDDING_CONFIG_KEYS)[number], unknown>> {
  const picked = pickAllowedKeys(input, TEST_EMBEDDING_CONFIG_KEYS);
  if (typeof picked.api_key === 'string' && picked.api_key.trim() === '') {
    delete picked.api_key;
  }
  return picked;
}

// --- Connections: OAuth Apps & Shared MCP & Personal Policy (shared/protocol/connector.go) ---

const UPSERT_OAUTH_APP_KEYS = [
  'name',
  'description',
  'icon',
  'color',
  'mcp_endpoint_url',
  'allow_private_ip',
  'config_mode',
  'manual_client_id',
  'manual_client_secret',
  'clear_manual_secret',
  'manual_auth_endpoint',
  'manual_token_endpoint',
  'manual_scopes',
  'force_read_only',
  'is_enabled',
  'sort_order',
] as const;

export function buildUpsertOAuthAppPayload(
  input: Record<string, unknown>,
): Partial<Record<(typeof UPSERT_OAUTH_APP_KEYS)[number], unknown>> {
  const picked = pickAllowedKeys(input, UPSERT_OAUTH_APP_KEYS);
  if (typeof picked.manual_client_secret === 'string' && picked.manual_client_secret.trim() === '') {
    delete picked.manual_client_secret;
  }
  return picked;
}

const CREATE_MCP_SERVER_KEYS = [
  'name',
  'description',
  'endpoint_url',
  'transport',
  'allow_private_ip',
  'auth_type',
  'auth_header_name',
  'auth_secret',
  'custom_headers',
  'force_read_only',
  'is_enabled',
] as const;

function sanitizeStringRecord(value: unknown): Record<string, string> | undefined {
  if (!isPlainRecord(value)) return undefined;
  const out: Record<string, string> = {};
  for (const [k, v] of Object.entries(value)) {
    const key = k.trim();
    if (key !== '' && typeof v === 'string') {
      out[key] = v;
    }
  }
  return Object.keys(out).length > 0 ? out : undefined;
}

export function buildCreateMCPServerPayload(
  input: Record<string, unknown>,
): Partial<Record<(typeof CREATE_MCP_SERVER_KEYS)[number], unknown>> {
  const picked = pickAllowedKeys(input, CREATE_MCP_SERVER_KEYS);
  if (typeof picked.auth_secret === 'string' && picked.auth_secret.trim() === '') {
    delete picked.auth_secret;
  }
  if ('custom_headers' in picked) {
    const cleanHeaders = sanitizeStringRecord(picked.custom_headers);
    if (cleanHeaders) {
      picked.custom_headers = cleanHeaders;
    } else {
      delete picked.custom_headers;
    }
  }
  return picked;
}

const UPDATE_MCP_SERVER_KEYS = CREATE_MCP_SERVER_KEYS;

export function buildUpdateMCPServerPayload(
  input: Record<string, unknown>,
): Partial<Record<(typeof UPDATE_MCP_SERVER_KEYS)[number], unknown>> {
  const picked = pickAllowedKeys(input, UPDATE_MCP_SERVER_KEYS);
  if (typeof picked.auth_secret === 'string' && picked.auth_secret.trim() === '') {
    delete picked.auth_secret;
  }
  if ('custom_headers' in picked) {
    const cleanHeaders = sanitizeStringRecord(picked.custom_headers);
    if (cleanHeaders) {
      picked.custom_headers = cleanHeaders;
    } else {
      delete picked.custom_headers;
    }
  }
  return picked;
}

const TEST_MCP_SERVER_KEYS = [
  'server_id',
  'name',
  'endpoint_url',
  'transport',
  'allow_private_ip',
  'auth_type',
  'auth_header_name',
  'auth_secret',
  'custom_headers',
  'force_read_only',
] as const;

export function buildTestMCPServerPayload(
  input: Record<string, unknown>,
): Partial<Record<(typeof TEST_MCP_SERVER_KEYS)[number], unknown>> {
  const picked = pickAllowedKeys(input, TEST_MCP_SERVER_KEYS);
  if (typeof picked.auth_secret === 'string' && picked.auth_secret.trim() === '') {
    delete picked.auth_secret;
  }
  if (typeof picked.server_id === 'string' && picked.server_id.trim() === '') {
    delete picked.server_id;
  }
  if ('custom_headers' in picked) {
    const cleanHeaders = sanitizeStringRecord(picked.custom_headers);
    if (cleanHeaders) {
      picked.custom_headers = cleanHeaders;
    } else {
      delete picked.custom_headers;
    }
  }
  return picked;
}

/** Mirrors shared/protocol.PersonalMCPPolicyDTO (PUT /v1/admin/connections/policy). */
const PERSONAL_MCP_POLICY_KEYS = ['allow_personal_mcp', 'max_per_user'] as const;

export function buildUpdatePersonalMCPPolicyPayload(
  input: Record<string, unknown>,
): Partial<Record<(typeof PERSONAL_MCP_POLICY_KEYS)[number], unknown>> {
  return pickAllowedKeys(input, PERSONAL_MCP_POLICY_KEYS);
}

// --- System Prompt (shared/protocol/admin.go) ---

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

const SYSTEM_PROMPT_RESET_KEYS = ['apply_immediately'] as const;

export function buildResetSystemPromptPayload(
  input: Record<string, unknown>,
): Partial<Record<(typeof SYSTEM_PROMPT_RESET_KEYS)[number], unknown>> {
  return pickAllowedKeys(input, SYSTEM_PROMPT_RESET_KEYS);
}

const SYSTEM_PROMPT_PREVIEW_KEYS = [
  'template',
  'bot_name',
  'timezone',
  'empty_procedural',
] as const;

export function buildPreviewSystemPromptPayload(
  input: Record<string, unknown>,
): Partial<Record<(typeof SYSTEM_PROMPT_PREVIEW_KEYS)[number], unknown>> {
  return pickAllowedKeys(input, SYSTEM_PROMPT_PREVIEW_KEYS);
}

// --- System Settings V25 (server/internal/admin/service.go) ---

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

const SYSTEM_SETTINGS_SCALAR_KEYS = [
  'extract_model_id',
  'context_compact_model_id',
  'outbound_ssrf_mode',
  'outbound_ssrf_fakeip_cidrs',
] as const;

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

// --- Web Search (Exa, shared/protocol/admin.go) ---

const UPDATE_WEB_SEARCH_KEYS = [
  'enabled',
  'provider',
  'base_url',
  'api_key',
  'clear_api_key',
  'search_type',
  'content_mode',
  'num_results',
  'max_characters',
  'max_age_hours',
  'timeout_seconds',
] as const;

export function buildUpdateWebSearchPayload(
  input: Record<string, unknown>,
): Partial<Record<(typeof UPDATE_WEB_SEARCH_KEYS)[number], unknown>> {
  const picked = pickAllowedKeys(input, UPDATE_WEB_SEARCH_KEYS);
  if (typeof picked.api_key === 'string' && picked.api_key.trim() === '') {
    delete picked.api_key;
  }
  return picked;
}

const TEST_WEB_SEARCH_KEYS = [
  'base_url',
  'api_key',
  'search_type',
  'content_mode',
  'max_characters',
  'max_age_hours',
  'timeout_seconds',
] as const;

export function buildTestWebSearchPayload(
  input: Record<string, unknown>,
): Partial<Record<(typeof TEST_WEB_SEARCH_KEYS)[number], unknown>> {
  const picked = pickAllowedKeys(input, TEST_WEB_SEARCH_KEYS);
  if (typeof picked.api_key === 'string' && picked.api_key.trim() === '') {
    delete picked.api_key;
  }
  return picked;
}

// --- Attachment Storage (shared/protocol/admin.go) ---

const ATTACHMENT_STORAGE_S3_KEYS = [
  'endpoint',
  'region',
  'bucket',
  'access_key_id',
  'secret_access_key',
  'key_prefix',
  'path_style',
  'allow_private_endpoint',
] as const;

function pickAttachmentS3(input: Record<string, unknown>): Record<string, unknown> {
  const picked = pickAllowedKeys(input, ATTACHMENT_STORAGE_S3_KEYS);
  if (typeof picked.secret_access_key === 'string' && picked.secret_access_key.trim() === '') {
    delete picked.secret_access_key;
  }
  return picked;
}

export function buildUpdateAttachmentStoragePayload(
  input: Record<string, unknown>,
): Record<string, unknown> {
  const out: Record<string, unknown> = pickAllowedKeys(input, ['driver'] as const);
  if (isPlainRecord(input.s3)) {
    out.s3 = pickAttachmentS3(input.s3);
  }
  return out;
}

export function buildTestAttachmentStoragePayload(
  input: Record<string, unknown>,
): Record<string, unknown> {
  const out: Record<string, unknown> = {};
  if (isPlainRecord(input.s3)) {
    out.s3 = pickAttachmentS3(input.s3);
  }
  return out;
}

// --- V4.5 Skills System (shared/protocol/skills.go) ---

const SKILL_FILE_INPUT_KEYS = ['file_path', 'content'] as const;

function sanitizeSkillFiles(raw: unknown): Array<Record<string, unknown>> | undefined {
  if (!Array.isArray(raw)) return undefined;
  const out: Array<Record<string, unknown>> = [];
  for (const item of raw) {
    if (!isPlainRecord(item)) continue;
    const picked = pickAllowedKeys(item, SKILL_FILE_INPUT_KEYS);
    if (typeof picked.file_path === 'string' && picked.file_path.trim() !== '') {
      out.push({
        file_path: picked.file_path.trim(),
        content: typeof picked.content === 'string' ? picked.content : '',
      });
    }
  }
  return out;
}

function sanitizeStringArray(raw: unknown): string[] | undefined {
  if (!Array.isArray(raw)) return undefined;
  return raw
    .filter((v): v is string => typeof v === 'string' && v.trim() !== '')
    .map((v) => v.trim());
}

const CREATE_SKILL_SCALAR_KEYS = [
  'name',
  'slug',
  'description',
  'content',
  'is_enabled',
  'sort_order',
] as const;

export function buildCreateSkillPayload(
  input: Record<string, unknown>,
): Record<string, unknown> {
  const picked: Record<string, unknown> = pickAllowedKeys(input, CREATE_SKILL_SCALAR_KEYS);
  if (typeof picked.slug === 'string' && picked.slug.trim() === '') {
    delete picked.slug;
  }
  if ('files' in input) {
    const cleanFiles = sanitizeSkillFiles(input.files);
    if (cleanFiles && cleanFiles.length > 0) {
      picked.files = cleanFiles;
    }
  }
  return picked;
}

const UPDATE_SKILL_SCALAR_KEYS = [
  'expected_version',
  'name',
  'slug',
  'description',
  'content',
  'is_enabled',
  'sort_order',
] as const;

export function buildUpdateSkillPayload(
  input: Record<string, unknown>,
): Record<string, unknown> {
  const picked: Record<string, unknown> = pickAllowedKeys(input, UPDATE_SKILL_SCALAR_KEYS);
  if (typeof picked.slug === 'string' && picked.slug.trim() === '') {
    delete picked.slug;
  }
  if ('files' in input) {
    const cleanFiles = sanitizeSkillFiles(input.files);
    if (cleanFiles !== undefined) {
      picked.files = cleanFiles;
    }
  }
  if ('exclude_file_paths' in input) {
    const cleanPaths = sanitizeStringArray(input.exclude_file_paths);
    if (cleanPaths && cleanPaths.length > 0) {
      picked.exclude_file_paths = cleanPaths;
    }
  }
  if ('delete_asset_paths' in input) {
    const cleanPaths = sanitizeStringArray(input.delete_asset_paths);
    if (cleanPaths && cleanPaths.length > 0) {
      picked.delete_asset_paths = cleanPaths;
    }
  }
  return picked;
}
