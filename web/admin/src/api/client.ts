import type { AdminLanguage } from '../i18n/messages';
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
} from './payloads';
import { isAdminRole } from './types';
import type {
  APIResponse,
  ActivateModelResponse,
  AdminApproveUserResponse,
  AdminGenerateResetCodeResponse,
  AdminModelDTO,
  AdminOAuthAppsResponse,
  AdminOAuthConnectorAppDTO,
  AdminSessionResponse,
  AdminSettingsSummary,
  AdminSystemPromptDTO,
  AdminUsageResponse,
  AttachmentStorageConfigDTO,
  DecisionConfigDTO,
  DiscoverModelsResponse,
  EmbeddingConfigDTO,
  LookupModelMetadataResponse,
  MCPServerDTO,
  MeResponse,
  PersonalMCPPolicyDTO,
  PreviewAdminSystemPromptResponse,
  SkillDetailDTO,
  SkillListResponse,
  SkillSummaryDTO,
  TestAttachmentStorageResponse,
  TestDecisionConfigResponse,
  TestEmbeddingConfigResponse,
  TestMCPServerResponse,
  TestOAuthConnectorAppResponse,
  TestWebSearchResponse,
  UserDTO,
  WebSearchConfigDTO,
} from './types';

export class APIError extends Error {
  readonly status: number;
  readonly code: string;
  readonly details?: unknown;

  constructor(status: number, code: string, message: string, details?: unknown) {
    super(message);
    this.name = 'APIError';
    this.status = status;
    this.code = code;
    this.details = details;
  }
}

// Memory-only closure for the short-lived Access JWT.
// SECURITY INVARIANT: NEVER persist Access Token to localStorage, sessionStorage, or document.cookie.
let memoryAccessToken: string | null = null;
let currentLanguage: AdminLanguage = 'zh-CN';
let authEpoch = 0;
let inflightRefresh: Promise<AdminSessionResponse | null> | null = null;
let refreshAbortController: AbortController | null = null;
let sessionUpdatedListener: ((session: AdminSessionResponse) => void) | null = null;
let sessionExpiredListener: (() => void) | null = null;

export function getAccessToken(): string | null {
  return memoryAccessToken;
}

export function setAccessToken(token: string | null): void {
  memoryAccessToken = token && token.trim() !== '' ? token : null;
}

export function clearAccessToken(): void {
  authEpoch += 1;
  memoryAccessToken = null;
  if (refreshAbortController) {
    refreshAbortController.abort();
    refreshAbortController = null;
  }
  inflightRefresh = null;
}

export function setApiLanguage(lang: AdminLanguage): void {
  currentLanguage = lang;
}

export function getApiLanguage(): AdminLanguage {
  return currentLanguage;
}

export function registerAuthCallbacks(callbacks: {
  onSessionUpdated?: (session: AdminSessionResponse) => void;
  onSessionExpired?: () => void;
}): () => void {
  sessionUpdatedListener = callbacks.onSessionUpdated ?? null;
  sessionExpiredListener = callbacks.onSessionExpired ?? null;
  return () => {
    if (sessionUpdatedListener === (callbacks.onSessionUpdated ?? null)) {
      sessionUpdatedListener = null;
    }
    if (sessionExpiredListener === (callbacks.onSessionExpired ?? null)) {
      sessionExpiredListener = null;
    }
  };
}

/** Reset internal state (for unit tests). */
export function resetApiClientStateForTest(): void {
  if (refreshAbortController) {
    refreshAbortController.abort();
    refreshAbortController = null;
  }
  authEpoch = 0;
  memoryAccessToken = null;
  inflightRefresh = null;
  sessionUpdatedListener = null;
  sessionExpiredListener = null;
}

interface RequestOptions {
  method?: 'GET' | 'POST' | 'PUT' | 'PATCH' | 'DELETE';
  body?: unknown;
  rawBody?: BodyInit;
  auth?: boolean;
  skipAuthRetry?: boolean;
  signal?: AbortSignal;
}

async function parseEnvelope<T>(res: Response): Promise<APIResponse<T>> {
  const text = await res.text();
  if (!text) {
    return {};
  }
  try {
    return JSON.parse(text) as APIResponse<T>;
  } catch {
    return {};
  }
}

