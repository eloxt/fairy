import { useCallback, useEffect, useState } from 'react';
import {
  CheckCircle2,
  AlertCircle,
  Plus,
  RefreshCw,
  Sparkles,
  Trash2,
} from 'lucide-react';
import {
  APIError,
  activateAdminModel,
  createAdminModel,
  deleteAdminModel,
  discoverAdminModels,
  getAdminSettings,
  getDecisionConfig,
  getEmbeddingConfig,
  listAdminModels,
  lookupAdminModelMetadata,
  testDecisionConfig,
  testEmbeddingConfig,
  updateAdminModel,
  updateAdminSettings,
  updateDecisionConfig,
  updateEmbeddingConfig,
} from '../api/client';
import type {
  AdminModelDTO,
  AdminSettingsSummary,
  ChatModelProvider,
  DecisionConfigDTO,
  DecisionProtocol,
  DiscoveredModelDTO,
  EmbeddingConfigDTO,
  EmbeddingProvider,
  ModelAPIFormat,
} from '../api/types';
import { Button } from '../components/ui/Button';
import { Card, CardRow, CardSection } from '../components/ui/Card';
import { ConfirmModal } from '../components/ui/ConfirmModal';
import { Input } from '../components/ui/Input';
import { Modal } from '../components/ui/Modal';
import { Select } from '../components/ui/Select';
import { Switch } from '../components/ui/Switch';
import { useToast } from '../components/ui/Toast';
import { useI18n } from '../i18n/I18nProvider';
import {
  decisionProtocolDefaultBaseURL,
  decisionProtocolDefaultModelID,
  formatInt,
  formatPricePerMillion,
  isOfficialDecisionBaseURL,
  isOfficialDecisionModelID,
  parseUsdPerMillionToMicros,
  providerLabel,
  secretPlaceholder,
} from '../utils/format';

interface ChatModelFormState {
  provider: ChatModelProvider;
  api_format: ModelAPIFormat;
  base_url: string;
  api_key: string;
  provider_model_id: string;
  display_name: string;
  context_window: string;
  max_output_tokens: string;
  price_input: string;
  price_output: string;
  price_cache_read: string;
  price_cache_write: string;
  supports_tools: boolean;
  supports_vision: boolean;
  supports_caching: boolean;
}

interface DecisionFormState {
  protocol: DecisionProtocol;
  base_url: string;
  api_key: string;
  model_id: string;
  display_name: string;
  price_input: string;
  allow_private_ip: boolean;
}

interface EmbeddingFormState {
  provider: EmbeddingProvider;
  base_url: string;
  api_key: string;
  provider_model_id: string;
  display_name: string;
  dimensions: string;
  price_input: string;
}

interface InlineTestResult {
  ok: boolean;
  message: string;
}

function defaultChatForm(): ChatModelFormState {
  return {
    provider: 'anthropic',
    api_format: 'auto',
    base_url: '',
    api_key: '',
    provider_model_id: '',
    display_name: '',
    context_window: '200000',
    max_output_tokens: '8192',
    price_input: '0',
    price_output: '0',
    price_cache_read: '0',
    price_cache_write: '0',
    supports_tools: true,
    supports_vision: true,
    supports_caching: true,
  };
}

function chatFormFromModel(m: AdminModelDTO): ChatModelFormState {
  return {
    provider: m.provider || 'anthropic',
    api_format:
      m.api_format === 'openai_chat' || m.api_format === 'openai_responses'
        ? m.api_format
        : 'auto',
    base_url: m.base_url ?? '',
    api_key: '',
    provider_model_id: m.provider_model_id ?? '',
    display_name: m.display_name ?? '',
    context_window: String(m.context_window || 200000),
    max_output_tokens: String(m.max_output_tokens || 8192),
    price_input: formatPricePerMillion(m.price_input_micros),
    price_output: formatPricePerMillion(m.price_output_micros),
    price_cache_read: formatPricePerMillion(m.price_cache_read_micros),
    price_cache_write: formatPricePerMillion(m.price_cache_write_micros),
    supports_tools: Boolean(m.supports_tools),
    supports_vision: Boolean(m.supports_vision),
    supports_caching: Boolean(m.supports_caching),
  };
}

function decisionFormFromDTO(dto: DecisionConfigDTO | null): DecisionFormState {
  const protocol: DecisionProtocol =
    dto?.protocol === 'systemone' || dto?.protocol === 'gemini_decisions'
      ? dto.protocol
      : 'openai_decisions';
  return {
    protocol,
    base_url: dto?.base_url || decisionProtocolDefaultBaseURL(protocol),
    api_key: '',
    model_id: dto?.model_id || decisionProtocolDefaultModelID(protocol),
    display_name: dto?.display_name ?? '',
    price_input: formatPricePerMillion(
      dto && dto.model_id ? dto.price_input_micros : 100000,
    ),
    allow_private_ip: Boolean(dto?.allow_private_ip),
  };
}

function embeddingFormFromDTO(dto: EmbeddingConfigDTO | null): EmbeddingFormState {
  const provider: EmbeddingProvider = dto?.provider === 'gemini' ? 'gemini' : 'openai_compat';
  return {
    provider,
    base_url: dto?.base_url ?? '',
    api_key: '',
    provider_model_id: dto?.provider_model_id ?? '',
    display_name: dto?.display_name ?? '',
    dimensions: String(dto?.dimensions || 1536),
    price_input: formatPricePerMillion(dto?.price_input_micros ?? 0),
  };
}

function errorMessage(err: unknown, fallback: string): string {
  if (err instanceof APIError && err.message) return err.message;
  if (err instanceof Error && err.message) return err.message;
  return fallback;
}

