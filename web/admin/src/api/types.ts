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

export interface AdminApproveUserResponse {
  user: UserDTO;
  default_bot?: {
    id: string;
    name: string;
  };
}

export interface AdminGenerateResetCodeResponse {
  user_id: string;
  code: string;
  expires_at: string;
}

// --- Models ---

export type ModelProvider = 'anthropic' | 'openai_compat' | 'gemini' | 'embedding';
export type ChatModelProvider = 'anthropic' | 'openai_compat' | 'gemini';
export type EmbeddingProvider = 'openai_compat' | 'gemini';
export type ModelAPIFormat = 'auto' | 'openai_chat' | 'openai_responses';

export interface AdminModelDTO {
  id: string;
  provider: ChatModelProvider;
  provider_model_id: string;
  api_format?: ModelAPIFormat | string;
  display_name: string;
  supports_tools: boolean;
  supports_caching: boolean;
  supports_vision: boolean;
  context_window: number;
  max_output_tokens: number;
  price_input_micros: number;
  price_cache_write_micros: number;
  price_cache_read_micros: number;
  price_output_micros: number;
  is_default: boolean;
  is_enabled: boolean;
  sort_order: number;
  created_at: string;
  updated_at: string;
  base_url?: string;
  api_key_ref?: string;
  api_key_masked: string;
  has_api_key: boolean;
}

/** Backwards-compatible alias for M3-W1 imports. */
export type AdminModelSummary = AdminModelDTO;

export interface ActivateModelResponse {
  model: AdminModelDTO;
  models: AdminModelDTO[];
}

export interface ModelCatalogLookupMatch {
  catalog_provider: string;
  catalog_model_id: string;
  display_name?: string;
  context_window: number;
  max_output_tokens: number;
  price_input_micros: number;
  price_cache_write_micros: number;
  price_cache_read_micros: number;
  price_output_micros: number;
  supports_tools: boolean;
  supports_caching: boolean;
  supports_vision: boolean;
}

export interface DiscoveredModelDTO {
  id: string;
  display_name?: string;
  catalog_metadata?: ModelCatalogLookupMatch;
}

export interface DiscoverModelsResponse {
  provider: ChatModelProvider;
  base_url: string;
  models: DiscoveredModelDTO[];
}

export interface LookupModelMetadataResponse {
  found: boolean;
  source: string;
  stale?: boolean;
  message?: string;
  match?: ModelCatalogLookupMatch;
}

// --- Decision Model ---

export type DecisionProtocol = 'openai_decisions' | 'systemone' | 'gemini_decisions';

export interface DecisionConfigDTO {
  enabled: boolean;
  protocol: DecisionProtocol;
  base_url: string;
  has_api_key: boolean;
  api_key_masked: string;
  model_id: string;
  display_name: string;
  price_input_micros: number;
  allow_private_ip: boolean;
  updated_at?: string;
}

export interface TestDecisionConfigResponse {
  ok: boolean;
  protocol: string;
  model_id: string;
  latency_ms: number;
  probability?: number;
  message: string;
}

// --- Embedding Model ---

export interface EmbeddingConfigDTO {
  provider: EmbeddingProvider;
  base_url: string;
  provider_model_id: string;
  display_name: string;
  api_key_masked: string;
  has_api_key: boolean;
  dimensions: number;
  price_input_micros: number;
  enabled: boolean;
}

export interface TestEmbeddingConfigResponse {
  ok: boolean;
  provider: EmbeddingProvider;
  model_id: string;
  dimensions: number;
  latency_ms: number;
  message?: string;
}

// --- Connections: OAuth Apps, Shared MCP, Personal Policy ---

export type OAuthConfigMode = 'auto' | 'manual';

export interface AdminOAuthConnectorAppDTO {
  id: string;
  name: string;
  description: string;
  icon: string;
  color: string;
  icon_url?: string;
  icon_updated_at?: string;
  mcp_endpoint_url: string;
  allow_private_ip: boolean;
  config_mode: OAuthConfigMode;
  callback_url: string;
  manual_client_id?: string;
  has_manual_client_secret: boolean;
  manual_auth_endpoint?: string;
  manual_token_endpoint?: string;
  manual_scopes?: string[];
  auth_mode: string;
  has_dcr_client: boolean;
  resolved_auth_endpoint?: string;
  resolved_token_endpoint?: string;
  resolved_supports_dcr: boolean;
  force_read_only: boolean;
  is_enabled: boolean;
  sort_order: number;
  connected_user_count: number;
  last_test_status?: string;
  last_test_error?: string;
  last_tested_at?: string;
  created_at: string;
  updated_at: string;
}