export async function refreshSession(): Promise<AdminSessionResponse | null> {
  if (inflightRefresh) {
    return inflightRefresh;
  }

  const epoch = authEpoch;
  const controller = new AbortController();
  refreshAbortController = controller;

  let task!: Promise<AdminSessionResponse | null>;
  task = (async () => {
    try {
      const res = await fetch('/v1/auth/refresh', {
        method: 'POST',
        credentials: 'same-origin',
        headers: {
          'Accept-Language': currentLanguage,
          'Content-Type': 'application/json',
        },
        body: '{}',
        signal: controller.signal,
      });
      if (epoch !== authEpoch) {
        return null;
      }
      if (!res.ok) {
        if (epoch === authEpoch) {
          memoryAccessToken = null;
        }
        return null;
      }
      const env = await parseEnvelope<AdminSessionResponse>(res);
      if (epoch !== authEpoch) {
        return null;
      }
      if (!env.data || !env.data.access_token || !isAdminRole(env.data.user?.role)) {
        if (epoch === authEpoch) {
          memoryAccessToken = null;
        }
        return null;
      }
      setAccessToken(env.data.access_token);
      sessionUpdatedListener?.(env.data);
      return env.data;
    } catch {
      return null;
    } finally {
      if (inflightRefresh === task) {
        inflightRefresh = null;
      }
      if (refreshAbortController === controller) {
        refreshAbortController = null;
      }
    }
  })();

  inflightRefresh = task;
  return task;
}

export async function apiRequest<T>(path: string, options: RequestOptions = {}): Promise<T> {
  const method = options.method ?? 'GET';
  const useAuth = options.auth ?? true;
  const isAuthPath = path.startsWith('/v1/auth/');
  const requestEpoch = authEpoch;

  const exec = async (tokenOverride?: string | null): Promise<Response> => {
    const headers: Record<string, string> = {
      'Accept-Language': currentLanguage,
    };
    if (options.body !== undefined) {
      headers['Content-Type'] = 'application/json';
    }
    const token = tokenOverride !== undefined ? tokenOverride : memoryAccessToken;
    if (useAuth && token) {
      headers['Authorization'] = `Bearer ${token}`;
    }

    return fetch(path, {
      method,
      credentials: 'same-origin',
      headers,
      body:
        options.rawBody !== undefined
          ? options.rawBody
          : options.body !== undefined
            ? JSON.stringify(options.body)
            : undefined,
      signal: options.signal,
    });
  };

  let res = await exec();

  if (res.status === 401 && useAuth && !options.skipAuthRetry && !isAuthPath) {
    const refreshed = await refreshSession();
    if (requestEpoch === authEpoch) {
      if (refreshed && refreshed.access_token) {
        res = await exec(refreshed.access_token);
      } else {
        clearAccessToken();
        sessionExpiredListener?.();
      }
    }
  }

  const envelope = await parseEnvelope<T>(res);
  if (!res.ok || envelope.error) {
    throw new APIError(
      res.status,
      envelope.error?.code ?? 'ERR_HTTP',
      envelope.error?.message ?? (res.statusText || 'Request failed'),
      envelope.error?.details,
    );
  }

  return envelope.data as T;
}

export const ALLOWED_RASTER_IMAGE_MIMES = new Set(['image/png', 'image/jpeg', 'image/webp']);

export function isAllowedRasterImageMime(rawMime: string | null | undefined): boolean {
  if (!rawMime) return false;
  const base = rawMime.split(';')[0]?.trim().toLowerCase() ?? '';
  return ALLOWED_RASTER_IMAGE_MIMES.has(base);
}

/**
 * Fetches an authenticated binary raster image asset (such as /v1/connectors/oauth-apps/{id}/icon
 * or /v1/users/{id}/avatar) with the in-memory Bearer token, single-flight 401 refresh, session
 * expiry synchronization, and strict raster MIME allowlist (PNG/JPEG/WebP only; rejects SVG).
 */