export function ModelsTab() {
  const { t, language } = useI18n();
  const { pushToast } = useToast();

  const [models, setModels] = useState<AdminModelDTO[]>([]);
  const [settings, setSettings] = useState<AdminSettingsSummary | null>(null);
  const [decision, setDecision] = useState<DecisionConfigDTO | null>(null);
  const [embedding, setEmbedding] = useState<EmbeddingConfigDTO | null>(null);

  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);

  // Chat Model modal state
  const [chatModalOpen, setChatModalOpen] = useState(false);
  const [editingModel, setEditingModel] = useState<AdminModelDTO | null>(null);
  const [chatForm, setChatForm] = useState<ChatModelFormState>(defaultChatForm);
  const [chatSaving, setChatSaving] = useState(false);
  const [chatError, setChatError] = useState<string | null>(null);
  const [discoveredModels, setDiscoveredModels] = useState<DiscoveredModelDTO[]>([]);
  const [useDiscoveredSelect, setUseDiscoveredSelect] = useState(false);
  const [discovering, setDiscovering] = useState(false);
  const [lookingUp, setLookingUp] = useState(false);
  const [chatTestResult, setChatTestResult] = useState<InlineTestResult | null>(null);

  // Delete model confirm
  const [deleteTarget, setDeleteTarget] = useState<AdminModelDTO | null>(null);
  const [deletingModel, setDeletingModel] = useState(false);
  const [activatingId, setActivatingId] = useState<string | null>(null);

  // Auxiliary saving state
  const [auxSavingSlot, setAuxSavingSlot] = useState<'extract' | 'compact' | null>(null);

  // Decision modal & switch state
  const [decisionModalOpen, setDecisionModalOpen] = useState(false);
  const [decisionForm, setDecisionForm] = useState<DecisionFormState>(() =>
    decisionFormFromDTO(null),
  );
  const [decisionSaving, setDecisionSaving] = useState(false);
  const [decisionTesting, setDecisionTesting] = useState(false);
  const [decisionToggling, setDecisionToggling] = useState(false);
  const [decisionError, setDecisionError] = useState<string | null>(null);
  const [decisionTestResult, setDecisionTestResult] = useState<InlineTestResult | null>(null);

  // Embedding modal & switch state
  const [embeddingModalOpen, setEmbeddingModalOpen] = useState(false);
  const [embeddingForm, setEmbeddingForm] = useState<EmbeddingFormState>(() =>
    embeddingFormFromDTO(null),
  );
  const [embeddingSaving, setEmbeddingSaving] = useState(false);
  const [embeddingTesting, setEmbeddingTesting] = useState(false);
  const [embeddingToggling, setEmbeddingToggling] = useState(false);
  const [embeddingError, setEmbeddingError] = useState<string | null>(null);
  const [embeddingTestResult, setEmbeddingTestResult] = useState<InlineTestResult | null>(null);
  const [embeddingRebuildConfirmOpen, setEmbeddingRebuildConfirmOpen] = useState(false);

  const loadAll = useCallback(async () => {
    setLoading(true);
    setLoadError(null);
    try {
      const [modelsRes, settingsRes, decisionRes, embeddingRes] = await Promise.all([
        listAdminModels(),
        getAdminSettings().catch(() => null),
        getDecisionConfig().catch(() => null),
        getEmbeddingConfig().catch(() => null),
      ]);
      setModels(modelsRes);
      setSettings(settingsRes);
      setDecision(decisionRes && decisionRes.protocol ? decisionRes : decisionRes);
      setEmbedding(embeddingRes);
    } catch (err) {
      setLoadError(errorMessage(err, t('common.loadFailed')));
    } finally {
      setLoading(false);
    }
  }, [t]);

  useEffect(() => {
    void loadAll();
  }, [loadAll]);

  // --- Chat Model handlers ---

  const openAddChatModel = () => {
    setEditingModel(null);
    setChatForm(defaultChatForm());
    setDiscoveredModels([]);
    setUseDiscoveredSelect(false);
    setChatError(null);
    setChatTestResult(null);
    setChatModalOpen(true);
  };

  const openEditChatModel = (m: AdminModelDTO) => {
    setEditingModel(m);
    setChatForm(chatFormFromModel(m));
    setDiscoveredModels([]);
    setUseDiscoveredSelect(false);
    setChatError(null);
    setChatTestResult(null);
    setChatModalOpen(true);
  };

  const handleActivateModel = async (m: AdminModelDTO) => {
    setActivatingId(m.id);
    try {
      const res = await activateAdminModel(m.id);
      if (Array.isArray(res?.models) && res.models.length > 0) {
        setModels(res.models);
      } else {
        setModels((prev) => prev.map((item) => ({ ...item, is_default: item.id === m.id })));
      }
      pushToast(t('models.activated'), 'success');
    } catch (err) {
      pushToast(errorMessage(err, t('common.saveFailed')), 'danger');
    } finally {
      setActivatingId(null);
    }
  };

  const handleConfirmDeleteModel = async () => {
    if (!deleteTarget) return;
    setDeletingModel(true);
    try {
      await deleteAdminModel(deleteTarget.id);
      setModels((prev) => prev.filter((item) => item.id !== deleteTarget.id));
      setDeleteTarget(null);
      pushToast(t('models.deleted'), 'success');
    } catch (err) {
      pushToast(errorMessage(err, t('common.saveFailed')), 'danger');
    } finally {
      setDeletingModel(false);
    }
  };

  const runDiscoverModels = async (markTestBar: boolean) => {
    setDiscovering(true);
    setChatError(null);
    if (markTestBar) setChatTestResult(null);
    try {
      const res = await discoverAdminModels({
        provider: chatForm.provider,
        base_url: chatForm.base_url.trim(),
        api_key: chatForm.api_key.trim(),
        existing_model_id: editingModel?.id,
      });
      const list = Array.isArray(res?.models) ? res.models : [];
      setDiscoveredModels(list);
      if (list.length > 0) {
        setUseDiscoveredSelect(true);
      }
      setChatTestResult({
        ok: true,
        message: t('models.discoverSuccess').replace('{count}', String(list.length)),
      });
    } catch (err) {
      setChatTestResult({
        ok: false,
        message: errorMessage(err, t('common.testFailed')),
      });
    } finally {
      setDiscovering(false);
    }
  };

  const applyDiscoveredModel = (modelId: string) => {
    const found = discoveredModels.find((d) => d.id === modelId);
    setChatForm((prev) => {
      const next: ChatModelFormState = {
        ...prev,
        provider_model_id: modelId,
        display_name: found?.display_name || found?.catalog_metadata?.display_name || prev.display_name || modelId,
      };
      const meta = found?.catalog_metadata;
      if (meta) {
        if (meta.context_window > 0) next.context_window = String(meta.context_window);
        if (meta.max_output_tokens > 0) next.max_output_tokens = String(meta.max_output_tokens);
        next.price_input = formatPricePerMillion(meta.price_input_micros);
        next.price_output = formatPricePerMillion(meta.price_output_micros);
        next.price_cache_read = formatPricePerMillion(meta.price_cache_read_micros);
        next.price_cache_write = formatPricePerMillion(meta.price_cache_write_micros);
        next.supports_tools = Boolean(meta.supports_tools);
        next.supports_vision = Boolean(meta.supports_vision);
        next.supports_caching = Boolean(meta.supports_caching);
      }
      return next;
    });
  };

  const handleLookupMetadata = async () => {
    const modelId = chatForm.provider_model_id.trim();
    if (!modelId) return;
    setLookingUp(true);
    setChatError(null);
    try {
      const res = await lookupAdminModelMetadata({
        provider: chatForm.provider,
        model_id: modelId,
      });
      if (res?.found && res.match) {
        const meta = res.match;
        setChatForm((prev) => ({
          ...prev,
          display_name: prev.display_name.trim() ? prev.display_name : meta.display_name || prev.provider_model_id,
          context_window: meta.context_window > 0 ? String(meta.context_window) : prev.context_window,
          max_output_tokens:
            meta.max_output_tokens > 0 ? String(meta.max_output_tokens) : prev.max_output_tokens,
          price_input: formatPricePerMillion(meta.price_input_micros),
          price_output: formatPricePerMillion(meta.price_output_micros),
          price_cache_read: formatPricePerMillion(meta.price_cache_read_micros),
          price_cache_write: formatPricePerMillion(meta.price_cache_write_micros),
          supports_tools: Boolean(meta.supports_tools),
          supports_vision: Boolean(meta.supports_vision),
          supports_caching: Boolean(meta.supports_caching),
        }));
        pushToast(t('models.lookupApplied'), 'success');
      } else {
        pushToast(res?.message || t('models.lookupNotFound'), 'info');
      }
    } catch (err) {
      pushToast(errorMessage(err, t('models.lookupNotFound')), 'warning');
    } finally {
      setLookingUp(false);
    }
  };

  const handleSaveChatModel = async () => {
    const modelId = chatForm.provider_model_id.trim();
    const displayName = chatForm.display_name.trim();
    if (!modelId || !displayName) {
      setChatError(t('models.validationModelRequired'));
      return;
    }
    const priceInput = parseUsdPerMillionToMicros(chatForm.price_input);
    const priceOutput = parseUsdPerMillionToMicros(chatForm.price_output);
    const priceCacheRead = parseUsdPerMillionToMicros(chatForm.price_cache_read);
    const priceCacheWrite = parseUsdPerMillionToMicros(chatForm.price_cache_write);
    if (priceInput < 0 || priceOutput < 0 || priceCacheRead < 0 || priceCacheWrite < 0) {
      setChatError(t('common.saveFailed'));
      return;
    }

    setChatSaving(true);
    setChatError(null);
    const payload: Record<string, unknown> = {
      provider: chatForm.provider,
      provider_model_id: modelId,
      api_format: chatForm.provider === 'openai_compat' ? chatForm.api_format : undefined,
      base_url: chatForm.base_url.trim(),
      api_key: chatForm.api_key.trim(),
      display_name: displayName,
      context_window: Math.max(1024, Number.parseInt(chatForm.context_window, 10) || 200000),
      max_output_tokens: Math.max(256, Number.parseInt(chatForm.max_output_tokens, 10) || 8192),
      price_input_micros: priceInput,
      price_output_micros: priceOutput,
      price_cache_read_micros: priceCacheRead,
      price_cache_write_micros: priceCacheWrite,
      supports_tools: chatForm.supports_tools,
      supports_vision: chatForm.supports_vision,
      supports_caching: chatForm.supports_caching,
    };
    if (!editingModel) {
      // Create as standby by default; backend auto-promotes when no active model exists.
      // Never pass is_enabled: true on edit so updating a standby model cannot hijack active chat.
      payload.is_enabled = false;
    }

    try {
      if (editingModel) {
        const updated = await updateAdminModel(editingModel.id, payload);
        setModels((prev) =>
          prev.map((item) => {
            if (item.id === updated.id) return updated;
            return updated.is_default ? { ...item, is_default: false } : item;
          }),
        );
      } else {
        const created = await createAdminModel(payload);
        setModels((prev) => [
          ...(created.is_default
            ? prev.map((item) => ({ ...item, is_default: false }))
            : prev),
          created,
        ]);
      }
      setChatModalOpen(false);
      pushToast(t('common.saved'), 'success');
    } catch (err) {
      setChatError(errorMessage(err, t('common.saveFailed')));
    } finally {
      setChatSaving(false);
    }
  };

  // --- Auxiliary Model handlers ---

  const handleAuxModelChange = async (slot: 'extract' | 'compact', modelId: string) => {
    const prevSettings = settings;
    setAuxSavingSlot(slot);
    setSettings((cur) => ({
      ...(cur ?? {}),
      ...(slot === 'extract'
        ? { extract_model_id: modelId }
        : { context_compact_model_id: modelId }),
    }));
    try {
      const updated = await updateAdminSettings(
        slot === 'extract'
          ? { extract_model_id: modelId }
          : { context_compact_model_id: modelId },
      );
      setSettings(updated);
      pushToast(t('models.auxSaved'), 'success');
    } catch (err) {
      setSettings(prevSettings);
      pushToast(errorMessage(err, t('common.saveFailed')), 'danger');
    } finally {
      setAuxSavingSlot(null);
    }
  };

  // --- Decision Model handlers ---

  const decisionConfigured = Boolean(decision?.model_id);

  const openDecisionModal = () => {
    setDecisionForm(decisionFormFromDTO(decision));
    setDecisionError(null);
    setDecisionTestResult(null);
    setDecisionModalOpen(true);
  };

  const handleDecisionProtocolChange = (nextProto: DecisionProtocol) => {
    setDecisionForm((prev) => ({
      ...prev,
      protocol: nextProto,
      base_url: isOfficialDecisionBaseURL(prev.base_url)
        ? decisionProtocolDefaultBaseURL(nextProto)
        : prev.base_url,
      model_id: isOfficialDecisionModelID(prev.model_id)
        ? decisionProtocolDefaultModelID(nextProto)
        : prev.model_id,
    }));
  };

  const handleToggleDecisionEnabled = async (nextEnabled: boolean) => {
    if (!decision || !decisionConfigured) return;
    const prev = decision;
    setDecisionToggling(true);
    setDecision({ ...decision, enabled: nextEnabled });
    try {
      const saved = await updateDecisionConfig({
        enabled: nextEnabled,
        protocol: decision.protocol,
        base_url: decision.base_url,
        model_id: decision.model_id,
        display_name: decision.display_name,
        price_input_micros: decision.price_input_micros,
        allow_private_ip: decision.allow_private_ip,
      });
      setDecision(saved);
      pushToast(t('common.saved'), 'success');
    } catch (err) {
      setDecision(prev);
      pushToast(errorMessage(err, t('common.saveFailed')), 'danger');
    } finally {
      setDecisionToggling(false);
    }
  };

  const handleTestDecision = async () => {
    if (!decisionForm.model_id.trim()) {
      setDecisionError(t('models.decisionModelRequired'));
      return;
    }
    setDecisionTesting(true);
    setDecisionError(null);
    setDecisionTestResult(null);
    try {
      const res = await testDecisionConfig({
        protocol: decisionForm.protocol,
        base_url: decisionForm.base_url.trim(),
        api_key: decisionForm.api_key.trim(),
        model_id: decisionForm.model_id.trim(),
        allow_private_ip: decisionForm.allow_private_ip,
      });
      if (res.ok) {
        const probText =
          typeof res.probability === 'number' ? res.probability.toFixed(2) : '—';
        setDecisionTestResult({
          ok: true,
          message: t('models.decisionTestOk')
            .replace('{ms}', String(res.latency_ms ?? 0))
            .replace('{prob}', probText),
        });
      } else {
        setDecisionTestResult({
          ok: false,
          message: res.message || t('common.testFailed'),
        });
      }
    } catch (err) {
      setDecisionTestResult({
        ok: false,
        message: errorMessage(err, t('common.testFailed')),
      });
    } finally {
      setDecisionTesting(false);
    }
  };

  const handleSaveDecision = async () => {
    const modelId = decisionForm.model_id.trim();
    if (!modelId) {
      setDecisionError(t('models.decisionModelRequired'));
      return;
    }
    const priceMicros = parseUsdPerMillionToMicros(decisionForm.price_input);
    if (priceMicros < 0) {
      setDecisionError(t('common.saveFailed'));
      return;
    }
    setDecisionSaving(true);
    setDecisionError(null);
    try {
      // V5.11 rule: modal has no enable toggle; first-time save enables it, subsequent edits keep existing enabled state.
      const nextEnabled = decisionConfigured ? Boolean(decision?.enabled) : true;
      const saved = await updateDecisionConfig({
        enabled: nextEnabled,
        protocol: decisionForm.protocol,
        base_url: decisionForm.base_url.trim(),
        api_key: decisionForm.api_key.trim(),
        model_id: modelId,
        display_name: decisionForm.display_name.trim(),
        price_input_micros: priceMicros,
        allow_private_ip: decisionForm.allow_private_ip,
      });
      setDecision(saved);
      setDecisionModalOpen(false);
      pushToast(t('common.saved'), 'success');
    } catch (err) {
      setDecisionError(errorMessage(err, t('common.saveFailed')));
    } finally {
      setDecisionSaving(false);
    }
  };

  // --- Embedding Model handlers ---

  const embeddingConfigured = Boolean(embedding?.provider_model_id);

  const openEmbeddingModal = () => {
    setEmbeddingForm(embeddingFormFromDTO(embedding));
    setEmbeddingError(null);
    setEmbeddingTestResult(null);
    setEmbeddingModalOpen(true);
  };

  const handleToggleEmbeddingEnabled = async (nextEnabled: boolean) => {
    if (!embedding || !embeddingConfigured) return;
    const prev = embedding;
    setEmbeddingToggling(true);
    setEmbedding({ ...embedding, enabled: nextEnabled });
    try {
      const saved = await updateEmbeddingConfig({
        provider: embedding.provider,
        base_url: embedding.base_url,
        provider_model_id: embedding.provider_model_id,
        display_name: embedding.display_name,
        dimensions: embedding.dimensions,
        price_input_micros: embedding.price_input_micros,
        enabled: nextEnabled,
      });
      setEmbedding(saved);
      pushToast(t('common.saved'), 'success');
    } catch (err) {
      setEmbedding(prev);
      pushToast(errorMessage(err, t('common.saveFailed')), 'danger');
    } finally {
      setEmbeddingToggling(false);
    }
  };

  const parseEmbeddingDimensions = (raw: string): number | null => {
    const trimmed = raw.trim();
    if (!/^\d+$/.test(trimmed)) return null;
    const dims = Number.parseInt(trimmed, 10);
    if (!Number.isInteger(dims) || dims < 1 || dims > 4096) return null;
    return dims;
  };

  const handleTestEmbedding = async () => {
    if (!embeddingForm.provider_model_id.trim()) {
      setEmbeddingError(t('models.embeddingModelRequired'));
      return;
    }
    const dims = parseEmbeddingDimensions(embeddingForm.dimensions);
    if (dims === null) {
      setEmbeddingError(t('models.embeddingDimsInvalid'));
      return;
    }
    setEmbeddingTesting(true);
    setEmbeddingError(null);
    setEmbeddingTestResult(null);
    try {
      const res = await testEmbeddingConfig({
        provider: embeddingForm.provider,
        base_url: embeddingForm.base_url.trim(),
        provider_model_id: embeddingForm.provider_model_id.trim(),
        api_key: embeddingForm.api_key.trim(),
        dimensions: dims,
      });
      if (res.ok) {
        setEmbeddingTestResult({
          ok: true,
          message: t('models.embeddingTestOk')
            .replace('{ms}', String(res.latency_ms ?? 0))
            .replace('{dims}', String(res.dimensions ?? dims)),
        });
      } else {
        setEmbeddingTestResult({
          ok: false,
          message: res.message || t('common.testFailed'),
        });
      }
    } catch (err) {
      setEmbeddingTestResult({
        ok: false,
        message: errorMessage(err, t('common.testFailed')),
      });
    } finally {
      setEmbeddingTesting(false);
    }
  };

  const commitEmbeddingSave = async () => {
    const modelId = embeddingForm.provider_model_id.trim();
    const dims = parseEmbeddingDimensions(embeddingForm.dimensions);
    if (dims === null) {
      setEmbeddingRebuildConfirmOpen(false);
      setEmbeddingError(t('models.embeddingDimsInvalid'));
      return;
    }
    const priceMicros = parseUsdPerMillionToMicros(embeddingForm.price_input);
    if (priceMicros < 0) {
      setEmbeddingRebuildConfirmOpen(false);
      setEmbeddingError(t('models.embeddingPriceInvalid'));
      return;
    }
    setEmbeddingSaving(true);
    setEmbeddingError(null);
    try {
      const nextEnabled = embeddingConfigured ? Boolean(embedding?.enabled) : true;
      const saved = await updateEmbeddingConfig({
        provider: embeddingForm.provider,
        base_url: embeddingForm.base_url.trim(),
        provider_model_id: modelId,
        display_name: embeddingForm.display_name.trim(),
        api_key: embeddingForm.api_key.trim(),
        dimensions: dims,
        price_input_micros: priceMicros,
        enabled: nextEnabled,
      });
      setEmbedding(saved);
      setEmbeddingRebuildConfirmOpen(false);
      setEmbeddingModalOpen(false);
      pushToast(t('common.saved'), 'success');
    } catch (err) {
      setEmbeddingRebuildConfirmOpen(false);
      setEmbeddingError(errorMessage(err, t('common.saveFailed')));
    } finally {
      setEmbeddingSaving(false);
    }
  };

  const handleRequestSaveEmbedding = () => {
    const modelId = embeddingForm.provider_model_id.trim();
    if (!modelId) {
      setEmbeddingError(t('models.embeddingModelRequired'));
      return;
    }
    const dims = parseEmbeddingDimensions(embeddingForm.dimensions);
    if (dims === null) {
      setEmbeddingError(t('models.embeddingDimsInvalid'));
      return;
    }
    const priceMicros = parseUsdPerMillionToMicros(embeddingForm.price_input);
    if (priceMicros < 0) {
      setEmbeddingError(t('models.embeddingPriceInvalid'));
      return;
    }
    const coreChanged =
      embeddingConfigured &&
      embedding &&
      (embedding.provider !== embeddingForm.provider ||
        embedding.provider_model_id !== modelId ||
        embedding.dimensions !== dims);

    if (coreChanged) {
      setEmbeddingRebuildConfirmOpen(true);
      return;
    }
    void commitEmbeddingSave();
  };

  return (
    <div className="space-y-6">
      {/* Group 1: Chat Models */}
      <CardSection
        title={t('models.chatGroup')}
        action={
          <Button variant="primary" onClick={openAddChatModel}>
            <Plus size={14} strokeWidth={1.7} />
            <span>{t('models.addModel')}</span>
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
        ) : models.length === 0 ? (
          <CardRow>
            <span className="text-[13.5px] text-[var(--text-muted)]">{t('models.empty')}</span>
          </CardRow>
        ) : (
          <div>
            {models.map((m) => {
              const cannotDelete = m.is_default || models.length <= 1;
              const deleteReason = m.is_default
                ? t('models.deleteProtectedActive')
                : models.length <= 1
                  ? t('models.deleteProtectedOnly')
                  : undefined;
              return (
                <CardRow key={m.id}>
                  <div className="flex flex-col md:flex-row md:items-center justify-between gap-3">
                    <div className="min-w-0 space-y-1">
                      <div className="flex items-center flex-wrap gap-2">
                        <span className="text-[13.5px] font-medium text-[var(--text-primary)] truncate">
                          {m.display_name || m.provider_model_id}
                        </span>
                        {m.is_default && (
                          <span className="inline-flex items-center px-2 py-0.5 rounded-full text-[11px] font-medium bg-[var(--accent-bg)] text-[var(--accent-fg)]">
                            {t('common.active')}
                          </span>
                        )}
                      </div>
                      <div className="flex items-center flex-wrap gap-x-2 gap-y-0.5 text-[12px] text-[var(--text-muted)]">
                        <span>{providerLabel(m.provider, language)}</span>
                        <span>·</span>
                        <code className="font-mono-code text-[11.5px] text-[var(--text-secondary)]">
                          {m.provider_model_id}
                        </code>
                        {m.context_window > 0 && (
                          <>
                            <span>·</span>
                            <span className="tnum">{formatInt(m.context_window)} ctx</span>
                          </>
                        )}
                        {(m.price_input_micros > 0 || m.price_output_micros > 0) && (
                          <>
                            <span>·</span>
                            <span className="tnum">
                              ${formatPricePerMillion(m.price_input_micros)} / $
                              {formatPricePerMillion(m.price_output_micros)}
                            </span>
                          </>
                        )}
                      </div>
                    </div>

                    <div className="flex items-center gap-1.5 shrink-0">
                      {!m.is_default && (
                        <Button
                          variant="secondary"
                          loading={activatingId === m.id}
                          onClick={() => void handleActivateModel(m)}
                        >
                          {t('models.activate')}
                        </Button>
                      )}
                      <Button variant="secondary" onClick={() => openEditChatModel(m)}>
                        {t('common.edit')}
                      </Button>
                      <Button
                        variant="ghost"
                        size="icon"
                        aria-label={t('common.delete')}
                        title={deleteReason ?? t('common.delete')}
                        disabled={cannotDelete}
                        onClick={() => setDeleteTarget(m)}
                        className="text-[var(--text-muted)] hover:text-[var(--danger)]"
                      >
                        <Trash2 size={15} strokeWidth={1.6} />
                      </Button>
                    </div>
                  </div>
                </CardRow>
              );
            })}
          </div>
        )}
      </CardSection>

      {/* Group 2: Auxiliary Models */}
      <CardSection title={t('models.auxGroup')}>
        <CardRow>
          <div className="flex flex-col sm:flex-row sm:items-center justify-between gap-2.5">
            <label
              htmlFor="aux-extract-model"
              className="text-[13.5px] font-medium text-[var(--text-primary)]"
            >
              {t('models.memoryExtraction')}
            </label>
            <div className="w-full sm:w-[280px]">
              <Select
                id="aux-extract-model"
                value={settings?.extract_model_id ?? ''}
                disabled={auxSavingSlot === 'extract'}
                onChange={(e) => void handleAuxModelChange('extract', e.target.value)}
              >
                <option value="">{t('models.followActiveChat')}</option>
                {models.map((m) => (
                  <option key={m.id} value={m.id}>
                    {m.display_name || m.provider_model_id}
                  </option>
                ))}
              </Select>
            </div>
          </div>
        </CardRow>
        <CardRow>
          <div className="flex flex-col sm:flex-row sm:items-center justify-between gap-2.5">
            <label
              htmlFor="aux-compact-model"
              className="text-[13.5px] font-medium text-[var(--text-primary)]"
            >
              {t('models.contextCompaction')}
            </label>
            <div className="w-full sm:w-[280px]">
              <Select
                id="aux-compact-model"
                value={settings?.context_compact_model_id ?? ''}
                disabled={auxSavingSlot === 'compact'}
                onChange={(e) => void handleAuxModelChange('compact', e.target.value)}
              >
                <option value="">{t('models.followActiveChat')}</option>
                {models.map((m) => (
                  <option key={m.id} value={m.id}>
                    {m.display_name || m.provider_model_id}
                  </option>
                ))}
              </Select>
            </div>
          </div>
        </CardRow>
      </CardSection>

      {/* Group 3: Decision Model (V5.11 single-row summary card) */}
      <CardSection title={t('models.decisionGroup')}>
        <CardRow>
          <div className="flex items-center justify-between gap-3">
            <div className="min-w-0">
              <div className="text-[13.5px] font-medium text-[var(--text-primary)] truncate">
                {decisionConfigured
                  ? decision?.display_name || decision?.model_id
                  : t('common.notConfigured')}
              </div>
              {decisionConfigured && decision && (
                <div className="text-[12px] text-[var(--text-muted)] mt-0.5 flex items-center flex-wrap gap-x-2">
                  <span>{providerLabel(decision.protocol, language)}</span>
                  <span>·</span>
                  <code className="font-mono-code text-[11.5px] text-[var(--text-secondary)]">
                    {decision.model_id}
                  </code>
                  <span>·</span>
                  <span className="tnum">
                    ${formatPricePerMillion(decision.price_input_micros)} {t('models.perMillionShort')}
                  </span>
                </div>
              )}
            </div>

            <div className="flex items-center gap-3 shrink-0">
              <Button variant="secondary" onClick={openDecisionModal}>
                {t('common.configure')}
              </Button>
              <Switch
                checked={Boolean(decisionConfigured && decision?.enabled)}
                disabled={!decisionConfigured || decisionToggling}
                ariaLabel={t('models.decisionToggleAria')}
                onChange={(checked) => void handleToggleDecisionEnabled(checked)}
              />
            </div>
          </div>
        </CardRow>
      </CardSection>

      {/* Group 4: Embedding Model (V5.11 single-row summary card) */}
      <CardSection title={t('models.embeddingGroup')}>
        <CardRow>
          <div className="flex items-center justify-between gap-3">
            <div className="min-w-0">
              <div className="text-[13.5px] font-medium text-[var(--text-primary)] truncate">
                {embeddingConfigured
                  ? embedding?.display_name || embedding?.provider_model_id
                  : t('common.notConfigured')}
              </div>
              {embeddingConfigured && embedding && (
                <div className="text-[12px] text-[var(--text-muted)] mt-0.5 flex items-center flex-wrap gap-x-2">
                  <span>{providerLabel(embedding.provider, language)}</span>
                  <span>·</span>
                  <code className="font-mono-code text-[11.5px] text-[var(--text-secondary)]">
                    {embedding.provider_model_id}
                  </code>
                  <span>·</span>
                  <span className="tnum">{embedding.dimensions}d</span>
                </div>
              )}
            </div>

            <div className="flex items-center gap-3 shrink-0">
              <Button variant="secondary" onClick={openEmbeddingModal}>
                {t('common.configure')}
              </Button>
              <Switch
                checked={Boolean(embeddingConfigured && embedding?.enabled)}
                disabled={!embeddingConfigured || embeddingToggling}
                ariaLabel={t('models.embeddingToggleAria')}
                onChange={(checked) => void handleToggleEmbeddingEnabled(checked)}
              />
            </div>
          </div>
        </CardRow>
      </CardSection>

      {/* Chat Model Add/Edit Modal (MD 480px) */}
      <Modal
        open={chatModalOpen}
        onClose={() => setChatModalOpen(false)}
        title={editingModel ? t('models.editModel') : t('models.addModel')}
        size="md"
        busy={chatSaving}
        closeLabel={t('common.close')}
        footer={
          <>
            <Button
              variant="secondary"
              loading={discovering}
              disabled={chatSaving}
              onClick={() => void runDiscoverModels(true)}
            >
              {discovering ? t('common.testing') : t('common.testConnection')}
            </Button>
            <div className="flex items-center gap-2">
              <Button
                variant="secondary"
                disabled={chatSaving}
                onClick={() => setChatModalOpen(false)}
              >
                {t('common.cancel')}
              </Button>
              <Button
                variant="primary"
                loading={chatSaving}
                onClick={() => void handleSaveChatModel()}
              >
                {chatSaving ? t('common.saving') : t('common.save')}
              </Button>
            </div>
          </>
        }
      >
        <div className="space-y-3.5">
          {chatError && (
            <div
              role="alert"
              className="px-3 py-2 rounded-[8px] text-[12.5px] bg-[var(--danger-soft)] text-[var(--danger)]"
            >
              {chatError}
            </div>
          )}

          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
            <div className="space-y-1">
              <label
                htmlFor="chat-provider"
                className="block text-[12px] font-medium text-[var(--text-secondary)]"
              >
                {t('models.provider')}
              </label>
              <Select
                id="chat-provider"
                value={chatForm.provider}
                onChange={(e) => {
                  const next = e.target.value as ChatModelProvider;
                  setChatForm((prev) => ({ ...prev, provider: next }));
                  setDiscoveredModels([]);
                  setUseDiscoveredSelect(false);
                }}
              >
                <option value="anthropic">{providerLabel('anthropic', language)}</option>
                <option value="openai_compat">{providerLabel('openai_compat', language)}</option>
                <option value="gemini">{providerLabel('gemini', language)}</option>
              </Select>
            </div>

            {chatForm.provider === 'openai_compat' && (
              <div className="space-y-1">
                <label
                  htmlFor="chat-api-format"
                  className="block text-[12px] font-medium text-[var(--text-secondary)]"
                >
                  {t('models.apiFormat')}
                </label>
                <Select
                  id="chat-api-format"
                  value={chatForm.api_format}
                  onChange={(e) =>
                    setChatForm((prev) => ({
                      ...prev,
                      api_format: e.target.value as ModelAPIFormat,
                    }))
                  }
                >
                  <option value="auto">{t('models.apiFormatAuto')}</option>
                  <option value="openai_chat">{t('models.apiFormatChat')}</option>
                  <option value="openai_responses">{t('models.apiFormatResponses')}</option>
                </Select>
              </div>
            )}
          </div>

          <div className="space-y-1">
            <label
              htmlFor="chat-base-url"
              className="block text-[12px] font-medium text-[var(--text-secondary)]"
            >
              {t('models.baseUrl')}
            </label>
            <Input
              id="chat-base-url"
              mono
              value={chatForm.base_url}
              placeholder={t('models.baseUrlPlaceholder')}
              onChange={(e) => setChatForm((prev) => ({ ...prev, base_url: e.target.value }))}
            />
          </div>

          <div className="space-y-1">
            <label
              htmlFor="chat-api-key"
              className="block text-[12px] font-medium text-[var(--text-secondary)]"
            >
              {t('models.apiKey')}
            </label>
            <Input
              id="chat-api-key"
              type="password"
              autoComplete="new-password"
              value={chatForm.api_key}
              placeholder={secretPlaceholder(
                Boolean(editingModel?.has_api_key),
                editingModel?.api_key_masked,
                t('models.apiKeyPlaceholder'),
                language,
              )}
              onChange={(e) => setChatForm((prev) => ({ ...prev, api_key: e.target.value }))}
            />
          </div>

          <div className="space-y-1.5">
            <div className="flex items-center justify-between gap-2">
              <label
                htmlFor="chat-model-id"
                className="text-[12px] font-medium text-[var(--text-secondary)]"
              >
                {t('models.modelId')}
              </label>
              <div className="flex items-center gap-1.5">
                {discoveredModels.length > 0 && (
                  <button
                    type="button"
                    onClick={() => setUseDiscoveredSelect((v) => !v)}
                    className="text-[11.5px] text-[var(--text-secondary)] hover:text-[var(--text-primary)] underline underline-offset-2 cursor-pointer fairy-focus-ring rounded"
                  >
                    {useDiscoveredSelect ? t('models.manualInput') : t('models.discoveredSelect')}
                  </button>
                )}
                <Button
                  variant="secondary"
                  loading={discovering}
                  onClick={() => void runDiscoverModels(false)}
                  className="h-7 px-2.5 text-[12px]"
                >
                  {discovering ? t('models.discovering') : t('models.discoverModels')}
                </Button>
              </div>
            </div>

            {useDiscoveredSelect && discoveredModels.length > 0 ? (
              <Select
                id="chat-model-id"
                value={chatForm.provider_model_id}
                onChange={(e) => applyDiscoveredModel(e.target.value)}
              >
                <option value="">{t('models.discoveredSelect')}</option>
                {discoveredModels.map((dm) => (
                  <option key={dm.id} value={dm.id}>
                    {dm.display_name && dm.display_name !== dm.id
                      ? `${dm.display_name} (${dm.id})`
                      : dm.id}
                  </option>
                ))}
              </Select>
            ) : (
              <Input
                id="chat-model-id"
                mono
                value={chatForm.provider_model_id}
                placeholder={t('models.modelIdPlaceholder')}
                onChange={(e) =>
                  setChatForm((prev) => ({ ...prev, provider_model_id: e.target.value }))
                }
              />
            )}

            <div className="flex justify-end">
              <Button
                variant="ghost"
                loading={lookingUp}
                disabled={!chatForm.provider_model_id.trim()}
                onClick={() => void handleLookupMetadata()}
                className="h-7 px-2 text-[12px]"
              >
                <Sparkles size={13} strokeWidth={1.6} />
                <span>{lookingUp ? t('models.lookingUp') : t('models.lookupMetadata')}</span>
              </Button>
            </div>
          </div>

          <div className="space-y-1">
            <label
              htmlFor="chat-display-name"
              className="block text-[12px] font-medium text-[var(--text-secondary)]"
            >
              {t('models.displayName')}
            </label>
            <Input
              id="chat-display-name"
              value={chatForm.display_name}
              placeholder={t('models.displayNamePlaceholder')}
              onChange={(e) => setChatForm((prev) => ({ ...prev, display_name: e.target.value }))}
            />
          </div>

          <div className="grid grid-cols-2 gap-3">
            <div className="space-y-1">
              <label
                htmlFor="chat-ctx"
                className="block text-[12px] font-medium text-[var(--text-secondary)]"
              >
                {t('models.contextWindow')}
              </label>
              <Input
                id="chat-ctx"
                type="number"
                min={1024}
                className="tnum"
                value={chatForm.context_window}
                onChange={(e) =>
                  setChatForm((prev) => ({ ...prev, context_window: e.target.value }))
                }
              />
            </div>
            <div className="space-y-1">
              <label
                htmlFor="chat-max-out"
                className="block text-[12px] font-medium text-[var(--text-secondary)]"
              >
                {t('models.maxOutputTokens')}
              </label>
              <Input
                id="chat-max-out"
                type="number"
                min={256}
                className="tnum"
                value={chatForm.max_output_tokens}
                onChange={(e) =>
                  setChatForm((prev) => ({ ...prev, max_output_tokens: e.target.value }))
                }
              />
            </div>
          </div>

          <div className="grid grid-cols-2 gap-3">
            <div className="space-y-1">
              <label
                htmlFor="chat-price-in"
                className="block text-[12px] font-medium text-[var(--text-secondary)]"
              >
                {t('models.priceInput')}
              </label>
              <Input
                id="chat-price-in"
                type="number"
                step="0.01"
                min={0}
                className="tnum"
                value={chatForm.price_input}
                onChange={(e) => setChatForm((prev) => ({ ...prev, price_input: e.target.value }))}
              />
            </div>
            <div className="space-y-1">
              <label
                htmlFor="chat-price-out"
                className="block text-[12px] font-medium text-[var(--text-secondary)]"
              >
                {t('models.priceOutput')}
              </label>
              <Input
                id="chat-price-out"
                type="number"
                step="0.01"
                min={0}
                className="tnum"
                value={chatForm.price_output}
                onChange={(e) => setChatForm((prev) => ({ ...prev, price_output: e.target.value }))}
              />
            </div>
            <div className="space-y-1">
              <label
                htmlFor="chat-price-cr"
                className="block text-[12px] font-medium text-[var(--text-secondary)]"
              >
                {t('models.priceCacheRead')}
              </label>
              <Input
                id="chat-price-cr"
                type="number"
                step="0.01"
                min={0}
                className="tnum"
                value={chatForm.price_cache_read}
                onChange={(e) =>
                  setChatForm((prev) => ({ ...prev, price_cache_read: e.target.value }))
                }
              />
            </div>
            <div className="space-y-1">
              <label
                htmlFor="chat-price-cw"
                className="block text-[12px] font-medium text-[var(--text-secondary)]"
              >
                {t('models.priceCacheWrite')}
              </label>
              <Input
                id="chat-price-cw"
                type="number"
                step="0.01"
                min={0}
                className="tnum"
                value={chatForm.price_cache_write}
                onChange={(e) =>
                  setChatForm((prev) => ({ ...prev, price_cache_write: e.target.value }))
                }
              />
            </div>
          </div>

          <Card className="divide-y divide-[var(--border-subtle)]">
            <div className="px-3 py-2.5 flex items-center justify-between gap-2">
              <span className="text-[13px] text-[var(--text-primary)]">
                {t('models.supportsTools')}
              </span>
              <Switch
                checked={chatForm.supports_tools}
                ariaLabel={t('models.supportsTools')}
                onChange={(v) => setChatForm((prev) => ({ ...prev, supports_tools: v }))}
              />
            </div>
            <div className="px-3 py-2.5 flex items-center justify-between gap-2">
              <span className="text-[13px] text-[var(--text-primary)]">
                {t('models.supportsVision')}
              </span>
              <Switch
                checked={chatForm.supports_vision}
                ariaLabel={t('models.supportsVision')}
                onChange={(v) => setChatForm((prev) => ({ ...prev, supports_vision: v }))}
              />
            </div>
            <div className="px-3 py-2.5 flex items-center justify-between gap-2">
              <span className="text-[13px] text-[var(--text-primary)]">
                {t('models.supportsCaching')}
              </span>
              <Switch
                checked={chatForm.supports_caching}
                ariaLabel={t('models.supportsCaching')}
                onChange={(v) => setChatForm((prev) => ({ ...prev, supports_caching: v }))}
              />
            </div>
          </Card>

          {chatTestResult && (
            <div
              role="status"
              className={[
                'flex items-center gap-2 px-3 py-2 rounded-[8px] text-[12.5px] tnum',
                chatTestResult.ok
                  ? 'bg-[var(--success-soft)] text-[var(--success)]'
                  : 'bg-[var(--danger-soft)] text-[var(--danger)]',
              ].join(' ')}
            >
              {chatTestResult.ok ? (
                <CheckCircle2 size={14} strokeWidth={1.7} className="shrink-0" />
              ) : (
                <AlertCircle size={14} strokeWidth={1.7} className="shrink-0" />
              )}
              <span className="truncate">{chatTestResult.message}</span>
            </div>
          )}
        </div>
      </Modal>

      {/* Delete Chat Model Confirm */}
      <ConfirmModal
        open={Boolean(deleteTarget)}
        onClose={() => setDeleteTarget(null)}
        title={t('models.deleteTitle')}
        description={t('models.deleteDesc')}
        confirmLabel={t('common.delete')}
        confirmVariant="danger"
        busy={deletingModel}
        onConfirm={() => void handleConfirmDeleteModel()}
      />

      {/* Decision Model Modal (MD 480px, NO enable switch inside per V5.11) */}
      <Modal
        open={decisionModalOpen}
        onClose={() => setDecisionModalOpen(false)}
        title={t('models.decisionModalTitle')}
        size="md"
        busy={decisionSaving}
        closeLabel={t('common.close')}
        footer={
          <>
            <Button
              variant="secondary"
              loading={decisionTesting}
              disabled={decisionSaving}
              onClick={() => void handleTestDecision()}
            >
              {decisionTesting ? t('common.testing') : t('common.testConnection')}
            </Button>
            <div className="flex items-center gap-2">
              <Button
                variant="secondary"
                disabled={decisionSaving}
                onClick={() => setDecisionModalOpen(false)}
              >
                {t('common.cancel')}
              </Button>
              <Button
                variant="primary"
                loading={decisionSaving}
                onClick={() => void handleSaveDecision()}
              >
                {decisionSaving ? t('common.saving') : t('common.save')}
              </Button>
            </div>
          </>
        }
      >
        <div className="space-y-3.5">
          {decisionError && (
            <div
              role="alert"
              className="px-3 py-2 rounded-[8px] text-[12.5px] bg-[var(--danger-soft)] text-[var(--danger)]"
            >
              {decisionError}
            </div>
          )}

          <div className="space-y-1">
            <label
              htmlFor="decision-protocol"
              className="block text-[12px] font-medium text-[var(--text-secondary)]"
            >
              {t('models.decisionProtocol')}
            </label>
            <Select
              id="decision-protocol"
              value={decisionForm.protocol}
              onChange={(e) => handleDecisionProtocolChange(e.target.value as DecisionProtocol)}
            >
              <option value="openai_decisions">
                {providerLabel('openai_decisions', language)}
              </option>
              <option value="systemone">{providerLabel('systemone', language)}</option>
              <option value="gemini_decisions">
                {providerLabel('gemini_decisions', language)}
              </option>
            </Select>
          </div>

          <div className="space-y-1">
            <label
              htmlFor="decision-base-url"
              className="block text-[12px] font-medium text-[var(--text-secondary)]"
            >
              {t('models.baseUrl')}
            </label>
            <Input
              id="decision-base-url"
              mono
              value={decisionForm.base_url}
              onChange={(e) => setDecisionForm((prev) => ({ ...prev, base_url: e.target.value }))}
            />
          </div>

          <div className="space-y-1">
            <label
              htmlFor="decision-api-key"
              className="block text-[12px] font-medium text-[var(--text-secondary)]"
            >
              {t('models.apiKey')}
            </label>
            <Input
              id="decision-api-key"
              type="password"
              autoComplete="new-password"
              value={decisionForm.api_key}
              placeholder={secretPlaceholder(
                Boolean(decision?.has_api_key),
                decision?.api_key_masked,
                t('models.apiKeyPlaceholder'),
                language,
              )}
              onChange={(e) => setDecisionForm((prev) => ({ ...prev, api_key: e.target.value }))}
            />
          </div>

          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
            <div className="space-y-1">
              <label
                htmlFor="decision-model-id"
                className="block text-[12px] font-medium text-[var(--text-secondary)]"
              >
                {t('models.modelId')}
              </label>
              <Input
                id="decision-model-id"
                mono
                value={decisionForm.model_id}
                onChange={(e) => setDecisionForm((prev) => ({ ...prev, model_id: e.target.value }))}
              />
            </div>
            <div className="space-y-1">
              <label
                htmlFor="decision-display-name"
                className="block text-[12px] font-medium text-[var(--text-secondary)]"
              >
                {t('models.displayName')}
              </label>
              <Input
                id="decision-display-name"
                value={decisionForm.display_name}
                placeholder={t('common.optional')}
                onChange={(e) =>
                  setDecisionForm((prev) => ({ ...prev, display_name: e.target.value }))
                }
              />
            </div>
          </div>

          <div className="space-y-1">
            <label
              htmlFor="decision-price"
              className="block text-[12px] font-medium text-[var(--text-secondary)]"
            >
              {t('models.priceInput')}
            </label>
            <Input
              id="decision-price"
              type="number"
              step="0.01"
              min={0}
              className="tnum"
              value={decisionForm.price_input}
              onChange={(e) =>
                setDecisionForm((prev) => ({ ...prev, price_input: e.target.value }))
              }
            />
            <p className="text-[11.5px] text-[var(--text-muted)]">{t('models.decisionPriceHint')}</p>
          </div>

          <div className="flex items-center justify-between gap-2 pt-1">
            <span className="text-[13px] text-[var(--text-primary)]">
              {t('models.decisionAllowPrivate')}
            </span>
            <Switch
              checked={decisionForm.allow_private_ip}
              ariaLabel={t('models.decisionAllowPrivate')}
              onChange={(v) => setDecisionForm((prev) => ({ ...prev, allow_private_ip: v }))}
            />
          </div>

          {decisionTestResult && (
            <div
              role="status"
              className={[
                'flex items-center gap-2 px-3 py-2 rounded-[8px] text-[12.5px] tnum',
                decisionTestResult.ok
                  ? 'bg-[var(--success-soft)] text-[var(--success)]'
                  : 'bg-[var(--danger-soft)] text-[var(--danger)]',
              ].join(' ')}
            >
              {decisionTestResult.ok ? (
                <CheckCircle2 size={14} strokeWidth={1.7} className="shrink-0" />
              ) : (
                <AlertCircle size={14} strokeWidth={1.7} className="shrink-0" />
              )}
              <span className="truncate">{decisionTestResult.message}</span>
            </div>
          )}
        </div>
      </Modal>

      {/* Embedding Model Modal (MD 480px) */}
      <Modal
        open={embeddingModalOpen}
        onClose={() => setEmbeddingModalOpen(false)}
        title={t('models.embeddingModalTitle')}
        size="md"
        busy={embeddingSaving}
        closeLabel={t('common.close')}
        footer={
          <>
            <Button
              variant="secondary"
              loading={embeddingTesting}
              disabled={embeddingSaving}
              onClick={() => void handleTestEmbedding()}
            >
              {embeddingTesting ? t('common.testing') : t('common.testConnection')}
            </Button>
            <div className="flex items-center gap-2">
              <Button
                variant="secondary"
                disabled={embeddingSaving}
                onClick={() => setEmbeddingModalOpen(false)}
              >
                {t('common.cancel')}
              </Button>
              <Button
                variant="primary"
                loading={embeddingSaving}
                onClick={handleRequestSaveEmbedding}
              >
                {embeddingSaving ? t('common.saving') : t('common.save')}
              </Button>
            </div>
          </>
        }
      >
        <div className="space-y-3.5">
          {embeddingError && (
            <div
              role="alert"
              className="px-3 py-2 rounded-[8px] text-[12.5px] bg-[var(--danger-soft)] text-[var(--danger)]"
            >
              {embeddingError}
            </div>
          )}

          <div className="space-y-1">
            <label
              htmlFor="embedding-provider"
              className="block text-[12px] font-medium text-[var(--text-secondary)]"
            >
              {t('models.provider')}
            </label>
            <Select
              id="embedding-provider"
              value={embeddingForm.provider}
              onChange={(e) =>
                setEmbeddingForm((prev) => ({
                  ...prev,
                  provider: e.target.value as EmbeddingProvider,
                }))
              }
            >
              <option value="openai_compat">{providerLabel('openai_compat', language)}</option>
              <option value="gemini">{providerLabel('gemini', language)}</option>
            </Select>
          </div>

          <div className="space-y-1">
            <label
              htmlFor="embedding-base-url"
              className="block text-[12px] font-medium text-[var(--text-secondary)]"
            >
              {t('models.baseUrl')}
            </label>
            <Input
              id="embedding-base-url"
              mono
              value={embeddingForm.base_url}
              placeholder={t('models.baseUrlPlaceholder')}
              onChange={(e) => setEmbeddingForm((prev) => ({ ...prev, base_url: e.target.value }))}
            />
          </div>

          <div className="space-y-1">
            <label
              htmlFor="embedding-api-key"
              className="block text-[12px] font-medium text-[var(--text-secondary)]"
            >
              {t('models.apiKey')}
            </label>
            <Input
              id="embedding-api-key"
              type="password"
              autoComplete="new-password"
              value={embeddingForm.api_key}
              placeholder={secretPlaceholder(
                Boolean(embedding?.has_api_key),
                embedding?.api_key_masked,
                t('models.apiKeyPlaceholder'),
                language,
              )}
              onChange={(e) => setEmbeddingForm((prev) => ({ ...prev, api_key: e.target.value }))}
            />
          </div>

          <div className="grid grid-cols-1 sm:grid-cols-2 gap-3">
            <div className="space-y-1">
              <label
                htmlFor="embedding-model-id"
                className="block text-[12px] font-medium text-[var(--text-secondary)]"
              >
                {t('models.modelId')}
              </label>
              <Input
                id="embedding-model-id"
                mono
                value={embeddingForm.provider_model_id}
                onChange={(e) =>
                  setEmbeddingForm((prev) => ({ ...prev, provider_model_id: e.target.value }))
                }
              />
            </div>
            <div className="space-y-1">
              <label
                htmlFor="embedding-display-name"
                className="block text-[12px] font-medium text-[var(--text-secondary)]"
              >
                {t('models.displayName')}
              </label>
              <Input
                id="embedding-display-name"
                value={embeddingForm.display_name}
                placeholder={t('common.optional')}
                onChange={(e) =>
                  setEmbeddingForm((prev) => ({ ...prev, display_name: e.target.value }))
                }
              />
            </div>
          </div>

          <div className="grid grid-cols-2 gap-3">
            <div className="space-y-1">
              <label
                htmlFor="embedding-dims"
                className="block text-[12px] font-medium text-[var(--text-secondary)]"
              >
                {t('models.embeddingDimensions')}
              </label>
              <Input
                id="embedding-dims"
                type="number"
                min={1}
                max={4096}
                className="tnum"
                value={embeddingForm.dimensions}
                onChange={(e) =>
                  setEmbeddingForm((prev) => ({ ...prev, dimensions: e.target.value }))
                }
              />
            </div>
            <div className="space-y-1">
              <label
                htmlFor="embedding-price"
                className="block text-[12px] font-medium text-[var(--text-secondary)]"
              >
                {t('models.priceInput')}
              </label>
              <Input
                id="embedding-price"
                type="number"
                step="0.01"
                min={0}
                className="tnum"
                value={embeddingForm.price_input}
                onChange={(e) =>
                  setEmbeddingForm((prev) => ({ ...prev, price_input: e.target.value }))
                }
              />
            </div>
          </div>

          {embeddingTestResult && (
            <div
              role="status"
              className={[
                'flex items-center gap-2 px-3 py-2 rounded-[8px] text-[12.5px] tnum',
                embeddingTestResult.ok
                  ? 'bg-[var(--success-soft)] text-[var(--success)]'
                  : 'bg-[var(--danger-soft)] text-[var(--danger)]',
              ].join(' ')}
            >
              {embeddingTestResult.ok ? (
                <CheckCircle2 size={14} strokeWidth={1.7} className="shrink-0" />
              ) : (
                <AlertCircle size={14} strokeWidth={1.7} className="shrink-0" />
              )}
              <span className="truncate">{embeddingTestResult.message}</span>
            </div>
          )}
        </div>

        {/* Nested Rebuild Warning Modal (depth 2) */}
        <ConfirmModal
          open={embeddingRebuildConfirmOpen}
          onClose={() => setEmbeddingRebuildConfirmOpen(false)}
          title={t('models.embeddingRebuildTitle')}
          description={t('models.embeddingRebuildDesc')}
          confirmLabel={t('common.saveAnyway')}
          confirmVariant="primary"
          busy={embeddingSaving}
          onConfirm={() => void commitEmbeddingSave()}
        />
      </Modal>
    </div>
  );
}
