import { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { RefreshCw } from 'lucide-react';
import { APIError, getAdminUsage, listAdminModels, listAdminUsers } from '../api/client';
import type {
  AdminModelDTO,
  AdminUsageResponse,
  TokenUsageSummary,
  UsageCallType,
  UserDTO,
} from '../api/types';
import { Button } from '../components/ui/Button';
import { Card, CardRow } from '../components/ui/Card';
import { Input } from '../components/ui/Input';
import { Select } from '../components/ui/Select';
import { useI18n } from '../i18n/I18nProvider';
import {
  callGroupLabel,
  callTypeLabel,
  formatDateInputValue,
  formatInt,
  formatPercent,
  formatUsdFromMicros,
  localDateToRFC3339,
  providerLabel,
} from '../utils/format';

type UsageDimension = 'group' | 'type' | 'user' | 'model';
type QuickRange = '7d' | '30d' | 'custom';

const ALL_CALL_TYPES: readonly UsageCallType[] = [
  'chat_main',
  'memory_extract',
  'memory_sleep',
  'memory_rewrite',
  'topic_routing',
  'context_compact',
  'memory_embedding',
  'scheduled_run',
  'tool_search',
];

const EMPTY_SUMMARY: TokenUsageSummary = {
  request_count: 0,
  input_tokens: 0,
  cache_write_tokens: 0,
  cache_read_tokens: 0,
  output_tokens: 0,
  cache_hit_rate: 0,
  cost_usd_micros: 0,
};

function computeDateRange(days: number): { from: string; to: string } {
  const now = new Date();
  const from = new Date(now.getTime() - (days - 1) * 24 * 60 * 60 * 1000);
  return {
    from: formatDateInputValue(from),
    to: formatDateInputValue(now),
  };
}

function errorMessage(err: unknown, fallback: string): string {
  if (err instanceof APIError && err.message) return err.message;
  if (err instanceof Error && err.message) return err.message;
  return fallback;
}

interface DimensionRow {
  key: string;
  primary: string;
  secondary?: string;
  provider?: string;
  summary: TokenUsageSummary;
}

export function UsageTab() {
  const { t, language } = useI18n();

  const initialRange = useMemo(() => computeDateRange(7), []);
  const [quickRange, setQuickRange] = useState<QuickRange>('7d');
  const [fromDate, setFromDate] = useState(initialRange.from);
  const [toDate, setToDate] = useState(initialRange.to);
  const [selectedUserId, setSelectedUserId] = useState('');
  const [selectedModelId, setSelectedModelId] = useState('');
  const [selectedCallType, setSelectedCallType] = useState('');
  const [dimension, setDimension] = useState<UsageDimension>('group');

  const [users, setUsers] = useState<UserDTO[]>([]);
  const [models, setModels] = useState<AdminModelDTO[]>([]);
  const [usage, setUsage] = useState<AdminUsageResponse | null>(null);
  const [loading, setLoading] = useState(true);
  const [loadError, setLoadError] = useState<string | null>(null);
  const requestSeqRef = useRef(0);
  const abortControllerRef = useRef<AbortController | null>(null);

  // Load filter options once
  useEffect(() => {
    let active = true;
    void Promise.all([
      listAdminUsers().catch(() => []),
      listAdminModels().catch(() => []),
    ]).then(([uList, mList]) => {
      if (!active) return;
      setUsers(uList);
      setModels(mList);
    });
    return () => {
      active = false;
    };
  }, []);

  const loadUsage = useCallback(async () => {
    abortControllerRef.current?.abort();
    const controller = new AbortController();
    abortControllerRef.current = controller;
    const seq = ++requestSeqRef.current;

    setLoading(true);
    setLoadError(null);
    try {
      const res = await getAdminUsage(
        {
          from: fromDate ? localDateToRFC3339(fromDate, false) : undefined,
          to: toDate ? localDateToRFC3339(toDate, true) : undefined,
          user_id: selectedUserId || undefined,
          model_id: selectedModelId || undefined,
          call_type: selectedCallType || undefined,
        },
        controller.signal,
      );
      if (controller.signal.aborted || seq !== requestSeqRef.current) return;
      setUsage(res);
    } catch (err) {
      if (controller.signal.aborted || seq !== requestSeqRef.current) return;
      setLoadError(errorMessage(err, t('common.loadFailed')));
    } finally {
      if (!controller.signal.aborted && seq === requestSeqRef.current) {
        setLoading(false);
      }
    }
  }, [fromDate, toDate, selectedUserId, selectedModelId, selectedCallType, t]);

  useEffect(() => {
    void loadUsage();
    return () => {
      abortControllerRef.current?.abort();
    };
  }, [loadUsage]);

  const handleSelectQuickRange = (days: 7 | 30) => {
    const range = computeDateRange(days);
    setQuickRange(days === 7 ? '7d' : '30d');
    setFromDate(range.from);
    setToDate(range.to);
  };

  const total = usage?.total ?? EMPTY_SUMMARY;

  const rows: DimensionRow[] = useMemo(() => {
    if (!usage) return [];
    if (dimension === 'group') {
      return (usage.by_call_group ?? []).map((row) => ({
        key: row.group,
        primary: callGroupLabel(row.group, language),
        summary: row.summary,
      }));
    }
    if (dimension === 'type') {
      return (usage.by_call_type ?? []).map((row) => ({
        key: row.call_type,
        primary: callTypeLabel(row.call_type, language),
        secondary: callGroupLabel(row.group, language),
        summary: row.summary,
      }));
    }
    if (dimension === 'user') {
      return (usage.by_user ?? []).map((row) => ({
        key: row.user_id || row.email,
        primary: row.nickname || row.email || row.user_id,
        secondary: row.email && row.nickname ? row.email : undefined,
        summary: row.summary,
      }));
    }
    return (usage.by_model ?? []).map((row, idx) => ({
      key: `${row.provider}-${row.model_name}-${idx}`,
      primary: row.model_name,
      provider: providerLabel(row.provider, language),
      summary: row.summary,
    }));
  }, [usage, dimension, language]);

  const dimensionTabs: Array<{ id: UsageDimension; label: string }> = [
    { id: 'group', label: t('usage.dimGroup') },
    { id: 'type', label: t('usage.dimType') },
    { id: 'user', label: t('usage.dimUser') },
    { id: 'model', label: t('usage.dimModel') },
  ];

  return (
    <div className="space-y-5">
      {/* Filter Bar */}
      <Card className="p-3.5 space-y-3">
        <div className="flex flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-1.5">
            <button
              type="button"
              onClick={() => handleSelectQuickRange(7)}
              className={[
                'h-8 px-3 rounded-[7px] text-[12.5px] font-medium transition-colors cursor-pointer fairy-focus-ring',
                quickRange === '7d'
                  ? 'bg-[var(--accent-bg)] text-[var(--accent-fg)]'
                  : 'bg-[var(--bg-well)] text-[var(--text-secondary)] hover:bg-[var(--ink-hover)]',
              ].join(' ')}
            >
              {t('usage.last7d')}
            </button>
            <button
              type="button"
              onClick={() => handleSelectQuickRange(30)}
              className={[
                'h-8 px-3 rounded-[7px] text-[12.5px] font-medium transition-colors cursor-pointer fairy-focus-ring',
                quickRange === '30d'
                  ? 'bg-[var(--accent-bg)] text-[var(--accent-fg)]'
                  : 'bg-[var(--bg-well)] text-[var(--text-secondary)] hover:bg-[var(--ink-hover)]',
              ].join(' ')}
            >
              {t('usage.last30d')}
            </button>
          </div>

          <div className="grid grid-cols-2 gap-2 w-full sm:w-auto sm:flex sm:items-center">
            <Input
              type="date"
              aria-label={t('usage.from')}
              className="tnum text-[12.5px] sm:w-[144px]"
              value={fromDate}
              onChange={(e) => {
                setQuickRange('custom');
                setFromDate(e.target.value);
              }}
            />
            <Input
              type="date"
              aria-label={t('usage.to')}
              className="tnum text-[12.5px] sm:w-[144px]"
              value={toDate}
              onChange={(e) => {
                setQuickRange('custom');
                setToDate(e.target.value);
              }}
            />
          </div>
        </div>

        <div className="grid grid-cols-1 sm:grid-cols-3 gap-2.5">
          <Select
            aria-label={t('usage.allUsers')}
            value={selectedUserId}
            onChange={(e) => setSelectedUserId(e.target.value)}
          >
            <option value="">{t('usage.allUsers')}</option>
            {users.map((u) => (
              <option key={u.id} value={u.id}>
                {u.nickname ? `${u.nickname} (${u.email})` : u.email}
              </option>
            ))}
          </Select>

          <Select
            aria-label={t('usage.allModels')}
            value={selectedModelId}
            onChange={(e) => setSelectedModelId(e.target.value)}
          >
            <option value="">{t('usage.allModels')}</option>
            {models.map((m) => (
              <option key={m.id} value={m.id}>
                {m.display_name || m.provider_model_id}
              </option>
            ))}
          </Select>

          <Select
            aria-label={t('usage.allCallTypes')}
            value={selectedCallType}
            onChange={(e) => setSelectedCallType(e.target.value)}
          >
            <option value="">{t('usage.allCallTypes')}</option>
            {ALL_CALL_TYPES.map((ct) => (
              <option key={ct} value={ct}>
                {callTypeLabel(ct, language)}
              </option>
            ))}
          </Select>
        </div>
      </Card>

      {/* 4 KPI Cards (2x2 mobile / 4-col desktop, all tnum) */}
      <div className="grid grid-cols-2 lg:grid-cols-4 gap-3">
        <Card className="p-4 flex flex-col justify-between gap-1.5">
          <span className="text-[12px] font-medium text-[var(--text-muted)]">
            {t('usage.totalCost')}
          </span>
          <span className="text-[22px] font-semibold tracking-[-0.02em] text-[var(--text-primary)] tnum">
            {formatUsdFromMicros(total.cost_usd_micros)}
          </span>
          <span className="text-[11.5px] text-[var(--text-muted)] tnum">
            {formatInt(total.request_count)} {t('usage.colRequests')}
          </span>
        </Card>

        <Card className="p-4 flex flex-col justify-between gap-1.5">
          <span className="text-[12px] font-medium text-[var(--text-muted)]">
            {t('usage.inputTokens')}
          </span>
          <div className="space-y-0.5 text-[12px] tnum">
            <div className="flex items-center justify-between gap-2">
              <span className="text-[var(--text-muted)]">{t('usage.inputDirect')}</span>
              <span className="font-medium text-[var(--text-primary)]">
                {formatInt(total.input_tokens)}
              </span>
            </div>
            <div className="flex items-center justify-between gap-2">
              <span className="text-[var(--text-muted)]">{t('usage.cacheRead')}</span>
              <span className="font-medium text-[var(--text-primary)]">
                {formatInt(total.cache_read_tokens)}
              </span>
            </div>
            <div className="flex items-center justify-between gap-2">
              <span className="text-[var(--text-muted)]">{t('usage.cacheWrite')}</span>
              <span className="font-medium text-[var(--text-primary)]">
                {formatInt(total.cache_write_tokens)}
              </span>
            </div>
          </div>
        </Card>

        <Card className="p-4 flex flex-col justify-between gap-1.5">
          <span className="text-[12px] font-medium text-[var(--text-muted)]">
            {t('usage.outputTokens')}
          </span>
          <span className="text-[22px] font-semibold tracking-[-0.02em] text-[var(--text-primary)] tnum">
            {formatInt(total.output_tokens)}
          </span>
          <span className="text-[11.5px] text-[var(--text-muted)]">&nbsp;</span>
        </Card>

        <Card className="p-4 flex flex-col justify-between gap-1.5">
          <span className="text-[12px] font-medium text-[var(--text-muted)]">
            {t('usage.cacheHitRate')}
          </span>
          <span className="text-[22px] font-semibold tracking-[-0.02em] text-[var(--text-primary)] tnum">
            {formatPercent(total.cache_hit_rate)}
          </span>
          <span className="text-[11.5px] text-[var(--text-muted)]">&nbsp;</span>
        </Card>
      </div>

      {/* 4-Dimension Segmented Tabs + Breakdown */}
      <Card>
        <div className="px-4 py-3 border-b border-[var(--border-subtle)] flex items-center justify-between gap-2">
          <div
            role="tablist"
            aria-label={t('usage.title')}
            className="flex items-center gap-1 overflow-x-auto no-scrollbar"
          >
            {dimensionTabs.map((tab) => {
              const selected = dimension === tab.id;
              return (
                <button
                  key={tab.id}
                  type="button"
                  role="tab"
                  aria-selected={selected}
                  onClick={() => setDimension(tab.id)}
                  className={[
                    'shrink-0 h-8 px-3 rounded-[7px] text-[13px] font-medium transition-colors cursor-pointer fairy-focus-ring',
                    selected
                      ? 'bg-[var(--ink-selected)] text-[var(--text-primary)]'
                      : 'text-[var(--text-secondary)] hover:bg-[var(--ink-hover)]',
                  ].join(' ')}
                >
                  {tab.label}
                </button>
              );
            })}
          </div>
          <Button
            variant="ghost"
            size="icon"
            aria-label={t('common.refresh')}
            onClick={() => void loadUsage()}
          >
            <RefreshCw size={14} strokeWidth={1.6} />
          </Button>
        </div>

        {loading ? (
          <CardRow>
            <span className="text-[13.5px] text-[var(--text-muted)]">{t('common.loading')}</span>
          </CardRow>
        ) : loadError ? (
          <CardRow>
            <div className="flex items-center justify-between gap-3">
              <span className="text-[13.5px] text-[var(--danger)]">{loadError}</span>
              <Button variant="secondary" onClick={() => void loadUsage()}>
                {t('common.refresh')}
              </Button>
            </div>
          </CardRow>
        ) : rows.length === 0 ? (
          <CardRow>
            <span className="text-[13.5px] text-[var(--text-muted)]">{t('usage.empty')}</span>
          </CardRow>
        ) : (
          <>
            {/* Desktop Table (>= 768px) */}
            <div className="hidden md:block overflow-x-auto">
              <table className="w-full border-collapse text-left">
                <thead>
                  <tr className="border-b border-[var(--border-subtle)] text-[11.5px] font-medium text-[var(--text-muted)]">
                    <th className="px-4 py-2.5 font-medium">{t('usage.colName')}</th>
                    {dimension === 'model' && (
                      <th className="px-3 py-2.5 font-medium">{t('usage.colProvider')}</th>
                    )}
                    <th className="px-3 py-2.5 font-medium text-right">{t('usage.colRequests')}</th>
                    <th className="px-3 py-2.5 font-medium text-right">{t('usage.colInput')}</th>
                    <th className="px-3 py-2.5 font-medium text-right">{t('usage.colCacheRead')}</th>
                    <th className="px-3 py-2.5 font-medium text-right">{t('usage.colOutput')}</th>
                    <th className="px-3 py-2.5 font-medium text-right">{t('usage.colHitRate')}</th>
                    <th className="px-4 py-2.5 font-medium text-right">{t('usage.colCost')}</th>
                  </tr>
                </thead>
                <tbody className="divide-y divide-[var(--border-subtle)]">
                  {rows.map((row) => (
                    <tr key={row.key} className="hover:bg-[var(--ink-hover)]/40 transition-colors">
                      <td className="px-4 py-3">
                        <div className="text-[13px] font-medium text-[var(--text-primary)]">
                          {row.primary}
                        </div>
                        {row.secondary && (
                          <div className="text-[11.5px] text-[var(--text-muted)]">
                            {row.secondary}
                          </div>
                        )}
                      </td>
                      {dimension === 'model' && (
                        <td className="px-3 py-3 text-[12.5px] text-[var(--text-secondary)] whitespace-nowrap">
                          {row.provider}
                        </td>
                      )}
                      <td className="px-3 py-3 text-[12.5px] text-[var(--text-secondary)] text-right tnum">
                        {formatInt(row.summary.request_count)}
                      </td>
                      <td className="px-3 py-3 text-[12.5px] text-[var(--text-secondary)] text-right tnum">
                        {formatInt(row.summary.input_tokens)}
                      </td>
                      <td className="px-3 py-3 text-[12.5px] text-[var(--text-secondary)] text-right tnum">
                        {formatInt(row.summary.cache_read_tokens)}
                      </td>
                      <td className="px-3 py-3 text-[12.5px] text-[var(--text-secondary)] text-right tnum">
                        {formatInt(row.summary.output_tokens)}
                      </td>
                      <td className="px-3 py-3 text-[12.5px] text-[var(--text-secondary)] text-right tnum">
                        {formatPercent(row.summary.cache_hit_rate)}
                      </td>
                      <td className="px-4 py-3 text-[13px] font-medium text-[var(--text-primary)] text-right tnum">
                        {formatUsdFromMicros(row.summary.cost_usd_micros)}
                      </td>
                    </tr>
                  ))}
                </tbody>
              </table>
            </div>

            {/* Mobile Stacked Cards (< 768px) */}
            <div className="md:hidden divide-y divide-[var(--border-subtle)]">
              {rows.map((row) => (
                <div key={row.key} className="p-3.5 space-y-2">
                  <div className="flex items-start justify-between gap-2">
                    <div className="min-w-0">
                      <div className="text-[13.5px] font-medium text-[var(--text-primary)] truncate">
                        {row.primary}
                      </div>
                      {(row.provider || row.secondary) && (
                        <div className="text-[12px] text-[var(--text-muted)] truncate">
                          {row.provider || row.secondary}
                        </div>
                      )}
                    </div>
                    <span className="text-[14px] font-semibold text-[var(--text-primary)] tnum shrink-0">
                      {formatUsdFromMicros(row.summary.cost_usd_micros)}
                    </span>
                  </div>
                  <div className="grid grid-cols-2 gap-x-4 gap-y-1 text-[12px] tnum">
                    <div className="flex justify-between">
                      <span className="text-[var(--text-muted)]">{t('usage.colRequests')}</span>
                      <span>{formatInt(row.summary.request_count)}</span>
                    </div>
                    <div className="flex justify-between">
                      <span className="text-[var(--text-muted)]">{t('usage.colHitRate')}</span>
                      <span>{formatPercent(row.summary.cache_hit_rate)}</span>
                    </div>
                    <div className="flex justify-between">
                      <span className="text-[var(--text-muted)]">{t('usage.colInput')}</span>
                      <span>{formatInt(row.summary.input_tokens)}</span>
                    </div>
                    <div className="flex justify-between">
                      <span className="text-[var(--text-muted)]">{t('usage.colOutput')}</span>
                      <span>{formatInt(row.summary.output_tokens)}</span>
                    </div>
                  </div>
                </div>
              ))}
            </div>
          </>
        )}
      </Card>
    </div>
  );
}