export async function fetchAuthenticatedBlob(url: string, signal?: AbortSignal): Promise<Blob | null> {
  const requestEpoch = authEpoch;
  const exec = async (tokenOverride?: string | null): Promise<Response> => {
    const headers: Record<string, string> = {
      'Accept-Language': currentLanguage,
    };
    const token = tokenOverride !== undefined ? tokenOverride : memoryAccessToken;
    if (token) {
      headers['Authorization'] = `Bearer ${token}`;
    }
    return fetch(url, {
      method: 'GET',
      credentials: 'same-origin',
      headers,
      signal,
    });
  };

  let res = await exec();
  if (res.status === 401) {
    const refreshed = await refreshSession();
    if (requestEpoch === authEpoch) {
      if (refreshed && refreshed.access_token) {
        res = await exec(refreshed.access_token);
      } else {
        clearAccessToken();
        sessionExpiredListener?.();
        return null;
      }
    }
  }
  if (!res.ok) {
    return null;
  }
  const headerMime = res.headers.get('Content-Type');
  if (headerMime && !isAllowedRasterImageMime(headerMime)) {
    return null;
  }
  const blob = await res.blob();
  const effectiveMime = blob.type || headerMime || '';
  if (!isAllowedRasterImageMime(effectiveMime)) {
    return null;
  }
  return blob;
}

// --- Auth ---

export async function loginAdmin(
  input: { email: string; password: string } & Record<string, unknown>,
): Promise<AdminSessionResponse> {
  const payload = buildLoginPayload(input);
  return apiRequest<AdminSessionResponse>('/v1/auth/login', {
    method: 'POST',
    body: payload,
    auth: false,
    skipAuthRetry: true,
  });
}

export async function exchangeAdminSSO(
  input: { code: string } & Record<string, unknown>,
): Promise<AdminSessionResponse> {
  const payload = buildAdminExchangePayload(input);
  return apiRequest<AdminSessionResponse>('/v1/auth/admin-exchange', {
    method: 'POST',
    body: payload,
    auth: false,
    skipAuthRetry: true,
  });
}

export async function logoutAdmin(options?: {
  all_devices?: boolean;
  tokenOverride?: string;
}): Promise<void> {
  const payload = buildLogoutPayload(options);
  const headers: Record<string, string> = {
    'Accept-Language': currentLanguage,
    'Content-Type': 'application/json',
  };
  const token = options?.tokenOverride ?? memoryAccessToken;
  if (token) {
    headers['Authorization'] = `Bearer ${token}`;
  }
  // Invalidate authEpoch and abort any in-flight refresh BEFORE awaiting the network logout call
  // so a slow refresh response can never resurrect a logged-out session.
  clearAccessToken();
  await fetch('/v1/auth/logout', {
    method: 'POST',
    credentials: 'same-origin',
    headers,
    body: JSON.stringify(payload),
  });
}

export async function fetchMe(): Promise<MeResponse> {
  return apiRequest<MeResponse>('/v1/auth/me');
}

// --- Users ---

export async function listAdminUsers(status?: string): Promise<UserDTO[]> {
  const qs = status ? `?status=${encodeURIComponent(status)}` : '';
  const data = await apiRequest<UserDTO[] | { users?: UserDTO[] }>(`/v1/admin/users${qs}`);
  if (Array.isArray(data)) {
    return data;
  }
  return Array.isArray(data?.users) ? data.users : [];
}

export async function approveAdminUser(userId: string): Promise<AdminApproveUserResponse> {
  return apiRequest<AdminApproveUserResponse>(`/v1/admin/users/${encodeURIComponent(userId)}/approve`, {
    method: 'POST',
  });
}

export async function rejectAdminUser(userId: string): Promise<UserDTO> {
  return apiRequest<UserDTO>(`/v1/admin/users/${encodeURIComponent(userId)}/reject`, {
    method: 'POST',
  });
}

export async function disableAdminUser(userId: string): Promise<UserDTO> {
  return apiRequest<UserDTO>(`/v1/admin/users/${encodeURIComponent(userId)}/disable`, {
    method: 'POST',
  });
}

export async function restoreAdminUser(userId: string): Promise<UserDTO> {
  return apiRequest<UserDTO>(`/v1/admin/users/${encodeURIComponent(userId)}/restore`, {
    method: 'POST',
  });
}

export async function generateUserResetCode(userId: string): Promise<AdminGenerateResetCodeResponse> {
  return apiRequest<AdminGenerateResetCodeResponse>(
    `/v1/admin/users/${encodeURIComponent(userId)}/reset-code`,
    { method: 'POST' },
  );
}