export interface AdminOAuthAppsResponse {
  callback_url: string;
  apps: AdminOAuthConnectorAppDTO[];
}

export interface TestOAuthConnectorAppResponse {
  ok: boolean;
  auth_mode?: string;
  authorization_endpoint?: string;
  token_endpoint?: string;
  supports_dcr: boolean;
  requires_manual_client?: boolean;
  discovered_scopes?: string[];
  message?: string;
  error?: string;
}

export type MCPScope = 'global' | 'user' | 'bot';
export type MCPTransport = 'streamable_http';
export type MCPAuthType = 'none' | 'bearer' | 'api_key' | 'custom_headers' | 'oauth';

export interface MCPServerDTO {
  id: string;
  scope: MCPScope;
  bot_id?: string;
  name: string;
  description: string;
  endpoint_url: string;
  transport: MCPTransport;
  allow_private_ip: boolean;
  auth_type: MCPAuthType;
  auth_header_name?: string;
  has_auth_secret: boolean;
  auth_secret_masked?: string;
  force_read_only: boolean;
  is_enabled: boolean;
  user_enabled?: boolean;
  tool_count: number;
  last_synced_at?: string;
  last_error?: string;
  created_at: string;
  updated_at: string;
}

export interface TestMCPServerResponse {
  ok: boolean;
  tool_count: number;
  read_only_count: number;
  write_count: number;
  message?: string;
  server: MCPServerDTO;
}

/** Mirrors shared/protocol.PersonalMCPPolicyDTO (GET/PUT /v1/admin/connections/policy). */
export interface PersonalMCPPolicyDTO {
  allow_personal_mcp: boolean;
  max_per_user: number;
}

// --- System Settings, System Prompt, Exa Web Search, Attachment Storage ---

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

export type MemoryExtractHealthStatus = 'ok' | 'empty' | 'degraded';

export interface MemoryExtractHealthDTO {
  status: MemoryExtractHealthStatus;
  consecutive_failures: number;
  last_success_at?: string;
  last_failure_at?: string;
  last_error_summary?: string;
}

export type WebSearchProvider = 'exa';
export type ExaSearchType = 'auto' | 'lite' | 'deep-lite' | 'deep';
export type ExaContentMode = 'highlights' | 'text';

export interface WebSearchConfigDTO {
  enabled: boolean;
  provider: WebSearchProvider;
  base_url?: string;
  has_api_key: boolean;
  api_key_masked?: string;
  search_type: ExaSearchType;
  content_mode: ExaContentMode;
  num_results: number;
  max_characters: number;
  max_age_hours: number;
  timeout_seconds: number;
  updated_at?: string;
}

export interface TestWebSearchResponse {
  ok: boolean;
  provider: string;
  latency_ms: number;
  count: number;
  message?: string;
}

export type AttachmentStorageDriver = 'local' | 's3';
export type AttachmentStorageSource = 'admin_setting' | 'env_default' | 'default';

export interface AttachmentStorageS3ConfigDTO {
  endpoint: string;
  region: string;
  bucket: string;
  access_key_id: string;
  has_secret_key: boolean;
  secret_key_masked?: string;
  key_prefix?: string;
  path_style: boolean;
  allow_private_endpoint: boolean;
}

export interface AttachmentStorageConfigDTO {
  driver: AttachmentStorageDriver;
  source: AttachmentStorageSource;
  s3?: AttachmentStorageS3ConfigDTO;
  updated_at?: string;
}

export interface TestAttachmentStorageResponse {
  ok: boolean;
  stage: string;
  latency_ms: number;
  message: string;
}

export interface ToolOverflowStatsDTO {
  blob_count: number;
  total_bytes: number;
  last_gc_at?: string;
  last_gc_deleted: number;
  last_gc_freed_bytes: number;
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
  web_search?: WebSearchConfigDTO;
  tool_overflow_stats?: ToolOverflowStatsDTO;
  memory_extract_health?: MemoryExtractHealthDTO;
  attachment_storage?: AttachmentStorageConfigDTO;
  memory_sleep?: MemorySleepPolicyConfig;
  memory_sleep_status?: MemorySleepOverviewDTO;
  outbound_ssrf_mode?: OutboundSSRFMode;
  outbound_ssrf_fakeip_cidrs?: string;
  updated_at?: string;
}

