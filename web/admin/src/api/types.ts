export type UserRole = 'owner' | 'admin' | 'user';
export type UserStatus = 'pending' | 'active' | 'rejected' | 'disabled';
export type DevicePlatform = 'macos' | 'windows' | 'linux' | 'ios' | 'android' | 'web' | 'unknown';

export interface APIErrorPayload {
  code: string;
  message: string;
  details?: unknown;
}

export interface PageMeta {
  total?: number;
  limit?: number;
  offset?: number;
  has_more?: boolean;
  next_cursor?: string;
}

export interface APIResponse<T> {
  data?: T;
  meta?: PageMeta;
  error?: APIErrorPayload;
}

export interface UserDTO {
  id: string;
  email: string;
  nickname: string;
  signup_note?: string;
  role: UserRole;
  status: UserStatus;
  token_version: number;
  avatar_url?: string;
  avatar_updated_at?: string;
  reviewed_by?: string;
  reviewed_at?: string;
  created_at: string;
  updated_at: string;
}

export interface AdminSessionResponse {
  access_token: string;
  access_expires_at: string;
  user: UserDTO;
}

export interface MeResponse {
  user: UserDTO;
  active_model_supports_vision: boolean;
}

export interface AdminModelSummary {
  id: string;
  provider: string;
  provider_model_id: string;
  display_name: string;
  is_default: boolean;
  is_enabled: boolean;
}

export type OutboundSSRFMode = 'strict' | 'transparent_proxy' | 'basic';

export interface EmbeddingModelConfig {
  provider?: string;
  provider_model_id?: string;
  base_url?: string;
  api_key_ref?: string;
  dimensions?: number;
  price_input_micros?: number;
}

export interface MemoryBudgetConfig {
  hot_max_tokens: number;
  hot_max_count: number;
  soft_buffer_ratio: number;
}

export interface SchedulePolicyConfig {
  max_active_per_user: number;
  catchup_window_minutes: number;
  once_late_notice_max_hours: number;
  max_consecutive_failures: number;
}

export interface MemorySleepPolicyConfig {
  enabled: boolean;
  daily_time: string;
  temporary_grace_days: number;
  similarity_merge_threshold: number;
  llm_merge_low: number;
  llm_batch_size: number;
  max_cluster_size: number;
  max_llm_calls_per_user_run: number;
  max_users_per_tick: number;
  consecutive_fail_backoff: number;
}

export interface MemorySleepOverviewDTO {
  last_run_at?: string;
  last_status: string;
  completed_users_24h: number;
  failed_users_24h: number;
}

/** Mirrors server/internal/store.SystemSettingsDTOV25 (GET /v1/admin/settings). */
export interface AdminSettingsSummary {
  default_chat_model_id?: string;
  decision_model_id?: string;
  extract_model_id?: string;
  context_compact_model_id?: string;
  embedding_model?: EmbeddingModelConfig;
  memory_budget?: MemoryBudgetConfig;
  schedule_policy?: SchedulePolicyConfig;
  memory_sleep?: MemorySleepPolicyConfig;
  memory_sleep_status?: MemorySleepOverviewDTO;
  outbound_ssrf_mode?: OutboundSSRFMode;
  outbound_ssrf_fakeip_cidrs?: string;
  updated_at?: string;
}

/** Mirrors shared/protocol.PersonalMCPPolicyDTO (GET/PUT /v1/admin/connections/policy). */
export interface PersonalMCPPolicyDTO {
  allow_personal_mcp: boolean;
  max_per_user: number;
}

export function isAdminRole(role?: string | null): boolean {
  return role === 'owner' || role === 'admin';
}