// --- Models ---

export async function listAdminModels(): Promise<AdminModelDTO[]> {
  const data = await apiRequest<AdminModelDTO[] | { models?: AdminModelDTO[] }>('/v1/admin/models');
  if (Array.isArray(data)) {
    return data;
  }
  return Array.isArray(data?.models) ? data.models : [];
}

export async function createAdminModel(input: Record<string, unknown>): Promise<AdminModelDTO> {
  return apiRequest<AdminModelDTO>('/v1/admin/models', {
    method: 'POST',
    body: buildCreateModelPayload(input),
  });
}

export async function updateAdminModel(
  modelId: string,
  input: Record<string, unknown>,
): Promise<AdminModelDTO> {
  return apiRequest<AdminModelDTO>(`/v1/admin/models/${encodeURIComponent(modelId)}`, {
    method: 'PATCH',
    body: buildUpdateModelPayload(input),
  });
}

export async function activateAdminModel(modelId: string): Promise<ActivateModelResponse> {
  return apiRequest<ActivateModelResponse>(
    `/v1/admin/models/${encodeURIComponent(modelId)}/activate`,
    { method: 'POST' },
  );
}

export async function deleteAdminModel(modelId: string): Promise<{ deleted: boolean }> {
  return apiRequest<{ deleted: boolean }>(`/v1/admin/models/${encodeURIComponent(modelId)}`, {
    method: 'DELETE',
  });
}

export async function discoverAdminModels(
  input: Record<string, unknown>,
): Promise<DiscoverModelsResponse> {
  return apiRequest<DiscoverModelsResponse>('/v1/admin/models/discover', {
    method: 'POST',
    body: buildDiscoverModelsPayload(input),
  });
}

export async function lookupAdminModelMetadata(
  input: Record<string, unknown>,
): Promise<LookupModelMetadataResponse> {
  return apiRequest<LookupModelMetadataResponse>('/v1/admin/models/lookup', {
    method: 'POST',
    body: buildLookupModelMetadataPayload(input),
  });
}

// --- Decision Config ---

export async function getDecisionConfig(): Promise<DecisionConfigDTO> {
  return apiRequest<DecisionConfigDTO>('/v1/admin/decision-config');
}

export async function updateDecisionConfig(
  input: Record<string, unknown>,
): Promise<DecisionConfigDTO> {
  return apiRequest<DecisionConfigDTO>('/v1/admin/decision-config', {
    method: 'PUT',
    body: buildUpdateDecisionConfigPayload(input),
  });
}

export async function testDecisionConfig(
  input: Record<string, unknown>,
): Promise<TestDecisionConfigResponse> {
  return apiRequest<TestDecisionConfigResponse>('/v1/admin/decision-config/test', {
    method: 'POST',
    body: buildTestDecisionConfigPayload(input),
  });
}

// --- Embedding Config ---

export async function getEmbeddingConfig(): Promise<EmbeddingConfigDTO> {
  return apiRequest<EmbeddingConfigDTO>('/v1/admin/embedding-config');
}

export async function updateEmbeddingConfig(
  input: Record<string, unknown>,
): Promise<EmbeddingConfigDTO> {
  return apiRequest<EmbeddingConfigDTO>('/v1/admin/embedding-config', {
    method: 'PUT',
    body: buildUpdateEmbeddingConfigPayload(input),
  });
}

export async function testEmbeddingConfig(
  input: Record<string, unknown>,
): Promise<TestEmbeddingConfigResponse> {
  return apiRequest<TestEmbeddingConfigResponse>('/v1/admin/embedding-config/test', {
    method: 'POST',
    body: buildTestEmbeddingConfigPayload(input),
  });
}

// --- Connections: OAuth Apps, Shared MCP, Personal Policy ---

export async function listAdminOAuthApps(): Promise<AdminOAuthAppsResponse> {
  const data = await apiRequest<AdminOAuthAppsResponse>('/v1/admin/connections/oauth-apps');
  return {
    callback_url: data?.callback_url ?? '',
    apps: Array.isArray(data?.apps) ? data.apps : [],
  };
}

