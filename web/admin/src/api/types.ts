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

export interface AdminSettingsSummary {
  default_model_id?: string;
  memory_extraction_model_id?: string;
  context_compaction_model_id?: string;
  max_memories_per_bot?: number;
  max_schedules_per_user?: number;
  sleep_consolidation_enabled?: boolean;
}

export function isAdminRole(role?: string | null): boolean {
  return role === 'owner' || role === 'admin';
}
