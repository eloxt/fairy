import type { AdminLanguage } from '../i18n/messages';
import {
  buildAdminExchangePayload,
  buildLoginPayload,
  buildLogoutPayload,
} from './payloads';
import { isAdminRole } from './types';
import type {
  APIResponse,
  AdminModelSummary,
  AdminSessionResponse,
  AdminSettingsSummary,
  MeResponse,
  UserDTO,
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
      body: options.body !== undefined ? JSON.stringify(options.body) : undefined,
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

export async function loginAdmin(input: { email: string; password: string } & Record<string, unknown>): Promise<AdminSessionResponse> {
  const payload = buildLoginPayload(input);
  const data = await apiRequest<AdminSessionResponse>('/v1/auth/login', {
    method: 'POST',
    body: payload,
    auth: false,
    skipAuthRetry: true,
  });
  return data;
}

export async function exchangeAdminSSO(input: { code: string } & Record<string, unknown>): Promise<AdminSessionResponse> {
  const payload = buildAdminExchangePayload(input);
  const data = await apiRequest<AdminSessionResponse>('/v1/auth/admin-exchange', {
    method: 'POST',
    body: payload,
    auth: false,
    skipAuthRetry: true,
  });
  return data;
}

export async function logoutAdmin(options?: { all_devices?: boolean; tokenOverride?: string }): Promise<void> {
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

export async function listAdminUsers(status?: string): Promise<UserDTO[]> {
  const qs = status ? `?status=${encodeURIComponent(status)}` : '';
  const data = await apiRequest<UserDTO[] | { users?: UserDTO[] }>(`/v1/admin/users${qs}`);
  if (Array.isArray(data)) {
    return data;
  }
  return Array.isArray(data?.users) ? data.users : [];
}

export async function listAdminModels(): Promise<AdminModelSummary[]> {
  const data = await apiRequest<AdminModelSummary[] | { models?: AdminModelSummary[] }>('/v1/admin/models');
  if (Array.isArray(data)) {
    return data;
  }
  return Array.isArray(data?.models) ? data.models : [];
}

export async function getAdminSettings(): Promise<AdminSettingsSummary> {
  return apiRequest<AdminSettingsSummary>('/v1/admin/settings');
}
