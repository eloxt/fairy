import { useCallback, useEffect, useRef, useState } from 'react';
import {
  AlertCircle,
  Check,
  CheckCircle2,
  Copy,
  ImagePlus,
  Plus,
  RefreshCw,
  Trash2,
} from 'lucide-react';
import {
  APIError,
  createAdminMCPServer,
  createAdminOAuthApp,
  deleteAdminMCPServer,
  deleteAdminOAuthApp,
  deleteAdminOAuthAppIcon,
  getPersonalMCPPolicy,
  listAdminMCPServers,
  listAdminOAuthApps,
  testAdminMCPServerById,
  testAdminMCPServerConfig,
  testAdminOAuthAppConfig,
  updateAdminMCPServer,
  updateAdminOAuthApp,
  updatePersonalMCPPolicy,
  uploadAdminOAuthAppIcon,
} from '../api/client';
import type {
  AdminOAuthConnectorAppDTO,
  MCPAuthType,
  MCPServerDTO,
  OAuthConfigMode,
  PersonalMCPPolicyDTO,
} from '../api/types';
import { AuthenticatedImage } from '../components/ui/AuthenticatedImage';
import { Button } from '../components/ui/Button';
import { CardRow, CardSection } from '../components/ui/Card';
import { ConfirmModal } from '../components/ui/ConfirmModal';
import { Input } from '../components/ui/Input';
import { Modal } from '../components/ui/Modal';
import { Select } from '../components/ui/Select';
import { Switch } from '../components/ui/Switch';
import { useToast } from '../components/ui/Toast';
import { useI18n } from '../i18n/I18nProvider';
import { copyTextToClipboard, secretPlaceholder } from '../utils/format';

const MAX_ICON_BYTES = 2 * 1024 * 1024;
const ALLOWED_ICON_MIMES = new Set(['image/png', 'image/jpeg', 'image/webp']);
const ALLOWED_ICON_EXTS = ['.png', '.jpg', '.jpeg', '.webp'];

interface OAuthFormState {
  name: string;
  description: string;
  mcp_endpoint_url: string;
  config_mode: OAuthConfigMode;
  manual_client_id: string;
  manual_client_secret: string;
  manual_auth_endpoint: string;
  manual_token_endpoint: string;
  manual_scopes: string;
  force_read_only: boolean;
  allow_private_ip: boolean;
}

interface MCPFormState {
  name: string;
  description: string;
  endpoint_url: string;
  auth_type: MCPAuthType;
  auth_header_name: string;
  auth_secret: string;
  custom_headers_json: string;
  force_read_only: boolean;
  allow_private_ip: boolean;
}

interface InlineTestResult {
  ok: boolean;
  message: string;
}

function defaultOAuthForm(): OAuthFormState {
  return {
    name: '',
    description: '',
    mcp_endpoint_url: '',
    config_mode: 'auto',
    manual_client_id: '',
    manual_client_secret: '',
    manual_auth_endpoint: '',
    manual_token_endpoint: '',
    manual_scopes: '',
    force_read_only: false,
    allow_private_ip: false,
  };
}

function oauthFormFromApp(app: AdminOAuthConnectorAppDTO): OAuthFormState {
  return {
    name: app.name ?? '',
    description: app.description ?? '',
    mcp_endpoint_url: app.mcp_endpoint_url ?? '',
    config_mode: app.config_mode === 'manual' ? 'manual' : 'auto',
    manual_client_id: app.manual_client_id ?? '',
    manual_client_secret: '',
    manual_auth_endpoint: app.manual_auth_endpoint ?? '',
    manual_token_endpoint: app.manual_token_endpoint ?? '',
    manual_scopes: Array.isArray(app.manual_scopes) ? app.manual_scopes.join(' ') : '',
    force_read_only: Boolean(app.force_read_only),
    allow_private_ip: Boolean(app.allow_private_ip),
  };
}

function defaultMCPForm(): MCPFormState {
  return {
    name: '',
    description: '',
    endpoint_url: '',
    auth_type: 'none',
    auth_header_name: 'X-API-Key',
    auth_secret: '',
    custom_headers_json: '',
    force_read_only: false,
    allow_private_ip: false,
  };
}

function mcpFormFromServer(srv: MCPServerDTO): MCPFormState {
  const authType: MCPAuthType = (srv.auth_type || 'none') as MCPAuthType;
  return {
    name: srv.name ?? '',
    description: srv.description ?? '',
    endpoint_url: srv.endpoint_url ?? '',
    auth_type: authType,
    auth_header_name: srv.auth_header_name || 'X-API-Key',
    auth_secret: '',
    custom_headers_json: '',
    force_read_only: Boolean(srv.force_read_only),
    allow_private_ip: Boolean(srv.allow_private_ip),
  };
}

function parseCustomHeadersJSON(
  raw: string,
): { ok: true; headers?: Record<string, string> } | { ok: false } {
  const trimmed = raw.trim();
  if (trimmed === '') {
    return { ok: true, headers: undefined };
  }
  try {
    const parsed: unknown = JSON.parse(trimmed);
    if (typeof parsed !== 'object' || parsed === null || Array.isArray(parsed)) {
      return { ok: false };
    }
    const entries = Object.entries(parsed as Record<string, unknown>);
    if (entries.length === 0) return { ok: false };
    const headers: Record<string, string> = {};
    for (const [k, v] of entries) {
      const key = k.trim();
      if (!key || typeof v !== 'string') {
        return { ok: false };
      }
      headers[key] = v;
    }
    return { ok: true, headers };
  } catch {
    return { ok: false };
  }
}

function errorMessage(err: unknown, fallback: string): string {
  if (err instanceof APIError && err.message) return err.message;
  if (err instanceof Error && err.message) return err.message;
  return fallback;
}

function parseScopes(raw: string): string[] {
  return raw
    .split(/[\s,]+/)
    .map((s) => s.trim())
    .filter(Boolean);
}

