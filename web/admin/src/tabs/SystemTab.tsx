import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  AlertCircle,
  AlertTriangle,
  CheckCircle2,
  ChevronDown,
  ChevronUp,
  Eye,
  RefreshCw,
  RotateCcw,
} from 'lucide-react';
import {
  APIError,
  getAdminSettings,
  getAdminSystemPrompt,
  getAttachmentStorageConfig,
  getWebSearchConfig,
  previewAdminSystemPrompt,
  resetAdminSystemPrompt,
  testAttachmentStorageConfig,
  testWebSearchConfig,
  updateAdminSettings,
  updateAdminSystemPrompt,
  updateAttachmentStorageConfig,
  updateWebSearchConfig,
} from '../api/client';
import type {
  AdminSettingsSummary,
  AdminSystemPromptDTO,
  AttachmentStorageConfigDTO,
  AttachmentStorageDriver,
  ExaContentMode,
  ExaSearchType,
  OutboundSSRFMode,
  PlaceholderSpec,
  PreviewAdminSystemPromptResponse,
  WebSearchConfigDTO,
} from '../api/types';
import { Button } from '../components/ui/Button';
import { CardRow, CardSection } from '../components/ui/Card';
import { ConfirmModal } from '../components/ui/ConfirmModal';
import { Input } from '../components/ui/Input';
import { Modal } from '../components/ui/Modal';
import { Select } from '../components/ui/Select';
import { Switch } from '../components/ui/Switch';
import { useToast } from '../components/ui/Toast';
import { useI18n } from '../i18n/I18nProvider';
import { formatInt, formatTimeHHMM, secretPlaceholder } from '../utils/format';
import {
  getDefaultPlaceholderSpecs,
  localizedPlaceholderDescription,
  localizedPlaceholderLabel,
  MAX_TEMPLATE_RUNES,
  normalizeTemplate,
  validatePromptTemplate,
} from '../utils/promptTemplate';

interface InlineTestResult {
  ok: boolean;
  message: string;
}

interface WebSearchFormState {
  api_key: string;
  search_type: ExaSearchType;
  content_mode: ExaContentMode;
  num_results: string;
  max_characters: string;
  max_age_hours: string;
  base_url: string;
  timeout_seconds: string;
}

interface S3FormState {
  bucket: string;
  region: string;
  endpoint: string;
  key_prefix: string;
  access_key_id: string;
  secret_access_key: string;
  path_style: boolean;
  allow_private_endpoint: boolean;
}

function defaultWebSearchForm(dto: WebSearchConfigDTO | null): WebSearchFormState {
  const st = dto?.search_type;
  const searchType: ExaSearchType =
    st === 'lite' || st === 'deep-lite' || st === 'deep' ? st : 'auto';
  const contentMode: ExaContentMode = dto?.content_mode === 'text' ? 'text' : 'highlights';
  const maxAge =
    dto && typeof dto.max_age_hours === 'number' ? String(dto.max_age_hours) : '-1';
  return {
    api_key: '',
    search_type: searchType,
    content_mode: contentMode,
    num_results: String(dto?.num_results || 5),
    max_characters: String(dto?.max_characters || 2000),
    max_age_hours: maxAge,
    base_url: dto?.base_url || 'https://api.exa.ai',
    timeout_seconds: String(dto?.timeout_seconds || 15),
  };
}

function defaultS3Form(dto: AttachmentStorageConfigDTO | null): S3FormState {
  const s3 = dto?.s3;
  return {
    bucket: s3?.bucket ?? '',
    region: s3?.region ?? '',
    endpoint: s3?.endpoint ?? '',
    key_prefix: s3?.key_prefix ?? '',
    access_key_id: s3?.access_key_id ?? '',
    secret_access_key: '',
    path_style: Boolean(s3?.path_style),
    allow_private_endpoint: Boolean(s3?.allow_private_endpoint),
  };
}

function s3DraftSignature(s3: S3FormState): string {
  return JSON.stringify({
    bucket: s3.bucket.trim(),
    region: s3.region.trim(),
    endpoint: s3.endpoint.trim(),
    key_prefix: s3.key_prefix.trim(),
    access_key_id: s3.access_key_id.trim(),
    secret_access_key: s3.secret_access_key.trim(),
    path_style: s3.path_style,
    allow_private_endpoint: s3.allow_private_endpoint,
  });
}

function errorMessage(err: unknown, fallback: string): string {
  if (err instanceof APIError && err.message) return err.message;
  if (err instanceof Error && err.message) return err.message;
  return fallback;
}