// --- Global System Prompt (shared/prompttmpl + shared/protocol/admin.go) ---

export interface PlaceholderSpec {
  key: string;
  token: string;
  label: string;
  description: string;
  example: string;
  cache_scope: string;
}

export type HighlightKind = 'valid_placeholder' | 'syntax_error';

export interface HighlightSpan {
  start_byte: number;
  end_byte: number;
  start_rune: number;
  end_rune: number;
  kind: HighlightKind;
  code?: string;
}

export interface ValidationIssue {
  code: string;
  message: string;
  placeholder?: string;
}

export interface ValidationResult {
  valid: boolean;
  blockers: ValidationIssue[];
  warnings: ValidationIssue[];
  used_placeholders: string[];
  highlights?: HighlightSpan[];
  rune_count: number;
  sha256_prefix: string;
}

export interface RenderVars {
  bot_name: string;
  local_date: string;
  date: string;
  weekday: string;
  timezone: string;
  procedural_preferences: string;
}

export interface AdminSystemPromptDTO {
  template: string;
  default_template: string;
  is_default: boolean;
  version: number;
  force_effective_version: number;
  updated_by?: string;
  updated_by_name?: string;
  updated_at?: string;
  sha256_prefix: string;
  placeholders: PlaceholderSpec[];
  validation: ValidationResult;
}

export interface PreviewAdminSystemPromptResponse {
  rendered: string;
  rune_count: number;
  est_tokens: number;
  sample_vars: RenderVars;
  validation: ValidationResult;
}

// --- Usage ---

export type UsageCallType =
  | 'chat_main'
  | 'memory_extract'
  | 'memory_sleep'
  | 'memory_rewrite'
  | 'topic_routing'
  | 'context_compact'
  | 'memory_embedding'
  | 'scheduled_run'
  | 'tool_search';

export type UsageCallGroup = 'chat' | 'background_memory' | 'embedding' | 'scheduled';

export interface TokenUsageSummary {
  request_count: number;
  input_tokens: number;
  cache_write_tokens: number;
  cache_read_tokens: number;
  output_tokens: number;
  cache_hit_rate: number;
  cost_usd_micros: number;
}

export interface AdminUserUsageRow {
  user_id: string;
  email: string;
  nickname: string;
  summary: TokenUsageSummary;
}

export interface AdminModelUsageRow {
  model_id?: string;
  provider: string;
  model_name: string;
  summary: TokenUsageSummary;
}

export interface AdminCallTypeUsageRow {
  call_type: UsageCallType;
  group: UsageCallGroup;
  summary: TokenUsageSummary;
}

export interface AdminCallGroupUsageRow {
  group: UsageCallGroup;
  summary: TokenUsageSummary;
}

export interface AdminUsageResponse {
  from?: string;
  to?: string;
  total: TokenUsageSummary;
  by_call_group: AdminCallGroupUsageRow[];
  by_call_type: AdminCallTypeUsageRow[];
  by_user: AdminUserUsageRow[];
  by_model: AdminModelUsageRow[];
}

export function isAdminRole(role?: string | null): boolean {
  return role === 'owner' || role === 'admin';
}

// --- V4.5 Skills System (shared/protocol/skills.go) ---

export type SkillScope = 'global' | 'bot';
export type SkillCreatedBy = 'admin' | 'ui' | 'chat' | 'import';

export interface SkillFrontmatterMeta {
  allowed_tools?: string[];
  disable_model_invocation?: boolean;
  license?: string;
  metadata?: Record<string, unknown>;
  adaptation_hints?: string[];
}

export interface SkillFileDTO {
  file_path: string;
  content: string;
  size_bytes?: number;
}

export interface SkillAssetDTO {
  id: string;
  path: string;
  filename: string;
  mime_type: string;
  size_bytes: number;
  sha256: string;
  created_at: string;
}

export interface SkillSummaryDTO {
  id: string;
  scope: SkillScope;
  bot_id?: string;
  slug: string;
  name: string;
  description: string;
  is_enabled: boolean;
  sort_order: number;
  version: number;
  companion_file_count: number;
  asset_count: number;
  frontmatter_meta?: SkillFrontmatterMeta;
  created_by: SkillCreatedBy;
  created_at: string;
  updated_at: string;
}

export interface SkillDetailDTO extends SkillSummaryDTO {
  content: string;
  files: SkillFileDTO[];
  assets: SkillAssetDTO[];
}

export interface SkillListResponse {
  skills: SkillSummaryDTO[];
}