export async function createAdminOAuthApp(
  input: Record<string, unknown>,
): Promise<AdminOAuthConnectorAppDTO> {
  return apiRequest<AdminOAuthConnectorAppDTO>('/v1/admin/connections/oauth-apps', {
    method: 'POST',
    body: buildUpsertOAuthAppPayload(input),
  });
}

export async function updateAdminOAuthApp(
  appId: string,
  input: Record<string, unknown>,
): Promise<AdminOAuthConnectorAppDTO> {
  return apiRequest<AdminOAuthConnectorAppDTO>(
    `/v1/admin/connections/oauth-apps/${encodeURIComponent(appId)}`,
    {
      method: 'PUT',
      body: buildUpsertOAuthAppPayload(input),
    },
  );
}

export async function deleteAdminOAuthApp(appId: string): Promise<{ deleted: boolean }> {
  return apiRequest<{ deleted: boolean }>(
    `/v1/admin/connections/oauth-apps/${encodeURIComponent(appId)}`,
    { method: 'DELETE' },
  );
}

export async function testAdminOAuthAppConfig(
  input: Record<string, unknown>,
): Promise<TestOAuthConnectorAppResponse> {
  return apiRequest<TestOAuthConnectorAppResponse>('/v1/admin/connections/oauth-apps/test', {
    method: 'POST',
    body: buildUpsertOAuthAppPayload(input),
  });
}

export async function uploadAdminOAuthAppIcon(
  appId: string,
  file: File,
): Promise<AdminOAuthConnectorAppDTO> {
  const form = new FormData();
  form.append('file', file);
  return apiRequest<AdminOAuthConnectorAppDTO>(
    `/v1/admin/connections/oauth-apps/${encodeURIComponent(appId)}/icon`,
    {
      method: 'PUT',
      rawBody: form,
    },
  );
}

export async function deleteAdminOAuthAppIcon(
  appId: string,
): Promise<AdminOAuthConnectorAppDTO> {
  return apiRequest<AdminOAuthConnectorAppDTO>(
    `/v1/admin/connections/oauth-apps/${encodeURIComponent(appId)}/icon`,
    { method: 'DELETE' },
  );
}

export async function listAdminMCPServers(): Promise<MCPServerDTO[]> {
  const data = await apiRequest<{ servers?: MCPServerDTO[] } | MCPServerDTO[]>(
    '/v1/admin/connections/mcp-servers',
  );
  if (Array.isArray(data)) return data;
  return Array.isArray(data?.servers) ? data.servers : [];
}

export async function createAdminMCPServer(
  input: Record<string, unknown>,
): Promise<MCPServerDTO> {
  return apiRequest<MCPServerDTO>('/v1/admin/connections/mcp-servers', {
    method: 'POST',
    body: buildCreateMCPServerPayload(input),
  });
}

export async function updateAdminMCPServer(
  serverId: string,
  input: Record<string, unknown>,
): Promise<MCPServerDTO> {
  return apiRequest<MCPServerDTO>(
    `/v1/admin/connections/mcp-servers/${encodeURIComponent(serverId)}`,
    {
      method: 'PATCH',
      body: buildUpdateMCPServerPayload(input),
    },
  );
}

export async function deleteAdminMCPServer(serverId: string): Promise<{ deleted: boolean }> {
  return apiRequest<{ deleted: boolean }>(
    `/v1/admin/connections/mcp-servers/${encodeURIComponent(serverId)}`,
    { method: 'DELETE' },
  );
}

export async function testAdminMCPServerById(serverId: string): Promise<TestMCPServerResponse> {
  return apiRequest<TestMCPServerResponse>(
    `/v1/admin/connections/mcp-servers/${encodeURIComponent(serverId)}/test`,
    { method: 'POST' },
  );
}

export async function testAdminMCPServerConfig(
  input: Record<string, unknown>,
): Promise<TestMCPServerResponse> {
  return apiRequest<TestMCPServerResponse>('/v1/admin/connections/mcp-servers/test', {
    method: 'POST',
    body: buildTestMCPServerPayload(input),
  });
}

export async function getPersonalMCPPolicy(): Promise<PersonalMCPPolicyDTO> {
  return apiRequest<PersonalMCPPolicyDTO>('/v1/admin/connections/policy');
}