export function SystemTab() {
  const { t, language } = useI18n();
  const { pushToast } = useToast();

  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);

  // Group 1: Global System Prompt
  const [promptDto, setPromptDto] = useState<AdminSystemPromptDTO | null>(null);
  const [promptDraft, setPromptDraft] = useState('');
  const [applyImmediately, setApplyImmediately] = useState(false);
  const [chipsExpandedMobile, setChipsExpandedMobile] = useState(true);
  const [savingPrompt, setSavingPrompt] = useState(false);
  const [warnConfirmOpen, setWarnConfirmOpen] = useState(false);
  const [resetModalOpen, setResetModalOpen] = useState(false);
  const [resettingPrompt, setResettingPrompt] = useState(false);
  const [conflictVersion, setConflictVersion] = useState<number | null>(null);
  const [rebasedFromVersion, setRebasedFromVersion] = useState<number | null>(null);
  const [pullingLatest, setPullingLatest] = useState(false);
  const [previewOpen, setPreviewOpen] = useState(false);
  const [previewEmptyPref, setPreviewEmptyPref] = useState(false);
  const [previewLoading, setPreviewLoading] = useState(false);
  const [previewData, setPreviewData] = useState<PreviewAdminSystemPromptResponse | null>(null);
  const [previewError, setPreviewError] = useState<string | null>(null);
  const textareaRef = useRef<HTMLTextAreaElement | null>(null);
  const backdropRef = useRef<HTMLDivElement | null>(null);

  // Group 2: Web Search (Exa)
  const [webSearch, setWebSearch] = useState<WebSearchConfigDTO | null>(null);
  const [webSearchModalOpen, setWebSearchModalOpen] = useState(false);
  const [webSearchForm, setWebSearchForm] = useState<WebSearchFormState>(() =>
    defaultWebSearchForm(null),
  );
  const [webSearchSaving, setWebSearchSaving] = useState(false);
  const [webSearchTesting, setWebSearchTesting] = useState(false);
  const [webSearchToggling, setWebSearchToggling] = useState(false);
  const [webSearchError, setWebSearchError] = useState<string | null>(null);
  const [webSearchTestResult, setWebSearchTestResult] = useState<InlineTestResult | null>(null);

  // Group 3, 4, 5, 7: Settings (Memory Budget, Schedule Policy, Consolidation, Health, SSRF)
  const [settings, setSettings] = useState<AdminSettingsSummary | null>(null);
  const [hotMaxCount, setHotMaxCount] = useState('100');
  const [hotMaxTokens, setHotMaxTokens] = useState('2500');
  const [schedMaxActive, setSchedMaxActive] = useState('20');
  const [schedCatchup, setSchedCatchup] = useState('15');
  const [schedLateHours, setSchedLateHours] = useState('24');
  const [schedMaxFail, setSchedMaxFail] = useState('3');
  const [savingMemory, setSavingMemory] = useState(false);
  const [savingSchedule, setSavingSchedule] = useState(false);
  const [togglingSleep, setTogglingSleep] = useState(false);
  const [ssrfMode, setSsrfMode] = useState<OutboundSSRFMode>('strict');
  const [ssrfCidrs, setSsrfCidrs] = useState('');
  const [savingSsrf, setSavingSsrf] = useState(false);

  // Group 6: Attachment Storage
  const [storage, setStorage] = useState<AttachmentStorageConfigDTO | null>(null);
  const [storageDriver, setStorageDriver] = useState<AttachmentStorageDriver>('local');
  const [s3Form, setS3Form] = useState<S3FormState>(() => defaultS3Form(null));
  const [s3TestedSig, setS3TestedSig] = useState<string | null>(null);
  const [storageTesting, setStorageTesting] = useState(false);
  const [storageSaving, setStorageSaving] = useState(false);
  const [storageTestResult, setStorageTestResult] = useState<InlineTestResult | null>(null);
  const [storageUntestedConfirmOpen, setStorageUntestedConfirmOpen] = useState(false);

  const hydrateSettings = useCallback((s: AdminSettingsSummary | null) => {
    setSettings(s);
    if (s?.memory_budget) {
      if (typeof s.memory_budget.hot_max_count === 'number') {
        setHotMaxCount(String(s.memory_budget.hot_max_count));
      }
      if (typeof s.memory_budget.hot_max_tokens === 'number') {
        setHotMaxTokens(String(s.memory_budget.hot_max_tokens));
      }
    }
    if (s?.schedule_policy) {
      if (typeof s.schedule_policy.max_active_per_user === 'number') {
        setSchedMaxActive(String(s.schedule_policy.max_active_per_user));
      }
      if (typeof s.schedule_policy.catchup_window_minutes === 'number') {
        setSchedCatchup(String(s.schedule_policy.catchup_window_minutes));
      }
      if (typeof s.schedule_policy.once_late_notice_max_hours === 'number') {
        setSchedLateHours(String(s.schedule_policy.once_late_notice_max_hours));
      }
      if (typeof s.schedule_policy.max_consecutive_failures === 'number') {
        setSchedMaxFail(String(s.schedule_policy.max_consecutive_failures));
      }
    }
    if (
      s?.outbound_ssrf_mode === 'strict' ||
      s?.outbound_ssrf_mode === 'transparent_proxy' ||
      s?.outbound_ssrf_mode === 'basic'
    ) {
      setSsrfMode(s.outbound_ssrf_mode);
    }
    if (typeof s?.outbound_ssrf_fakeip_cidrs === 'string') {
      setSsrfCidrs(s.outbound_ssrf_fakeip_cidrs);
    }
  }, []);

  const hydrateStorage = useCallback((dto: AttachmentStorageConfigDTO | null) => {
    setStorage(dto);
    const drv: AttachmentStorageDriver = dto?.driver === 's3' ? 's3' : 'local';
    setStorageDriver(drv);
    const form = defaultS3Form(dto);
    setS3Form(form);
    // Existing saved S3 config starts untested if edited; treat initial unchanged saved state as already saved.
    setS3TestedSig(null);
    setStorageTestResult(null);
  }, []);

  const loadAll = useCallback(async () => {
    setLoading(true);
    setLoadError(null);
    try {
      const [settingsRes, promptRes, webSearchRes, storageRes] = await Promise.all([
        getAdminSettings(),
        getAdminSystemPrompt().catch(() => null),
        getWebSearchConfig().catch(() => null),
        getAttachmentStorageConfig().catch(() => null),
      ]);
      hydrateSettings(settingsRes);
      if (promptRes && typeof promptRes.template === 'string') {
        setPromptDto(promptRes);
        setPromptDraft(promptRes.template);
        setRebasedFromVersion(null);
      }
      const ws = webSearchRes?.provider ? webSearchRes : settingsRes?.web_search ?? null;
      setWebSearch(ws);
      const st = storageRes?.driver ? storageRes : settingsRes?.attachment_storage ?? null;
      hydrateStorage(st);
    } catch (err) {
      setLoadError(errorMessage(err, t('common.loadFailed')));
    } finally {
      setLoading(false);
    }
  }, [hydrateSettings, hydrateStorage, t]);

  useEffect(() => {
    void loadAll();
  }, [loadAll]);

  // --- Group 1: Global System Prompt logic ---

  const placeholderSpecs: readonly PlaceholderSpec[] = useMemo(() => {
    if (promptDto && Array.isArray(promptDto.placeholders) && promptDto.placeholders.length > 0) {
      return promptDto.placeholders;
    }
    return getDefaultPlaceholderSpecs(language);
  }, [promptDto, language]);

  const promptValidation = useMemo(
    () => validatePromptTemplate(promptDraft, language),
    [promptDraft, language],
  );

  const highlightSegments = useMemo(() => {
    const normalized = normalizeTemplate(promptDraft);
    const chars = Array.from(normalized);
    const spans = [...(promptValidation.highlights ?? [])].sort(
      (a, b) => a.start_rune - b.start_rune,
    );
    const segments: Array<{
      key: string;
      text: string;
      kind: 'plain' | 'valid_placeholder' | 'syntax_error';
    }> = [];
    let cursor = 0;
    for (const span of spans) {
      const start = Math.max(cursor, Math.min(span.start_rune, chars.length));
      const end = Math.max(start, Math.min(span.end_rune, chars.length));
      if (start > cursor) {
        segments.push({
          key: `p-${cursor}-${start}`,
          text: chars.slice(cursor, start).join(''),
          kind: 'plain',
        });
      }
      if (end > start) {
        segments.push({
          key: `${span.kind}-${start}-${end}`,
          text: chars.slice(start, end).join(''),
          kind: span.kind,
        });
      }
      cursor = Math.max(cursor, end);
    }
    if (cursor < chars.length) {
      segments.push({
        key: `p-${cursor}-${chars.length}`,
        text: chars.slice(cursor).join(''),
        kind: 'plain',
      });
    }
    return segments;
  }, [promptDraft, promptValidation.highlights]);

  const isPromptDirty = promptDto ? promptDraft !== promptDto.template : promptDraft.length > 0;
  const hasBlockers = promptValidation.blockers.length > 0;
  const hasWarnings = promptValidation.warnings.length > 0;

  const insertPlaceholderAtCursor = (token: string) => {
    const el = textareaRef.current;
    if (!el) {
      setPromptDraft((prev) => `${prev}${token}`);
      return;
    }
    const start = el.selectionStart ?? promptDraft.length;
    const end = el.selectionEnd ?? start;
    const next = promptDraft.slice(0, start) + token + promptDraft.slice(end);
    setPromptDraft(next);
    const nextPos = start + token.length;
    window.requestAnimationFrame(() => {
      if (textareaRef.current) {
        textareaRef.current.focus();
        textareaRef.current.setSelectionRange(nextPos, nextPos);
      }
    });
  };

  const commitPromptSave = async () => {
    setSavingPrompt(true);
    try {
      const saved = await updateAdminSystemPrompt({
        template: promptDraft,
        expected_version: promptDto?.version ?? 0,
        apply_immediately: applyImmediately,
      });
      setPromptDto(saved);
      setPromptDraft(saved.template);
      setRebasedFromVersion(null);
      setWarnConfirmOpen(false);
      pushToast(
        t('system.promptSaved').replace('{version}', String(saved.version)),
        'success',
      );
    } catch (err) {
      setWarnConfirmOpen(false);
      if (err instanceof APIError && err.status === 409) {
        const details = err.details as { current_version?: number } | undefined;
        setConflictVersion(
          typeof details?.current_version === 'number'
            ? details.current_version
            : (promptDto?.version ?? 0) + 1,
        );
      } else {
        pushToast(errorMessage(err, t('common.saveFailed')), 'danger');
      }
    } finally {
      setSavingPrompt(false);
    }
  };

  const handleRequestSavePrompt = () => {
    if (hasBlockers) return;
    if (hasWarnings) {
      setWarnConfirmOpen(true);
      return;
    }
    void commitPromptSave();
  };

  const handlePullLatestPrompt = async () => {
    setPullingLatest(true);
    try {
      const latest = await getAdminSystemPrompt();
      setPromptDto(latest);
      setPromptDraft(latest.template);
      setConflictVersion(null);
      setRebasedFromVersion(null);
      pushToast(
        t('system.promptSaved').replace('{version}', String(latest.version)),
        'info',
      );
    } catch (err) {
      pushToast(errorMessage(err, t('common.loadFailed')), 'danger');
    } finally {
      setPullingLatest(false);
    }
  };

  const runPreview = useCallback(
    async (emptyPref: boolean) => {
      setPreviewLoading(true);
      setPreviewError(null);
      try {
        const res = await previewAdminSystemPrompt({
          template: promptDraft,
          empty_procedural: emptyPref,
        });
        setPreviewData(res);
      } catch (err) {
        setPreviewError(errorMessage(err, t('common.loadFailed')));
      } finally {
        setPreviewLoading(false);
      }
    },
    [promptDraft, t],
  );

  const handleOpenPreview = () => {
    setPreviewOpen(true);
    setPreviewEmptyPref(false);
    setPreviewData(null);
    setPreviewError(null);
    if (!hasBlockers) {
      void runPreview(false);
    }
  };

  const handleResetFillOnly = () => {
    if (promptDto?.default_template !== undefined) {
      setPromptDraft(promptDto.default_template);
      pushToast(t('system.promptResetFilled'), 'info');
    }
    setResetModalOpen(false);
  };

  const handleResetSaveNow = async () => {
    setResettingPrompt(true);
    try {
      const saved = await resetAdminSystemPrompt({
        apply_immediately: applyImmediately,
      });
      setPromptDto(saved);
      setPromptDraft(saved.template);
      setRebasedFromVersion(null);
      setResetModalOpen(false);
      pushToast(
        t('system.promptResetSaved').replace('{version}', String(saved.version)),
        'success',
      );
    } catch (err) {
      pushToast(errorMessage(err, t('common.saveFailed')), 'danger');
    } finally {
      setResettingPrompt(false);
    }
  };

  // --- Group 2: Web Search (Exa) logic ---

  const webSearchConfigured = Boolean(webSearch?.has_api_key);

  const openWebSearchModal = () => {
    setWebSearchForm(defaultWebSearchForm(webSearch));
    setWebSearchError(null);
    setWebSearchTestResult(null);
    setWebSearchModalOpen(true);
  };

  const handleToggleWebSearch = async (nextEnabled: boolean) => {
    if (!webSearch || !webSearchConfigured) return;
    const prev = webSearch;
    setWebSearchToggling(true);
    setWebSearch({ ...webSearch, enabled: nextEnabled });
    try {
      const saved = await updateWebSearchConfig({
        enabled: nextEnabled,
        provider: 'exa',
        base_url: webSearch.base_url,
        search_type: webSearch.search_type,
        content_mode: webSearch.content_mode,
        num_results: webSearch.num_results,
        max_characters: webSearch.max_characters,
        max_age_hours: webSearch.max_age_hours,
        timeout_seconds: webSearch.timeout_seconds,
      });
      setWebSearch(saved);
      pushToast(t('common.saved'), 'success');
    } catch (err) {
      setWebSearch(prev);
      pushToast(errorMessage(err, t('common.saveFailed')), 'danger');
    } finally {
      setWebSearchToggling(false);
    }
  };

  const effectiveWebSearchMaxAge = () => {
    if (webSearchForm.search_type === 'lite') return -1;
    const parsed = Number.parseInt(webSearchForm.max_age_hours, 10);
    return Number.isFinite(parsed) ? parsed : -1;
  };

  const handleTestWebSearch = async () => {
    setWebSearchTesting(true);
    setWebSearchError(null);
    setWebSearchTestResult(null);
    try {
      const res = await testWebSearchConfig({
        base_url: webSearchForm.base_url.trim(),
        api_key: webSearchForm.api_key.trim(),
        search_type: webSearchForm.search_type,
        content_mode: webSearchForm.content_mode,
        max_characters: Math.max(
          500,
          Math.min(10000, Number.parseInt(webSearchForm.max_characters, 10) || 2000),
        ),
        max_age_hours: effectiveWebSearchMaxAge(),
        timeout_seconds: Math.max(
          3,
          Math.min(60, Number.parseInt(webSearchForm.timeout_seconds, 10) || 15),
        ),
      });
      if (res.ok) {
        setWebSearchTestResult({
          ok: true,
          message: t('system.webSearchTestOk')
            .replace('{ms}', String(res.latency_ms ?? 0))
            .replace('{count}', String(res.count ?? 0)),
        });
      } else {
        setWebSearchTestResult({
          ok: false,
          message: res.message || t('common.testFailed'),
        });
      }
    } catch (err) {
      setWebSearchTestResult({
        ok: false,
        message: errorMessage(err, t('common.testFailed')),
      });
    } finally {
      setWebSearchTesting(false);
    }
  };

  const handleSaveWebSearch = async () => {
    setWebSearchSaving(true);
    setWebSearchError(null);
    try {
      const nextEnabled = webSearchConfigured ? Boolean(webSearch?.enabled) : true;
      const saved = await updateWebSearchConfig({
        enabled: nextEnabled,
        provider: 'exa',
        base_url: webSearchForm.base_url.trim(),
        api_key: webSearchForm.api_key.trim(),
        search_type: webSearchForm.search_type,
        content_mode: webSearchForm.content_mode,
        num_results: Math.max(
          1,
          Math.min(20, Number.parseInt(webSearchForm.num_results, 10) || 5),
        ),
        max_characters: Math.max(
          500,
          Math.min(10000, Number.parseInt(webSearchForm.max_characters, 10) || 2000),
        ),
        max_age_hours: effectiveWebSearchMaxAge(),
        timeout_seconds: Math.max(
          3,
          Math.min(60, Number.parseInt(webSearchForm.timeout_seconds, 10) || 15),
        ),
      });
      setWebSearch(saved);
      setWebSearchModalOpen(false);
      pushToast(t('common.saved'), 'success');
    } catch (err) {
      setWebSearchError(errorMessage(err, t('common.saveFailed')));
    } finally {
      setWebSearchSaving(false);
    }
  };

  // --- Group 3, 4, 5, 7: Settings handlers ---

  const handleSaveMemoryBudget = async () => {
    setSavingMemory(true);
    try {
      const saved = await updateAdminSettings({
        memory_budget: {
          hot_max_count: Math.max(10, Number.parseInt(hotMaxCount, 10) || 100),
          hot_max_tokens: Math.max(500, Number.parseInt(hotMaxTokens, 10) || 2500),
          soft_buffer_ratio: settings?.memory_budget?.soft_buffer_ratio ?? 0.2,
        },
      });
      hydrateSettings(saved);
      pushToast(t('system.capacitySaved'), 'success');
    } catch (err) {
      pushToast(errorMessage(err, t('common.saveFailed')), 'danger');
    } finally {
      setSavingMemory(false);
    }
  };

  const handleSaveSchedulePolicy = async () => {
    setSavingSchedule(true);
    try {
      const saved = await updateAdminSettings({
        schedule_policy: {
          max_active_per_user: Math.max(1, Number.parseInt(schedMaxActive, 10) || 20),
          catchup_window_minutes: Math.max(1, Number.parseInt(schedCatchup, 10) || 15),
          once_late_notice_max_hours: Math.max(1, Number.parseInt(schedLateHours, 10) || 24),
          max_consecutive_failures: Math.max(1, Number.parseInt(schedMaxFail, 10) || 3),
        },
      });
      hydrateSettings(saved);
      pushToast(t('system.capacitySaved'), 'success');
    } catch (err) {
      pushToast(errorMessage(err, t('common.saveFailed')), 'danger');
    } finally {
      setSavingSchedule(false);
    }
  };

  const handleToggleMemorySleep = async (nextEnabled: boolean) => {
    const prev = settings;
    const baseSleep = settings?.memory_sleep ?? {
      enabled: nextEnabled,
      daily_time: '03:00',
      temporary_grace_days: 7,
      similarity_merge_threshold: 0.95,
      llm_merge_low: 0.75,
      llm_batch_size: 20,
      max_cluster_size: 50,
      max_llm_calls_per_user_run: 10,
      max_users_per_tick: 20,
      consecutive_fail_backoff: 3,
    };
    setTogglingSleep(true);
    setSettings((cur) => ({
      ...(cur ?? {}),
      memory_sleep: { ...baseSleep, enabled: nextEnabled },
    }));
    try {
      const saved = await updateAdminSettings({
        memory_sleep: { ...baseSleep, enabled: nextEnabled },
      });
      hydrateSettings(saved);
      pushToast(t('common.saved'), 'success');
    } catch (err) {
      setSettings(prev);
      pushToast(errorMessage(err, t('common.saveFailed')), 'danger');
    } finally {
      setTogglingSleep(false);
    }
  };

  const handleSaveSSRF = async () => {
    setSavingSsrf(true);
    try {
      const saved = await updateAdminSettings({
        outbound_ssrf_mode: ssrfMode,
        outbound_ssrf_fakeip_cidrs: ssrfCidrs.trim(),
      });
      hydrateSettings(saved);
      pushToast(t('system.ssrfSaved'), 'success');
    } catch (err) {
      pushToast(errorMessage(err, t('common.saveFailed')), 'danger');
    } finally {
      setSavingSsrf(false);
    }
  };

  // --- Group 6: Attachment Storage handlers ---

  const currentS3Sig = useMemo(() => s3DraftSignature(s3Form), [s3Form]);
  const s3PassedCurrentTest = s3TestedSig !== null && s3TestedSig === currentS3Sig;

  const storageBackendOrBucketChanged = useMemo(() => {
    if (!storage) return false;
    if (storageDriver !== storage.driver) return true;
    if (storageDriver === 's3' && (storage.s3?.bucket ?? '') !== s3Form.bucket.trim()) {
      return true;
    }
    return false;
  }, [storage, storageDriver, s3Form.bucket]);

  const handleTestAttachmentStorage = async () => {
    setStorageTesting(true);
    setStorageTestResult(null);
    try {
      const res = await testAttachmentStorageConfig({
        s3: {
          bucket: s3Form.bucket.trim(),
          region: s3Form.region.trim(),
          endpoint: s3Form.endpoint.trim(),
          key_prefix: s3Form.key_prefix.trim(),
          access_key_id: s3Form.access_key_id.trim(),
          secret_access_key: s3Form.secret_access_key.trim(),
          path_style: s3Form.path_style,
          allow_private_endpoint: s3Form.allow_private_endpoint,
        },
      });
      if (res.ok) {
        setS3TestedSig(currentS3Sig);
        setStorageTestResult({
          ok: true,
          message:
            res.message ||
            t('system.storageTestOk').replace('{ms}', String(res.latency_ms ?? 0)),
        });
      } else {
        setS3TestedSig(null);
        setStorageTestResult({
          ok: false,
          message: res.message || t('common.testFailed'),
        });
      }
    } catch (err) {
      setS3TestedSig(null);
      setStorageTestResult({
        ok: false,
        message: errorMessage(err, t('common.testFailed')),
      });
    } finally {
      setStorageTesting(false);
    }
  };

  const commitAttachmentStorageSave = async () => {
    setStorageSaving(true);
    try {
      const payload: Record<string, unknown> =
        storageDriver === 's3'
          ? {
              driver: 's3',
              s3: {
                bucket: s3Form.bucket.trim(),
                region: s3Form.region.trim(),
                endpoint: s3Form.endpoint.trim(),
                key_prefix: s3Form.key_prefix.trim(),
                access_key_id: s3Form.access_key_id.trim(),
                secret_access_key: s3Form.secret_access_key.trim(),
                path_style: s3Form.path_style,
                allow_private_endpoint: s3Form.allow_private_endpoint,
              },
            }
          : { driver: 'local' };
      const saved = await updateAttachmentStorageConfig(payload);
      hydrateStorage(saved);
      setStorageUntestedConfirmOpen(false);
      pushToast(t('system.storageSaved'), 'success');
    } catch (err) {
      setStorageUntestedConfirmOpen(false);
      pushToast(errorMessage(err, t('common.saveFailed')), 'danger');
    } finally {
      setStorageSaving(false);
    }
  };

  const handleRequestSaveStorage = () => {
    if (storageDriver === 's3' && !s3PassedCurrentTest) {
      setStorageUntestedConfirmOpen(true);
      return;
    }
    void commitAttachmentStorageSave();
  };

  // --- Extract health status rendering ---
  const extractHealth = settings?.memory_extract_health;
  const renderExtractHealthStatus = () => {
    if (!extractHealth || extractHealth.status === 'empty') {
      return (
        <span className="inline-flex items-center gap-1.5 text-[12.5px] text-[var(--text-muted)]">
          <span className="w-[7px] h-[7px] rounded-full bg-[var(--text-muted)]" />
          <span>{t('system.extractHealthEmpty')}</span>
        </span>
      );
    }
    if (extractHealth.status === 'degraded') {
      return (
        <div className="flex flex-col items-end gap-0.5 min-w-0">
          <span className="inline-flex items-center gap-1.5 text-[12.5px] font-medium text-[var(--warning)] tnum">
            <span className="w-[7px] h-[7px] rounded-full bg-[var(--warning)]" />
            <span>
              {t('system.extractHealthDegraded').replace(
                '{count}',
                String(extractHealth.consecutive_failures ?? 1),
              )}
            </span>
          </span>
          {extractHealth.last_error_summary && (
            <span className="text-[11.5px] text-[var(--text-muted)] truncate max-w-[320px]">
              {extractHealth.last_error_summary}
            </span>
          )}
        </div>
      );
    }
    const hhmm = formatTimeHHMM(extractHealth.last_success_at);
    return (
      <span className="inline-flex items-center gap-1.5 text-[12.5px] text-[var(--success)] tnum">
        <span className="w-[7px] h-[7px] rounded-full bg-[var(--success)]" />
        <span>
          {hhmm
            ? t('system.extractHealthOkWithTime').replace('{time}', hhmm)
            : t('system.extractHealthOk')}
        </span>
      </span>
    );
  };

  if (loading && !settings && !promptDto) {
    return (
      <CardSection title={t('system.promptGroup')}>
        <CardRow>
          <span className="text-[13.5px] text-[var(--text-muted)]">{t('common.loading')}</span>
        </CardRow>
      </CardSection>
    );
  }

  if (loadError && !settings) {
    return (
      <CardSection title={t('system.title')}>
        <CardRow>
          <div className="flex items-center justify-between gap-3">
            <span className="text-[13.5px] text-[var(--danger)]">{loadError}</span>
            <Button variant="secondary" onClick={() => void loadAll()}>
              <RefreshCw size={13} strokeWidth={1.6} />
              <span>{t('common.refresh')}</span>
            </Button>
          </div>
        </CardRow>
      </CardSection>
    );
  }

  return (
    <div className="space-y-6">
      {/* Group 1: Global System Prompt (Top Priority) */}
      <CardSection title={t('system.promptGroup')}>
        {/* Top meta toolbar */}
        <CardRow>
          <div className="flex flex-wrap items-center justify-between gap-2">
            <div className="flex items-center gap-2">
              <span className="px-2 py-0.5 rounded-[6px] text-[12px] font-medium bg-[var(--bg-well)] text-[var(--text-primary)] border border-[var(--border-subtle)] tnum">
                v{promptDto?.version ?? 0}
              </span>
              {isPromptDirty && (
                <span className="inline-flex items-center gap-1.5 text-[12px] font-medium text-[var(--warning)]">
                  <span className="w-[6px] h-[6px] rounded-full bg-[var(--warning)]" />
                  <span>{t('system.promptUnsaved')}</span>
                </span>
              )}
            </div>
            <div className="flex items-center gap-2">
              <Button variant="secondary" onClick={handleOpenPreview}>
                <Eye size={14} strokeWidth={1.6} />
                <span>{t('system.promptPreview')}</span>
              </Button>
              <Button variant="secondary" onClick={() => setResetModalOpen(true)}>
                <RotateCcw size={14} strokeWidth={1.6} />
                <span>{t('system.promptReset')}</span>
              </Button>
            </div>
          </div>
          {rebasedFromVersion !== null && (
            <div
              role="status"
              data-testid="prompt-rebased-notice"
              className="mt-2.5 px-3 py-1.5 rounded-[7px] text-[12px] bg-[var(--warning-soft)] text-[var(--warning)]"
            >
              {t('system.promptRebasedNotice').replace('{version}', String(rebasedFromVersion))}
            </div>
          )}
        </CardRow>

        {/* Placeholder Chips Bar (Q8: mobile single-row horizontal scroll + right fade mask + <480px collapsible) */}
        <CardRow className="py-2.5">
          <div className="space-y-1.5">
            <div className="flex items-center justify-between gap-2">
              <span className="text-[11.5px] font-medium text-[var(--text-muted)]">
                {t('system.promptPlaceholdersLabel')}
              </span>
              <button
                type="button"
                onClick={() => setChipsExpandedMobile((v) => !v)}
                className="max-[479px]:inline-flex hidden items-center gap-1 text-[11.5px] text-[var(--text-secondary)] cursor-pointer fairy-focus-ring rounded px-1"
              >
                <span>
                  {chipsExpandedMobile
                    ? t('system.promptCollapseChips')
                    : t('system.promptExpandChips')}
                </span>
                {chipsExpandedMobile ? (
                  <ChevronUp size={13} strokeWidth={1.6} />
                ) : (
                  <ChevronDown size={13} strokeWidth={1.6} />
                )}
              </button>
            </div>

            <div
              className={[
                'relative',
                chipsExpandedMobile ? 'block' : 'hidden min-[480px]:block',
              ].join(' ')}
            >
              <div
                data-testid="placeholder-chips-bar"
                className="flex items-center gap-1.5 flex-nowrap overflow-x-auto no-scrollbar pr-6 md:flex-wrap md:overflow-visible md:pr-0"
              >
                {placeholderSpecs.map((spec) => (
                  <button
                    key={spec.key}
                    type="button"
                    title={`${localizedPlaceholderLabel(spec.key, language, spec.label)} — ${localizedPlaceholderDescription(spec.key, language, spec.description)}`}
                    onClick={() => insertPlaceholderAtCursor(spec.token)}
                    className="shrink-0 h-7 px-2.5 rounded-[7px] bg-[var(--bg-well)] border border-[var(--border-default)] hover:bg-[var(--ink-hover)] text-[12px] font-mono-code text-[var(--text-primary)] transition-colors cursor-pointer fairy-focus-ring"
                  >
                    {spec.token}
                  </button>
                ))}
              </div>
              <div
                aria-hidden="true"
                className="md:hidden pointer-events-none absolute right-0 top-0 bottom-0 w-6"
                style={{
                  background: 'linear-gradient(to left, var(--bg-surface), transparent)',
                }}
              />
            </div>
          </div>
        </CardRow>

        {/* Monospace Editor + Synchronized Highlight Backdrop + Live Validation */}
        <CardRow className="space-y-3">
          <div className="space-y-1.5">
            <div className="relative rounded-[8px] border border-[var(--border-default)] bg-[var(--bg-surface)] focus-within:border-[var(--accent-bg)] focus-within:ring-2 focus-within:ring-[var(--focus-ring)] transition-colors">
              <div
                ref={backdropRef}
                aria-hidden="true"
                data-testid="prompt-highlight-backdrop"
                className="pointer-events-none absolute inset-0 overflow-hidden p-3 font-mono-code text-[12.5px] leading-[1.55] whitespace-pre-wrap break-words text-[var(--text-primary)]"
              >
                {highlightSegments.map((seg) =>
                  seg.kind === 'valid_placeholder' ? (
                    <mark
                      key={seg.key}
                      data-highlight-kind="valid_placeholder"
                      className="rounded-[3px] bg-[var(--ink-selected)] text-[var(--text-primary)]"
                    >
                      {seg.text}
                    </mark>
                  ) : seg.kind === 'syntax_error' ? (
                    <mark
                      key={seg.key}
                      data-highlight-kind="syntax_error"
                      className="rounded-[3px] bg-[var(--danger-soft)] text-[var(--danger)] underline decoration-[var(--danger)] decoration-wavy"
                    >
                      {seg.text}
                    </mark>
                  ) : (
                    <span key={seg.key}>{seg.text}</span>
                  ),
                )}
                {promptDraft.endsWith('\n') ? '\n ' : ''}
              </div>
              <textarea
                ref={textareaRef}
                aria-label={t('system.promptGroup')}
                value={promptDraft}
                onChange={(e) => setPromptDraft(e.target.value)}
                onScroll={(e) => {
                  if (backdropRef.current) {
                    backdropRef.current.scrollTop = e.currentTarget.scrollTop;
                    backdropRef.current.scrollLeft = e.currentTarget.scrollLeft;
                  }
                }}
                spellCheck={false}
                className="relative z-10 block w-full h-[320px] max-md:h-auto max-md:min-h-[260px] p-3 font-mono-code text-[12.5px] leading-[1.55] whitespace-pre-wrap break-words resize-y bg-transparent text-transparent caret-[var(--text-primary)] selection:bg-[var(--ink-selected)] focus:outline-none"
              />
            </div>
            <div className="flex flex-wrap items-center justify-between gap-2 text-[11.5px]">
              <div className="flex items-center flex-wrap gap-1.5">
                {promptValidation.used_placeholders.map((key) => (
                  <span
                    key={key}
                    className="px-1.5 py-0.5 rounded-[5px] font-mono-code text-[11px] bg-[var(--bg-well)] text-[var(--text-secondary)] border border-[var(--border-subtle)]"
                  >
                    {`{{${key}}}`}
                  </span>
                ))}
              </div>
              <span
                className={[
                  'tnum',
                  promptValidation.rune_count > MAX_TEMPLATE_RUNES
                    ? 'text-[var(--danger)] font-medium'
                    : 'text-[var(--text-muted)]',
                ].join(' ')}
              >
                {t('system.promptCharCount').replace(
                  '{count}',
                  formatInt(promptValidation.rune_count),
                )}
              </span>
            </div>
          </div>

          {/* Red Blocker Banner */}
          {hasBlockers && (
            <div
              role="alert"
              className="px-3 py-2.5 rounded-[8px] bg-[var(--danger-soft)] border border-[var(--danger)]/25 space-y-1"
            >
              {promptValidation.blockers.map((issue, idx) => (
                <div
                  key={`${issue.code}-${idx}`}
                  className="flex items-start gap-2 text-[12.5px] text-[var(--danger)]"
                >
                  <AlertCircle size={14} strokeWidth={1.7} className="shrink-0 mt-0.5" />
                  <span>{issue.message}</span>
                </div>
              ))}
            </div>
          )}

          {/* Amber Soft Warning Banner */}
          {hasWarnings && (
            <div
              role="status"
              className="px-3 py-2.5 rounded-[8px] bg-[var(--warning-soft)] border border-[var(--warning)]/25 space-y-1"
            >
              {promptValidation.warnings.map((issue) => (
                <div
                  key={issue.code}
                  className="flex items-start gap-2 text-[12.5px] text-[var(--warning)]"
                >
                  <AlertTriangle size={14} strokeWidth={1.7} className="shrink-0 mt-0.5" />
                  <span>{issue.message}</span>
                </div>
              ))}
            </div>
          )}

          {/* Footer: Apply Immediately Switch + Save */}
          <div className="flex flex-col sm:flex-row sm:items-center justify-between gap-3 pt-1">
            <div className="flex items-center gap-2.5">
              <Switch
                checked={applyImmediately}
                ariaLabel={t('system.promptApplyImmediately')}
                onChange={setApplyImmediately}
              />
              <span className="text-[13px] text-[var(--text-secondary)]">
                {t('system.promptApplyImmediately')}
              </span>
            </div>
            <Button
              variant="primary"
              loading={savingPrompt}
              disabled={hasBlockers || (!isPromptDirty && rebasedFromVersion === null)}
              onClick={handleRequestSavePrompt}
            >
              {savingPrompt ? t('common.saving') : t('common.save')}
            </Button>
          </div>
        </CardRow>
      </CardSection>

      {/* Group 2: Web Search (Exa) */}
      <CardSection title={t('system.searchGroup')}>
        <CardRow>
          <div className="flex items-center justify-between gap-3">
            <div className="min-w-0">
              <div className="text-[13.5px] font-medium text-[var(--text-primary)] truncate">
                {webSearchConfigured
                  ? `Exa · ${webSearch?.search_type ?? 'auto'} · ${webSearch?.content_mode ?? 'highlights'}`
                  : t('common.notConfigured')}
              </div>
              <div className="text-[12px] text-[var(--text-muted)] mt-0.5">
                {t('system.webSearchSubtitle')}
              </div>
            </div>
            <div className="flex items-center gap-3 shrink-0">
              <Button variant="secondary" onClick={openWebSearchModal}>
                {t('common.configure')}
              </Button>
              <Switch
                checked={Boolean(webSearchConfigured && webSearch?.enabled)}
                disabled={!webSearchConfigured || webSearchToggling}
                ariaLabel={t('system.webSearchToggleAria')}
                onChange={(checked) => void handleToggleWebSearch(checked)}
              />
            </div>
          </div>
        </CardRow>
      </CardSection>

      {/* Group 3: Memory Capacity */}
      <CardSection title={t('system.memoryGroup')}>
        <CardRow className="space-y-3">
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
            <div className="space-y-1">
              <label
                htmlFor="sys-hot-max-count"
                className="block text-[12px] font-medium text-[var(--text-secondary)]"
              >
                {t('system.memoryLimitLabel')}
              </label>
              <Input
                id="sys-hot-max-count"
                type="number"
                min={10}
                className="tnum"
                value={hotMaxCount}
                onChange={(e) => setHotMaxCount(e.target.value)}
              />
            </div>
            <div className="space-y-1">
              <label
                htmlFor="sys-hot-max-tokens"
                className="block text-[12px] font-medium text-[var(--text-secondary)]"
              >
                {t('system.memoryTokenLimitLabel')}
              </label>
              <Input
                id="sys-hot-max-tokens"
                type="number"
                min={500}
                className="tnum"
                value={hotMaxTokens}
                onChange={(e) => setHotMaxTokens(e.target.value)}
              />
            </div>
          </div>
          <div className="flex justify-end">
            <Button
              variant="secondary"
              loading={savingMemory}
              onClick={() => void handleSaveMemoryBudget()}
            >
              {t('common.save')}
            </Button>
          </div>
        </CardRow>
      </CardSection>

      {/* Group 4: Scheduled Reminders */}
      <CardSection title={t('system.reminderGroup')}>
        <CardRow className="space-y-3">
          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
            <div className="space-y-1">
              <label
                htmlFor="sys-sched-max-active"
                className="block text-[12px] font-medium text-[var(--text-secondary)]"
              >
                {t('system.scheduleLimitLabel')}
              </label>
              <Input
                id="sys-sched-max-active"
                type="number"
                min={1}
                className="tnum"
                value={schedMaxActive}
                onChange={(e) => setSchedMaxActive(e.target.value)}
              />
            </div>
            <div className="space-y-1">
              <label
                htmlFor="sys-sched-catchup"
                className="block text-[12px] font-medium text-[var(--text-secondary)]"
              >
                {t('system.scheduleCatchupLabel')}
              </label>
              <Input
                id="sys-sched-catchup"
                type="number"
                min={1}
                className="tnum"
                value={schedCatchup}
                onChange={(e) => setSchedCatchup(e.target.value)}
              />
            </div>
            <div className="space-y-1">
              <label
                htmlFor="sys-sched-late-hours"
                className="block text-[12px] font-medium text-[var(--text-secondary)]"
              >
                {t('system.scheduleLateHoursLabel')}
              </label>
              <Input
                id="sys-sched-late-hours"
                type="number"
                min={1}
                className="tnum"
                value={schedLateHours}
                onChange={(e) => setSchedLateHours(e.target.value)}
              />
            </div>
            <div className="space-y-1">
              <label
                htmlFor="sys-sched-max-fail"
                className="block text-[12px] font-medium text-[var(--text-secondary)]"
              >
                {t('system.scheduleMaxFailuresLabel')}
              </label>
              <Input
                id="sys-sched-max-fail"
                type="number"
                min={1}
                className="tnum"
                value={schedMaxFail}
                onChange={(e) => setSchedMaxFail(e.target.value)}
              />
            </div>
          </div>
          <div className="flex justify-end">
            <Button
              variant="secondary"
              loading={savingSchedule}
              onClick={() => void handleSaveSchedulePolicy()}
            >
              {t('common.save')}
            </Button>
          </div>
        </CardRow>
      </CardSection>

      {/* Group 5: Memory Consolidation & Extraction Health */}
      <CardSection title={t('system.consolidationGroup')}>
        <CardRow>
          <div className="flex items-center justify-between gap-3">
            <span className="text-[13.5px] font-medium text-[var(--text-primary)]">
              {t('system.memorySleepLabel')}
            </span>
            <Switch
              checked={Boolean(settings?.memory_sleep?.enabled)}
              disabled={togglingSleep}
              ariaLabel={t('system.memorySleepToggleAria')}
              onChange={(checked) => void handleToggleMemorySleep(checked)}
            />
          </div>
        </CardRow>
        <CardRow>
          <div className="flex items-center justify-between gap-3">
            <span className="text-[13px] text-[var(--text-secondary)]">
              {t('system.extractHealthLabel')}
            </span>
            {renderExtractHealthStatus()}
          </div>
        </CardRow>
      </CardSection>

      {/* Group 6: Attachment Storage (V2.10 D5) */}
      <CardSection
        title={t('system.storageGroup')}
        action={
          storage?.source === 'env_default' ? (
            <span className="px-2 py-0.5 rounded-[6px] text-[11px] font-medium bg-[var(--bg-well)] text-[var(--text-secondary)] border border-[var(--border-subtle)]">
              {t('system.storageEnvPresetBadge')}
            </span>
          ) : undefined
        }
      >
        <CardRow className="space-y-3.5">
          {storage?.source === 'env_default' && (
            <div className="text-[12px] text-[var(--text-muted)]">
              {t('system.storageEnvPresetHint')}
            </div>
          )}

          <div className="grid grid-cols-1 sm:grid-cols-2 gap-2.5">
            {(['local', 's3'] as const).map((drv) => {
              const selected = storageDriver === drv;
              return (
                <label
                  key={drv}
                  className={[
                    'flex items-center gap-2.5 px-3 py-2.5 rounded-[9px] border cursor-pointer transition-colors',
                    selected
                      ? 'border-[var(--accent-bg)] bg-[var(--bg-well)]'
                      : 'border-[var(--border-default)] hover:bg-[var(--ink-hover)]',
                  ].join(' ')}
                >
                  <input
                    type="radio"
                    name="attachment-storage-driver"
                    value={drv}
                    checked={selected}
                    onChange={() => {
                      setStorageDriver(drv);
                      setStorageTestResult(null);
                    }}
                    className="accent-[var(--accent-bg)] fairy-focus-ring rounded-full"
                  />
                  <span className="text-[13px] font-medium text-[var(--text-primary)]">
                    {drv === 'local'
                      ? t('system.storageDriverLocal')
                      : t('system.storageDriverS3')}
                  </span>
                </label>
              );
            })}
          </div>

          {storageBackendOrBucketChanged && (
            <div className="px-3 py-2 rounded-[8px] text-[12px] bg-[var(--bg-well)] text-[var(--text-secondary)] border border-[var(--border-subtle)]">
              {t('system.storageSwitchHint')}
            </div>
          )}

          {storageDriver === 's3' && (
            <div className="space-y-3 pt-1">
              <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                <div className="space-y-1">
                  <label
                    htmlFor="s3-bucket"
                    className="block text-[12px] font-medium text-[var(--text-secondary)]"
                  >
                    {t('system.storageBucket')}
                  </label>
                  <Input
                    id="s3-bucket"
                    mono
                    value={s3Form.bucket}
                    onChange={(e) => setS3Form((prev) => ({ ...prev, bucket: e.target.value }))}
                  />
                </div>
                <div className="space-y-1">
                  <label
                    htmlFor="s3-region"
                    className="block text-[12px] font-medium text-[var(--text-secondary)]"
                  >
                    {t('system.storageRegion')}
                  </label>
                  <Input
                    id="s3-region"
                    mono
                    value={s3Form.region}
                    onChange={(e) => setS3Form((prev) => ({ ...prev, region: e.target.value }))}
                  />
                </div>
              </div>

              <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                <div className="space-y-1">
                  <label
                    htmlFor="s3-endpoint"
                    className="block text-[12px] font-medium text-[var(--text-secondary)]"
                  >
                    {t('system.storageEndpoint')}
                  </label>
                  <Input
                    id="s3-endpoint"
                    mono
                    value={s3Form.endpoint}
                    onChange={(e) => setS3Form((prev) => ({ ...prev, endpoint: e.target.value }))}
                  />
                </div>
                <div className="space-y-1">
                  <label
                    htmlFor="s3-prefix"
                    className="block text-[12px] font-medium text-[var(--text-secondary)]"
                  >
                    {t('system.storageKeyPrefix')}
                  </label>
                  <Input
                    id="s3-prefix"
                    mono
                    value={s3Form.key_prefix}
                    onChange={(e) => setS3Form((prev) => ({ ...prev, key_prefix: e.target.value }))}
                  />
                </div>
              </div>

              <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
                <div className="space-y-1">
                  <label
                    htmlFor="s3-ak"
                    className="block text-[12px] font-medium text-[var(--text-secondary)]"
                  >
                    {t('system.storageAccessKey')}
                  </label>
                  <Input
                    id="s3-ak"
                    mono
                    value={s3Form.access_key_id}
                    onChange={(e) =>
                      setS3Form((prev) => ({ ...prev, access_key_id: e.target.value }))
                    }
                  />
                </div>
                <div className="space-y-1">
                  <label
                    htmlFor="s3-sk"
                    className="block text-[12px] font-medium text-[var(--text-secondary)]"
                  >
                    {t('system.storageSecretKey')}
                  </label>
                  <Input
                    id="s3-sk"
                    type="password"
                    autoComplete="new-password"
                    value={s3Form.secret_access_key}
                    placeholder={secretPlaceholder(
                      Boolean(storage?.s3?.has_secret_key),
                      storage?.s3?.secret_key_masked,
                      t('system.storageSecretPlaceholder'),
                      language,
                    )}
                    onChange={(e) =>
                      setS3Form((prev) => ({ ...prev, secret_access_key: e.target.value }))
                    }
                  />
                </div>
              </div>

              <div className="space-y-2 pt-0.5">
                <div className="flex items-center justify-between gap-2">
                  <span className="text-[13px] text-[var(--text-primary)]">
                    {t('system.storagePathStyle')}
                  </span>
                  <Switch
                    checked={s3Form.path_style}
                    ariaLabel={t('system.storagePathStyle')}
                    onChange={(v) => setS3Form((prev) => ({ ...prev, path_style: v }))}
                  />
                </div>
                <div className="flex items-center justify-between gap-2">
                  <span className="text-[13px] text-[var(--text-primary)]">
                    {t('system.storageAllowPrivate')}
                  </span>
                  <Switch
                    checked={s3Form.allow_private_endpoint}
                    ariaLabel={t('system.storageAllowPrivate')}
                    onChange={(v) =>
                      setS3Form((prev) => ({ ...prev, allow_private_endpoint: v }))
                    }
                  />
                </div>
              </div>
            </div>
          )}

          {storageTestResult && storageDriver === 's3' && (
            <div
              role="status"
              className={[
                'flex items-center gap-2 px-3 py-2 rounded-[8px] text-[12.5px] tnum',
                storageTestResult.ok
                  ? 'bg-[var(--success-soft)] text-[var(--success)]'
                  : 'bg-[var(--danger-soft)] text-[var(--danger)]',
              ].join(' ')}
            >
              {storageTestResult.ok ? (
                <CheckCircle2 size={14} strokeWidth={1.7} className="shrink-0" />
              ) : (
                <AlertCircle size={14} strokeWidth={1.7} className="shrink-0" />
              )}
              <span className="truncate">{storageTestResult.message}</span>
            </div>
          )}

          <div className="flex items-center justify-between gap-2 pt-1">
            <div>
              {storageDriver === 's3' && (
                <Button
                  variant="secondary"
                  loading={storageTesting}
                  disabled={storageSaving}
                  onClick={() => void handleTestAttachmentStorage()}
                >
                  {storageTesting ? t('common.testing') : t('common.testConnection')}
                </Button>
              )}
            </div>
            <Button
              variant="primary"
              loading={storageSaving}
              onClick={handleRequestSaveStorage}
            >
              {storageSaving ? t('common.saving') : t('system.storageSaveBtn')}
            </Button>
          </div>
        </CardRow>
      </CardSection>

      {/* Group 7: Outbound Security Policy (SSRF) */}
      <CardSection title={t('system.ssrfGroup')}>
        <CardRow className="space-y-3.5">
          <div className="space-y-2">
            {(
              [
                {
                  id: 'strict' as const,
                  label: t('system.ssrfModeStrict'),
                  desc: t('system.ssrfModeStrictDesc'),
                },
                {
                  id: 'transparent_proxy' as const,
                  label: t('system.ssrfModeProxy'),
                  desc: t('system.ssrfModeProxyDesc'),
                },
                {
                  id: 'basic' as const,
                  label: t('system.ssrfModeBasic'),
                  desc: t('system.ssrfModeBasicDesc'),
                },
              ] as const
            ).map((opt) => (
              <label
                key={opt.id}
                className={[
                  'flex items-start gap-2.5 px-3 py-2.5 rounded-[9px] border cursor-pointer transition-colors',
                  ssrfMode === opt.id
                    ? 'border-[var(--accent-bg)] bg-[var(--bg-well)]'
                    : 'border-[var(--border-default)] hover:bg-[var(--ink-hover)]',
                ].join(' ')}
              >
                <input
                  type="radio"
                  name="outbound-ssrf-mode"
                  value={opt.id}
                  checked={ssrfMode === opt.id}
                  onChange={() => setSsrfMode(opt.id)}
                  className="mt-1 accent-[var(--accent-bg)] fairy-focus-ring rounded-full"
                />
                <div className="min-w-0">
                  <div className="text-[13px] font-medium text-[var(--text-primary)]">
                    {opt.label}
                  </div>
                  <div className="text-[12px] text-[var(--text-muted)] mt-0.5">{opt.desc}</div>
                </div>
              </label>
            ))}
          </div>

          <div className="space-y-1">
            <label
              htmlFor="ssrf-fakeip-cidrs"
              className="block text-[12px] font-medium text-[var(--text-secondary)]"
            >
              {t('system.ssrfFakeIpLabel')}
            </label>
            <textarea
              id="ssrf-fakeip-cidrs"
              rows={3}
              value={ssrfCidrs}
              onChange={(e) => setSsrfCidrs(e.target.value)}
              placeholder="198.18.0.0/15"
              className="w-full p-2.5 font-mono-code text-[12.5px] leading-relaxed fairy-input"
            />
          </div>

          <div className="flex justify-end">
            <Button
              variant="secondary"
              loading={savingSsrf}
              onClick={() => void handleSaveSSRF()}
            >
              {t('common.save')}
            </Button>
          </div>
        </CardRow>
      </CardSection>

      {/* System Prompt Soft-Warning Confirm Modal */}
      <ConfirmModal
        open={warnConfirmOpen}
        onClose={() => setWarnConfirmOpen(false)}
        title={t('system.promptWarnTitle')}
        description={
          <div className="space-y-2">
            <p>{t('system.promptWarnDesc')}</p>
            <ul className="list-disc pl-4 space-y-1 text-[12.5px] text-[var(--warning)]">
              {promptValidation.warnings.map((w) => (
                <li key={w.code}>{w.message}</li>
              ))}
            </ul>
          </div>
        }
        confirmLabel={t('common.saveAnyway')}
        confirmVariant="primary"
        busy={savingPrompt}
        onConfirm={() => void commitPromptSave()}
      />

      {/* System Prompt 409 Conflict Modal */}
      <ConfirmModal
        open={conflictVersion !== null}
        onClose={() => setConflictVersion(null)}
        title={t('system.promptConflictTitle')}
        description={t('system.promptConflictDesc').replace(
          '{version}',
          String(conflictVersion ?? ''),
        )}
        confirmLabel={t('system.promptConflictPullLatest')}
        confirmVariant="primary"
        leftActionLabel={t('system.promptConflictKeepLocal')}
        onLeftAction={() => {
          if (conflictVersion !== null) {
            setPromptDto((prev) => (prev ? { ...prev, version: conflictVersion } : prev));
            setRebasedFromVersion(conflictVersion);
          }
          setConflictVersion(null);
        }}
        busy={pullingLatest}
        onConfirm={() => void handlePullLatestPrompt()}
      />

      {/* System Prompt Reset Two-Option Modal */}
      <Modal
        open={resetModalOpen}
        onClose={() => setResetModalOpen(false)}
        title={t('system.promptResetTitle')}
        size="sm"
        busy={resettingPrompt}
        closeLabel={t('common.close')}
        footer={
          <>
            <Button
              variant="secondary"
              disabled={resettingPrompt}
              onClick={() => setResetModalOpen(false)}
            >
              {t('common.cancel')}
            </Button>
            <div className="flex items-center gap-2">
              <Button
                variant="secondary"
                disabled={resettingPrompt}
                onClick={handleResetFillOnly}
              >
                {t('system.promptResetFillOnly')}
              </Button>
              <Button
                variant="primary"
                loading={resettingPrompt}
                onClick={() => void handleResetSaveNow()}
              >
                {t('system.promptResetSaveNow')}
              </Button>
            </div>
          </>
        }
      >
        <p className="text-[13.5px] leading-relaxed text-[var(--text-secondary)]">
          {t('system.promptResetDesc')}
        </p>
      </Modal>

      {/* System Prompt Render Preview Modal (XL 640px) */}
      <Modal
        open={previewOpen}
        onClose={() => setPreviewOpen(false)}
        title={t('system.promptPreviewTitle')}
        size="xl"
        closeLabel={t('common.close')}
        footer={
          <div className="w-full flex justify-end">
            <Button variant="primary" onClick={() => setPreviewOpen(false)}>
              {t('common.close')}
            </Button>
          </div>
        }
      >
        <div className="space-y-3">
          {hasBlockers ? (
            <div
              role="alert"
              className="px-3 py-2.5 rounded-[8px] bg-[var(--danger-soft)] text-[var(--danger)] text-[13px]"
            >
              {t('system.promptPreviewBlocked')}
            </div>
          ) : (
            <>
              <div className="flex flex-wrap items-center justify-between gap-2 pb-2 border-b border-[var(--border-subtle)]">
                <span className="text-[12.5px] text-[var(--text-muted)] tnum">
                  {previewData
                    ? t('system.promptPreviewMeta')
                        .replace('{runes}', formatInt(previewData.rune_count))
                        .replace('{tokens}', formatInt(previewData.est_tokens))
                    : t('common.loading')}
                </span>
                <div className="flex items-center gap-2">
                  <span className="text-[12.5px] text-[var(--text-secondary)]">
                    {t('system.promptPreviewEmptyPref')}
                  </span>
                  <Switch
                    checked={previewEmptyPref}
                    disabled={previewLoading}
                    ariaLabel={t('system.promptPreviewEmptyPref')}
                    onChange={(checked) => {
                      setPreviewEmptyPref(checked);
                      void runPreview(checked);
                    }}
                  />
                </div>
              </div>

              {previewError && (
                <div
                  role="alert"
                  className="px-3 py-2 rounded-[8px] bg-[var(--danger-soft)] text-[var(--danger)] text-[12.5px]"
                >
                  {previewError}
                </div>
              )}

              <pre className="p-3.5 rounded-[10px] bg-[var(--bg-well)] border border-[var(--border-subtle)] font-mono-code text-[12px] leading-[1.55] text-[var(--text-primary)] whitespace-pre-wrap break-words max-h-[55vh] overflow-y-auto">
                {previewLoading ? t('common.loading') : previewData?.rendered ?? ''}
              </pre>
            </>
          )}
        </div>
      </Modal>

      {/* Exa Web Search Modal (MD 480px) */}
      <Modal
        open={webSearchModalOpen}
        onClose={() => setWebSearchModalOpen(false)}
        title={t('system.webSearchModalTitle')}
        size="md"
        busy={webSearchSaving}
        closeLabel={t('common.close')}
        footer={
          <>
            <Button
              variant="secondary"
              loading={webSearchTesting}
              disabled={webSearchSaving}
              onClick={() => void handleTestWebSearch()}
            >
              {webSearchTesting ? t('common.testing') : t('system.webSearchTestBtn')}
            </Button>
            <div className="flex items-center gap-2">
              <Button
                variant="secondary"
                disabled={webSearchSaving}
                onClick={() => setWebSearchModalOpen(false)}
              >
                {t('common.cancel')}
              </Button>
              <Button
                variant="primary"
                loading={webSearchSaving}
                onClick={() => void handleSaveWebSearch()}
              >
                {webSearchSaving ? t('common.saving') : t('common.save')}
              </Button>
            </div>
          </>
        }
      >
        <div className="space-y-3.5">
          {webSearchError && (
            <div
              role="alert"
              className="px-3 py-2 rounded-[8px] text-[12.5px] bg-[var(--danger-soft)] text-[var(--danger)]"
            >
              {webSearchError}
            </div>
          )}

          <div className="space-y-1">
            <label
              htmlFor="exa-api-key"
              className="block text-[12px] font-medium text-[var(--text-secondary)]"
            >
              {t('models.apiKey')}
            </label>
            <Input
              id="exa-api-key"
              type="password"
              autoComplete="new-password"
              value={webSearchForm.api_key}
              placeholder={secretPlaceholder(
                Boolean(webSearch?.has_api_key),
                webSearch?.api_key_masked,
                t('system.webSearchApiKeyPlaceholder'),
                language,
              )}
              onChange={(e) => setWebSearchForm((prev) => ({ ...prev, api_key: e.target.value }))}
            />
          </div>

          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
            <div className="space-y-1">
              <label
                htmlFor="exa-search-type"
                className="block text-[12px] font-medium text-[var(--text-secondary)]"
              >
                {t('system.webSearchType')}
              </label>
              <Select
                id="exa-search-type"
                value={webSearchForm.search_type}
                onChange={(e) =>
                  setWebSearchForm((prev) => ({
                    ...prev,
                    search_type: e.target.value as ExaSearchType,
                  }))
                }
              >
                <option value="auto">{t('system.webSearchTypeAuto')}</option>
                <option value="lite">{t('system.webSearchTypeLite')}</option>
                <option value="deep-lite">{t('system.webSearchTypeDeepLite')}</option>
                <option value="deep">{t('system.webSearchTypeDeep')}</option>
              </Select>
            </div>
            <div className="space-y-1">
              <label
                htmlFor="exa-content-mode"
                className="block text-[12px] font-medium text-[var(--text-secondary)]"
              >
                {t('system.webSearchContentMode')}
              </label>
              <Select
                id="exa-content-mode"
                value={webSearchForm.content_mode}
                onChange={(e) =>
                  setWebSearchForm((prev) => ({
                    ...prev,
                    content_mode: e.target.value as ExaContentMode,
                  }))
                }
              >
                <option value="highlights">{t('system.webSearchContentHighlights')}</option>
                <option value="text">{t('system.webSearchContentText')}</option>
              </Select>
            </div>
          </div>

          <div className="grid grid-cols-2 gap-3">
            <div className="space-y-1">
              <label
                htmlFor="exa-num-results"
                className="block text-[12px] font-medium text-[var(--text-secondary)]"
              >
                {t('system.webSearchNumResults')}
              </label>
              <Input
                id="exa-num-results"
                type="number"
                min={1}
                max={20}
                className="tnum"
                value={webSearchForm.num_results}
                onChange={(e) =>
                  setWebSearchForm((prev) => ({ ...prev, num_results: e.target.value }))
                }
              />
            </div>
            <div className="space-y-1">
              <label
                htmlFor="exa-max-chars"
                className="block text-[12px] font-medium text-[var(--text-secondary)]"
              >
                {t('system.webSearchMaxChars')}
              </label>
              <Input
                id="exa-max-chars"
                type="number"
                min={500}
                max={10000}
                className="tnum"
                value={webSearchForm.max_characters}
                onChange={(e) =>
                  setWebSearchForm((prev) => ({ ...prev, max_characters: e.target.value }))
                }
              />
            </div>
          </div>

          <div className="space-y-1">
            <label
              htmlFor="exa-freshness"
              className="block text-[12px] font-medium text-[var(--text-secondary)]"
            >
              {t('system.webSearchFreshness')}
            </label>
            <Select
              id="exa-freshness"
              disabled={webSearchForm.search_type === 'lite'}
              value={webSearchForm.search_type === 'lite' ? '-1' : webSearchForm.max_age_hours}
              onChange={(e) =>
                setWebSearchForm((prev) => ({ ...prev, max_age_hours: e.target.value }))
              }
            >
              <option value="-1">{t('system.webSearchFreshnessCache')}</option>
              <option value="24">{t('system.webSearchFreshness24h')}</option>
              <option value="1">{t('system.webSearchFreshness1h')}</option>
              <option value="0">{t('system.webSearchFreshnessLive')}</option>
            </Select>
            {webSearchForm.search_type === 'lite' && (
              <p className="text-[11.5px] text-[var(--text-muted)]">
                {t('system.webSearchLiteNote')}
              </p>
            )}
          </div>

          <div className="grid grid-cols-1 sm:grid-cols-3 gap-3">
            <div className="sm:col-span-2 space-y-1">
              <label
                htmlFor="exa-base-url"
                className="block text-[12px] font-medium text-[var(--text-secondary)]"
              >
                {t('system.webSearchBaseUrl')}
              </label>
              <Input
                id="exa-base-url"
                mono
                value={webSearchForm.base_url}
                onChange={(e) =>
                  setWebSearchForm((prev) => ({ ...prev, base_url: e.target.value }))
                }
              />
            </div>
            <div className="space-y-1">
              <label
                htmlFor="exa-timeout"
                className="block text-[12px] font-medium text-[var(--text-secondary)]"
              >
                {t('system.webSearchTimeout')}
              </label>
              <Input
                id="exa-timeout"
                type="number"
                min={3}
                max={60}
                className="tnum"
                value={webSearchForm.timeout_seconds}
                onChange={(e) =>
                  setWebSearchForm((prev) => ({ ...prev, timeout_seconds: e.target.value }))
                }
              />
            </div>
          </div>

          {webSearchTestResult && (
            <div
              role="status"
              className={[
                'flex items-center gap-2 px-3 py-2 rounded-[8px] text-[12.5px] tnum',
                webSearchTestResult.ok
                  ? 'bg-[var(--success-soft)] text-[var(--success)]'
                  : 'bg-[var(--danger-soft)] text-[var(--danger)]',
              ].join(' ')}
            >
              {webSearchTestResult.ok ? (
                <CheckCircle2 size={14} strokeWidth={1.7} className="shrink-0" />
              ) : (
                <AlertCircle size={14} strokeWidth={1.7} className="shrink-0" />
              )}
              <span className="truncate">{webSearchTestResult.message}</span>
            </div>
          )}
        </div>
      </Modal>

      {/* Untested S3 Save Warning Confirm Modal */}
      <ConfirmModal
        open={storageUntestedConfirmOpen}
        onClose={() => setStorageUntestedConfirmOpen(false)}
        title={t('system.storageUntestedTitle')}
        description={t('system.storageUntestedDesc')}
        confirmLabel={t('common.saveAnyway')}
        confirmVariant="primary"
        leftActionLabel={t('system.storageTestFirst')}
        onLeftAction={() => {
          setStorageUntestedConfirmOpen(false);
          void handleTestAttachmentStorage();
        }}
        busy={storageSaving}
        onConfirm={() => void commitAttachmentStorageSave()}
      />
    </div>
  );
}