export function ConnectionsTab() {
  const { t, language } = useI18n();
  const { pushToast } = useToast();

  const [oauthApps, setOAuthApps] = useState<AdminOAuthConnectorAppDTO[]>([]);
  const [callbackUrl, setCallbackUrl] = useState('');
  const [mcpServers, setMCPServers] = useState<MCPServerDTO[]>([]);
  const [policy, setPolicy] = useState<PersonalMCPPolicyDTO>({
    allow_personal_mcp: true,
    max_per_user: 5,
  });
  const [maxPerUserInput, setMaxPerUserInput] = useState('5');

  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);

  // OAuth Modal state
  const [oauthModalOpen, setOAuthModalOpen] = useState(false);
  const [editingOAuth, setEditingOAuth] = useState<AdminOAuthConnectorAppDTO | null>(null);
  const [oauthForm, setOAuthForm] = useState<OAuthFormState>(defaultOAuthForm);
  const [oauthSaving, setOAuthSaving] = useState(false);
  const [oauthTesting, setOAuthTesting] = useState(false);
  const [oauthError, setOAuthError] = useState<string | null>(null);
  const [oauthTestResult, setOAuthTestResult] = useState<InlineTestResult | null>(null);
  const [copiedCallback, setCopiedCallback] = useState(false);

  // Local icon upload preview state (zero dirty write until Save)
  const fileInputRef = useRef<HTMLInputElement | null>(null);
  const [pendingIconFile, setPendingIconFile] = useState<File | null>(null);
  const [pendingIconPreviewUrl, setPendingIconPreviewUrl] = useState<string | null>(null);
  const [iconCleared, setIconCleared] = useState(false);
  const [iconError, setIconError] = useState<string | null>(null);

  // OAuth Delete confirm
  const [deleteOAuthTarget, setDeleteOAuthTarget] = useState<AdminOAuthConnectorAppDTO | null>(null);
  const [deletingOAuth, setDeletingOAuth] = useState(false);

  // Shared MCP Modal & row state
  const [mcpModalOpen, setMCPModalOpen] = useState(false);
  const [editingMCP, setEditingMCP] = useState<MCPServerDTO | null>(null);
  const [mcpForm, setMCPForm] = useState<MCPFormState>(defaultMCPForm);
  const [mcpSaving, setMCPSaving] = useState(false);
  const [mcpTesting, setMCPTesting] = useState(false);
  const [mcpError, setMCPError] = useState<string | null>(null);
  const [mcpTestResult, setMCPTestResult] = useState<InlineTestResult | null>(null);
  const [testingServerId, setTestingServerId] = useState<string | null>(null);
  const [togglingServerId, setTogglingServerId] = useState<string | null>(null);
  const [deleteMCPTarget, setDeleteMCPTarget] = useState<MCPServerDTO | null>(null);
  const [deletingMCP, setDeletingMCP] = useState(false);

  // Personal MCP Policy state
  const [savingPolicy, setSavingPolicy] = useState(false);
  const [policyError, setPolicyError] = useState<string | null>(null);

  const revokePreviewUrl = useCallback((url: string | null) => {
    if (url && url.startsWith('blob:')) {
      URL.revokeObjectURL(url);
    }
  }, []);

  useEffect(() => {
    return () => {
      revokePreviewUrl(pendingIconPreviewUrl);
    };
  }, [pendingIconPreviewUrl, revokePreviewUrl]);

  const loadAll = useCallback(async () => {
    setLoading(true);
    setLoadError(null);
    try {
      const [oauthRes, mcpRes, policyRes] = await Promise.all([
        listAdminOAuthApps(),
        listAdminMCPServers(),
        getPersonalMCPPolicy().catch(() => ({ allow_personal_mcp: true, max_per_user: 5 })),
      ]);
      setOAuthApps(oauthRes.apps);
      setCallbackUrl(oauthRes.callback_url);
      setMCPServers(mcpRes);
      setPolicy(policyRes);
      setMaxPerUserInput(String(policyRes.max_per_user ?? 5));
    } catch (err) {
      setLoadError(errorMessage(err, t('common.loadFailed')));
    } finally {
      setLoading(false);
    }
  }, [t]);

  useEffect(() => {
    void loadAll();
  }, [loadAll]);

  // --- OAuth Connector handlers ---

  const resetIconDraft = () => {
    revokePreviewUrl(pendingIconPreviewUrl);
    setPendingIconFile(null);
    setPendingIconPreviewUrl(null);
    setIconCleared(false);
    setIconError(null);
    if (fileInputRef.current) {
      fileInputRef.current.value = '';
    }
  };

  const openAddOAuth = () => {
    resetIconDraft();
    setEditingOAuth(null);
    setOAuthForm(defaultOAuthForm());
    setOAuthError(null);
    setOAuthTestResult(null);
    setCopiedCallback(false);
    setOAuthModalOpen(true);
  };

  const openEditOAuth = (app: AdminOAuthConnectorAppDTO) => {
    resetIconDraft();
    setEditingOAuth(app);
    setOAuthForm(oauthFormFromApp(app));
    setOAuthError(null);
    setOAuthTestResult(null);
    setCopiedCallback(false);
    setOAuthModalOpen(true);
  };

  const closeOAuthModal = () => {
    resetIconDraft();
    setOAuthModalOpen(false);
  };

  const handleIconFileSelected = (file: File | null) => {
    setIconError(null);
    if (!file) return;

    const lowerName = file.name.toLowerCase();
    const mime = (file.type || '').toLowerCase();

    if (mime === 'image/svg+xml' || lowerName.endsWith('.svg')) {
      setIconError(t('connections.iconInvalidSvg'));
      if (fileInputRef.current) fileInputRef.current.value = '';
      return;
    }

    const validMime = ALLOWED_ICON_MIMES.has(mime);
    const validExt = ALLOWED_ICON_EXTS.some((ext) => lowerName.endsWith(ext));
    if (!validMime && !validExt) {
      setIconError(t('connections.iconInvalidType'));
      if (fileInputRef.current) fileInputRef.current.value = '';
      return;
    }
    if (mime && !validMime) {
      setIconError(t('connections.iconInvalidType'));
      if (fileInputRef.current) fileInputRef.current.value = '';
      return;
    }

    if (file.size > MAX_ICON_BYTES) {
      setIconError(t('connections.iconTooLarge'));
      if (fileInputRef.current) fileInputRef.current.value = '';
      return;
    }

    revokePreviewUrl(pendingIconPreviewUrl);
    const localUrl = URL.createObjectURL(file);
    setPendingIconFile(file);
    setPendingIconPreviewUrl(localUrl);
    setIconCleared(false);
  };

  const handleClearIcon = () => {
    revokePreviewUrl(pendingIconPreviewUrl);
    setPendingIconFile(null);
    setPendingIconPreviewUrl(null);
    setIconCleared(true);
    setIconError(null);
    if (fileInputRef.current) {
      fileInputRef.current.value = '';
    }
  };

  const buildOAuthPayloadInput = (): Record<string, unknown> => ({
    name: oauthForm.name.trim(),
    description: oauthForm.description.trim(),
    mcp_endpoint_url: oauthForm.mcp_endpoint_url.trim(),
    config_mode: oauthForm.config_mode,
    manual_client_id: oauthForm.manual_client_id.trim(),
    manual_client_secret: oauthForm.manual_client_secret.trim(),
    manual_auth_endpoint:
      oauthForm.config_mode === 'manual' ? oauthForm.manual_auth_endpoint.trim() : undefined,
    manual_token_endpoint:
      oauthForm.config_mode === 'manual' ? oauthForm.manual_token_endpoint.trim() : undefined,
    manual_scopes:
      oauthForm.config_mode === 'manual' ? parseScopes(oauthForm.manual_scopes) : undefined,
    force_read_only: oauthForm.force_read_only,
    allow_private_ip: oauthForm.allow_private_ip,
    is_enabled: editingOAuth ? editingOAuth.is_enabled : true,
  });

  const handleTestOAuthConfig = async () => {
    if (!oauthForm.name.trim() || !oauthForm.mcp_endpoint_url.trim()) {
      setOAuthError(t('connections.oauthRequired'));
      return;
    }
    setOAuthTesting(true);
    setOAuthError(null);
    setOAuthTestResult(null);
    try {
      const res = await testAdminOAuthAppConfig(buildOAuthPayloadInput());
      if (res.ok) {
        setOAuthTestResult({
          ok: true,
          message:
            res.message ||
            t('connections.oauthTestOk').replace('{mode}', res.auth_mode || oauthForm.config_mode),
        });
      } else {
        setOAuthTestResult({
          ok: false,
          message: res.error || res.message || t('common.testFailed'),
        });
      }
    } catch (err) {
      setOAuthTestResult({
        ok: false,
        message: errorMessage(err, t('common.testFailed')),
      });
    } finally {
      setOAuthTesting(false);
    }
  };

  const handleSaveOAuth = async () => {
    if (!oauthForm.name.trim() || !oauthForm.mcp_endpoint_url.trim()) {
      setOAuthError(t('connections.oauthRequired'));
      return;
    }
    setOAuthSaving(true);
    setOAuthError(null);
    try {
      const isEdit = Boolean(editingOAuth);
      const hadExistingIcon = Boolean(editingOAuth?.icon_url);
      let saved = editingOAuth
        ? await updateAdminOAuthApp(editingOAuth.id, buildOAuthPayloadInput())
        : await createAdminOAuthApp(buildOAuthPayloadInput());

      // Immediately sync saved connector into state and switch modal to edit mode so
      // an icon upload failure cannot cause duplicate POST on retry.
      setOAuthApps((prev) =>
        isEdit ? prev.map((item) => (item.id === saved.id ? saved : item)) : [...prev, saved],
      );
      setEditingOAuth(saved);

      // Commit icon upload / deletion ONLY on explicit Save (zero dirty write on file pick).
      if (pendingIconFile || ((hadExistingIcon || Boolean(saved.icon_url)) && iconCleared)) {
        try {
          if (pendingIconFile) {
            saved = await uploadAdminOAuthAppIcon(saved.id, pendingIconFile);
          } else {
            saved = await deleteAdminOAuthAppIcon(saved.id);
          }
          setOAuthApps((prev) => prev.map((item) => (item.id === saved.id ? saved : item)));
          setEditingOAuth(saved);
        } catch (iconErr) {
          const detail = errorMessage(iconErr, '');
          setOAuthError(
            detail
              ? `${t('connections.oauthIconPartialFailed')} (${detail})`
              : t('connections.oauthIconPartialFailed'),
          );
          return;
        }
      }

      closeOAuthModal();
      pushToast(t('common.saved'), 'success');
    } catch (err) {
      setOAuthError(errorMessage(err, t('common.saveFailed')));
    } finally {
      setOAuthSaving(false);
    }
  };

  const handleConfirmDeleteOAuth = async () => {
    if (!deleteOAuthTarget) return;
    setDeletingOAuth(true);
    try {
      await deleteAdminOAuthApp(deleteOAuthTarget.id);
      setOAuthApps((prev) => prev.filter((item) => item.id !== deleteOAuthTarget.id));
      setDeleteOAuthTarget(null);
      pushToast(t('connections.oauthDeleted'), 'success');
    } catch (err) {
      pushToast(errorMessage(err, t('common.saveFailed')), 'danger');
    } finally {
      setDeletingOAuth(false);
    }
  };

  const handleCopyCallback = async () => {
    const targetUrl = editingOAuth?.callback_url || callbackUrl;
    if (!targetUrl) return;
    const ok = await copyTextToClipboard(targetUrl);
    if (ok) {
      setCopiedCallback(true);
      window.setTimeout(() => setCopiedCallback(false), 1800);
    }
  };

  // --- Shared MCP handlers ---

  const openAddMCP = () => {
    setEditingMCP(null);
    setMCPForm(defaultMCPForm());
    setMCPError(null);
    setMCPTestResult(null);
    setMCPModalOpen(true);
  };

  const openEditMCP = (srv: MCPServerDTO) => {
    setEditingMCP(srv);
    setMCPForm(mcpFormFromServer(srv));
    setMCPError(null);
    setMCPTestResult(null);
    setMCPModalOpen(true);
  };

  const handleToggleMCPEnabled = async (srv: MCPServerDTO, nextEnabled: boolean) => {
    const prevList = mcpServers;
    setTogglingServerId(srv.id);
    setMCPServers((list) =>
      list.map((item) => (item.id === srv.id ? { ...item, is_enabled: nextEnabled } : item)),
    );
    try {
      const updated = await updateAdminMCPServer(srv.id, { is_enabled: nextEnabled });
      setMCPServers((list) => list.map((item) => (item.id === updated.id ? updated : item)));
      pushToast(t('common.saved'), 'success');
    } catch (err) {
      setMCPServers(prevList);
      pushToast(errorMessage(err, t('common.saveFailed')), 'danger');
    } finally {
      setTogglingServerId(null);
    }
  };

  const handleTestMCPById = async (srv: MCPServerDTO) => {
    setTestingServerId(srv.id);
    try {
      const res = await testAdminMCPServerById(srv.id);
      if (res.server) {
        setMCPServers((list) =>
          list.map((item) => (item.id === res.server.id ? res.server : item)),
        );
      }
      if (res.ok) {
        pushToast(
          t('connections.mcpTestOk').replace('{count}', String(res.tool_count ?? 0)),
          'success',
        );
      } else {
        pushToast(res.message || t('common.testFailed'), 'danger');
      }
    } catch (err) {
      pushToast(errorMessage(err, t('common.testFailed')), 'danger');
    } finally {
      setTestingServerId(null);
    }
  };

  const buildMCPAuthFields = ():
    | {
        ok: true;
        auth_header_name?: string;
        auth_secret?: string;
        custom_headers?: Record<string, string>;
      }
    | { ok: false } => {
    if (mcpForm.auth_type === 'custom_headers') {
      const parsed = parseCustomHeadersJSON(mcpForm.custom_headers_json);
      if (!parsed.ok) {
        setMCPError(t('connections.mcpCustomHeadersInvalid'));
        return { ok: false };
      }
      return { ok: true, custom_headers: parsed.headers };
    }
    if (mcpForm.auth_type === 'bearer' || mcpForm.auth_type === 'api_key') {
      return {
        ok: true,
        auth_header_name:
          mcpForm.auth_type === 'api_key' ? mcpForm.auth_header_name.trim() : undefined,
        auth_secret: mcpForm.auth_secret.trim() || undefined,
      };
    }
    return { ok: true };
  };

  const handleTestMCPModal = async () => {
    if (!mcpForm.name.trim() || !mcpForm.endpoint_url.trim()) {
      setMCPError(t('connections.mcpRequired'));
      return;
    }
    const authFields = buildMCPAuthFields();
    if (!authFields.ok) return;

    setMCPTesting(true);
    setMCPError(null);
    setMCPTestResult(null);
    try {
      const res = await testAdminMCPServerConfig({
        server_id: editingMCP?.id,
        name: mcpForm.name.trim(),
        endpoint_url: mcpForm.endpoint_url.trim(),
        transport: 'streamable_http',
        allow_private_ip: mcpForm.allow_private_ip,
        auth_type: mcpForm.auth_type,
        auth_header_name: authFields.auth_header_name,
        auth_secret: authFields.auth_secret,
        custom_headers: authFields.custom_headers,
        force_read_only: mcpForm.force_read_only,
      });
      if (res.ok) {
        setMCPTestResult({
          ok: true,
          message: t('connections.mcpTestOk').replace('{count}', String(res.tool_count ?? 0)),
        });
      } else {
        setMCPTestResult({
          ok: false,
          message: res.message || t('common.testFailed'),
        });
      }
    } catch (err) {
      setMCPTestResult({
        ok: false,
        message: errorMessage(err, t('common.testFailed')),
      });
    } finally {
      setMCPTesting(false);
    }
  };

  const handleSaveMCP = async () => {
    if (!mcpForm.name.trim() || !mcpForm.endpoint_url.trim()) {
      setMCPError(t('connections.mcpRequired'));
      return;
    }
    const authFields = buildMCPAuthFields();
    if (!authFields.ok) return;

    setMCPSaving(true);
    setMCPError(null);
    const payload: Record<string, unknown> = {
      name: mcpForm.name.trim(),
      description: mcpForm.description.trim(),
      endpoint_url: mcpForm.endpoint_url.trim(),
      transport: 'streamable_http',
      allow_private_ip: mcpForm.allow_private_ip,
      auth_type: mcpForm.auth_type,
      auth_header_name: authFields.auth_header_name,
      auth_secret: authFields.auth_secret,
      custom_headers: authFields.custom_headers,
      force_read_only: mcpForm.force_read_only,
      is_enabled: editingMCP ? editingMCP.is_enabled : true,
    };
    try {
      const saved = editingMCP
        ? await updateAdminMCPServer(editingMCP.id, payload)
        : await createAdminMCPServer(payload);
      setMCPServers((prev) =>
        editingMCP
          ? prev.map((item) => (item.id === saved.id ? saved : item))
          : [...prev, saved],
      );
      setMCPModalOpen(false);
      pushToast(t('common.saved'), 'success');
    } catch (err) {
      setMCPError(errorMessage(err, t('common.saveFailed')));
    } finally {
      setMCPSaving(false);
    }
  };

  const handleConfirmDeleteMCP = async () => {
    if (!deleteMCPTarget) return;
    setDeletingMCP(true);
    try {
      await deleteAdminMCPServer(deleteMCPTarget.id);
      setMCPServers((prev) => prev.filter((item) => item.id !== deleteMCPTarget.id));
      setDeleteMCPTarget(null);
      pushToast(t('connections.mcpDeleted'), 'success');
    } catch (err) {
      pushToast(errorMessage(err, t('common.saveFailed')), 'danger');
    } finally {
      setDeletingMCP(false);
    }
  };

  // --- Personal MCP Policy handlers ---

  const handleTogglePersonalMCP = async (nextAllow: boolean) => {
    const persistedMax = Math.max(1, Math.min(50, policy.max_per_user || 5));
    const prevPolicy = policy;
    setPolicyError(null);
    setSavingPolicy(true);
    setPolicy({ allow_personal_mcp: nextAllow, max_per_user: persistedMax });
    try {
      const saved = await updatePersonalMCPPolicy({
        allow_personal_mcp: nextAllow,
        max_per_user: persistedMax,
      });
      setPolicy(saved);
      setMaxPerUserInput(String(saved.max_per_user));
      pushToast(t('connections.policySaved'), 'success');
    } catch (err) {
      setPolicy(prevPolicy);
      setMaxPerUserInput(String(prevPolicy.max_per_user));
      pushToast(errorMessage(err, t('common.saveFailed')), 'danger');
    } finally {
      setSavingPolicy(false);
    }
  };

  const handleSavePolicy = async () => {
    const trimmed = maxPerUserInput.trim();
    if (!/^\d+$/.test(trimmed)) {
      setPolicyError(t('connections.maxPersonalRangeError'));
      pushToast(t('connections.maxPersonalRangeError'), 'danger');
      return;
    }
    const maxVal = Number.parseInt(trimmed, 10);
    if (!Number.isInteger(maxVal) || maxVal < 1 || maxVal > 50) {
      setPolicyError(t('connections.maxPersonalRangeError'));
      pushToast(t('connections.maxPersonalRangeError'), 'danger');
      return;
    }
    const prevPolicy = policy;
    setPolicyError(null);
    setSavingPolicy(true);
    setPolicy({ allow_personal_mcp: policy.allow_personal_mcp, max_per_user: maxVal });
    try {
      const saved = await updatePersonalMCPPolicy({
        allow_personal_mcp: policy.allow_personal_mcp,
        max_per_user: maxVal,
      });
      setPolicy(saved);
      setMaxPerUserInput(String(saved.max_per_user));
      pushToast(t('connections.policySaved'), 'success');
    } catch (err) {
      setPolicy(prevPolicy);
      setMaxPerUserInput(String(prevPolicy.max_per_user));
      pushToast(errorMessage(err, t('common.saveFailed')), 'danger');
    } finally {
      setSavingPolicy(false);
    }
  };

  const modalIconSrc =
    pendingIconPreviewUrl ?? (iconCleared ? null : editingOAuth?.icon_url ?? null);
  const hasModalIcon = Boolean(modalIconSrc);
  const effectiveCallbackUrl = editingOAuth?.callback_url || callbackUrl;

  return (
    <div className="space-y-6">
      {/* Group 1: OAuth Connectors */}
      <CardSection
        title={t('connections.oauthGroup')}
        action={
          <Button variant="primary" onClick={openAddOAuth}>
            <Plus size={14} strokeWidth={1.7} />
            <span>{t('connections.addOAuth')}</span>
          </Button>
        }
      >
        {loading ? (
          <CardRow>
            <span className="text-[13.5px] text-[var(--text-muted)]">{t('common.loading')}</span>
          </CardRow>
        ) : loadError ? (
          <CardRow>
            <div className="flex items-center justify-between gap-3">
              <span className="text-[13.5px] text-[var(--danger)]">{loadError}</span>
              <Button variant="secondary" onClick={() => void loadAll()}>
                <RefreshCw size={13} strokeWidth={1.6} />
                <span>{t('common.refresh')}</span>
              </Button>
            </div>
          </CardRow>
        ) : oauthApps.length === 0 ? (
          <CardRow>
            <span className="text-[13.5px] text-[var(--text-muted)]">
              {t('connections.oauthEmpty')}
            </span>
          </CardRow>
        ) : (
          <div>
            {oauthApps.map((app) => (
              <CardRow key={app.id}>
                <div className="flex flex-col sm:flex-row sm:items-center justify-between gap-3">
                  <div className="flex items-center gap-3 min-w-0">
                    <AuthenticatedImage
                      src={app.icon_url}
                      alt={app.name}
                      fallbackText={app.name}
                      size={32}
                      roundedClass="rounded-[8px]"
                    />
                    <div className="min-w-0 space-y-0.5">
                      <div className="flex items-center flex-wrap gap-1.5">
                        <span className="text-[13.5px] font-medium text-[var(--text-primary)] truncate">
                          {app.name}
                        </span>
                        {app.force_read_only && (
                          <span className="px-1.5 py-0.5 rounded-[5px] text-[11px] font-medium bg-[var(--bg-well)] text-[var(--text-secondary)] border border-[var(--border-subtle)]">
                            {t('common.readOnly')}
                          </span>
                        )}
                        {app.allow_private_ip && (
                          <span className="px-1.5 py-0.5 rounded-[5px] text-[11px] font-medium bg-[var(--warning-soft)] text-[var(--warning)]">
                            {t('common.privateNet')}
                          </span>
                        )}
                      </div>
                      <div className="text-[12px] text-[var(--text-muted)] truncate">
                        <code className="font-mono-code text-[11.5px]">{app.mcp_endpoint_url}</code>
                      </div>
                    </div>
                  </div>

                  <div className="flex items-center gap-1.5 shrink-0">
                    <Button variant="secondary" onClick={() => openEditOAuth(app)}>
                      {t('common.edit')}
                    </Button>
                    <Button
                      variant="ghost"
                      size="icon"
                      aria-label={t('common.delete')}
                      onClick={() => setDeleteOAuthTarget(app)}
                      className="text-[var(--text-muted)] hover:text-[var(--danger)]"
                    >
                      <Trash2 size={15} strokeWidth={1.6} />
                    </Button>
                  </div>
                </div>
              </CardRow>
            ))}
          </div>
        )}
      </CardSection>

      {/* Group 2: Shared MCP Servers */}
      <CardSection
        title={t('connections.sharedMcpGroup')}
        action={
          <Button variant="secondary" onClick={openAddMCP}>
            <Plus size={14} strokeWidth={1.7} />
            <span>{t('connections.addSharedMcp')}</span>
          </Button>
        }
      >
        {loading ? (
          <CardRow>
            <span className="text-[13.5px] text-[var(--text-muted)]">{t('common.loading')}</span>
          </CardRow>
        ) : mcpServers.length === 0 ? (
          <CardRow>
            <span className="text-[13.5px] text-[var(--text-muted)]">
              {t('connections.sharedMcpEmpty')}
            </span>
          </CardRow>
        ) : (
          <div>
            {mcpServers.map((srv) => (
              <CardRow key={srv.id}>
                <div className="flex flex-col sm:flex-row sm:items-center justify-between gap-3">
                  <div className="min-w-0 space-y-0.5">
                    <div className="flex items-center flex-wrap gap-1.5">
                      <span className="text-[13.5px] font-medium text-[var(--text-primary)] truncate">
                        {srv.name}
                      </span>
                      {srv.force_read_only && (
                        <span className="px-1.5 py-0.5 rounded-[5px] text-[11px] font-medium bg-[var(--bg-well)] text-[var(--text-secondary)] border border-[var(--border-subtle)]">
                          {t('common.readOnly')}
                        </span>
                      )}
                      {srv.allow_private_ip && (
                        <span className="px-1.5 py-0.5 rounded-[5px] text-[11px] font-medium bg-[var(--warning-soft)] text-[var(--warning)]">
                          {t('common.privateNet')}
                        </span>
                      )}
                      {srv.tool_count > 0 && (
                        <span className="text-[11.5px] text-[var(--text-muted)] tnum">
                          · {t('connections.mcpToolsCount').replace('{count}', String(srv.tool_count))}
                        </span>
                      )}
                    </div>
                    <div className="text-[12px] text-[var(--text-muted)] truncate">
                      <code className="font-mono-code text-[11.5px]">{srv.endpoint_url}</code>
                    </div>
                    {srv.last_error && (
                      <div className="text-[11.5px] text-[var(--danger)] truncate">
                        {srv.last_error}
                      </div>
                    )}
                  </div>

                  <div className="flex items-center gap-2 shrink-0">
                    <Button
                      variant="secondary"
                      loading={testingServerId === srv.id}
                      onClick={() => void handleTestMCPById(srv)}
                    >
                      {t('common.testConnection')}
                    </Button>
                    <Button variant="secondary" onClick={() => openEditMCP(srv)}>
                      {t('common.edit')}
                    </Button>
                    <Button
                      variant="ghost"
                      size="icon"
                      aria-label={t('common.delete')}
                      onClick={() => setDeleteMCPTarget(srv)}
                      className="text-[var(--text-muted)] hover:text-[var(--danger)]"
                    >
                      <Trash2 size={15} strokeWidth={1.6} />
                    </Button>
                    <Switch
                      checked={Boolean(srv.is_enabled)}
                      disabled={togglingServerId === srv.id}
                      ariaLabel={`${t('connections.mcpToggleAria')}: ${srv.name}`}
                      onChange={(checked) => void handleToggleMCPEnabled(srv, checked)}
                    />
                  </div>
                </div>
              </CardRow>
            ))}
          </div>
        )}
      </CardSection>

      {/* Group 3: Personal MCP Policy */}
      <CardSection title={t('connections.personalPolicyGroup')}>
        <CardRow>
          <div className="flex items-center justify-between gap-3">
            <div>
              <div className="text-[13.5px] font-medium text-[var(--text-primary)]">
                {t('connections.allowPersonalMcp')}
              </div>
              <div className="text-[12px] text-[var(--text-muted)] mt-0.5">
                {t('connections.allowPersonalMcpDesc')}
              </div>
            </div>
            <Switch
              checked={policy.allow_personal_mcp}
              disabled={savingPolicy}
              ariaLabel={t('connections.allowPersonalMcp')}
              onChange={(checked) => void handleTogglePersonalMCP(checked)}
            />
          </div>
        </CardRow>
        <CardRow>
          <div className="space-y-1.5">
            <div className="flex flex-col sm:flex-row sm:items-center justify-between gap-2.5">
              <label
                htmlFor="personal-mcp-max"
                className="text-[13.5px] font-medium text-[var(--text-primary)]"
              >
                {t('connections.maxPersonalPerUser')}
              </label>
              <div className="flex items-center gap-2">
                <div className="w-[100px]">
                  <Input
                    id="personal-mcp-max"
                    type="number"
                    min={1}
                    max={50}
                    className="tnum"
                    value={maxPerUserInput}
                    onChange={(e) => {
                      setMaxPerUserInput(e.target.value);
                      if (policyError) setPolicyError(null);
                    }}
                  />
                </div>
                <Button
                  variant="secondary"
                  loading={savingPolicy}
                  onClick={() => void handleSavePolicy()}
                >
                  {t('common.save')}
                </Button>
              </div>
            </div>
            {policyError && (
              <div role="alert" className="text-[12px] text-[var(--danger)]">
                {policyError}
              </div>
            )}
          </div>
        </CardRow>
      </CardSection>

      {/* OAuth Connector Add/Edit Modal (LG 560px) */}
      <Modal
        open={oauthModalOpen}
        onClose={closeOAuthModal}
        title={editingOAuth ? t('connections.editOAuth') : t('connections.addOAuth')}
        size="lg"
        busy={oauthSaving}
        closeLabel={t('common.close')}
        footer={
          <>
            <Button
              variant="secondary"
              loading={oauthTesting}
              disabled={oauthSaving}
              onClick={() => void handleTestOAuthConfig()}
            >
              {oauthTesting ? t('common.testing') : t('connections.testConfig')}
            </Button>
            <div className="flex items-center gap-2">
              <Button variant="secondary" disabled={oauthSaving} onClick={closeOAuthModal}>
                {t('common.cancel')}
              </Button>
              <Button
                variant="primary"
                loading={oauthSaving}
                onClick={() => void handleSaveOAuth()}
              >
                {oauthSaving ? t('common.saving') : t('common.save')}
              </Button>
            </div>
          </>
        }
      >
        <div className="space-y-4">
          {oauthError && (
            <div
              role="alert"
              className="px-3 py-2 rounded-[8px] text-[12.5px] bg-[var(--danger-soft)] text-[var(--danger)]"
            >
              {oauthError}
            </div>
          )}

          {/* V2.20 0028 Icon Upload Control (zero 11-color palette / 16-icon grid) */}
          <div className="flex items-center gap-3.5">
            <AuthenticatedImage
              src={modalIconSrc}
              alt={oauthForm.name || 'Connector'}
              fallbackText={oauthForm.name || 'O'}
              size={48}
              roundedClass="rounded-[11px]"
            />
            <div className="space-y-1.5 min-w-0 flex-1">
              <div className="flex items-center flex-wrap gap-2">
                <input
                  ref={fileInputRef}
                  type="file"
                  aria-label={hasModalIcon ? t('connections.iconReplace') : t('connections.iconChoose')}
                  accept="image/png,image/jpeg,image/webp,.png,.jpg,.jpeg,.webp"
                  className="hidden"
                  onChange={(e) => handleIconFileSelected(e.target.files?.[0] ?? null)}
                />
                <Button
                  variant="secondary"
                  onClick={() => fileInputRef.current?.click()}
                  className="h-8 text-[12.5px]"
                >
                  <ImagePlus size={14} strokeWidth={1.6} />
                  <span>
                    {hasModalIcon ? t('connections.iconReplace') : t('connections.iconChoose')}
                  </span>
                </Button>
                {hasModalIcon && (
                  <Button
                    variant="ghost"
                    onClick={handleClearIcon}
                    className="h-8 text-[12.5px]"
                  >
                    {t('connections.iconClear')}
                  </Button>
                )}
              </div>
              <div className="text-[11.5px] text-[var(--text-muted)]">{t('connections.iconHint')}</div>
              {iconError && (
                <div role="alert" className="text-[12px] text-[var(--danger)]">
                  {iconError}
                </div>
              )}
            </div>
          </div>

          {effectiveCallbackUrl && (
            <div className="space-y-1">
              <label
                htmlFor="oauth-callback-url"
                className="block text-[12px] font-medium text-[var(--text-secondary)]"
              >
                {t('connections.callbackUrl')}
              </label>
              <div className="flex items-center gap-2">
                <Input id="oauth-callback-url" mono readOnly value={effectiveCallbackUrl} />
                <Button variant="secondary" onClick={() => void handleCopyCallback()}>
                  {copiedCallback ? (
                    <>
                      <Check size={14} strokeWidth={1.7} />
                      <span>{t('common.copied')}</span>
                    </>
                  ) : (
                    <>
                      <Copy size={14} strokeWidth={1.6} />
                      <span>{t('common.copy')}</span>
                    </>
                  )}
                </Button>
              </div>
            </div>
          )}

          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
            <div className="space-y-1">
              <label
                htmlFor="oauth-name"
                className="block text-[12px] font-medium text-[var(--text-secondary)]"
              >
                {t('connections.name')}
              </label>
              <Input
                id="oauth-name"
                value={oauthForm.name}
                placeholder={t('connections.namePlaceholder')}
                onChange={(e) => setOAuthForm((prev) => ({ ...prev, name: e.target.value }))}
              />
            </div>
            <div className="space-y-1">
              <label
                htmlFor="oauth-desc"
                className="block text-[12px] font-medium text-[var(--text-secondary)]"
              >
                {t('connections.description')}
              </label>
              <Input
                id="oauth-desc"
                value={oauthForm.description}
                placeholder={t('connections.descriptionPlaceholder')}
                onChange={(e) => setOAuthForm((prev) => ({ ...prev, description: e.target.value }))}
              />
            </div>
          </div>

          <div className="space-y-1">
            <label
              htmlFor="oauth-endpoint"
              className="block text-[12px] font-medium text-[var(--text-secondary)]"
            >
              {t('connections.mcpEndpoint')}
            </label>
            <Input
              id="oauth-endpoint"
              mono
              value={oauthForm.mcp_endpoint_url}
              placeholder={t('connections.mcpEndpointPlaceholder')}
              onChange={(e) =>
                setOAuthForm((prev) => ({ ...prev, mcp_endpoint_url: e.target.value }))
              }
            />
          </div>

          <div className="space-y-1">
            <label
              htmlFor="oauth-mode"
              className="block text-[12px] font-medium text-[var(--text-secondary)]"
            >
              {t('connections.configMode')}
            </label>
            <Select
              id="oauth-mode"
              value={oauthForm.config_mode}
              onChange={(e) =>
                setOAuthForm((prev) => ({
                  ...prev,
                  config_mode: e.target.value as OAuthConfigMode,
                }))
              }
            >
              <option value="auto">{t('connections.modeAuto')}</option>
              <option value="manual">{t('connections.modeManual')}</option>
            </Select>
          </div>

          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
            <div className="space-y-1">
              <label
                htmlFor="oauth-client-id"
                className="block text-[12px] font-medium text-[var(--text-secondary)]"
              >
                {t('connections.clientId')}
              </label>
              <Input
                id="oauth-client-id"
                mono
                value={oauthForm.manual_client_id}
                placeholder={t('common.optional')}
                onChange={(e) =>
                  setOAuthForm((prev) => ({ ...prev, manual_client_id: e.target.value }))
                }
              />
            </div>
            <div className="space-y-1">
              <label
                htmlFor="oauth-client-secret"
                className="block text-[12px] font-medium text-[var(--text-secondary)]"
              >
                {t('connections.clientSecret')}
              </label>
              <Input
                id="oauth-client-secret"
                type="password"
                autoComplete="new-password"
                value={oauthForm.manual_client_secret}
                placeholder={secretPlaceholder(
                  Boolean(editingOAuth?.has_manual_client_secret),
                  undefined,
                  t('connections.clientSecretPlaceholder'),
                  language,
                )}
                onChange={(e) =>
                  setOAuthForm((prev) => ({ ...prev, manual_client_secret: e.target.value }))
                }
              />
            </div>
          </div>

          {oauthForm.config_mode === 'manual' && (
            <div className="space-y-3 pt-1">
              <div className="space-y-1">
                <label
                  htmlFor="oauth-auth-ep"
                  className="block text-[12px] font-medium text-[var(--text-secondary)]"
                >
                  {t('connections.authEndpoint')}
                </label>
                <Input
                  id="oauth-auth-ep"
                  mono
                  value={oauthForm.manual_auth_endpoint}
                  onChange={(e) =>
                    setOAuthForm((prev) => ({ ...prev, manual_auth_endpoint: e.target.value }))
                  }
                />
              </div>
              <div className="space-y-1">
                <label
                  htmlFor="oauth-token-ep"
                  className="block text-[12px] font-medium text-[var(--text-secondary)]"
                >
                  {t('connections.tokenEndpoint')}
                </label>
                <Input
                  id="oauth-token-ep"
                  mono
                  value={oauthForm.manual_token_endpoint}
                  onChange={(e) =>
                    setOAuthForm((prev) => ({ ...prev, manual_token_endpoint: e.target.value }))
                  }
                />
              </div>
              <div className="space-y-1">
                <label
                  htmlFor="oauth-scopes"
                  className="block text-[12px] font-medium text-[var(--text-secondary)]"
                >
                  {t('connections.scopes')}
                </label>
                <Input
                  id="oauth-scopes"
                  mono
                  value={oauthForm.manual_scopes}
                  placeholder={t('connections.scopesPlaceholder')}
                  onChange={(e) =>
                    setOAuthForm((prev) => ({ ...prev, manual_scopes: e.target.value }))
                  }
                />
              </div>
            </div>
          )}

          <div className="space-y-2.5 pt-1">
            <div className="flex items-center justify-between gap-2">
              <span className="text-[13px] text-[var(--text-primary)]">
                {t('connections.forceReadOnly')}
              </span>
              <Switch
                checked={oauthForm.force_read_only}
                ariaLabel={t('connections.forceReadOnly')}
                onChange={(v) => setOAuthForm((prev) => ({ ...prev, force_read_only: v }))}
              />
            </div>
            <div className="flex items-center justify-between gap-2">
              <span className="text-[13px] text-[var(--text-primary)]">
                {t('connections.allowPrivateIp')}
              </span>
              <Switch
                checked={oauthForm.allow_private_ip}
                ariaLabel={t('connections.allowPrivateIp')}
                onChange={(v) => setOAuthForm((prev) => ({ ...prev, allow_private_ip: v }))}
              />
            </div>
          </div>

          {oauthTestResult && (
            <div
              role="status"
              className={[
                'flex items-center gap-2 px-3 py-2 rounded-[8px] text-[12.5px]',
                oauthTestResult.ok
                  ? 'bg-[var(--success-soft)] text-[var(--success)]'
                  : 'bg-[var(--danger-soft)] text-[var(--danger)]',
              ].join(' ')}
            >
              {oauthTestResult.ok ? (
                <CheckCircle2 size={14} strokeWidth={1.7} className="shrink-0" />
              ) : (
                <AlertCircle size={14} strokeWidth={1.7} className="shrink-0" />
              )}
              <span className="truncate">{oauthTestResult.message}</span>
            </div>
          )}
        </div>
      </Modal>

      {/* OAuth Delete Confirm */}
      <ConfirmModal
        open={Boolean(deleteOAuthTarget)}
        onClose={() => setDeleteOAuthTarget(null)}
        title={t('connections.oauthDeleteTitle')}
        description={t('connections.oauthDeleteDesc')}
        confirmLabel={t('common.delete')}
        confirmVariant="danger"
        busy={deletingOAuth}
        onConfirm={() => void handleConfirmDeleteOAuth()}
      />

      {/* Shared MCP Add/Edit Modal (MD 480px, no transport dropdown) */}
      <Modal
        open={mcpModalOpen}
        onClose={() => setMCPModalOpen(false)}
        title={editingMCP ? t('connections.editSharedMcp') : t('connections.addSharedMcp')}
        size="md"
        busy={mcpSaving}
        closeLabel={t('common.close')}
        footer={
          <>
            <Button
              variant="secondary"
              loading={mcpTesting}
              disabled={mcpSaving}
              onClick={() => void handleTestMCPModal()}
            >
              {mcpTesting ? t('common.testing') : t('common.testConnection')}
            </Button>
            <div className="flex items-center gap-2">
              <Button
                variant="secondary"
                disabled={mcpSaving}
                onClick={() => setMCPModalOpen(false)}
              >
                {t('common.cancel')}
              </Button>
              <Button
                variant="primary"
                loading={mcpSaving}
                onClick={() => void handleSaveMCP()}
              >
                {mcpSaving ? t('common.saving') : t('common.save')}
              </Button>
            </div>
          </>
        }
      >
        <div className="space-y-3.5">
          {mcpError && (
            <div
              role="alert"
              className="px-3 py-2 rounded-[8px] text-[12.5px] bg-[var(--danger-soft)] text-[var(--danger)]"
            >
              {mcpError}
            </div>
          )}

          <div className="space-y-1">
            <label
              htmlFor="mcp-name"
              className="block text-[12px] font-medium text-[var(--text-secondary)]"
            >
              {t('connections.name')}
            </label>
            <Input
              id="mcp-name"
              value={mcpForm.name}
              onChange={(e) => setMCPForm((prev) => ({ ...prev, name: e.target.value }))}
            />
          </div>

          <div className="space-y-1">
            <label
              htmlFor="mcp-desc"
              className="block text-[12px] font-medium text-[var(--text-secondary)]"
            >
              {t('connections.description')}
            </label>
            <Input
              id="mcp-desc"
              value={mcpForm.description}
              placeholder={t('connections.descriptionPlaceholder')}
              onChange={(e) => setMCPForm((prev) => ({ ...prev, description: e.target.value }))}
            />
          </div>

          <div className="space-y-1">
            <label
              htmlFor="mcp-endpoint"
              className="block text-[12px] font-medium text-[var(--text-secondary)]"
            >
              {t('connections.mcpEndpoint')}
            </label>
            <Input
              id="mcp-endpoint"
              mono
              value={mcpForm.endpoint_url}
              placeholder={t('connections.mcpEndpointPlaceholder')}
              onChange={(e) => setMCPForm((prev) => ({ ...prev, endpoint_url: e.target.value }))}
            />
          </div>

          <div className="space-y-1">
            <label
              htmlFor="mcp-auth-type"
              className="block text-[12px] font-medium text-[var(--text-secondary)]"
            >
              {t('connections.mcpAuthType')}
            </label>
            <Select
              id="mcp-auth-type"
              value={mcpForm.auth_type}
              onChange={(e) =>
                setMCPForm((prev) => ({ ...prev, auth_type: e.target.value as MCPAuthType }))
              }
            >
              <option value="none">{t('connections.mcpAuthNone')}</option>
              <option value="bearer">{t('connections.mcpAuthBearer')}</option>
              <option value="api_key">{t('connections.mcpAuthApiKey')}</option>
              <option value="custom_headers">{t('connections.mcpAuthCustomHeaders')}</option>
              {mcpForm.auth_type !== 'none' &&
                mcpForm.auth_type !== 'bearer' &&
                mcpForm.auth_type !== 'api_key' &&
                mcpForm.auth_type !== 'custom_headers' && (
                  <option value={mcpForm.auth_type}>{mcpForm.auth_type}</option>
                )}
            </Select>
          </div>

          {mcpForm.auth_type === 'api_key' && (
            <div className="space-y-1">
              <label
                htmlFor="mcp-header-name"
                className="block text-[12px] font-medium text-[var(--text-secondary)]"
              >
                {t('connections.mcpAuthHeaderName')}
              </label>
              <Input
                id="mcp-header-name"
                mono
                value={mcpForm.auth_header_name}
                onChange={(e) =>
                  setMCPForm((prev) => ({ ...prev, auth_header_name: e.target.value }))
                }
              />
            </div>
          )}

          {(mcpForm.auth_type === 'bearer' || mcpForm.auth_type === 'api_key') && (
            <div className="space-y-1">
              <label
                htmlFor="mcp-auth-secret"
                className="block text-[12px] font-medium text-[var(--text-secondary)]"
              >
                {t('connections.mcpAuthSecret')}
              </label>
              <Input
                id="mcp-auth-secret"
                type="password"
                autoComplete="new-password"
                value={mcpForm.auth_secret}
                placeholder={secretPlaceholder(
                  Boolean(editingMCP?.has_auth_secret),
                  editingMCP?.auth_secret_masked,
                  t('connections.mcpAuthSecretPlaceholder'),
                  language,
                )}
                onChange={(e) => setMCPForm((prev) => ({ ...prev, auth_secret: e.target.value }))}
              />
            </div>
          )}

          {mcpForm.auth_type === 'custom_headers' && (
            <div className="space-y-1">
              <label
                htmlFor="mcp-custom-headers"
                className="block text-[12px] font-medium text-[var(--text-secondary)]"
              >
                {t('connections.mcpCustomHeadersLabel')}
              </label>
              <textarea
                id="mcp-custom-headers"
                rows={3}
                value={mcpForm.custom_headers_json}
                placeholder={secretPlaceholder(
                  Boolean(editingMCP?.has_auth_secret),
                  editingMCP?.auth_secret_masked,
                  t('connections.mcpCustomHeadersPlaceholder'),
                  language,
                )}
                onChange={(e) =>
                  setMCPForm((prev) => ({ ...prev, custom_headers_json: e.target.value }))
                }
                className="w-full p-2.5 font-mono-code text-[12px] leading-relaxed fairy-input"
              />
            </div>
          )}

          <div className="space-y-2.5 pt-1">
            <div className="flex items-center justify-between gap-2">
              <span className="text-[13px] text-[var(--text-primary)]">
                {t('connections.forceReadOnly')}
              </span>
              <Switch
                checked={mcpForm.force_read_only}
                ariaLabel={t('connections.forceReadOnly')}
                onChange={(v) => setMCPForm((prev) => ({ ...prev, force_read_only: v }))}
              />
            </div>
            <div className="flex items-center justify-between gap-2">
              <span className="text-[13px] text-[var(--text-primary)]">
                {t('connections.allowPrivateIp')}
              </span>
              <Switch
                checked={mcpForm.allow_private_ip}
                ariaLabel={t('connections.allowPrivateIp')}
                onChange={(v) => setMCPForm((prev) => ({ ...prev, allow_private_ip: v }))}
              />
            </div>
          </div>

          {mcpTestResult && (
            <div
              role="status"
              className={[
                'flex items-center gap-2 px-3 py-2 rounded-[8px] text-[12.5px]',
                mcpTestResult.ok
                  ? 'bg-[var(--success-soft)] text-[var(--success)]'
                  : 'bg-[var(--danger-soft)] text-[var(--danger)]',
              ].join(' ')}
            >
              {mcpTestResult.ok ? (
                <CheckCircle2 size={14} strokeWidth={1.7} className="shrink-0" />
              ) : (
                <AlertCircle size={14} strokeWidth={1.7} className="shrink-0" />
              )}
              <span className="truncate">{mcpTestResult.message}</span>
            </div>
          )}
        </div>
      </Modal>

      {/* Shared MCP Delete Confirm */}
      <ConfirmModal
        open={Boolean(deleteMCPTarget)}
        onClose={() => setDeleteMCPTarget(null)}
        title={t('connections.mcpDeleteTitle')}
        description={t('connections.mcpDeleteDesc')}
        confirmLabel={t('common.delete')}
        confirmVariant="danger"
        busy={deletingMCP}
        onConfirm={() => void handleConfirmDeleteMCP()}
      />
    </div>
  );
}