export async function updatePersonalMCPPolicy(
  input: Record<string, unknown>,
): Promise<PersonalMCPPolicyDTO> {
  return apiRequest<PersonalMCPPolicyDTO>('/v1/admin/connections/policy', {
    method: 'PUT',
    body: buildUpdatePersonalMCPPolicyPayload(input),
  });
}

// --- System Settings, Prompt, Web Search, Attachment Storage ---

export async function getAdminSettings(): Promise<AdminSettingsSummary> {
  return apiRequest<AdminSettingsSummary>('/v1/admin/settings');
}

export async function updateAdminSettings(
  input: Record<string, unknown>,
): Promise<AdminSettingsSummary> {
  return apiRequest<AdminSettingsSummary>('/v1/admin/settings', {
    method: 'PUT',
    body: buildUpdateSystemSettingsPayload(input),
  });
}

export async function getAdminSystemPrompt(): Promise<AdminSystemPromptDTO> {
  return apiRequest<AdminSystemPromptDTO>('/v1/admin/system-prompt');
}

export async function updateAdminSystemPrompt(
  input: Record<string, unknown>,
): Promise<AdminSystemPromptDTO> {
  return apiRequest<AdminSystemPromptDTO>('/v1/admin/system-prompt', {
    method: 'PUT',
    body: buildUpdateSystemPromptPayload(input),
  });
}

export async function resetAdminSystemPrompt(
  input: Record<string, unknown>,
): Promise<AdminSystemPromptDTO> {
  return apiRequest<AdminSystemPromptDTO>('/v1/admin/system-prompt/reset', {
    method: 'POST',
    body: buildResetSystemPromptPayload(input),
  });
}

export async function previewAdminSystemPrompt(
  input: Record<string, unknown>,
): Promise<PreviewAdminSystemPromptResponse> {
  return apiRequest<PreviewAdminSystemPromptResponse>('/v1/admin/system-prompt/preview', {
    method: 'POST',
    body: buildPreviewSystemPromptPayload(input),
  });
}

export async function getWebSearchConfig(): Promise<WebSearchConfigDTO> {
  return apiRequest<WebSearchConfigDTO>('/v1/admin/settings/web-search');
}

export async function updateWebSearchConfig(
  input: Record<string, unknown>,
): Promise<WebSearchConfigDTO> {
  return apiRequest<WebSearchConfigDTO>('/v1/admin/settings/web-search', {
    method: 'PUT',
    body: buildUpdateWebSearchPayload(input),
  });
}

export async function testWebSearchConfig(
  input: Record<string, unknown>,
): Promise<TestWebSearchResponse> {
  return apiRequest<TestWebSearchResponse>('/v1/admin/settings/web-search/test', {
    method: 'POST',
    body: buildTestWebSearchPayload(input),
  });
}

export async function getAttachmentStorageConfig(): Promise<AttachmentStorageConfigDTO> {
  return apiRequest<AttachmentStorageConfigDTO>('/v1/admin/attachment-storage');
}

export async function updateAttachmentStorageConfig(
  input: Record<string, unknown>,
): Promise<AttachmentStorageConfigDTO> {
  return apiRequest<AttachmentStorageConfigDTO>('/v1/admin/attachment-storage', {
    method: 'PUT',
    body: buildUpdateAttachmentStoragePayload(input),
  });
}

export async function testAttachmentStorageConfig(
  input: Record<string, unknown>,
): Promise<TestAttachmentStorageResponse> {
  return apiRequest<TestAttachmentStorageResponse>('/v1/admin/attachment-storage/test', {
    method: 'POST',
    body: buildTestAttachmentStoragePayload(input),
  });
}

// --- Usage ---

export interface AdminUsageQuery {
  from?: string;
  to?: string;
  user_id?: string;
  model_id?: string;
  call_type?: string;
}

export async function getAdminUsage(
  query: AdminUsageQuery = {},
  signal?: AbortSignal,
): Promise<AdminUsageResponse> {
  const params = new URLSearchParams();
  if (query.from) params.set('from', query.from);
  if (query.to) params.set('to', query.to);
  if (query.user_id) params.set('user_id', query.user_id);
  if (query.model_id) params.set('model_id', query.model_id);
  if (query.call_type) params.set('call_type', query.call_type);
  const qs = params.toString();
  return apiRequest<AdminUsageResponse>(`/v1/admin/usage${qs ? `?${qs}` : ''}`, { signal });
}

// --- V4.5 Global Skills ---

export async function listAdminSkills(signal?: AbortSignal): Promise<SkillSummaryDTO[]> {
  const data = await apiRequest<SkillListResponse>('/v1/admin/skills', { signal });
  return Array.isArray(data?.skills) ? data.skills : [];
}

export async function getAdminSkill(id: string, signal?: AbortSignal): Promise<SkillDetailDTO> {
  return apiRequest<SkillDetailDTO>(`/v1/admin/skills/${encodeURIComponent(id)}`, { signal });
}

export async function createAdminSkill(input: Record<string, unknown>): Promise<SkillDetailDTO> {
  return apiRequest<SkillDetailDTO>('/v1/admin/skills', {
    method: 'POST',
    body: buildCreateSkillPayload(input),
  });
}

export async function importAdminSkill(
  file: File,
  options: { overwrite?: boolean; is_enabled?: boolean } = {},
): Promise<SkillDetailDTO> {
  const formData = new FormData();
  formData.append('file', file);
  const params = new URLSearchParams();
  if (options.overwrite) {
    params.set('overwrite', 'true');
  }
  if (options.is_enabled !== undefined) {
    params.set('is_enabled', options.is_enabled ? 'true' : 'false');
  }
  const qs = params.toString();
  return apiRequest<SkillDetailDTO>(`/v1/admin/skills/import${qs ? `?${qs}` : ''}`, {
    method: 'POST',
    rawBody: formData,
  });
}

export async function updateAdminSkill(
  id: string,
  input: Record<string, unknown>,
): Promise<SkillDetailDTO> {
  return apiRequest<SkillDetailDTO>(`/v1/admin/skills/${encodeURIComponent(id)}`, {
    method: 'PATCH',
    body: buildUpdateSkillPayload(input),
  });
}

export async function deleteAdminSkill(id: string): Promise<{ deleted: boolean }> {
  return apiRequest<{ deleted: boolean }>(`/v1/admin/skills/${encodeURIComponent(id)}`, {
    method: 'DELETE',
  });
}

function parseFilenameFromContentDisposition(header: string | null, fallback: string): string {
  if (!header) return fallback;
  const quoted = /filename="([^"]+)"/i.exec(header);
  if (quoted && quoted[1]) return quoted[1];
  const bare = /filename=([^;\s]+)/i.exec(header);
  if (bare && bare[1]) return bare[1];
  return fallback;
}

export async function exportAdminSkillZip(
  id: string,
  fallbackSlug = 'skill',
): Promise<{ blob: Blob; filename: string }> {
  const path = `/v1/admin/skills/${encodeURIComponent(id)}/export`;
  const requestEpoch = authEpoch;
  const exec = async (tokenOverride?: string | null): Promise<Response> => {
    const headers: Record<string, string> = {
      'Accept-Language': currentLanguage,
    };
    const token = tokenOverride !== undefined ? tokenOverride : memoryAccessToken;
    if (token) {
      headers['Authorization'] = `Bearer ${token}`;
    }
    return fetch(path, {
      method: 'GET',
      credentials: 'same-origin',
      headers,
    });
  };

  let res = await exec();
  if (res.status === 401) {
    const refreshed = await refreshSession();
    if (requestEpoch === authEpoch) {
      if (refreshed && refreshed.access_token) {
        res = await exec(refreshed.access_token);
      } else {
        clearAccessToken();
        sessionExpiredListener?.();
      }
    }
  }

  if (!res.ok) {
    const envelope = await parseEnvelope<unknown>(res);
    throw new APIError(
      res.status,
      envelope.error?.code ?? 'ERR_HTTP',
      envelope.error?.message ?? (res.statusText || 'Export failed'),
      envelope.error?.details,
    );
  }

  const blob = await res.blob();
  const safeSlug = fallbackSlug.trim() || 'skill';
  const filename = parseFilenameFromContentDisposition(
    res.headers.get('Content-Disposition'),
    `${safeSlug}.zip`,
  );
  return { blob, filename };
}
